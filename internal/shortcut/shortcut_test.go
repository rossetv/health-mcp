package shortcut

import (
	"bytes"
	"cmp"
	"encoding/xml"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/rossetv/health-mcp/internal/kinds"
)

// decode reads an XML property list back.
func decode(t *testing.T, data []byte) any {
	t.Helper()
	d := xml.NewDecoder(bytes.NewReader(data))
	next := func() xml.Token {
		tok, err := d.Token()
		if err != nil {
			t.Fatalf("property list: %v", err)
		}
		return tok
	}
	chars := func() string {
		var s strings.Builder
		for {
			switch tok := next().(type) {
			case xml.CharData:
				s.Write(tok)
			case xml.EndElement:
				return s.String()
			}
		}
	}
	var read func(xml.StartElement) any
	// inner gives the next element inside the current one, or false at its end.
	inner := func() (xml.StartElement, bool) {
		for {
			switch tok := next().(type) {
			case xml.StartElement:
				return tok, true
			case xml.EndElement:
				return xml.StartElement{}, false
			}
		}
	}
	read = func(e xml.StartElement) any {
		switch e.Name.Local {
		case "dict":
			out := map[string]any{}
			for _, ok := inner(); ok; _, ok = inner() {
				name := chars()
				v, _ := inner()
				out[name] = read(v)
			}
			return out
		case "array":
			out := []any{}
			for v, ok := inner(); ok; v, ok = inner() {
				out = append(out, read(v))
			}
			return out
		case "string":
			return chars()
		case "integer":
			n, _ := strconv.Atoi(chars())
			return n
		case "real":
			n, _ := strconv.ParseFloat(chars(), 64)
			return n
		case "true", "false":
			chars()
			return e.Name.Local == "true"
		}
		t.Fatalf("element %q", e.Name.Local)
		return nil
	}
	for {
		if _, ok := next().(xml.StartElement); ok {
			v, _ := inner()
			return read(v)
		}
	}
}

// get walks into nested dictionaries and arrays, giving nil where there is nothing.
func get(v any, path ...any) any {
	for _, step := range path {
		switch step := step.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[step]
		case int:
			a, _ := v.([]any)
			if step >= len(a) {
				return nil
			}
			v = a[step]
		}
	}
	return v
}

type action struct {
	name   string
	params any
}

type file struct {
	root    any
	actions []action
	// made holds the index of the action that has each UUID.
	made map[string]int
}

var parsed = sync.OnceValue(File)

func open(t *testing.T) file {
	t.Helper()
	f := file{root: decode(t, parsed()), made: map[string]int{}}
	list, _ := get(f.root, "WFWorkflowActions").([]any)
	for i, a := range list {
		name, _ := get(a, "WFWorkflowActionIdentifier").(string)
		params := get(a, "WFWorkflowActionParameters")
		f.actions = append(f.actions, action{strings.TrimPrefix(name, "is.workflow.actions."), params})
		if uuid, ok := get(params, "UUID").(string); ok {
			f.made[uuid] = i
		}
	}
	return f
}

// source gives the action whose output ref is.
func (f file) source(t *testing.T, ref any) int {
	t.Helper()
	i, ok := f.made[asString(get(ref, "OutputUUID"))]
	if !ok {
		t.Fatalf("not the output of an action: %v", ref)
	}
	return i
}

func asString(v any) string { s, _ := v.(string); return s }

// words gives the plain string of a text with variables, and variables its variables in order.
func words(v any) string { return asString(get(v, "Value", "string")) }

func variable(v any) any { return get(v, "Value", "attachmentsByRange", "{0, 1}") }

func dictionaryKey(ref any) string {
	return asString(get(ref, "Aggrandizements", 1, "DictionaryKey"))
}

// body gives the fields of a request's headers or JSON body.
func body(v any) map[string]any {
	out := map[string]any{}
	items, _ := get(v, "Value", "WFDictionaryFieldValueItems").([]any)
	for _, item := range items {
		out[words(get(item, "WFKey"))] = get(item, "WFValue")
	}
	return out
}

func (f file) path(i int) string {
	if f.actions[i].name != "downloadurl" {
		return ""
	}
	return strings.TrimPrefix(words(get(f.actions[i].params, "WFURL")), "\uFFFC/sync/")
}

