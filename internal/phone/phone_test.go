package phone

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/access"
	"github.com/rossetv/health-mcp/internal/devaccess"
	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/store"
)

const (
	keyID, keySecret = "made-up-id.access", "made-up-secret"
	source           = "Alex Sample's iPhone"
)

var (
	zone     = time.FixedZone("plus one", 3600)
	settings = model.Settings{
		Team:      "example.cloudflareaccess.com",
		Audiences: map[model.Part]string{model.Sync: "sync-audience"},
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

// home is the server with the real store, and the phone that syncs with it.
type home struct {
	t     *testing.T
	s     *store.Store
	now   time.Time
	app   http.Handler
	front http.Handler
	log   bytes.Buffer
}

// newHome is a server that knows Health to hold every kind.
func newHome(t *testing.T, change ...func(*model.Settings)) *home {
	h := emptyHome(t, change...)
	for _, k := range kinds.All {
		h.ok(h.s.InHealth(context.Background(), k.Name))
	}
	return h
}

func emptyHome(t *testing.T, change ...func(*model.Settings)) *home {
	t.Parallel()
	h := &home{t: t, now: time.Date(2026, 1, 10, 12, 30, 0, 0, time.UTC)}
	s, err := store.Open(context.Background(), t.TempDir())
	h.ok(err)
	t.Cleanup(func() { h.ok(s.Close()) })
	s.SetClock(func() time.Time { return h.now })
	h.s = s
	set := settings
	for _, c := range change {
		c(&set)
	}
	h.app = New(Parts{
		Store: s, Settings: set,
		Check: access.New(set, func() (string, error) { return keyID, nil }),
		Log:   slog.New(slog.NewTextHandler(&lockedWriter{w: &h.log}, nil)),
	})
	h.front = cloudflare.Front(h.app, "person@example.com")
	return h
}

type lockedWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func (h *home) ok(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Error(err)
	}
}

type reply struct {
	Run     string            `json:"run"`
	Entries int               `json:"entries"`
	Ask     map[string]ask    `json:"ask"`
	Refused map[string]string `json:"refused"`
	ID      string            `json:"id"`
	Kind    string            `json:"kind"`
	Value   float64           `json:"value"`
	Value2  *float64          `json:"value2"`
	Unit    string            `json:"unit"`
	At      string            `json:"at"`
	End     string            `json:"end"`
	Stage   string            `json:"stage"`
	OK      bool              `json:"ok"`
	status  int
}

func (h *home) send(handler http.Handler, path, body, secret string) reply {
	r := httptest.NewRequest(http.MethodPost, "/sync/"+path, strings.NewReader(body))
	r.Header.Set("CF-Access-Client-Id", keyID)
	r.Header.Set("CF-Access-Client-Secret", secret)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	out := reply{status: w.Code}
	if got := w.Header().Get("Cache-Control"); w.Code != http.StatusForbidden && got != "no-store" {
		h.t.Errorf("%s: Cache-Control %q", path, got)
	}
	if w.Code == http.StatusOK {
		h.ok(json.Unmarshal(w.Body.Bytes(), &out))
	}
	return out
}

func (h *home) post(path string, body any) reply {
	b, err := json.Marshal(body)
	h.ok(err)
	return h.send(h.front, path, string(b), keySecret)
}

func (h *home) startAs(proofDate, number string) reply {
	return h.post("start", map[string]any{"v": 2, "proof": proofDate, "number": number})
}

// start begins a run of a phone that can read Health and writes 1,234.5.
func (h *home) start() reply { return h.startAs(h.stamp(h.now.Add(-time.Hour)), "1,234.5") }

func (h *home) next(run, done string) reply {
	return h.post("next", map[string]any{"run": run, "done": done})
}

func (h *home) samples(run, kind string, c columns) reply {
	return h.post("samples", map[string]any{"run": run, "kinds": map[string]columns{kind: c}})
}

func (h *home) end(run string) reply {
	return h.post("end", map[string]any{"run": run, "proof": h.stamp(h.now.Add(-time.Hour))})
}

func (h *home) stamp(t time.Time) string { return t.In(zone).Format(time.RFC3339) }

type reading struct {
	at          time.Time
	value, unit string
}

// list writes readings as the Shortcut does.
func (h *home) list(name string, rows ...reading) columns {
	var kind, value, unit, start, from []string
	for _, r := range rows {
		kind, value, unit = append(kind, name), append(value, r.value), append(unit, r.unit)
		start, from = append(start, h.stamp(r.at)), append(from, source)
	}
	join := func(s []string) string { return strings.Join(s, "\n") }
	return columns{Kind: join(kind), Value: join(value), Unit: join(unit), Start: join(start), End: join(start), Source: join(from)}
}

func (h *home) ago(d time.Duration) time.Time { return h.now.Add(-d).Truncate(time.Second) }

func (h *home) held(kind string) []float64 {
	h.t.Helper()
	rows, err := h.s.Samples(context.Background(), kind, h.now.AddDate(-1, 0, 0), h.now.AddDate(0, 0, 1), -1)
	h.ok(err)
	var values []float64
	for _, r := range rows {
		values = append(values, float64(int(r.Value*1000+0.5))/1000)
	}
	return values
}

func (h *home) holds(kind string, want ...float64) {
	h.t.Helper()
	if got := h.held(kind); !slices.Equal(got, want) {
		h.t.Errorf("the copy holds %v of %s, want %v", got, kind, want)
	}
}

func (h *home) add(e model.Entry) string {
	h.t.Helper()
	added, _, err := h.s.AddEntries(context.Background(), []model.Entry{e})
	if err != nil {
		h.t.Fatal(err)
	}
	return added[0].ID
}

func (h *home) status(id string, want model.Status) {
	h.t.Helper()
	all, err := h.s.Entries(context.Background())
	h.ok(err)
	for _, e := range all {
		if e.ID == id {
			if got := e.Status(h.now); got != want {
				h.t.Errorf("entry is %q, want %q", got, want)
			}
			return
		}
	}
	h.t.Error("no such entry")
}

// synced puts one weight into the copy by a whole run.
func (h *home) synced(value string, at time.Time) {
	r := h.start()
	h.samples(r.Run, "weight", h.list("Weight", reading{at, value, "kg"}))
	h.end(r.Run)
}

func TestAWeightIsLoggedOnceWithItsValueAndTime(t *testing.T) {
	h := newHome(t)
	at := h.ago(time.Hour)
	id := h.add(model.Entry{Kind: "weight", Value: 82.4, Unit: "kg", At: at})

	r := h.start()
	if r.Entries != 1 {
		t.Fatalf("promised %d entries", r.Entries)
	}
	got := h.next(r.Run, "")
	want := reply{ID: id, Kind: "weight", Value: 82.4, Unit: "kg", At: at.In(zone).Format(time.RFC3339), status: 200}
	if got.ID != want.ID || got.Kind != want.Kind || got.Value != want.Value || got.Value2 != nil || got.Unit != want.Unit || got.At != want.At {
		t.Errorf("handed out %+v, want %+v", got, want)
	}
	if after := h.next(r.Run, got.ID); after.ID != "" || after.status != 200 {
		t.Errorf("a second entry: %+v", after)
	}
	// The phone's word that it logged it is enough, before any reading shows it.
	h.status(id, model.StatusAdded)
	h.samples(r.Run, "weight", h.list("Weight", reading{at, "82.4", "kg"}))
	h.end(r.Run)

	h.status(id, model.StatusAdded)
	h.holds("weight", 82.4)
	if again := h.start(); again.Entries != 0 {
		t.Errorf("promised %d entries again", again.Entries)
	}
}

func TestAnEntryGoesOutInTheUnitThePhoneLogs(t *testing.T) {
	second := 4.0
	for name, c := range map[string]struct {
		entry         model.Entry
		value, value2 float64
		unit          string
	}{
		"pounds":         {model.Entry{Kind: "weight", Value: 200, Unit: "lb"}, 90.718474, 0, "kg"},
		"ounces":         {model.Entry{Kind: "water", Value: 10, Unit: "fl_oz_us"}, 295.735295625, 0, "mL"},
		"kilojoules":     {model.Entry{Kind: "food_energy", Value: 418.4, Unit: "kJ"}, 100, 0, "kcal"},
		"blood pressure": {model.Entry{Kind: "blood_pressure", Value: 7, Value2: &second, Unit: "mmHg"}, 7, 4, "mmHg"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t)
			h.add(c.entry)
			got := h.next(h.start().Run, "")
			if got.Kind != c.entry.Kind || got.Unit != c.unit || got.Value < c.value-1e-9 || got.Value > c.value+1e-9 {
				t.Errorf("handed out %v %s %s", got.Value, got.Unit, got.Kind)
			}
			if (got.Value2 != nil) != (c.value2 != 0) || got.Value2 != nil && *got.Value2 != c.value2 {
				t.Errorf("second value %v", got.Value2)
			}
		})
	}
}

