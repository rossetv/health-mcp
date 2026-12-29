package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/devaccess"
	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/store"
)

const (
	owner              = "person@example.com"
	keyID, keySecret   = "made-up-id.access", "made-up-secret"
	source             = "Alex Sample's iPhone"
	person             = `{"given":"Alex","family":"Sample","birth_date":"1990-01-31"}`
	exportStamp        = "2006-01-02 15:04:05 -0700"
	heartbeatOfAPoll   = 100 * time.Millisecond
	patienceWithExport = 2 * time.Minute
)

var (
	zone     = time.FixedZone("plus one", 3600)
	settings = model.Settings{
		Site:      "https://health.example.com",
		Team:      "example.cloudflareaccess.com",
		Audiences: map[model.Part]string{model.Site: "site", model.MCP: "mcp", model.Sync: "sync"},
		Owners:    []string{owner},
		Zone:      zone,
	}
	cloudflare *devaccess.Access
)

func TestMain(m *testing.M) {
	var err error
	if cloudflare, err = devaccess.New(settings, keyID, keySecret); err != nil {
		panic(err)
	}
	http.DefaultTransport = cloudflare
	os.Exit(m.Run())
}

// world is the whole program behind the pretend Access. Its store's clock starts
// three hours ago and is only moved forward, as Claude's tools read the machine's.
type world struct {
	t       *testing.T
	s       *store.Store
	secrets string
	data    string
	app     http.Handler
	front   http.Handler
	log     logBuffer

	// health is what the pretend phone holds, by kind.
	health map[string][]reading

	start time.Time
	ahead atomic.Int64
	// read, where set, is closed at the next reading of the store's clock.
	read atomic.Pointer[chan struct{}]
}

type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, health: map[string][]reading{}, secrets: t.TempDir(), start: time.Now().Add(-3 * time.Hour).Truncate(time.Second)}
	w.secret("phone-key", keyID+" "+keySecret)
	w.secret("person.json", person)
	w.data = t.TempDir()
	data := w.data
	s, err := store.Open(context.Background(), data)
	w.ok(err)
	t.Cleanup(func() { _ = s.Close() })
	s.SetClock(func() time.Time {
		if c := w.read.Swap(nil); c != nil {
			close(*c)
		}
		return w.now()
	})
	w.s = s
	log := slog.New(slog.NewJSONHandler(&w.log, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	w.app, err = Handler(Parts{Store: s, Settings: settings, Log: log, Data: data, Secrets: w.secrets})
	w.ok(err)
	w.front = cloudflare.Front(w.app, owner)
	return w
}

func (w *world) now() time.Time           { return w.start.Add(time.Duration(w.ahead.Load())) }
func (w *world) pass(d time.Duration)     { w.ahead.Add(int64(d)) }
func (w *world) stamp(t time.Time) string { return t.In(zone).Format(time.RFC3339) }

func (w *world) ok(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) secret(name, content string) {
	w.t.Helper()
	w.ok(os.WriteFile(filepath.Join(w.secrets, name), []byte(content), 0o600))
}

func (w *world) has(text string, wanted ...string) {
	w.t.Helper()
	for _, s := range wanted {
		if !strings.Contains(text, s) {
			w.t.Errorf("no %q in: %s", s, text)
		}
	}
}

func (w *world) hasNot(text string, unwanted ...string) {
	w.t.Helper()
	for _, s := range unwanted {
		if strings.Contains(text, s) {
			w.t.Errorf("%q is in: %s", s, text)
		}
	}
}

func (w *world) request(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	out := httptest.NewRecorder()
	h.ServeHTTP(out, r)
	return out
}

func (w *world) get(h http.Handler, path string) *httptest.ResponseRecorder {
	return w.request(h, httptest.NewRequest(http.MethodGet, path, nil))
}

// ask calls one of Claude's tools and gives everything the answer says.
func (w *world) ask(tool string, args map[string]any) string {
	w.t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args}})
	w.ok(err)
	r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	answer := w.request(w.front, r)
	var out struct {
		Result struct {
			Content []struct{ Text string }
			IsError bool
		}
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &out); err != nil || out.Result.IsError || len(out.Result.Content) == 0 {
		w.t.Errorf("%s answered %d: %s", tool, answer.Code, answer.Body)
	}
	var texts []string
	for _, c := range out.Result.Content {
		texts = append(texts, c.Text)
	}
	return strings.Join(texts, "\n")
}