func (f file) all(name string) []int {
	var out []int
	for i, a := range f.actions {
		if a.name == name {
			out = append(out, i)
		}
	}
	return out
}

// within gives the actions of the If or Repeat that begins at i.
func (f file) within(i int) []int {
	group := get(f.actions[i].params, "GroupingIdentifier")
	var out []int
	for j := i + 1; j < len(f.actions); j++ {
		if get(f.actions[j].params, "GroupingIdentifier") == group {
			return out
		}
		out = append(out, j)
	}
	return nil
}

// ifs gives, for each If that compares for equality, where it begins by what it compares with.
func (f file) ifs() map[string][]int {
	out := map[string][]int{}
	for _, i := range f.all("conditional") {
		p := f.actions[i].params
		if get(p, "WFControlFlowMode") == 0 && get(p, "WFCondition") == is {
			with := asString(get(p, "WFConditionalActionString"))
			out[with] = append(out[with], i)
		}
	}
	return out
}

func TestEveryRequestCarriesBothHalvesOfTheKey(t *testing.T) {
	f := open(t)
	// The site, the id and the secret are the three words of the set-up code.
	part := func(ref any) any { return get(f.actions[f.source(t, ref)].params, "WFItemIndex") }
	requests := f.all("downloadurl")
	if len(requests) == 0 {
		t.Fatal("no requests")
	}
	for _, i := range requests {
		p := f.actions[i].params
		headers := body(get(p, "WFHTTPHeaders"))
		if part(variable(get(p, "WFURL"))) != 1 ||
			part(variable(headers["CF-Access-Client-Id"])) != 2 ||
			part(variable(headers["CF-Access-Client-Secret"])) != 3 {
			t.Errorf("request %d: address or headers are not the set-up code's", i)
		}
		if get(p, "WFHTTPMethod") != "POST" {
			t.Errorf("request %d is not a POST", i)
		}
	}
}

func TestTheOnlyQuestionAsksForTheSetUpCode(t *testing.T) {
	f := open(t)
	questions, _ := get(f.root, "WFWorkflowImportQuestions").([]any)
	if len(questions) != 1 || get(questions, 0, "ActionIndex") != 0 {
		t.Fatalf("questions: %v", questions)
	}
	first := f.actions[0]
	if first.name != "gettext" || words(get(first.params, "WFTextActionText")) != "" {
		t.Error("the question does not point at an empty Text action")
	}
	if split := f.actions[1]; split.name != "text.split" || f.source(t, get(split.params, "text", "Value")) != 0 {
		t.Error("the answer is not split")
	}
}

func TestNothingInTheFileLooksLikeAnAddressOrAKey(t *testing.T) {
	f := open(t)
	address := regexp.MustCompile(`://|@|\b\d{1,3}(\.\d{1,3}){3}\b|\b[a-z0-9-]+\.(com|net|org|ie|io|dev|local)\b|[0-9a-f]{32}`)
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				// Shortcuts' own action names are dotted.
				if k != "WFWorkflowActionIdentifier" {
					walk(x)
				}
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		case string:
			if address.MatchString(v) {
				t.Errorf("looks like an address or a key: %q", v)
			}
		}
	}
	walk(f.root)
}