func TestAValueThatCannotBeConvertedNeverGoesOut(t *testing.T) {
	h := newHome(t)
	h.add(model.Entry{Kind: "weight", Value: 5, Unit: "mL"})
	got := h.next(h.start().Run, "")
	if got.status != http.StatusInternalServerError || got.Value != 0 {
		t.Errorf("answered %+v", got)
	}
}

func TestALockedPhoneIsCaughtUpWithNoGap(t *testing.T) {
	h := newHome(t)
	h.synced("80", h.ago(time.Hour))
	id := h.add(model.Entry{Kind: "weight", Value: 82.4, Unit: "kg"})

	h.now = h.now.Add(48 * time.Hour)
	locked := h.startAs("", "1,234.5")
	if locked.Entries != 0 || h.next(locked.Run, "").ID != "" {
		t.Error("a locked phone collected an entry")
	}
	if got := h.samples(locked.Run, "weight", columns{}); locked.Ask["weight"].How != "no" || got.Refused["weight"] == "" {
		t.Errorf("a locked phone is asked for %+v, and what it sends is taken: %+v", locked.Ask["weight"], got)
	}
	h.post("end", map[string]any{"run": locked.Run, "proof": ""})
	h.holds("weight", 80)
	h.status(id, model.StatusWaiting)

	h.now = h.now.Add(48 * time.Hour)
	r := h.start()
	if from, err := time.Parse(time.RFC3339, r.Ask["weight"].From); err != nil || from.After(h.ago(97*time.Hour)) {
		t.Errorf("asks from %v (%v), which leaves a gap", from, err)
	}
	h.samples(r.Run, "weight", h.list("Weight", reading{h.ago(96*time.Hour + time.Hour), "80", "kg"}, reading{h.ago(50 * time.Hour), "81", "kg"}))
	h.end(r.Run)
	h.holds("weight", 80, 81)
}