type answer struct {
	Run     string `json:"run"`
	Entries int    `json:"entries"`
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Ask     map[string]struct{ How, From, To string }
	Value   float64
	Unit    string
	At      string
	status  int
}

// sync sends one of the phone's requests, with its key.
func (w *world) sync(path string, body map[string]any) answer {
	w.t.Helper()
	b, err := json.Marshal(body)
	w.ok(err)
	r := httptest.NewRequest(http.MethodPost, "/sync/"+path, bytes.NewReader(b))
	r.Header.Set("CF-Access-Client-Id", keyID)
	r.Header.Set("CF-Access-Client-Secret", keySecret)
	got := w.request(w.front, r)
	out := answer{status: got.Code}
	if got.Code == http.StatusOK {
		w.ok(json.Unmarshal(got.Body.Bytes(), &out))
	}
	return out
}

// proof is what the phone shows of the newest steps reading, nothing where it is locked.
func (w *world) proof(locked bool) string {
	if locked {
		return ""
	}
	return w.stamp(w.now().Add(-time.Hour))
}

func (w *world) begin(locked bool) answer {
	w.t.Helper()
	a := w.sync("start", map[string]any{"v": 1, "proof": w.proof(locked), "number": "1,234.5"})
	if a.status != http.StatusOK || a.Run == "" {
		w.t.Fatalf("a sync did not start: %d", a.status)
	}
	return a
}

// collect logs what the run is handed into Health, and reports each.
func (w *world) collect(run answer) (logged []answer) {
	w.t.Helper()
	done := ""
	for range run.Entries + 1 {
		e := w.sync("next", map[string]any{"run": run.Run, "done": done})
		done = e.ID
		if e.ID != "" {
			logged = append(logged, e)
			at, err := time.Parse(time.RFC3339, e.At)
			w.ok(err)
			w.takes(e.Kind, at, strconv.FormatFloat(e.Value, 'f', -1, 64))
		}
	}
	return logged
}

type reading struct {
	at    time.Time
	value string
}

// takes has the pretend phone's Health hold a reading.
func (w *world) takes(kind string, at time.Time, value string) {
	w.health[kind] = append(w.health[kind], reading{at, value})
}

// reads goes through what the run is asked, in the Shortcut's order, a kind at a
// time and by whole days. As the real Shortcut, it stops for good at a kind that
// Health holds nothing of, and gives that kind. A locked phone finds nothing.
func (w *world) reads(run answer, locked bool) (stopped string) {
	w.t.Helper()
	midnight := func(text string) time.Time {
		t, err := time.Parse(time.RFC3339, text)
		w.ok(err)
		t = t.In(zone)
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, zone)
	}
	for _, k := range kinds.All {
		ask := run.Ask[k.Name]
		if k.Find == "" || ask.How == "no" {
			continue
		}
		if len(w.health[k.Name]) == 0 {
			return k.Name
		}
		from, to := midnight(ask.From), midnight(ask.To)
		var rows []reading
		for _, r := range w.health[k.Name] {
			if !locked && !r.at.Before(from) && r.at.Before(to) {
				rows = append(rows, r)
			}
		}
		w.send(run, k, rows...)
	}
	return ""
}

// whole is a sync that nothing breaks off but a kind that Health does not hold.
func (w *world) whole() (stopped string) {
	w.t.Helper()
	run := w.begin(false)
	w.collect(run)
	if stopped = w.reads(run, false); stopped == "" {
		w.finish(run, false)
	}
	return stopped
}