func TestEveryKindThatCanBeLoggedHasItsBranch(t *testing.T) {
	f := open(t)
	branches := f.ifs()
	logs := 0
	for _, k := range kinds.All {
		if k.Log == "" {
			continue
		}
		name := k.Name
		if k.Pair != "" {
			name = "blood_pressure"
		}
		if len(branches[name]) != 1 {
			t.Errorf("%s: %d branches", name, len(branches[name]))
			continue
		}
		var log any
		for _, i := range f.within(branches[name][0]) {
			if f.actions[i].name == "health.quantity.log" {
				log = f.actions[i].params
				logs++
			}
		}
		if get(log, "WFQuantitySampleType") != k.Log {
			t.Errorf("%s logs %v", name, get(log, "WFQuantitySampleType"))
		}
		amounts := map[string]string{"WFQuantitySampleQuantity": "value"}
		texts := map[string]string{"WFQuantitySampleDate": "at"}
		if k.Area == kinds.Sleep {
			amounts = nil
			texts["WFCategorySampleEnumeration"], texts["WFSampleEndDate"] = "stage", "end"
		}
		if k.Pair != "" {
			amounts["WFQuantitySampleAdditionalQuantity"] = "value2"
		}
		for param, from := range amounts {
			amount := get(log, param)
			magnitude := get(amount, "Value", "Magnitude")
			// Anything but the bare variable is logged as 0, with no error.
			if get(magnitude, "Type") != "ActionOutput" || get(magnitude, "Value") != nil || dictionaryKey(magnitude) != from {
				t.Errorf("%s: %s is not the bare %s: %v", name, param, from, magnitude)
			}
			if get(amount, "Value", "Unit") != k.LogUnit {
				t.Errorf("%s: unit %v", name, get(amount, "Value", "Unit"))
			}
		}
		for param, from := range texts {
			if dictionaryKey(variable(get(log, param))) != from {
				t.Errorf("%s: %s is not the entry's %s", name, param, from)
			}
		}
	}
	if got := len(f.all("health.quantity.log")); got != logs {
		t.Errorf("%d log actions, %d in branches", got, logs)
	}
}

func TestDoneIsSetOnlyAfterTheLogOfThatEntry(t *testing.T) {
	f := open(t)
	logged := 0
	for i, a := range f.actions {
		if a.name != "setvariable" && a.name != "appendvariable" || get(a.params, "WFVariableName") != "done" {
			continue
		}
		from := f.source(t, get(a.params, "WFInput", "Value"))
		value := get(f.actions[from].params, "WFTextActionText")
		if f.actions[from].name == "gettext" && words(value) == "" {
			continue
		}
		if f.actions[from].name != "gettext" || dictionaryKey(variable(value)) != "id" ||
			from != i-1 || f.actions[i-2].name != "health.quantity.log" {
			t.Errorf("action %d sets done without a log just before", i)
		}
		logged++
	}
	if logs := len(f.all("health.quantity.log")); logged != logs || logs == 0 {
		t.Errorf("done is set after %d of %d logs", logged, logs)
	}
	for i := range f.actions {
		if f.path(i) != "next" {
			continue
		}
		done := variable(body(get(f.actions[i].params, "WFJSONValues"))["done"])
		if get(done, "VariableName") != "done" {
			t.Errorf("request %d does not report done", i)
		}
	}
}

// A done left over from the entry before must not stand for one that was not logged.
func TestDoneIsEmptiedAfterEachReport(t *testing.T) {
	f := open(t)
	loop := f.within(f.all("repeat.count")[0])
	if len(loop) < 2 || f.path(loop[0]) != "next" || f.actions[loop[1]].name != "setvariable" {
		t.Fatal("the loop does not start by asking and emptying done")
	}
	from := f.source(t, get(f.actions[loop[1]].params, "WFInput", "Value"))
	if words(get(f.actions[from].params, "WFTextActionText")) != "" {
		t.Error("done is not emptied")
	}
}

func TestEveryFindHasATypeAndADateRow(t *testing.T) {
	f := open(t)
	finds := f.all("filter.health.quantity")
	if len(finds) == 0 {
		t.Fatal("no Find")
	}
	for _, i := range finds {
		rows := get(f.actions[i].params, "WFContentItemFilter", "Value", "WFActionParameterFilterTemplates")
		if get(rows, 0, "Property") != "Type" || asString(get(rows, 0, "Values", "Enumeration", "Value")) == "" ||
			get(rows, 1, "Property") != "Start Date" {
			t.Errorf("Find %d: %v", i, rows)
		}
		// 1001 is "in the last", 1003 "is between".
		dates := []any{get(rows, 1, "Values", "Number")}
		if get(rows, 1, "Operator") == 1003 {
			dates = []any{get(rows, 1, "Values", "Date", "Value"), get(rows, 1, "Values", "AnotherDate", "Value")}
		} else if get(rows, 1, "Operator") != 1001 {
			t.Errorf("Find %d compares dates by %v", i, get(rows, 1, "Operator"))
		}
		if slices.Contains(dates, nil) {
			t.Errorf("Find %d has no dates: %v", i, rows)
		}
	}
}