func TestARunThatBreaksOffNeverAddsAnEntryTwice(t *testing.T) {
	for name, c := range map[string]struct {
		logged bool
		want   model.Status
	}{
		"after Health took it":  {true, model.StatusAdded},
		"before Health took it": {false, model.StatusNotInHealth},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t)
			h.synced("80", h.ago(2*time.Hour))
			at := h.ago(time.Hour)
			id := h.add(model.Entry{Kind: "weight", Value: 82.4, Unit: "kg", At: at})
			h.next(h.start().Run, "") // and the connection drops

			h.now = h.now.Add(5 * time.Minute)
			h.status(id, model.StatusChecking)
			r := h.start()
			if r.Entries != 0 || h.next(r.Run, "").ID != "" {
				t.Fatal("handed out again")
			}
			rows := []reading{{h.ago(2*time.Hour + 5*time.Minute), "80", "kg"}}
			if c.logged {
				rows = append(rows, reading{at, "82.4", "kg"})
			}
			h.samples(r.Run, "weight", h.list("Weight", rows...))
			h.end(r.Run)
			h.status(id, c.want)
		})
	}
}

func TestAnEntryNotYetCollectedWaitsForTheNextRun(t *testing.T) {
	h := newHome(t)
	id := h.add(model.Entry{Kind: "weight", Value: 82.4, Unit: "kg"})
	h.start() // and the connection drops
	h.status(id, model.StatusWaiting)
	if got := h.next(h.start().Run, ""); got.ID != id {
		t.Errorf("handed out %q", got.ID)
	}
}

func TestABreakBeforeTheEndErasesNothing(t *testing.T) {
	h := newHome(t)
	h.synced("80", h.ago(time.Hour))
	h.samples(h.start().Run, "weight", columns{})
	h.holds("weight", 80)
}

func TestTwoRunsAtOnceCollectAnEntryOnce(t *testing.T) {
	h := newHome(t)
	h.add(model.Entry{Kind: "weight", Value: 82.4, Unit: "kg"})
	// Both runs are promised the entry before either asks for it.
	first, second := h.start().Run, h.start().Run
	ids := make(chan string, 2)
	var wg sync.WaitGroup
	for _, run := range []string{first, second} {
		wg.Go(func() { ids <- h.next(run, "").ID })
	}
	wg.Wait()
	if a, b := <-ids, <-ids; (a == "") == (b == "") {
		t.Errorf("the two runs got %q and %q", a, b)
	}
}

func TestOnlyThePhonesKeyGetsIn(t *testing.T) {
	h := newHome(t)
	id := h.add(model.Entry{Kind: "weight", Value: 82.4, Unit: "kg"})
	body := `{"v":1,"proof":"` + h.stamp(h.now) + `","number":"1,234.5"}`
	if got := h.send(h.front, "start", body, "wrong"); got.status != http.StatusForbidden || got.Run != "" {
		t.Errorf("a wrong key: %+v", got)
	}
	// Nothing from Access, as when the server is reached around it.
	if got := h.send(h.app, "start", body, keySecret); got.status != http.StatusForbidden || got.Run != "" {
		t.Errorf("no proof: %+v", got)
	}
	// A proof for a service token that is no longer the phone's.
	other := cloudflare.Front(New(Parts{
		Store: h.s, Settings: settings, Log: slog.New(slog.DiscardHandler),
		Check: access.New(settings, func() (string, error) { return "another-id.access", nil }),
	}), "person@example.com")
	if got := h.send(other, "start", body, keySecret); got.status != http.StatusForbidden {
		t.Errorf("another token: %+v", got)
	}
	h.status(id, model.StatusWaiting)
}