// send sends one kind as the Shortcut does; no readings is what a locked phone sends too.
func (w *world) send(run answer, k kinds.Kind, rows ...reading) {
	w.t.Helper()
	var name, value, unit, start, end, from []string
	for _, r := range rows {
		lasts := time.Minute
		if k.Name == "sleep" {
			lasts = time.Hour
		}
		name, value = append(name, k.Find), append(value, r.value)
		start, end = append(start, w.stamp(r.at)), append(end, w.stamp(r.at.Add(lasts)))
		if k.Unit != "" {
			unit, from = append(unit, k.LogUnit), append(from, source)
		}
	}
	join := func(s []string) string { return strings.Join(s, "\n") }
	a := w.sync("samples", map[string]any{"run": run.Run, "kinds": map[string]any{k.Name: map[string]string{
		"kind": join(name), "value": join(value), "unit": join(unit), "start": join(start), "end": join(end), "source": join(from)}}})
	if a.status != http.StatusOK {
		w.t.Errorf("%s was not taken: %d", k.Name, a.status)
	}
}

func (w *world) finish(run answer, locked bool) {
	w.t.Helper()
	if a := w.sync("end", map[string]any{"run": run.Run, "proof": w.proof(locked)}); a.status != http.StatusOK {
		w.t.Errorf("a sync did not end: %d", a.status)
	}
}

func (w *world) weights() string {
	w.t.Helper()
	return w.ask("read_health", map[string]any{"kinds": []string{"weight"}, "by": "reading",
		"from": w.start.Add(-72 * time.Hour).In(zone).Format(time.DateOnly)})
}

// stepsAre adds up every month, as the hours may fall in two.
func (w *world) stepsAre(want float64) {
	w.t.Helper()
	text := w.ask("read_health", map[string]any{"kinds": []string{"steps"}, "by": "month"})
	var got struct {
		Series []struct{ Rows []struct{ Total float64 } }
	}
	w.ok(json.Unmarshal([]byte(text[strings.LastIndex(text, "\n")+1:]), &got))
	var sum float64
	for _, s := range got.Series {
		for _, r := range s.Rows {
			sum += r.Total
		}
	}
	if math.Abs(sum-want) > 0.5 {
		w.t.Errorf("the steps add up to %v, want %v", sum, want)
	}
}

func (w *world) add(entries ...map[string]any) string {
	w.t.Helper()
	return w.ask("add_to_health", map[string]any{"entries": entries})
}

// ids gives the entry ids in a tool's answer, which follows what stands above it.
func ids(text, list string) (out []string) {
	var got map[string][]struct{ ID string }
	_ = json.Unmarshal([]byte(text[strings.LastIndex(text, "\n")+1:]), &got)
	for _, e := range got[list] {
		out = append(out, e.ID)
	}
	return out
}

func (w *world) upload(export string) {
	w.t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	f, err := z.Create("apple_health_export/export.xml")
	w.ok(err)
	_, err = io.WriteString(f, export)
	w.ok(err)
	w.ok(z.Close())

	file := buf.Bytes()
	for at, half := 0, len(file)/2+1; at < len(file); at += half {
		r := httptest.NewRequest(http.MethodPut, "/setup/export?at="+strconv.Itoa(at)+"&size="+strconv.Itoa(len(file)),
			bytes.NewReader(file[at:min(at+half, len(file))]))
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		if got := w.request(w.front, r); got.Code != http.StatusOK {
			w.t.Fatalf("a piece was not taken: %d %s", got.Code, got.Body)
		}
	}
	for deadline := time.Now().Add(patienceWithExport); ; time.Sleep(heartbeatOfAPoll) {
		state := w.get(w.front, "/setup/state").Body.String()
		if strings.Contains(state, `"done"`) {
			return
		}
		if strings.Contains(state, `"failed"`) || time.Now().After(deadline) {
			w.t.Fatalf("the export was not read: %s", state)
		}
	}
}