func TestEveryIfComparesTheResultOfATextAction(t *testing.T) {
	f := open(t)
	ifs := 0
	for _, i := range f.all("conditional") {
		p := f.actions[i].params
		if get(p, "WFControlFlowMode") != 0 {
			continue
		}
		ifs++
		ref := get(p, "WFInput", "Variable", "Value")
		if f.actions[f.source(t, ref)].name != "gettext" || get(ref, "Aggrandizements") != nil {
			t.Errorf("If %d does not compare plain text", i)
		}
	}
	if ifs == 0 {
		t.Fatal("no If")
	}
}

func TestARunAsksForEntriesBeforeItReads(t *testing.T) {
	f := open(t)
	var order []string
	for i, a := range f.actions {
		switch a.name {
		case "downloadurl":
			order = append(order, f.path(i))
		case "filter.health.quantity":
			order = append(order, "find")
		case "repeat.count":
			order = append(order, "repeat")
		}
	}
	// The second repeat marker closes the loop, and the next after it only reports.
	head := []string{"find", "start", "repeat", "next", "repeat", "next", "find"}
	if len(order) < len(head)+2 || !slices.Equal(order[:len(head)], head) ||
		!slices.Equal(order[len(order)-2:], []string{"find", "end"}) {
		t.Fatalf("order: %v", order)
	}

	loop := f.actions[f.all("repeat.count")[0]].params
	promised := f.source(t, get(loop, "WFRepeatCount", "Value"))
	if dictionaryKey(variable(get(f.actions[promised].params, "WFNumberActionNumber"))) != "entries" {
		t.Error("the loop is not as long as the entries promised")
	}

	finds := f.all("filter.health.quantity")
	steps, _ := kinds.ByName("steps")
	for path, find := range map[string]int{"start": finds[0], "end": finds[len(finds)-1]} {
		p := f.actions[find].params
		if get(p, "WFContentItemFilter", "Value", "WFActionParameterFilterTemplates", 0, "Values", "Enumeration", "Value") != steps.Find ||
			get(p, "WFContentItemLimitNumber") != 1 || get(p, "WFContentItemSortOrder") != "Latest First" {
			t.Errorf("%s: the proof is not the newest steps reading", path)
		}
		i := slices.IndexFunc(f.all("downloadurl"), func(i int) bool { return f.path(i) == path })
		proof := variable(body(get(f.actions[f.all("downloadurl")[i]].params, "WFJSONValues"))["proof"])
		if f.source(t, proof) != find || get(proof, "Aggrandizements", 0, "PropertyName") != "Start Date" {
			t.Errorf("%s does not send that reading's start", path)
		}
	}
}