// refused sends one list of a kind over a copy of it, which must stay as it was.
func refused(t *testing.T, kind string, c func(h *home) columns, want string) {
	h := newHome(t)
	h.synced("80", h.ago(time.Hour))
	before := h.held(kind)
	r := h.start()
	got := h.samples(r.Run, kind, c(h))
	h.end(r.Run)
	if got.Refused[kind] != want {
		t.Errorf("refused %q, want %q", got.Refused[kind], want)
	}
	h.holds(kind, before...)
	f, err := h.s.Freshness(context.Background())
	h.ok(err)
	if f.ByKind[kind].Refused != want {
		t.Errorf("the store was told %q", f.ByKind[kind].Refused)
	}
}

func TestAListThatCannotBeTrustedIsRefused(t *testing.T) {
	one := func(name, value, unit string) func(*home) columns {
		return func(h *home) columns { return h.list(name, reading{h.ago(time.Hour), value, unit}) }
	}
	change := func(f func(*columns)) func(*home) columns {
		return func(h *home) columns {
			c := h.list("Weight", reading{h.ago(time.Hour), "81", "kg"}, reading{h.ago(time.Minute), "82", "kg"})
			f(&c)
			return c
		}
	}
	for name, c := range map[string]struct {
		kind string
		list func(*home) columns
		want string
	}{
		"steps as weight":    {"weight", one("Steps", "80", "count"), wrongKind},
		"fat as protein":     {"protein", one("Total Fat", "5", "g"), wrongKind},
		"a unit of length":   {"weight", one("Weight", "80", "km"), wrongUnit},
		"no unit":            {"weight", one("Weight", "80", ""), wrongUnit},
		"a value short":      {"weight", change(func(c *columns) { c.Value = "81" }), wrongColumns},
		"a start short":      {"weight", change(func(c *columns) { c.Start, _, _ = strings.Cut(c.Start, "\n") }), wrongColumns},
		"a source too many":  {"weight", change(func(c *columns) { c.Source += "\nx" }), wrongColumns},
		"values and no kind": {"weight", change(func(c *columns) { c.Kind = "" }), wrongColumns},
		"a word":             {"weight", one("Weight", "eighty", "kg"), wrongNumber},
		"signs that clash": {"water", func(h *home) columns {
			return h.list("Water", reading{h.ago(time.Hour), "12,5", "mL"}, reading{h.ago(time.Minute), "1,234", "mL"})
		}, wrongNumber},
		"a date": {"weight", change(func(c *columns) { c.End = "today\ntoday" }), wrongDate},
		"sleep without a stage": {"sleep", func(h *home) columns {
			c := h.list("Sleep", reading{h.ago(time.Hour), "", ""}, reading{h.ago(time.Minute), "REM", ""})
			return c
		}, wrongStage},
	} {
		t.Run(name, func(t *testing.T) { refused(t, c.kind, c.list, c.want) })
	}
}

// Health takes a weight of -5 kg from an app, and would send it for ever.
func TestAReadingBelowZeroIsLeftOutAndTheRestTaken(t *testing.T) {
	for name, c := range map[string]struct {
		send []reading
		want []float64
	}{
		"among others": {[]reading{{time.Time{}, "81", "kg"}, {time.Time{}, "-5", "kg"}, {time.Time{}, "82,5", "kg"}}, []float64{81, 82.5}},
		"on its own":   {[]reading{{time.Time{}, "\u22125", "kg"}}, []float64{80}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t)
			h.synced("80", h.ago(time.Hour))
			var dated time.Time
			for i := range c.send {
				c.send[i].at = h.ago(time.Duration(10-i) * time.Minute)
				if !strings.HasPrefix(c.send[i].value, "8") {
					dated = c.send[i].at
				}
			}
			r := h.start()
			got := h.samples(r.Run, "weight", h.list("Weight", c.send...))
			h.end(r.Run)
			if got.Refused["weight"] != "" {
				t.Errorf("refused: %q", got.Refused["weight"])
			}
			h.holds("weight", c.want...)
			f, err := h.s.Freshness(context.Background())
			h.ok(err)
			if state := f.ByKind["weight"]; state.Skipped != 1 || !state.SkippedAt.Equal(dated) || state.Refused != "" {
				t.Errorf("the store was told of %d at %v, refused %q", state.Skipped, state.SkippedAt, state.Refused)
			}
		})
	}
}