func (w *world) link(text string) string {
	w.t.Helper()
	_, after, ok := strings.Cut(text, settings.Site+"/labs/")
	token, _, _ := strings.Cut(after, `"`)
	if !ok || token == "" {
		w.t.Fatalf("no link in: %s", text)
	}
	return token
}

func TestTheWholeProgramWithAPretendPhone(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	before := w.start.Add(-24 * time.Hour)

	// A first sync brings steps alone, and sleep once the person says it is there.
	w.takes("steps", w.start.Add(-2*time.Hour), "4321")
	w.takes("sleep", before, "Core")
	w.takes("weight", before, "83.15")
	if stopped := w.whole(); stopped != "" {
		t.Fatalf("the first sync stopped at %s", stopped)
	}
	w.has(w.ask("health_status", nil), "steps only so far")
	w.has(w.ask("read_sleep", nil), "Last sync that read Health", "read_from_now_on", `"nights":[]`)
	w.ask("read_from_now_on", map[string]any{"kinds": []string{"sleep"}})
	w.pass(time.Minute)
	w.whole()
	w.has(w.ask("read_sleep", nil), `"core_min":60`)

	// The export brings the past, and the reading both hold counts once.
	long := w.start.AddDate(-2, 0, 0)
	record := func(at time.Time, value string) string {
		return fmt.Sprintf(`<Record type="HKQuantityTypeIdentifierBodyMass" sourceName="%s" unit="kg" value="%s" startDate="%s" endDate="%s"/>`,
			"Alex Sample", value, at.Format(exportStamp), at.Format(exportStamp))
	}
	w.pass(time.Minute)
	w.upload(`<?xml version="1.0"?><HealthData><ExportDate value="` + w.now().Format(exportStamp) + `"/>` +
		record(long, "91.35") + record(before, "83.15") + `</HealthData>`)
	w.has(w.ask("read_health", map[string]any{"kinds": []string{"weight"}, "by": "month", "from": long.Format(time.DateOnly)}), "91.35")
	if got := strings.Count(w.weights(), "83.15"); got != 1 {
		t.Errorf("the reading in both is there %d times", got)
	}

	// A weight, a meal, and a weight taken back before the phone has it.
	w.pass(time.Minute)
	w.has(w.add(map[string]any{"kind": "weight", "value": 82.45, "unit": "kg"}), "waiting for the next sync")
	var meal []map[string]any
	for kind, v := range map[string]struct {
		value float64
		unit  string
	}{"food_energy": {412.5, "kcal"}, "protein": {14.25, "g"}, "carbohydrates": {51.75, "g"}, "fat": {12.65, "g"}} {
		meal = append(meal, map[string]any{"kind": kind, "value": v.value, "unit": v.unit, "meal": "porridge"})
	}
	w.add(meal...)
	wrong := ids(w.add(map[string]any{"kind": "weight", "value": 84.25, "unit": "kg"}), "entries")
	if len(wrong) != 1 {
		t.Fatalf("no id of the weight to cancel: %v", wrong)
	}
	w.has(w.ask("cancel_entry", map[string]any{"id": wrong[0]}), "cancelled")

	// The next sync, with a question while it runs.
	w.pass(time.Minute)
	run := w.begin(false)
	if run.Entries != 5 {
		t.Fatalf("the sync is promised %d entries, want 5", run.Entries)
	}
	asked, answered := make(chan struct{}), make(chan string, 1)
	w.read.Store(&asked)
	go func() { answered <- w.ask("health_status", map[string]any{"wait_for_sync": true}) }()
	<-asked
	var weight answer
	for _, e := range w.collect(run) {
		if e.Value == 84.25 {
			t.Error("the cancelled weight was handed out")
		}
		if e.Kind == "weight" {
			weight = e
		}
	}
	if weight.Value != 82.45 || weight.Unit != "kg" {
		t.Errorf("the weight handed out is %v %s", weight.Value, weight.Unit)
	}
	w.takes("steps", w.start.Add(-time.Hour), "765")
	if stopped := w.reads(run, false); stopped != "" {
		t.Fatalf("stopped at %s", stopped)
	}
	w.finish(run, false)
	w.has(<-answered, "the sync has finished")
	w.stepsAre(5086)
	if got := strings.Count(w.weights(), "82.45"); got != 1 {
		t.Errorf("the logged weight is there %d times", got)
	}
	w.has(w.ask("list_entries", map[string]any{"state": "added"}), "82.45", "porridge")
	w.hasNot(w.ask("list_entries", map[string]any{"state": "waiting"}), "porridge", "84.25")

	// A phone that locks during the reads: the entry has landed, nothing is erased.
	w.pass(time.Minute)
	w.add(map[string]any{"kind": "water", "value": 250.5, "unit": "mL"})
	run = w.begin(false)
	if got := w.collect(run); len(got) != 1 {
		t.Fatalf("%d entries, not the water alone", len(got))
	}
	w.reads(run, true)
	w.finish(run, true)
	w.has(w.ask("list_entries", map[string]any{"state": "added"}), "250.5")
	w.has(w.weights(), "82.45", "83.15")

	// A phone locked from the start gets nothing; the next one brings the time between.
	w.pass(time.Minute)
	w.add(map[string]any{"kind": "weight", "value": 81.75, "unit": "kg"})
	run = w.begin(true)
	if run.Entries != 0 || len(w.collect(run)) != 0 {
		t.Error("a locked phone was given an entry")
	}
	w.reads(run, true)
	w.finish(run, true)
	w.pass(10 * time.Minute)
	run = w.begin(false)

	// The connection drops after the hand-out.
	if e := w.sync("next", map[string]any{"run": run.Run, "done": ""}); e.Value != 81.75 {
		t.Fatalf("handed out %v", e.Value)
	}
	w.pass(time.Minute)
	run = w.begin(false)
	if run.Entries != 0 || len(w.collect(run)) != 0 {
		t.Error("the run after a break was given an entry")
	}
	w.takes("steps", w.start, "1111")
	w.reads(run, false)
	w.finish(run, false)
	w.stepsAre(6197)
	w.pass(5 * time.Minute)
	w.has(w.ask("list_entries", map[string]any{"state": "unsettled"}), "81.75", "being checked")
	w.pass(10 * time.Minute)
	run = w.begin(false)
	if len(w.collect(run)) != 0 {
		t.Error("the entry was handed out twice")
	}
	w.reads(run, false)
	w.finish(run, false)
	w.has(w.ask("health_status", nil), "Tell the person", "81.75", "not in Health")

	// A kind that Health holds nothing of holds up two syncs and no more.
	w.ask("read_from_now_on", map[string]any{"kinds": []string{"height"}})
	for i, want := range []string{"height", "", "height", "", ""} {
		w.pass(10 * time.Minute)
		w.takes("steps", w.now().Add(-time.Minute), "10")
		if stopped := w.whole(); stopped != want {
			t.Errorf("sync %d stopped at %q, want %q", i, stopped, want)
		}
	}
	w.has(w.ask("read_health", map[string]any{"kinds": []string{"height"}}), "no longer read")
	w.stepsAre(6247)

	// A misread blood test is corrected, and the old link ends.
	saved := w.ask("save_blood_test", map[string]any{"date": before.Format(time.DateOnly),
		"results": []map[string]any{{"name": "Ferritin", "value": 887.5, "unit": "ng/mL"}}})
	old := w.link(saved)
	_, after, _ := strings.Cut(saved, `"test":{"id":"`)
	id, _, _ := strings.Cut(after, `"`)
	if got := w.get(w.front, "/labs/"+old); got.Code != http.StatusOK {
		t.Errorf("the link answered %d", got.Code)
	}
	fresh := w.link(w.ask("change_blood_test", map[string]any{"id": id,
		"results": []map[string]any{{"name": "Ferritin", "value": 88.75, "unit": "ng/mL"}}}))
	if got := w.get(w.front, "/labs/"+old); got.Code != http.StatusNotFound {
		t.Errorf("the old link answered %d", got.Code)
	}
	if got := w.get(w.front, "/labs/"+fresh); got.Code != http.StatusOK || got.Header().Get("Content-Type") != "application/smart-health-card" {
		t.Errorf("the new link answered %d", got.Code)
	}
	tests := w.ask("read_blood_tests", nil)
	w.has(tests, "88.75")
	w.hasNot(tests, "887.5")

	// The set-up page is the owner's: it, the code for the Shortcut and the Shortcut.
	w.ok(os.WriteFile(filepath.Join(w.data, "health.shortcut"), []byte("a signed Shortcut"), 0o600))
	if got := w.get(w.front, "/"); got.Code != http.StatusFound || got.Header().Get("Location") != "/setup" {
		t.Errorf("the site's address answered %d", got.Code)
	}
	page := w.get(w.front, "/setup").Body.String() + w.get(w.front, "/setup/page.js").Body.String()
	w.has(page, `data-shortcut="ready"`, settings.Site+"/mcp")
	w.hasNot(page, keyID, keySecret)
	if got := w.get(w.front, "/setup/code").Body.String(); got != settings.Site+" "+keyID+" "+keySecret {
		t.Errorf("the set-up code is %q", got)
	}
	if got := w.get(w.front, "/setup/shortcut").Body.String(); got != "a signed Shortcut" {
		t.Errorf("the Shortcut is %q", got)
	}

	// A stranger, and a request with no proof at all.
	for name, h := range map[string]http.Handler{"a stranger": cloudflare.Front(w.app, "stranger@example.com"), "no sign-in": w.app} {
		for _, path := range []string{"/mcp", "/labs/" + fresh, "/setup/state", "/", "/setup", "/setup/code", "/setup/shortcut"} {
			if got := w.get(h, path); got.Code != http.StatusForbidden || strings.Contains(got.Body.String(), keyID) {
				t.Errorf("%s at %s got %d", name, path, got.Code)
			}
		}
	}
	if got := w.request(w.app, httptest.NewRequest(http.MethodPost, "/sync/start", strings.NewReader("{}"))); got.Code != http.StatusForbidden {
		t.Errorf("no key at /sync got %d", got.Code)
	}

	// The phone's key is replaced: the old one is refused at once, Claude goes on.
	w.secret("phone-key", "another-id.access another-secret")
	if a := w.sync("start", map[string]any{"v": 1, "proof": "", "number": "1,234.5"}); a.status != http.StatusForbidden {
		t.Errorf("the revoked key got %d", a.status)
	}
	w.has(w.ask("health_status", nil), "Last sync that read Health")
	w.has(w.get(w.front, "/setup/code").Body.String(), "another-id.access another-secret")

	log := w.log.String()
	w.has(log, "sync ended", "the export is read", "blood test link")
	w.hasNot(log, "82.45", "84.25", "81.75", "83.15", "91.35", "412.5", "250.5", "887.5", "88.75", "porridge",
		"Ferritin", "ferritin", "Alex", "Sample", "1990-01-31", owner, "stranger@", keyID, keySecret, "another-", old, fresh)
}

func TestTheStoreCutsHoursInTheZoneOfTheSettings(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	set := settings
	set.Zone = time.FixedZone("", 5*3600+1800)
	if _, err := Handler(Parts{Store: s, Settings: set, Log: slog.New(slog.DiscardHandler), Data: t.TempDir(), Secrets: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if err := s.InHealth(ctx, "water"); err != nil {
		t.Fatal(err)
	}
	run, err := s.StartRun(ctx, "2026-03-10T11:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	// The hour in which the first stretch, of three days, begins.
	hour := now.Add(-72*time.Hour - 30*time.Minute)
	if err := s.Apply(ctx, run.ID, "water", []model.Sample{{Start: hour, End: hour.Add(time.Hour), Value: 100}}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Samples(ctx, "water", hour, now, -1); err != nil || len(got) != 1 {
		t.Errorf("the copy holds %v of that hour (%v)", got, err)
	}
}