func TestEachKindIsReadAsTheServerAsks(t *testing.T) {
	f := open(t)
	got := map[string][]string{}
	// Each way reads the time of so many Watches, and then that of every source.
	for way, watches := range map[string][]string{"readings": nil, "hours": nil, "watch": {"watch"}, "watches": {"watch", "watch2"}} {
		for _, start := range f.ifs()[way] {
			var finds []int
			var send int
			for _, i := range f.within(start) {
				switch f.actions[i].name {
				case "filter.health.quantity":
					finds = append(finds, i)
				case "downloadurl":
					send = i
				}
			}
			if len(finds) != len(watches)+1 {
				t.Fatalf("%s reads %d times", way, len(finds))
			}
			sent := body(get(f.actions[send].params, "WFJSONValues"))
			for n, find := range finds {
				p := f.actions[find].params
				rows := get(p, "WFContentItemFilter", "Value", "WFActionParameterFilterTemplates")
				name := asString(get(rows, 0, "Values", "Enumeration", "Value"))

				group, _ := get(p, "WFHKSampleFilteringGroupBy").(string)
				if (way == "readings") != (group == "") || group != "" && (group != "Hour" || get(p, "WFHKSampleFilteringFillMissing") != false) {
					t.Errorf("%s %s is grouped by %q", name, way, group)
				}
				var asked any
				for side, name := range map[string]string{"Date": "from", "AnotherDate": "to"} {
					said := get(rows, 1, "Values", side, "Value")
					if dictionaryKey(said) != name {
						t.Errorf("%s: %s is not what the server says as %s", way, side, name)
					}
					asked = f.actions[f.source(t, said)].params
				}
				source := get(rows, 2)
				if n == len(watches) && source != nil {
					t.Errorf("%s %s: the last read leaves sources out", name, way)
				}
				if n < len(watches) {
					said := variable(get(source, "Values", "Enumeration", "Value"))
					if get(source, "Property") != "Source" || get(source, "Operator") != is || dictionaryKey(said) != watches[n] ||
						!reflect.DeepEqual(f.actions[f.source(t, said)].params, asked) {
						t.Errorf("%s %s: read %d is not of the source the server names", name, way, n)
					}
				}

				for kind, columns := range body(get(sent["kinds"], "Value")) {
					k, ok := kinds.ByName(kind)
					if !ok || k.Find != name || get(asked, "WFDictionaryKey") != kind {
						t.Errorf("%s is sent as %q, over the dates of %v", name, kind, get(asked, "WFDictionaryKey"))
					}
					cols := body(get(columns, "Value"))
					if n < len(watches) {
						cols = body(get(cols[watches[n]], "Value"))
					} else {
						got[name] = append(got[name], way)
					}
					for column, property := range map[string]string{"kind": "Type", "value": "Value", "unit": "Unit",
						"start": "Start Date", "end": "End Date", "source": "Source"} {
						ref := variable(cols[column])
						if get(ref, "Aggrandizements", 0, "PropertyName") != property || f.source(t, ref) != find {
							t.Errorf("%s %s: column %s", name, way, column)
						}
					}
				}
			}
		}
	}
	for _, k := range kinds.All {
		want := []string{"readings"}
		if k.ByHour {
			want = []string{"hours", "watch", "watches"}
		}
		ways := got[k.Find]
		slices.Sort(ways)
		if !slices.Equal(ways, want) {
			t.Errorf("%s is read %v, want %v", k.Name, ways, want)
		}
		delete(got, k.Find)
	}
	if len(got) != 0 {
		t.Errorf("read and not in the table: %v", got)
	}
}

func TestRequestsShareAnIDSoThatIOSAsksOnceForThem(t *testing.T) {
	f := open(t)
	held := map[string][]string{}
	for i, a := range f.actions {
		if id := asString(get(a.params, "UUID")); id != "" {
			held[id] = append(held[id], cmp.Or(f.path(i), a.name))
		}
	}
	shared := map[string]int{}
	for id, by := range held {
		if len(by) == 1 {
			continue
		}
		slices.Sort(by)
		what := strings.Join(slices.Compact(slices.Clone(by)), " ")
		shared[what]++
		// What comes out of an action is found by its id, so nothing may use it here.
		if what == "end samples" && bytes.Count(parsed(), []byte(id)) != len(by) {
			t.Errorf("something reads the answer of %s", what)
		}
	}
	if want := map[string]int{"next": 1, "end samples": 1}; !maps.Equal(shared, want) {
		t.Errorf("sharing an id: %v, want %v", shared, want)
	}
	if n := len(held[asString(get(f.actions[f.ifs()["readings"][0]+2].params, "UUID"))]); n < len(kinds.All) {
		t.Errorf("%d requests share the id of the first that sends readings", n)
	}
}

func TestTheShortcutHandsNothingToWhoeverRanIt(t *testing.T) {
	f := open(t)
	if last := f.actions[len(f.actions)-1].name; last != "nothing" {
		t.Errorf("it ends with what %s gives", last)
	}
}

func TestARefusedKeyNotifiesOnceAndStops(t *testing.T) {
	f := open(t)
	notices := f.all("notification")
	if len(notices) != 1 || len(f.all("showresult")) != 0 || len(f.all("alert")) != 0 {
		t.Fatal("the Shortcut shows something else than one notification")
	}
	i := notices[0] - 1
	p := f.actions[i].params
	if f.actions[i].name != "conditional" || get(p, "WFCondition") != doesNotContain ||
		get(p, "WFConditionalActionString") != `"run"` || f.actions[notices[0]+1].name != "exit" {
		t.Fatal("the notification is not for an answer without a run, followed by a stop")
	}
	looked := f.actions[f.source(t, get(p, "WFInput", "Variable", "Value"))].params
	answer := f.source(t, variable(get(looked, "WFTextActionText")))
	if f.path(answer) != "start" {
		t.Error("it does not look at the answer of start")
	}
}