func TestSleepNeedsNoUnitAndNoSource(t *testing.T) {
	h := newHome(t)
	r := h.start()
	c := h.list("Sleep", reading{h.ago(2 * time.Hour), "Core", ""}, reading{h.ago(time.Hour), "REM", ""})
	c.Unit, c.Source = "", ""
	c.Kind += "\n"
	c.Value += "\n"
	if got := h.samples(r.Run, "sleep", c); len(got.Refused) != 0 {
		t.Fatalf("refused %v", got.Refused)
	}
	rows, err := h.s.Samples(context.Background(), "sleep", h.ago(24*time.Hour), h.now, -1)
	h.ok(err)
	if len(rows) != 2 || rows[0].Text != "Core" || rows[1].Text != "REM" {
		t.Errorf("read %+v", rows)
	}
}

func TestEveryWordForSleepThatIsKnownIsTaken(t *testing.T) {
	h := newHome(t)
	r := h.start()
	var sent []model.Sample
	for i, word := range append([]string{"Unspecified", "InBed", "HKCategoryValueSleepAnalysisAsleepCore"}, kinds.SleepStages...) {
		at := h.ago(time.Duration(20-i) * time.Hour)
		sent = append(sent, model.Sample{Text: word, Start: at, End: at.Add(time.Hour)})
	}
	if got := h.samples(r.Run, "sleep", h.slept(sent...)); len(got.Refused) != 0 {
		t.Errorf("refused %v", got.Refused)
	}
}

// An iPhone update may word a stage another way, and the nights it then sends again are the stored ones.
func TestASleepStageThatIsNotKnownIsSaidAndHarmsNoStoredNight(t *testing.T) {
	h := newHome(t)
	sync := func(first, second string) reply {
		r := h.start()
		got := h.samples(r.Run, "sleep", h.slept(
			model.Sample{Text: first, Start: h.ago(20 * time.Hour), End: h.ago(19 * time.Hour)},
			model.Sample{Text: second, Start: h.ago(19 * time.Hour), End: h.ago(18 * time.Hour)}))
		h.end(r.Run)
		return got
	}
	holds := func(refused string) {
		t.Helper()
		rows, err := h.s.Samples(context.Background(), "sleep", h.ago(24*time.Hour), h.now, -1)
		h.ok(err)
		if len(rows) != 2 || rows[0].Text != "Core" || rows[1].Text != "REM" {
			t.Errorf("the copy holds %+v", rows)
		}
		f, err := h.s.Freshness(context.Background())
		h.ok(err)
		if got := f.ByKind["sleep"].Refused; got != refused {
			t.Errorf("the store was told %q, want %q", got, refused)
		}
	}
	sync("Core", "REM")

	if got := sync("Light", "REM"); got.Refused["sleep"] != unknownStage {
		t.Errorf("refused %v", got.Refused)
	}
	holds(unknownStage)

	sync("Core", "REM")
	holds("")
}

func TestNumbersAreReadAsThePhoneWritesThem(t *testing.T) {
	for name, c := range map[string]struct {
		phone  string
		values []string
		want   []float64
	}{
		"a thousand by comma":                          {"1,234.5", []string{"1,234"}, []float64{1234}},
		"a decimal comma":                              {"1.234,5", []string{"1,234"}, []float64{1.234}},
		"both kinds of line":                           {"1.234,5", []string{"12,5", "1,234"}, []float64{12.5, 1.234}},
		"a phone that writes no groups, comma decimal": {"1234,5", []string{"1.234"}, []float64{1234}},
		"both signs":                                   {"1,234.5", []string{"1.234,5", "2.000,25"}, []float64{1234.5, 2000.25}},
		"spaces":                                       {"1 234,5", []string{"1 234,5", "2\u202f000"}, []float64{1234.5, 2000}},
		"apostrophe":                                   {"1’234.5", []string{"1’234.5"}, []float64{1234.5}},
		"no number from the phone, none needed":        {"", []string{"82.4", "0.250", "1234.567", "1,000,000"}, []float64{82.4, 0.25, 1234.567, 1000000}},
	} {
		t.Run(name, func(t *testing.T) {
			var s signs
			for i, v := range c.values {
				got, err := s.number(v, decimalSign(c.phone))
				if err != nil || got != c.want[i] {
					t.Errorf("%q read as %v (%v), want %v", v, got, err, c.want[i])
				}
			}
			if s.disagree() {
				t.Error("the lines are taken to disagree")
			}
		})
	}
	for _, bad := range []string{"1,234", "12,34.5.6", "1,23,456", "1.234,56,7", "12 ", " ", "1  234", "1e3", ",5", "5.", "NaN"} {
		var s signs
		got, err := s.number(bad, 0)
		if bad == "12 " {
			if got != 12 || err != nil {
				t.Errorf("%q read as %v (%v)", bad, got, err)
			}
		} else if err == nil {
			t.Errorf("%q read as %v", bad, got)
		}
	}
}

// Shortcuts writes a value under 0.0001 with an exponent.
func TestAValueWrittenWithAnExponentIsRead(t *testing.T) {
	h := newHome(t)
	take := func(kind, name, unit string, values ...string) ([]float64, string) {
		k, _ := kinds.ByName(kind)
		var send []reading
		for _, v := range values {
			send = append(send, reading{h.ago(time.Hour), v, unit})
		}
		rows, _, reason := read(k, h.list(name, send...), 0)
		var got []float64
		for _, r := range rows {
			got = append(got, r.Value)
		}
		return got, reason
	}
	distance := func(values ...string) ([]float64, string) {
		return take("walking_running_distance", "Walking + Running Distance", "km", values...)
	}
	for _, c := range []struct {
		values []string
		want   []float64
	}{
		{[]string{"5e-05", "9.000000000000001e-05", "8.7123456789012e-05", "0.0001", "1.5"},
			[]float64{5e-05, 9.000000000000001e-05, 8.7123456789012e-05, 0.0001, 1.5}},
		{[]string{"8,7E-05", "5e-05", "1,5"}, []float64{8.7e-05, 5e-05, 1.5}},
	} {
		if got, reason := distance(c.values...); !slices.Equal(got, c.want) {
			t.Errorf("%q read as %v %q, want %v", c.values, got, reason, c.want)
		}
	}
	for _, values := range [][]string{
		{"8.7e-05", "1,5"},
		{"e-05"}, {"5e"}, {"5e-"}, {"5e+20"}, {"5e20"}, {"5e-0005"}, {"15e-05"}, {"1.e-05"}, {"1.2.3e-05"}, {"5 e-05"},
	} {
		if got, reason := distance(values...); reason != wrongNumber {
			t.Errorf("%q read as %v %q", values, got, reason)
		}
	}
	if got, reason := take("active_energy", "Active Calories", "J", "2092"); !slices.Equal(got, []float64{0.5}) {
		t.Errorf("joules read as %v %q", got, reason)
	}
}

func TestWeightsInKilogramsAndGramsBecomeKilograms(t *testing.T) {
	h := newHome(t)
	r := h.start()
	h.samples(r.Run, "weight", h.list("Weight", reading{h.ago(2 * time.Hour), "81.5", "kg"}, reading{h.ago(time.Hour), "82,400", "g"}))
	h.holds("weight", 81.5, 82.4)
}

func TestTheSettingsSayHowEachKindIsRead(t *testing.T) {
	h := newHome(t, func(s *model.Settings) { s.OffRead = map[string]bool{"water": true} })
	r := h.start()
	for kind, want := range map[string]string{"steps": "readings", "weight": "readings", "water": "no", "heart_rate": "readings"} {
		got := r.Ask[kind]
		if got.How != want {
			t.Errorf("%s: asked %+v, want how %q", kind, got, want)
		}
		from, errFrom := time.Parse(time.RFC3339, got.From)
		to, errTo := time.Parse(time.RFC3339, got.To)
		if want != "no" && (errFrom != nil || errTo != nil || !from.Before(h.now) || !to.After(h.now.Add(24*time.Hour))) {
			t.Errorf("%s: asked from %q to %q", kind, got.From, got.To)
		}
	}
	got := h.samples(r.Run, "water", h.list("Water", reading{h.ago(time.Hour), "200", "mL"}))
	if got.Refused["water"] == "" {
		t.Error("took a kind that is switched off")
	}
	h.holds("water")
}

func TestEveryKindTheShortcutKnowsIsAnsweredAndAStrangeOneNotAsked(t *testing.T) {
	h := emptyHome(t)
	r := h.start()
	for _, k := range kinds.All {
		got, there := r.Ask[k.Name]
		want := "no"
		if k.Name == "steps" {
			want = "readings"
		}
		if !there || got.How != want {
			t.Errorf("%s: %+v", k.Name, got)
		}
	}
	// What a Shortcut sends unasked stays out, and the others go in.
	got := h.post("samples", map[string]any{"run": r.Run, "kinds": map[string]columns{
		"weight": h.list("Weight", reading{h.ago(time.Hour), "82", "kg"}),
		"steps":  h.list("Steps", reading{h.ago(time.Hour), "100", "count"}),
	}})
	if len(got.Refused) != 1 || got.Refused["weight"] == "" {
		t.Errorf("refused %v", got.Refused)
	}
	h.holds("weight")
	h.holds("steps", 100)
}

func TestALargestBodyOfLineBreaksIsNoLongerThanItsReadingsCouldBe(t *testing.T) {
	if n := len(lines(strings.Repeat("\n", maxBody), -1)); n > maxBody/80 {
		t.Errorf("it is taken for %d lines", n)
	}
}

// atLog runs do at each line that is logged.
type atLog struct {
	slog.Handler
	do func()
}

func (a atLog) Handle(context.Context, slog.Record) error {
	a.do()
	return nil
}

func TestOneSyncRequestIsTakenInAtATimeButNoneWaitsForAnothersBody(t *testing.T) {
	var logged atomic.Bool
	inside, leave := make(chan struct{}), make(chan struct{})
	h := newHome(t)
	h.app = New(Parts{
		Store: h.s, Settings: settings,
		Check: access.New(settings, func() (string, error) { return keyID, nil }),
		Log: slog.New(atLog{slog.NewTextHandler(io.Discard, nil), func() {
			if !logged.Swap(true) {
				close(inside)
				<-leave
			}
		}}),
	})
	h.front = cloudflare.Front(h.app, "person@example.com")
	send := func(body io.Reader) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			r := httptest.NewRequest(http.MethodPost, "/sync/start", body)
			r.Header.Set("CF-Access-Client-Id", keyID)
			r.Header.Set("CF-Access-Client-Secret", keySecret)
			w := httptest.NewRecorder()
			if h.front.ServeHTTP(w, r); w.Code != http.StatusOK {
				t.Errorf("answered %d", w.Code)
			}
		}()
		return done
	}
	const start = `{"v":2,"proof":"","number":"1.5"}`
	slow, rest := io.Pipe()
	slowDone := send(slow)
	_, err := io.WriteString(rest, start[:5])
	h.ok(err)

	first := send(strings.NewReader(start))
	<-inside
	second := send(strings.NewReader(start))
	select {
	case <-second:
		t.Error("a second request was taken in beside the first")
	case <-time.After(50 * time.Millisecond):
	}
	close(leave)
	<-first
	<-second
	_, err = io.WriteString(rest, start[5:])
	h.ok(errors.Join(err, rest.Close()))
	<-slowDone
}

func TestOneRequestThatFailsTakesNoOtherKindWithIt(t *testing.T) {
	h := newHome(t)
	r := h.start()
	huge := h.list("Heart Rate", reading{h.ago(time.Hour), "61", "count/min"})
	huge.Source = strings.Repeat("x", maxBody)
	if got := h.samples(r.Run, "heart_rate", huge); got.status != http.StatusRequestEntityTooLarge {
		t.Errorf("too large a body answered %d", got.status)
	}
	got := h.post("samples", map[string]any{"run": r.Run, "kinds": map[string]columns{
		"protein": h.list("Total Fat", reading{h.ago(time.Hour), "5", "g"}),
		"weight":  h.list("Weight", reading{h.ago(time.Hour), "82", "kg"}),
		"made_up": h.list("Weight", reading{h.ago(time.Hour), "82", "kg"}),
	}})
	if !got.OK || len(got.Refused) != 2 {
		t.Errorf("answered %+v", got)
	}
	h.end(r.Run)
	h.holds("weight", 82)
	h.holds("heart_rate")
	h.holds("protein")
}

func TestARunNobodyStartedIsNotFound(t *testing.T) {
	h := newHome(t)
	for path, got := range map[string]reply{
		"next":    h.next("nobody", ""),
		"samples": h.samples("nobody", "weight", h.list("Weight", reading{h.now, "80", "kg"})),
		"end":     h.end("nobody"),
	} {
		if got.status != http.StatusNotFound {
			t.Errorf("%s answered %d", path, got.status)
		}
	}
}

func TestTheLogHoldsNoValueNameOrKey(t *testing.T) {
	h := newHome(t)
	h.add(model.Entry{Kind: "weight", Value: 82.4375, Unit: "kg"})
	r := h.start()
	got := h.next(r.Run, "")
	h.next(r.Run, got.ID)
	h.samples(r.Run, "weight", h.list("Weight", reading{h.ago(time.Hour), "82.4375", "kg"}))
	h.samples(r.Run, "protein", h.list("Secret Kind", reading{h.ago(time.Hour), "73.125", "g"}))
	h.samples(r.Run, "a name of the phone's", columns{})
	h.send(h.front, "samples", `{"run":73.125`, keySecret)
	h.end(r.Run)
	log := h.log.String()
	for _, private := range []string{"82.4375", "73.125", "Alex", "Secret Kind", "a name of", keyID, keySecret, got.ID} {
		if strings.Contains(log, private) {
			t.Errorf("the log holds %q:\n%s", private, log)
		}
	}
}

func TestAKindSwitchedOffForAddingIsNotHandedOut(t *testing.T) {
	h := newHome(t, func(s *model.Settings) { s.OffLog = map[string]bool{"water": true} })
	water := h.add(model.Entry{Kind: "water", Value: 250, Unit: "mL"})
	r := h.start()
	if r.Entries != 0 {
		t.Errorf("promised %d entries", r.Entries)
	}
	weight := h.add(model.Entry{Kind: "weight", Value: 82.4, Unit: "kg"})
	r = h.start()
	if got := h.next(r.Run, ""); got.ID != weight {
		t.Errorf("handed out %q, want the weight", got.Kind)
	}
	h.status(water, model.StatusWaiting)
}

// night is an entry as the tool makes it.
func (h *home) night() model.Entry {
	at := h.ago(10 * time.Hour)
	return model.Entry{Kind: "sleep", Stage: "Asleep", At: at, End: at.Add(8 * time.Hour)}
}

func TestSleepGoesOutWithItsStageAndTimes(t *testing.T) {
	h := newHome(t)
	night := h.night()
	h.add(night)
	if got := h.next(h.start().Run, ""); got.Kind != "sleep" || got.Stage != "Asleep" || got.At != h.stamp(night.At) || got.End != h.stamp(night.End) {
		t.Errorf("it went out as %+v", got)
	}
}

// Health takes a word it does not know for In Bed.
func TestAStageShortcutsDoesNotKnowNeverGoesOut(t *testing.T) {
	h := newHome(t)
	night := h.night()
	night.Stage = "core"
	h.add(night)
	if got := h.next(h.start().Run, ""); got.status != http.StatusInternalServerError {
		t.Errorf("answered %+v", got)
	}
}

// Each case is a point at which the Shortcut stops, with what Health then holds.
func TestSleepIsNeitherLostNorAddedTwiceWhereverTheShortcutStops(t *testing.T) {
	for name, c := range map[string]struct {
		calls, inHealth int
		want            model.Status
	}{
		"before it asks for an entry": {0, 0, model.StatusAdded},
		"before Health took it":       {1, 0, model.StatusNotInHealth},
		"before it reports":           {1, 1, model.StatusAdded},
		"after it reported":           {2, 1, model.StatusAdded},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t)
			e := h.night()
			id := h.add(e)
			night := model.Sample{Text: e.Stage, Start: e.At, End: e.End}
			held := []model.Sample{{Text: "Core", Start: h.ago(20 * time.Hour), End: h.ago(19 * time.Hour)}}
			added := c.inHealth
			if added == 1 {
				held = append(held, night)
			}

			r, done := h.start(), ""
			for range c.calls {
				done = h.next(r.Run, done).ID
			}
			// The connection drops, and later syncs come through.
			for range 3 {
				h.now = h.now.Add(10 * time.Minute)
				r := h.start()
				for done := h.next(r.Run, "").ID; done != ""; done = h.next(r.Run, done).ID {
					added++
					held = append(held, night)
				}
				h.samples(r.Run, "sleep", h.slept(held...))
				h.end(r.Run)
			}
			h.status(id, c.want)
			want := 0
			if c.want == model.StatusAdded {
				want = 1
			}
			copied, err := h.s.Samples(context.Background(), "sleep", e.At, e.At.Add(time.Second), -1)
			h.ok(err)
			if added != want || len(copied) != want {
				t.Errorf("it is in Health %d times and in the copy %d times, want %d", added, len(copied), want)
			}
		})
	}
}

// slept writes sleep as the Shortcut does: without a unit or a source.
func (h *home) slept(rows ...model.Sample) columns {
	var kind, value, start, end []string
	for _, r := range rows {
		kind, value = append(kind, "Sleep"), append(value, r.Text)
		start, end = append(start, h.stamp(r.Start)), append(end, h.stamp(r.End))
	}
	join := func(s []string) string { return strings.Join(s, "\n") }
	return columns{Kind: join(kind), Value: join(value), Start: join(start), End: join(end)}
}

func TestAnEarlierShortcutIsHandedOnlyWhatItKnows(t *testing.T) {
	h := newHome(t)
	night := h.add(h.night())
	weight := h.add(model.Entry{Kind: "weight", Value: 82.4, Unit: "kg"})
	r := h.post("start", map[string]any{"v": 1, "proof": h.stamp(h.ago(time.Hour)), "number": "1,234.5"})
	if r.Entries != 1 {
		t.Errorf("promised %d entries", r.Entries)
	}
	if got := h.next(r.Run, ""); got.ID != weight {
		t.Errorf("handed out %q, want the weight", got.Kind)
	}
	h.next(r.Run, weight)
	h.status(night, model.StatusWaiting)
	if r := h.start(); r.Entries != 1 {
		t.Errorf("the new Shortcut was promised %d entries", r.Entries)
	}
}
