package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rossetv/health-mcp/internal/access"
	"github.com/rossetv/health-mcp/internal/devaccess"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/store"
)

const (
	owner   = "person@example.com"
	phoneID = "phone.access"
	proof   = "2026-03-10T12:00:00+01:00"
)

var (
	// start is the moment every test begins at.
	start    = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	settings = model.Settings{
		Team:      "example.cloudflareaccess.com",
		Audiences: map[model.Part]string{model.Site: "tag-site", model.MCP: "tag-mcp", model.Sync: "tag-sync"},
		Owners:    []string{owner},
		Zone:      time.FixedZone("test", 3600),
	}
	cloudflare *devaccess.Access
)

func TestMain(m *testing.M) {
	var err error
	if cloudflare, err = devaccess.New(settings, phoneID, "secret"); err != nil {
		panic(err)
	}
	// The team's keys come from here; no test reaches the network.
	http.DefaultTransport = cloudflare
	os.Exit(m.Run())
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type home struct {
	t       *testing.T
	store   *store.Store
	svc     *service
	log     *syncBuffer
	now     time.Time
	session *sdk.ClientSession
}

// inProcess serves a request without a network.
type inProcess struct{ h http.Handler }

func (p inProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body == nil {
		r.Body = http.NoBody
	}
	w := httptest.NewRecorder()
	p.h.ServeHTTP(w, r)
	return w.Result(), nil
}

// newHome is a service over an empty store, with a clock the test moves.
func newHome(t *testing.T, change ...func(*Parts)) *home {
	t.Helper()
	t.Parallel()
	return aloneHome(t, change...)
}

// aloneHome is newHome for a test that no other one may run beside.
func aloneHome(t *testing.T, change ...func(*Parts)) *home {
	t.Helper()
	s, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	h := &home{t: t, store: s, log: &syncBuffer{}, now: start}
	s.SetClock(func() time.Time { return h.now })
	p := Parts{
		Store: s, Settings: settings, Log: slog.New(slog.NewTextHandler(h.log, nil)),
		Check: access.New(settings, func() (string, error) { return phoneID, nil }),
	}
	for _, c := range change {
		c(&p)
	}
	h.svc = newService(p)
	h.svc.now = func() time.Time { return h.now }
	h.svc.sleep = func(context.Context, time.Duration) error { return nil }
	for _, kind := range []string{"weight", "heart_rate", "sleep"} {
		h.ok(s.InHealth(t.Context(), kind))
	}
	return h
}

func (h *home) call(tool string, args any) (header, body string, failed bool) {
	h.t.Helper()
	if h.session == nil {
		client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
		session, err := client.Connect(h.t.Context(), &sdk.StreamableClientTransport{
			Endpoint:             "http://health.example.com/mcp",
			HTTPClient:           &http.Client{Transport: inProcess{cloudflare.Front(h.svc.handler(), owner)}},
			DisableStandaloneSSE: true,
		}, nil)
		h.ok(err)
		h.t.Cleanup(func() { _ = session.Close() })
		h.session = session
	}
	res, err := h.session.CallTool(h.t.Context(), &sdk.CallToolParams{Name: tool, Arguments: args})
	h.ok(err)
	if len(res.Content) != 2 {
		h.t.Fatalf("%s answered with %d parts, want what stands above and the answer", tool, len(res.Content))
	}
	text := func(i int) string { return res.Content[i].(*sdk.TextContent).Text }
	return text(0), text(1), res.IsError
}

// ask calls a tool that must succeed and reads its answer into out.
func (h *home) ask(tool string, args, out any) (header string) {
	h.t.Helper()
	header, body, failed := h.call(tool, args)
	if failed {
		h.t.Fatalf("%s failed: %s", tool, body)
	}
	if out != nil {
		h.ok(json.Unmarshal([]byte(body), out))
	}
	return header
}

func (h *home) ok(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *home) pass(d time.Duration) { h.now = h.now.Add(d) }

func (h *home) run() store.Run {
	h.t.Helper()
	r, err := h.store.StartRun(h.t.Context(), proof)
	h.ok(err)
	return r
}

func (h *home) apply(r store.Run, kind string, rows ...model.Sample) {
	h.t.Helper()
	h.ok(h.store.Apply(h.t.Context(), r.ID, kind, rows))
}

func (h *home) end(r store.Run) {
	h.t.Helper()
	h.ok(h.store.EndRun(h.t.Context(), r.ID, proof))
}

// collect is a phone that takes one waiting entry and is not heard of again.
func (h *home) collect() model.Entry {
	h.t.Helper()
	e, err := h.store.Next(h.t.Context(), h.run().ID, "")
	h.ok(err)
	return e
}

func (h *home) entries() []model.Entry {
	h.t.Helper()
	all, err := h.store.Entries(h.t.Context())
	h.ok(err)
	return all
}

func reading(kind string, at time.Time, value float64) model.Sample {
	return model.Sample{Kind: kind, Start: at, End: at, Value: value, Source: "Watch"}
}

type list = []map[string]any

func weight(value float64) map[string]any {
	return map[string]any{"entries": list{{"kind": "weight", "value": value, "unit": "kg"}}}
}

type answered struct {
	Entries []entryView `json:"entries"`
}

func TestOnlyTheOwnersProofForClaudesPartIsLetIn(t *testing.T) {
	h := newHome(t)
	app := h.svc.handler()
	post := func(handler http.Handler, path string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"health_status","arguments":{}}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		body, _ := io.ReadAll(w.Result().Body)
		return w.Code, string(body)
	}
	// Front signs for the site anywhere but under /mcp.
	sitesProof := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cloudflare.Front(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { app.ServeHTTP(w, r) }), owner).ServeHTTP(w, r)
	})
	for what, got := range map[string]func() (int, string){
		"no proof":             func() (int, string) { return post(app, "/mcp") },
		"a proof for the site": func() (int, string) { return post(sitesProof, "/setup") },
		"someone else":         func() (int, string) { return post(cloudflare.Front(app, "other@example.com"), "/mcp") },
	} {
		if status, body := got(); status != http.StatusForbidden || body != "" {
			t.Errorf("%s: %d %q, want 403 and nothing", what, status, body)
		}
	}
	if status, body := post(cloudflare.Front(app, owner), "/mcp"); status != http.StatusOK {
		t.Errorf("the owner: %d %s", status, body)
	}
}

func TestAWeightIsQueuedOnceAndCollectedByTheNextSync(t *testing.T) {
	h := newHome(t)
	var first, again answered
	h.ask("add_to_health", weight(82.4), &first)
	h.pass(30 * time.Second)
	h.ask("add_to_health", weight(82.4), &again)

	if len(h.entries()) != 1 {
		t.Fatalf("%d entries, want the repeat not queued", len(h.entries()))
	}
	if first.Entries[0].Status != model.StatusWaiting || first.Entries[0].Note != "" {
		t.Errorf("the first answer: %+v", first.Entries[0])
	}
	if again.Entries[0].ID != first.Entries[0].ID || again.Entries[0].Note == "" {
		t.Errorf("the repeat does not say it was not queued: %+v", again.Entries[0])
	}
	if e := h.collect(); e.Value != 82.4 || e.Kind != "weight" || !e.At.Equal(start) {
		t.Errorf("the phone got %+v, want the weight at the time it was said", e)
	}
}

func TestAWrongEntryQueuesNothingAndSaysWhatToDo(t *testing.T) {
	h := newHome(t, func(p *Parts) { p.Settings.OffLog = map[string]bool{"water": true} })
	one := func(kind string, value float64, unit string, more ...any) map[string]any {
		e := map[string]any{"kind": kind, "value": value, "unit": unit}
		for i := 0; i+1 < len(more); i += 2 {
			e[more[i].(string)] = more[i+1]
		}
		return e
	}
	for what, c := range map[string]struct {
		entry map[string]any
		says  string
	}{
		"implausible":                  {one("weight", 4321, "kg"), "from 20 to 400 kg"},
		"pounds taken for stones":      {one("weight", 180, "st"), "400 kg"},
		"negative":                     {one("protein", -4321, "g"), "above 0"},
		"a unit of another measure":    {one("weight", 82, "mmHg"), "kg"},
		"a kind that does not exist":   {one("mood", 1, "count"), "weight (kg)"},
		"one Health may hold":          {one("vitamin_d", 1, "mcg"), "Health may hold it"},
		"one that cannot be added":     {one("exercise_minutes", 4321, "min"), "This service cannot add exercise_minutes"},
		"sleep as a number":            {one("sleep", 4321, "min"), "add_sleep"},
		"a workout":                    {one("workouts", 4321, "min"), "none of the kinds"},
		"switched off":                 {one("water", 250, "mL"), "switched off"},
		"one pressure alone":           {one("systolic", 120, "mmHg"), "blood_pressure"},
		"a pressure without the lower": {one("blood_pressure", 120, "mmHg"), "value2"},
		"pressures the wrong way":      {one("blood_pressure", 80, "mmHg", "value2", 120.0), "less than"},
		"a second value elsewhere":     {one("weight", 82, "kg", "value2", 1.0), "blood_pressure only"},
		"a time to come":               {one("weight", 82, "kg", "at", "2026-03-10T14:00"), "future"},
		"a day without a time":         {one("weight", 82, "kg", "at", "2026-03-09"), "time of day"},
		"no date at all":               {one("weight", 82, "kg", "at", "yesterday"), "2026-01-31T08:15"},
	} {
		_, body, failed := h.call("add_to_health", map[string]any{"entries": list{one("protein", 12, "g"), c.entry}})
		if !failed || !strings.Contains(body, c.says) || strings.Contains(body, "4321") {
			t.Errorf("%s: failed %v, %q, want %q and no value", what, failed, body, c.says)
		}
	}
	if n := len(h.entries()); n != 0 {
		t.Errorf("%d entries queued from refused calls", n)
	}
	if strings.Contains(h.log.String(), "4321") {
		t.Errorf("a value is in the log:\n%s", h.log)
	}
}

func TestAGivenTimeIsInTheOwnersZone(t *testing.T) {
	h := newHome(t)
	h.ask("add_to_health", map[string]any{"entries": list{{"kind": "blood_pressure", "value": 120, "value2": 80, "unit": "mmHg", "at": "2026-03-10T08:15"}}}, nil)
	e := h.entries()[0]
	if want := time.Date(2026, 3, 10, 7, 15, 0, 0, time.UTC); !e.At.Equal(want) || e.Value2 == nil || *e.Value2 != 80 {
		t.Errorf("queued %+v, want %v and both values", e, want)
	}
	// The way a person elsewhere is given: an offset, without seconds.
	h.ask("add_to_health", map[string]any{"entries": list{{"kind": "weight", "value": 82, "unit": "kg", "at": "2026-03-10T03:15-04:00"}}}, nil)
	if e, want := h.entries()[0], time.Date(2026, 3, 10, 7, 15, 0, 0, time.UTC); !e.At.Equal(want) {
		t.Errorf("queued at %v, want %v", e.At, want)
	}
}

func TestACancelledMealNeverReachesThePhone(t *testing.T) {
	h := newHome(t)
	h.ask("add_to_health", map[string]any{"entries": list{
		{"kind": "food_energy", "value": 320, "unit": "kcal", "meal": "breakfast"},
		{"kind": "protein", "value": 18, "unit": "g", "meal": "breakfast"},
	}}, nil)
	h.ask("add_to_health", weight(82.4), nil)
	var out struct {
		Cancelled []entryView `json:"cancelled"`
	}
	h.ask("cancel_entry", map[string]any{"meal": "Breakfast"}, &out)
	if len(out.Cancelled) != 2 {
		t.Fatalf("cancelled %+v", out.Cancelled)
	}
	if e := h.collect(); e.Kind != "weight" {
		t.Errorf("the phone got %q, want the weight alone", e.Kind)
	}
}

func TestAMealNameWaitingForTwoDaysCancelsNothing(t *testing.T) {
	h := newHome(t)
	for _, at := range []string{"2026-03-09T08:00", "2026-03-10T08:00"} {
		h.ask("add_to_health", map[string]any{"entries": list{{"kind": "protein", "value": 18, "unit": "g", "meal": "breakfast", "at": at}}}, nil)
	}
	if _, body, failed := h.call("cancel_entry", map[string]any{"meal": "breakfast"}); !failed || !strings.Contains(body, "by id") {
		t.Errorf("failed %v: %s", failed, body)
	}
	if e := h.collect(); e.Kind != "protein" {
		t.Error("an entry was cancelled")
	}
}

func TestAnEntryThePhoneHasCannotBeCancelled(t *testing.T) {
	h := newHome(t)
	h.ask("add_to_health", weight(82.4), nil)
	e := h.collect()
	if _, body, failed := h.call("cancel_entry", map[string]any{"id": e.ID}); !failed || !strings.Contains(body, "already has") {
		t.Errorf("failed %v: %s", failed, body)
	}
}

func TestAnEntryInDoubtStandsAboveEveryAnswerUntilSettled(t *testing.T) {
	h := newHome(t, func(p *Parts) {
		p.More = []func(*sdk.Server){func(s *sdk.Server) {
			sdk.AddTool(s, &sdk.Tool{Name: "another"}, func(context.Context, *sdk.CallToolRequest, struct{}) (*sdk.CallToolResult, any, error) {
				return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "{}"}}}, nil, nil
			})
		}}
	})
	h.ask("add_to_health", weight(82.4), nil)
	id := h.collect().ID
	if header := h.ask("list_entries", map[string]any{}, nil); strings.Contains(header, id) {
		t.Errorf("an entry on its way is told as trouble: %s", header)
	}

	h.pass(4 * time.Minute)
	if header := h.ask("list_entries", map[string]any{}, nil); strings.Contains(header, id) {
		t.Errorf("an entry being checked is told as trouble: %s", header)
	}
	if _, body, failed := h.call("settle_entry", map[string]any{"id": id, "how": "add_again"}); !failed || len(h.entries()) != 1 {
		t.Errorf("added again while being checked: %s", body)
	}

	h.pass(24 * time.Hour)
	for tool, args := range map[string]any{
		"another": map[string]any{}, "health_status": map[string]any{}, "read_sleep": map[string]any{},
		"list_entries": map[string]any{"state": "unsettled"}, "settle_entry": map[string]any{"id": "x", "how": "leave_it"},
	} {
		header, _, _ := h.call(tool, args)
		for _, want := range []string{id, "82.4", string(model.StatusInDoubt), "Tell the person"} {
			if !strings.Contains(header, want) {
				t.Errorf("%s: no %q above the answer: %s", tool, want, header)
			}
		}
	}

	if header := h.ask("settle_entry", map[string]any{"id": id, "how": "leave_it"}, nil); strings.Contains(header, id) {
		t.Errorf("a settled entry is still told: %s", header)
	}
}

func TestEachKindAskedAboutSaysHowOldItsOwnDataIs(t *testing.T) {
	h := newHome(t)
	r := h.run()
	h.apply(r, "weight", reading("weight", start.Add(-time.Hour), 82))
	h.apply(r, "heart_rate", reading("heart_rate", start.Add(-time.Hour), 60))
	h.end(r)
	h.pass(5 * time.Hour)
	r = h.run()
	h.apply(r, "weight", reading("weight", start.Add(-time.Hour), 82))
	h.ok(h.store.Refuse(t.Context(), r.ID, "heart_rate", "unit"))
	h.end(r)
	h.pass(time.Minute)
	h.run()

	header := h.ask("read_health", map[string]any{"kinds": []string{"weight", "heart_rate"}}, nil)
	for _, want := range []string{
		"weight: data up to 2026-03-10T18:00+01:00 (1 min ago)",
		"heart_rate: data up to 2026-03-10T13:00+01:00 (5 hours ago); what the last sync sent was refused (unit)",
		"A sync is running",
	} {
		if !strings.Contains(header, want) {
			t.Errorf("no %q in:\n%s", want, header)
		}
	}
}

func TestHealthStatusNamesWhatIsMissingAndWhy(t *testing.T) {
	h := newHome(t, func(p *Parts) {
		p.Settings.OffRead = map[string]bool{"water": true}
		p.Settings.OffLog = map[string]bool{"blood_pressure": true, "systolic": true}
		p.Export = func() model.ExportState { return model.ExportState{State: "reading", Readings: 7} }
	})
	r := h.run()
	for _, kind := range []string{"weight", "heart_rate", "steps"} {
		h.apply(r, kind, reading(kind, start.Add(-time.Hour), 80))
	}
	h.end(r)
	h.pass(72 * time.Hour)
	r = h.run()
	// Steps are not sent at all, weight comes empty and heart rate is refused.
	h.ok(h.store.Empty(t.Context(), r.ID, "weight"))
	h.ok(h.store.Refuse(t.Context(), r.ID, "heart_rate", "unit"))
	h.end(r)
	h.ask("add_to_health", weight(82.4), nil)

	var out statusOut
	h.ask("health_status", map[string]any{}, &out)
	names := func(kinds []kindTime) (all []string) {
		for _, k := range kinds {
			all = append(all, k.Kind)
		}
		return all
	}
	for what, c := range map[string]struct{ got, want string }{
		"came empty":       {strings.Join(names(out.Empty), " "), "weight"},
		"refused":          {strings.Join(names(out.Refused), " "), "heart_rate"},
		"a gap":            {strings.Join(names(out.Gaps), " "), "steps"},
		"reading off":      {strings.Join(out.OffRead, " "), "water"},
		"adding off":       {strings.Join(out.OffAdd, " "), "blood_pressure"},
		"being read":       {out.Export.State, "reading"},
		"waiting to go in": {out.Waiting[0].Kind, "weight"},
	} {
		if c.got != c.want {
			t.Errorf("%s: %q, want %q", what, c.got, c.want)
		}
	}
	if never := strings.Join(out.NeverSent, " "); never != "sleep" {
		t.Errorf("never sent: %s", never)
	}
	if notRead := strings.Join(out.NotRead, " "); !strings.Contains(notRead, "protein") || strings.Contains(notRead, "water") ||
		strings.Contains(notRead, "sleep") {
		t.Errorf("not read: %s", notRead)
	}
	if out.OnlySteps != "" || out.Stopped != "" {
		t.Errorf("only steps %q, stopped %q", out.OnlySteps, out.Stopped)
	}
}

// stopsAt is a sync that gets as far as a kind and is not heard of again.
func (h *home) stopsAt(kind string, before ...string) {
	h.t.Helper()
	r := h.run()
	_, err := h.store.Next(h.t.Context(), r.ID, "")
	h.ok(err)
	for _, k := range before {
		if _, asked := r.Ask[k]; asked {
			h.apply(r, k, reading(k, h.now.Add(-time.Hour), 60))
		}
	}
	if _, asked := r.Ask[kind]; !asked {
		h.end(r)
	}
}

func TestAKindThatStopsSyncsIsToldUntilThePersonSaysItIsThere(t *testing.T) {
	h := newHome(t)
	for range 3 {
		h.stopsAt("weight", "steps", "heart_rate", "sleep")
		h.pass(10 * time.Minute)
	}
	var out statusOut
	h.ask("health_status", map[string]any{}, &out)
	if !strings.Contains(out.Stopped, "2026-03-10T13:20+01:00") || !strings.Contains(out.Stopped, "stopped at weight") || !strings.Contains(out.Stopped, "alert") {
		t.Errorf("the stop: %q", out.Stopped)
	}
	h.stopsAt("weight", "steps", "heart_rate", "sleep")
	out = statusOut{}
	h.ask("health_status", map[string]any{}, &out)
	if out.Stopped != "" || len(out.LeftOut) != 1 || out.LeftOut[0].Kind != "weight" || out.LeftOut[0].Why == "" {
		t.Errorf("stopped %q, left out %+v", out.Stopped, out.LeftOut)
	}
	asks := func() string {
		t.Helper()
		return h.ask("read_health", map[string]any{"kinds": []string{"weight"}}, nil)
	}
	if header := asks(); !strings.Contains(header, "weight: nothing read from Health yet; no longer read") {
		t.Errorf("above an answer about it:\n%s", header)
	}
	h.ask("read_from_now_on", map[string]any{"kinds": []string{"weight"}}, nil)
	if _, asked := h.run().Ask["weight"]; !asked {
		t.Error("the next sync does not read it")
	}
	if header := asks(); strings.Contains(header, "no longer read") {
		t.Errorf("still said:\n%s", header)
	}
}

func TestReadFromNowOnTakesOnlyWhatASyncCanRead(t *testing.T) {
	h := newHome(t, func(p *Parts) { p.Settings.OffRead = map[string]bool{"water": true} })
	for name, c := range map[string]struct {
		kinds []string
		want  string
	}{
		"a made-up kind":   {[]string{"protein", "mood"}, "Health may hold it"},
		"one switched off": {[]string{"protein", "water"}, "switched off"},
		"none":             {nil, "at least one"},
	} {
		_, body, failed := h.call("read_from_now_on", map[string]any{"kinds": append([]string{}, c.kinds...)})
		if !failed || !strings.Contains(body, c.want) {
			t.Errorf("%s: failed %v, %s", name, failed, body)
		}
	}
	h.ask("read_from_now_on", map[string]any{"kinds": []string{"blood_pressure"}}, nil)
	ask := h.run().Ask
	for kind, want := range map[string]bool{"systolic": true, "diastolic": true, "protein": false} {
		if _, asked := ask[kind]; asked != want {
			t.Errorf("%s is read: %v", kind, asked)
		}
	}
}

func TestItIsSaidThatOnlyStepsAreReadSoFar(t *testing.T) {
	h := newHome(t, func(p *Parts) {
		p.Settings.OffRead = map[string]bool{"weight": true, "heart_rate": true, "sleep": true}
	})
	var out statusOut
	h.ask("health_status", map[string]any{}, &out)
	if !strings.Contains(out.OnlySteps, "If no Health export was sent at the set-up") {
		t.Errorf("said %q", out.OnlySteps)
	}
	h.ask("read_from_now_on", map[string]any{"kinds": []string{"protein"}}, nil)
	out = statusOut{}
	h.ask("health_status", map[string]any{}, &out)
	if out.OnlySteps != "" {
		t.Errorf("still said %q", out.OnlySteps)
	}
}

func TestWaitingForTheSync(t *testing.T) {
	const finished, none, still = "the sync has finished", "no sync is running", "had not finished"
	for name, c := range map[string]struct {
		running bool
		// at says what the phone does at the nth look.
		begins, ends int
		want         string
		looks        int
	}{
		"a running one that ends":        {running: true, ends: 3, want: finished, looks: 3},
		"one that never ends":            {running: true, want: still, looks: 50},
		"one about to begin":             {begins: 2, ends: 4, want: finished, looks: 4},
		"none comes to an old copy":      {want: none, looks: 16},
		"none is expected just after it": {ends: -1, want: none, looks: 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t)
			r := h.run()
			h.end(r)
			if c.ends != -1 {
				h.pass(3 * time.Hour)
			}
			if c.running {
				r = h.run()
			}
			looks := 0
			h.svc.sleep = func(context.Context, time.Duration) error {
				looks++
				if looks == c.begins {
					r = h.run()
				}
				if looks == c.ends {
					h.end(r)
				}
				return nil
			}
			var out statusOut
			h.ask("health_status", map[string]any{"wait_for_sync": true}, &out)
			if !strings.Contains(out.Waited, c.want) || looks != c.looks {
				t.Errorf("%q after %d looks, want %q after %d", out.Waited, looks, c.want, c.looks)
			}
		})
	}
}

func TestReadingsAreTakenByTheOwnersDays(t *testing.T) {
	h := newHome(t)
	h.ok(h.store.InHealth(t.Context(), "systolic"))
	r := h.run()
	at := func(day, hour int) time.Time { return time.Date(2026, 3, day, hour, 30, 0, 0, time.UTC) }
	// The last one is after midnight in the owner's zone.
	h.apply(r, "steps", reading("steps", at(8, 9), 100), reading("steps", at(8, 10), 200), reading("steps", at(8, 23), 50))
	h.apply(r, "systolic", reading("systolic", at(8, 9), 120), reading("systolic", at(8, 10), 130))
	h.end(r)

	var out struct {
		Series []series `json:"series"`
	}
	h.ask("read_health", map[string]any{"kinds": []string{"steps", "blood_pressure"}, "from": "2026-03-08", "to": "2026-03-08"}, &out)
	if len(out.Series) != 3 || len(out.Series[0].Rows) != 1 || len(out.Series[1].Rows) != 1 {
		t.Fatalf("%+v", out.Series)
	}
	if got := out.Series[0].Rows[0]; got.At != "2026-03-08" || *got.Total != 300 {
		t.Errorf("steps %+v", got)
	}
	if got := out.Series[1].Rows[0]; got.Total != nil || *got.Avg != 125 || *got.Min != 120 || *got.Max != 130 {
		t.Errorf("pressure %+v", got)
	}
}

func TestALongAnswerSharesTheLimitAndKeepsTheNewest(t *testing.T) {
	h := newHome(t)
	var rows []model.Sample
	for i := range 700 {
		rows = append(rows, reading("heart_rate", start.Add(-time.Duration(i+1)*time.Minute), 60))
	}
	r := h.run()
	h.apply(r, "heart_rate", rows...)
	h.apply(r, "steps", rows...)
	h.apply(r, "weight", rows[:100]...)
	h.end(r)
	var out struct {
		Series []struct {
			Cut  string `json:"cut"`
			Rows []row  `json:"rows"`
		} `json:"series"`
	}
	h.ask("read_health", map[string]any{"kinds": []string{"heart_rate", "steps", "weight", "steps"}, "by": "reading"}, &out)
	if len(out.Series) != 3 {
		t.Fatalf("%d series, want one for each kind", len(out.Series))
	}
	for i, want := range []int{450, 450, 100} {
		got := out.Series[i]
		if len(got.Rows) != want || got.Rows[want-1].At != h.svc.local(start.Add(-time.Minute)) {
			t.Fatalf("series %d: %d rows up to %s, want the newest %d", i, len(got.Rows), got.Rows[len(got.Rows)-1].At, want)
		}
		if whole := want == 100; (got.Cut == "") != whole || !whole && !strings.Contains(got.Cut, got.Rows[0].At) {
			t.Errorf("series %d from %s says %q", i, got.Rows[0].At, got.Cut)
		}
	}
}

func TestALongListOfNightsKeepsTheNewest(t *testing.T) {
	h := newHome(t)
	_, err := h.store.Import(t.Context(), start, func(add func(model.Sample) error) error {
		for i := range 1100 {
			at := start.Add(-time.Duration(i)*24*time.Hour - 10*time.Hour)
			if err := add(model.Sample{Kind: "sleep", Start: at, End: at.Add(time.Hour), Text: "Core", Source: "Watch"}); err != nil {
				return err
			}
		}
		return nil
	}, nil)
	h.ok(err)
	var out struct {
		Nights []struct{ Date string }
		More   string
	}
	h.ask("read_sleep", map[string]any{"from": "2022-01-01"}, &out)
	if n := len(out.Nights); n != 1000 || out.Nights[n-1].Date != "2026-03-10" || !strings.Contains(out.More, out.Nights[0].Date) {
		t.Errorf("%d nights, more %q", n, out.More)
	}
}

func TestSleepIsReadByTheNightItEndsOn(t *testing.T) {
	h := newHome(t)
	sleep := func(from, to time.Time) model.Sample {
		return model.Sample{Kind: "sleep", Start: from, End: to, Text: "Core", Source: "Watch"}
	}
	evening := func(day int) time.Time { return time.Date(2026, 3, day, 22, 0, 0, 0, time.UTC) }
	r := h.run()
	h.apply(r, "sleep", sleep(evening(8), evening(8).Add(7*time.Hour)), sleep(evening(9), evening(9).Add(6*time.Hour)))
	h.end(r)
	var out struct {
		Nights []struct {
			Date   string `json:"date"`
			Asleep int    `json:"asleep_min"`
		} `json:"nights"`
	}
	h.ask("read_sleep", map[string]any{"from": "2026-03-10"}, &out)
	if len(out.Nights) != 1 || out.Nights[0].Date != "2026-03-10" || out.Nights[0].Asleep != 360 {
		t.Errorf("%+v", out.Nights)
	}
}

func TestABrokenStoreIsSaidAndNotPassedOff(t *testing.T) {
	h := newHome(t)
	h.ask("list_entries", map[string]any{}, nil)
	h.ok(h.store.Close())
	header, body, failed := h.call("add_to_health", weight(82.4))
	if !failed || !strings.Contains(body, "could not") {
		t.Errorf("failed %v: %s", failed, body)
	}
	if !strings.Contains(header, "in doubt could not be read") {
		t.Errorf("above the answer: %s", header)
	}
}

func TestAnAnswerReachingTheFirstSyncedDaySaysNothingBeforeItIsThere(t *testing.T) {
	h := newHome(t)
	r := h.run()
	h.apply(r, "steps", reading("steps", start.Add(-time.Hour), 500))
	h.end(r)
	const note = "complete only from 2026-03-07T13:00+01:00"
	for from, want := range map[string]bool{"2026-03-07": true, "2026-03-08": false} {
		header := h.ask("read_health", map[string]any{"kinds": []string{"steps"}, "from": from}, nil)
		if strings.Contains(header, note) != want {
			t.Errorf("from %s, want the note %v:\n%s", from, want, header)
		}
	}
}

func TestAWeekOrMonthIsCountedWhole(t *testing.T) {
	h := newHome(t)
	_, err := h.store.Import(t.Context(), start, func(add func(model.Sample) error) error {
		for d := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC); d.Before(start.Add(-time.Hour)); d = d.AddDate(0, 0, 1) {
			if err := add(reading("food_energy", d, 2000)); err != nil {
				return err
			}
		}
		return nil
	}, nil)
	h.ok(err)
	for name, c := range map[string]struct {
		args  map[string]any
		at    string
		total float64
	}{
		"a week asked from its Sunday":   {map[string]any{"by": "week", "from": "2026-02-15"}, "2026-02-09", 14000},
		"a month with no dates":          {map[string]any{"by": "month"}, "2026-03-01", 18000},
		"a month asked to its tenth day": {map[string]any{"by": "month", "from": "2026-02-01", "to": "2026-02-10"}, "2026-02-01", 56000},
		"a week asked to its Monday":     {map[string]any{"by": "week", "from": "2026-02-09", "to": "2026-02-09"}, "2026-02-09", 14000},
	} {
		var out struct {
			Series []series `json:"series"`
		}
		c.args["kinds"] = []string{"food_energy"}
		h.ask("read_health", c.args, &out)
		if got := out.Series[0].Rows[0]; got.At != c.at || *got.Total != c.total {
			t.Errorf("%s: %s %g, want %s %g", name, got.At, *got.Total, c.at, c.total)
		}
	}
}

func TestCancellingAMealSaysWhichPartsThePhoneHas(t *testing.T) {
	h := newHome(t)
	lunch := func(kind string, value float64) map[string]any {
		return map[string]any{"kind": kind, "value": value, "unit": "g", "meal": "lunch"}
	}
	h.ask("add_to_health", map[string]any{"entries": list{lunch("protein", 30), lunch("fat", 12)}}, nil)
	r := h.run()
	for range 2 {
		_, err := h.store.Next(t.Context(), r.ID, "")
		h.ok(err)
	}
	h.ask("add_to_health", map[string]any{"entries": list{lunch("sugar", 5)}}, nil)

	for try, cancelled := range []int{1, 0} {
		var out struct {
			Cancelled []entryView `json:"cancelled"`
			TooLate   []entryView `json:"not_cancelled_as_the_phone_has_taken_them"`
		}
		h.ask("cancel_entry", map[string]any{"meal": "lunch"}, &out)
		if len(out.Cancelled) != cancelled || len(out.TooLate) != 2 {
			t.Errorf("try %d: cancelled %+v, too late %+v", try+1, out.Cancelled, out.TooLate)
		}
	}
}

func TestReadFromNowOnSaysWhereEachKindIsReadFrom(t *testing.T) {
	h := newHome(t)
	r := h.run()
	h.apply(r, "weight", reading("weight", h.now.Add(-time.Hour), 70))
	h.end(r)
	h.pass(10 * 24 * time.Hour)
	var out struct{ Say string }
	h.ask("read_from_now_on", map[string]any{"kinds": []string{"protein", "heart_rate", "weight"}}, &out)
	if !strings.Contains(out.Say, "protein: the first read goes about three days back, and within a week or so one goes about 30 days back; syncs bring nothing older") ||
		!strings.Contains(out.Say, "heart_rate: the first read goes about three days back; syncs bring nothing older") ||
		!strings.Contains(out.Say, "weight: the read goes on from "+h.svc.local(start)) {
		t.Errorf("said %q", out.Say)
	}
}

func TestSyncsThatStoppedAreSaidWithWhatToDo(t *testing.T) {
	h := newHome(t)
	const promise, byHand = "opens Claude", `run "Health Sync"`
	protein := 10.0
	says := func(when string, wantHeader, wantPromise bool, words ...string) {
		t.Helper()
		var out struct{ Say string }
		protein++
		header := h.ask("add_to_health", map[string]any{"entries": list{{"kind": "protein", "value": protein, "unit": "g"}}}, &out)
		if strings.Contains(header, byHand) != wantHeader || strings.Contains(out.Say, promise) != wantPromise {
			t.Errorf("%s: said %q under\n%s", when, out.Say, header)
		}
		for _, word := range words {
			if !strings.Contains(header, word) {
				t.Errorf("%s: no %q in\n%s", when, word, header)
			}
		}
	}
	says("before any sync", true, false, "set-up is not finished")
	h.end(h.run())
	h.pass(23 * time.Hour)
	says("within a day", false, true)
	h.pass(2 * time.Hour)
	says("after a day", true, false, "over a day", "Enabled")
	h.run()
	says("while one runs", false, true, "A sync is running")
}

func TestASyncThatBrokeOffIsSaidAboveEveryAnswer(t *testing.T) {
	h := newHome(t)
	h.end(h.run())
	h.pass(time.Hour)
	h.stopsAt("weight", "steps", "heart_rate", "sleep")
	h.pass(11 * time.Minute)
	var out struct{ Say string }
	header := h.ask("add_to_health", weight(82.4), &out)
	if !strings.Contains(header, "stopped at weight") || !strings.Contains(header, "alert") || strings.Contains(out.Say, "opens Claude") {
		t.Errorf("said %q under\n%s", out.Say, header)
	}
	h.run()
	if header := h.ask("list_entries", map[string]any{}, nil); strings.Contains(header, "no other sync runs") {
		t.Errorf("said while another sync runs:\n%s", header)
	}
}

func TestOnlyTheNewestEntriesInDoubtStandAboveAnAnswer(t *testing.T) {
	h := newHome(t)
	var add list
	for i := range 25 {
		add = append(add, map[string]any{"kind": "protein", "value": i + 1, "unit": "g"})
	}
	h.ask("add_to_health", map[string]any{"entries": add}, nil)
	r := h.run()
	var ids []string
	for range add {
		e, err := h.store.Next(t.Context(), r.ID, "")
		h.ok(err)
		ids = append(ids, e.ID)
		h.pass(time.Second)
	}
	h.pass(25 * time.Hour)
	header := h.ask("list_entries", map[string]any{}, nil)
	for i, id := range ids {
		if strings.Contains(header, id) != (i >= 5) {
			t.Errorf("entry %d of 25 is told: %v", i+1, i < 5)
		}
	}
	if !strings.Contains(header, "5 older") {
		t.Errorf("not said that there are more:\n%s", header)
	}
}

func TestATimeMoreThanAYearBackIsTakenOnlyWhenSaidAgain(t *testing.T) {
	h := newHome(t)
	old := map[string]any{"kind": "weight", "value": 82, "unit": "kg", "at": "2025-03-09T08:15"}
	if _, body, failed := h.call("add_to_health", map[string]any{"entries": list{old}}); !failed || !strings.Contains(body, "long_ago") {
		t.Errorf("failed %v: %s", failed, body)
	}
	if n := len(h.entries()); n != 0 {
		t.Fatalf("%d entries queued", n)
	}
	old["long_ago"] = true
	h.ask("add_to_health", map[string]any{"entries": list{old, {"kind": "weight", "value": 81, "unit": "kg", "at": "2025-03-11T08:15"}}}, nil)
	if n := len(h.entries()); n != 2 {
		t.Errorf("%d entries queued, want both", n)
	}
}

func TestAnEntryOfAKindSwitchedOffIsNotAddedAgain(t *testing.T) {
	h := newHome(t)
	h.ask("add_to_health", weight(82.4), nil)
	id := h.collect().ID
	h.pass(25 * time.Hour)
	h.svc.Settings.OffLog = map[string]bool{"weight": true}
	_, body, failed := h.call("settle_entry", map[string]any{"id": id, "how": "add_again"})
	if all := h.entries(); !failed || !strings.Contains(body, "switched off") || len(all) != 1 || all[0].Settled != "" {
		t.Errorf("failed %v, %s: %+v", failed, body, all)
	}
	h.ask("settle_entry", map[string]any{"id": id, "how": "it_arrived"}, nil)
}

func TestTwoMealsOfOneNameOnOneDayAreNotCancelledTogether(t *testing.T) {
	h := newHome(t)
	for _, at := range []string{"2026-03-10T08:00", "2026-03-10T11:00"} {
		h.ask("add_to_health", map[string]any{"entries": list{{"kind": "protein", "value": 18, "unit": "g", "meal": "snack", "at": at}}}, nil)
	}
	if _, body, failed := h.call("cancel_entry", map[string]any{"meal": "snack"}); !failed || !strings.Contains(body, "by id") {
		t.Errorf("failed %v: %s", failed, body)
	}
	for _, e := range h.entries() {
		if !e.Cancelled.IsZero() {
			t.Error("an entry was cancelled")
		}
	}
}

func TestWhatIsTooLateToCancelSaysHowToPutItRight(t *testing.T) {
	h := newHome(t)
	h.ask("add_to_health", map[string]any{"entries": list{{"kind": "protein", "value": 18, "unit": "g", "meal": "snack"}}}, nil)
	id := h.collect().ID
	if _, body, _ := h.call("cancel_entry", map[string]any{"id": id}); !strings.Contains(body, "add the right value as a new entry") {
		t.Errorf("said %s", body)
	}
}

func TestUnitsAreTakenAsPeopleWriteThem(t *testing.T) {
	h := newHome(t)
	for _, c := range []struct {
		kind, said, unit string
		value            float64
	}{
		{"water", "ml", "mL", 250}, {"water", "l", "L", 1}, {"water", "Litres", "L", 2},
		{"weight", "lbs", "lb", 180}, {"weight", "kilos", "kg", 82}, {"weight", "KG", "kg", 83}, {"protein", "grams", "g", 20},
		{"food_energy", "calories", "kcal", 300}, {"heart_rate", "bpm", "count/min", 60}, {"body_temperature", "°C", "degC", 37},
	} {
		h.ask("add_to_health", map[string]any{"entries": list{{"kind": c.kind, "value": c.value, "unit": c.said}}}, nil)
		if e := h.entries()[0]; e.Kind != c.kind || e.Unit != c.unit || e.Value != c.value {
			t.Errorf("%v %s was queued as %v %s", c.value, c.said, e.Value, e.Unit)
		}
	}
	h.ask("add_to_health", map[string]any{"entries": list{{"kind": "blood_pressure", "value": 120, "value2": 80, "unit": "mmhg"}}}, nil)

	// The same weight said with the unit written another way is still a repeat.
	before := len(h.entries())
	h.ask("add_to_health", map[string]any{"entries": list{{"kind": "weight", "value": 180, "unit": "lb"}}}, nil)
	if n := len(h.entries()); n != before {
		t.Errorf("%d entries, want the repeat not queued", n)
	}
	// 1 cal is a thousandth of what food calls a calorie, and ounces are of mass or of volume.
	for _, c := range [][2]string{{"food_energy", "cal"}, {"water", "oz"}, {"weight", "mL"}} {
		if _, body, failed := h.call("add_to_health", map[string]any{"entries": list{{"kind": c[0], "value": 100, "unit": c[1]}}}); !failed {
			t.Errorf("%s in %s was taken: %s", c[0], c[1], body)
		}
	}
}

func TestAMonthsTotalSaysOverHowManyDays(t *testing.T) {
	h := newHome(t)
	_, err := h.store.Import(t.Context(), start, func(add func(model.Sample) error) error {
		for _, at := range []string{"2026-02-03T08:00:00Z", "2026-02-03T12:00:00Z", "2026-02-20T12:00:00Z", "2026-02-28T23:30:00Z", "2026-03-02T12:00:00Z"} {
			when, _ := time.Parse(time.RFC3339, at)
			if err := add(reading("food_energy", when, 600)); err != nil {
				return err
			}
		}
		return nil
	}, nil)
	h.ok(err)
	var out struct {
		Series []struct {
			Rows []struct {
				Total   float64 `json:"total"`
				Days    int     `json:"days_with_data"`
				Average float64 `json:"average_a_day"`
			} `json:"rows"`
		} `json:"series"`
	}
	h.ask("read_health", map[string]any{"kinds": []string{"food_energy"}, "by": "month", "from": "2026-02-01"}, &out)
	// The reading of 23:30 UTC on the last of February is one of March here.
	rows := out.Series[0].Rows
	if len(rows) != 2 || rows[0].Total != 1800 || rows[0].Days != 2 || rows[0].Average != 900 || rows[1].Days != 2 || rows[1].Average != 600 {
		t.Errorf("%+v", rows)
	}
}

func TestAKindWithNoReadingIsNotSaidToHaveDataUpToADate(t *testing.T) {
	h := newHome(t)
	_, err := h.store.Import(t.Context(), start, func(add func(model.Sample) error) error {
		for _, kind := range []string{"protein", "fat"} {
			if err := add(reading(kind, start.Add(-time.Hour), 20)); err != nil {
				return err
			}
		}
		return nil
	}, nil)
	h.ok(err)
	header := h.ask("read_health", map[string]any{"kinds": []string{"cycling_distance", "protein"}}, nil)
	if !strings.Contains(header, "cycling_distance: nothing read") || !strings.Contains(header, "protein: data up to") {
		t.Errorf("above the answer:\n%s", header)
	}
	_, body, _ := h.call("health_status", map[string]any{})
	if strings.Contains(body, `"kind":"cycling_distance"`) || strings.Count(body, h.svc.local(start)) != 1 || !strings.Contains(body, `"protein","fat"`) {
		t.Errorf("the status: %s", body)
	}
}

func TestReadingAKindThatIsNotCopiedDoesNotDenyThatHealthHoldsIt(t *testing.T) {
	h := newHome(t)
	_, body, failed := h.call("read_health", map[string]any{"kinds": []string{"swimming_distance"}})
	if !failed || !strings.Contains(body, "Health may hold it") || !strings.Contains(body, "heart_rate") {
		t.Errorf("failed %v: %s", failed, body)
	}
}

func TestASyncThatTakesLongIsNotSaidToBeRunningForCertain(t *testing.T) {
	h := newHome(t)
	h.end(h.run())
	h.run()
	h.pass(47 * time.Second)
	if header := h.ask("list_entries", map[string]any{}, nil); !strings.Contains(header, "A sync is running now") || strings.Contains(header, "alert") {
		t.Errorf("in an ordinary sync:\n%s", header)
	}
	h.pass(2 * time.Minute)
	var out struct{ Waited string }
	header := h.ask("health_status", map[string]any{"wait_for_sync": true}, &out)
	if strings.Contains(header, "is running now") || !strings.Contains(header, "alert may be waiting") || !strings.Contains(header, "catching up") {
		t.Errorf("after minutes:\n%s", header)
	}
	if strings.Contains(out.Waited, "running") || !strings.Contains(out.Waited, "alert") {
		t.Errorf("waited: %q", out.Waited)
	}
}

func TestADayNotOverIsLeftOutOfTheAverage(t *testing.T) {
	h := newHome(t)
	type total struct {
		Total   float64  `json:"total"`
		Average *float64 `json:"average_a_day"`
		Without string   `json:"not_in_average_from"`
	}
	var held []model.Sample
	ask := func() total {
		t.Helper()
		var out struct {
			Series []struct {
				Rows []total `json:"rows"`
			} `json:"series"`
		}
		h.ask("read_health", map[string]any{"kinds": []string{"steps"}, "by": "week", "from": "2026-03-09"}, &out)
		return out.Series[0].Rows[0]
	}
	week := func(steps float64) total {
		t.Helper()
		held = append(held, reading("steps", h.now.Add(-time.Hour), steps))
		r := h.run()
		h.apply(r, "steps", held...)
		h.end(r)
		return ask()
	}
	h.pass(-24 * time.Hour)
	if got := week(7000); got.Total != 7000 || got.Average != nil || got.Without != "2026-03-09" {
		t.Errorf("on the Monday: %+v", got)
	}
	h.pass(24 * time.Hour)
	if got := week(50); got.Total != 7050 || got.Average == nil || *got.Average != 7000 || got.Without != "2026-03-10" {
		t.Errorf("on the Tuesday: %+v", got)
	}
	h.pass(24 * time.Hour)
	if got := ask(); got.Total != 7050 || got.Average == nil || *got.Average != 7000 || got.Without != "2026-03-10" {
		t.Errorf("on the Wednesday, with the last sync on the Tuesday: %+v", got)
	}
}

func TestCancellingAMealNamesAllThePhoneHasOfItAndAsksForNoDeletion(t *testing.T) {
	h := newHome(t)
	breakfast := func(kind, unit, at string) {
		h.ask("add_to_health", map[string]any{"entries": list{{"kind": kind, "value": 18, "unit": unit, "meal": "breakfast", "at": at}}}, nil)
	}
	breakfast("protein", "g", "2026-03-10T08:00")
	eggs := h.collect().ID
	breakfast("caffeine", "mg", "2026-03-10T11:00")
	for what, cancelled := range []int{1, 0} {
		var out struct {
			Cancelled []entryView `json:"cancelled"`
			Not       []entryView `json:"not_cancelled_as_the_phone_has_taken_them"`
		}
		_, body, _ := h.call("cancel_entry", map[string]any{"meal": "breakfast"})
		h.ok(json.Unmarshal([]byte(body), &out))
		if len(out.Cancelled) != cancelled || len(out.Not) != 1 || out.Not[0].ID != eggs || out.Not[0].At != "2026-03-10T08:00+01:00" {
			t.Errorf("with %d waiting: %s", 1-what, body)
		}
		if strings.Contains(body, "delete") {
			t.Errorf("a deletion is asked for: %s", body)
		}
	}
}

func TestSyncsThatComeButCannotReadHealthAreToldApartFromNone(t *testing.T) {
	h := newHome(t)
	const access, byHand = "Privacy & Security", `run "Health Sync"`
	above := func() string { return h.ask("list_entries", map[string]any{}, nil) }
	blind := func() {
		r, err := h.store.StartRun(t.Context(), "")
		h.ok(err)
		h.ok(h.store.EndRun(t.Context(), r.ID, ""))
	}
	h.end(h.run())
	h.pass(20 * time.Hour)
	blind()
	if header := above(); strings.Contains(header, access) {
		t.Errorf("said after one locked sync:\n%s", header)
	}
	h.pass(5 * time.Hour)
	if header := above(); !strings.Contains(header, access) || !strings.Contains(header, "locked") || strings.Contains(header, "Enabled") {
		t.Errorf("syncs come and read nothing:\n%s", header)
	}
	h.pass(48 * time.Hour)
	if header := above(); strings.Contains(header, access) || !strings.Contains(header, byHand) {
		t.Errorf("none comes any more:\n%s", header)
	}
}

func TestARefusedCallersOwnTextIsNotLogged(t *testing.T) {
	h := newHome(t)
	h.svc.handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("CALLERSTEXT", "/mcp", nil))
	if log := h.log.String(); !strings.Contains(log, "mcp refused") || strings.Contains(log, "CALLERSTEXT") {
		t.Errorf("logged %s", log)
	}
}

func TestHealthStatusSaysWhichReadingsBelowZeroAreLeftOut(t *testing.T) {
	h := newHome(t)
	r := h.run()
	at := start.Add(-time.Hour)
	h.ok(h.store.Apply(t.Context(), r.ID, "weight", []model.Sample{reading("weight", at, 82)}, at.Add(-time.Hour)))
	h.ok(h.store.Apply(t.Context(), r.ID, "heart_rate", []model.Sample{reading("heart_rate", at, 60)}, at.Add(-time.Hour), at))
	h.end(r)
	var out struct {
		Below []string `json:"left_out_as_below_zero"`
	}
	h.ask("health_status", map[string]any{}, &out)
	said := strings.Join(out.Below, "\n")
	for _, want := range []string{"2 heart_rate readings", "1 weight reading ", h.svc.local(at), h.svc.local(at.Add(-time.Hour)), "delete", "nothing more to do", "until later syncs"} {
		if !strings.Contains(said, want) {
			t.Errorf("no %q in: %s", want, said)
		}
	}
	if len(out.Below) != 2 {
		t.Errorf("%d kinds, want only the two that have any", len(out.Below))
	}
}

func TestAReadingBelowZeroIsToldOfOnlyWhileSyncsReadItAgain(t *testing.T) {
	h := newHome(t)
	told := func() string {
		t.Helper()
		var out struct {
			Below []string `json:"left_out_as_below_zero"`
		}
		h.ask("health_status", map[string]any{}, &out)
		return strings.Join(out.Below, "\n")
	}
	_, err := h.store.Import(t.Context(), start, func(add func(model.Sample) error) error {
		return errors.Join(add(reading("weight", start.AddDate(0, -2, 0), -5)), add(reading("weight", start.Add(-time.Hour), 82)),
			add(reading("protein", start.Add(-40*time.Hour), -5)), add(reading("protein", start.Add(-time.Hour), 20)))
	}, nil)
	h.ok(err)
	if got := told(); !strings.Contains(got, "protein") || strings.Contains(got, "weight") {
		t.Errorf("of an export, before any sync: %q", got)
	}
	for day := range 6 {
		h.pass(24 * time.Hour)
		r := h.run()
		for _, kind := range []string{"weight", "protein"} {
			h.apply(r, kind, reading(kind, h.now.Add(-time.Hour), 82))
		}
		var late []time.Time
		if day == 0 {
			late = append(late, h.now.Add(-50*time.Hour))
		}
		h.ok(h.store.Apply(t.Context(), r.ID, "heart_rate", []model.Sample{reading("heart_rate", h.now.Add(-time.Hour), 60)}, late...))
		h.end(r)
		if got := told(); strings.Contains(got, "weight") || day == 0 && !strings.Contains(got, "heart_rate") || day == 5 && got != "" {
			t.Errorf("after sync %d: %q", day+1, got)
		}
	}
}

func TestAReadingBelowZeroStaysToldOfWhereNothingCameAfterIt(t *testing.T) {
	h := newHome(t)
	wrong := start.Add(-20 * time.Hour)
	r := h.run()
	h.ok(h.store.Apply(t.Context(), r.ID, "weight", []model.Sample{reading("weight", start.Add(-time.Hour), 82)}, wrong))
	h.end(r)
	for range 6 {
		h.pass(24 * time.Hour)
		r := h.run()
		h.ok(h.store.Empty(t.Context(), r.ID, "weight", wrong))
		h.end(r)
	}
	if _, body, _ := h.call("health_status", map[string]any{}); !strings.Contains(body, "1 weight reading below zero") {
		t.Errorf("the status: %s", body)
	}
}

func TestAKindReadOnlyInPartSaysThatTheNextSyncsReadOn(t *testing.T) {
	h := newHome(t)
	const partly, readOn = "not all read yet", "the next syncs should read on, a stretch at a time"
	sync := func() {
		t.Helper()
		r := h.run()
		h.apply(r, "heart_rate", reading("heart_rate", r.Ask["heart_rate"].From.Add(26*time.Hour), 60))
		if h.now.Equal(start) {
			h.apply(r, "weight", reading("weight", start.Add(-time.Hour), 82))
		} else {
			h.ok(h.store.Empty(t.Context(), r.ID, "weight"))
		}
		h.end(r)
	}
	says := func(when, want string) {
		t.Helper()
		header := h.ask("read_health", map[string]any{"kinds": []string{"heart_rate", "weight"}}, nil)
		heart, weight, _ := strings.Cut(header[strings.Index(header, "heart_rate:"):], "\n")
		if want == "" && strings.Contains(heart, partly) || !strings.Contains(heart, want) {
			t.Errorf("%s: %s", when, heart)
		}
		// A month is more than one sync reads of weight as well.
		if behind := when == "after a month"; strings.Contains(weight, partly) != behind {
			t.Errorf("%s, with no newer weight: %s", when, weight)
		}
	}
	sync()
	says("all read", "")
	h.pass(40 * time.Hour)
	sync()
	says("after 40 hours", readOn)
	h.pass(2 * time.Hour)
	sync()
	says("a sync later", "")
	h.pass(30 * 24 * time.Hour)
	sync()
	says("after a month", readOn)
}

func TestAddingStepsOrEnergyPromisesNoHigherTotal(t *testing.T) {
	h := newHome(t)
	for kind, c := range map[string]struct {
		unit string
		want bool
	}{"steps": {"count", true}, "active_energy": {"kcal", true}, "food_energy": {"kcal", false}, "weight": {"kg", false}} {
		var out struct{ Say string }
		h.ask("add_to_health", map[string]any{"entries": list{{"kind": kind, "value": 100, "unit": c.unit}}}, &out)
		if strings.Contains(out.Say, "may not raise the day's total") != c.want {
			t.Errorf("%s: said %q", kind, out.Say)
		}
	}
}

func TestEnergyThatTheNextSyncReadsIsNotPutDownToThePhoneOrToAccess(t *testing.T) {
	h := newHome(t)
	h.ok(h.store.InHealth(t.Context(), "active_energy"))
	status := func() (out struct {
		Never   []string   `json:"never_sent_by_the_phone_or_access_not_allowed"`
		Later   []string   `json:"not_read_yet_and_coming_once_syncs_read_health"`
		Refused []kindTime `json:"refused"`
	}) {
		t.Helper()
		h.ask("health_status", map[string]any{}, &out)
		if strings.Contains(strings.Join(out.Never, " "), "active_energy") {
			t.Errorf("never sent, or no access: %v", out.Never)
		}
		return out
	}

	// Nothing has shown yet which readings are a Watch's, so energy is not asked for.
	steps := reading("steps", start.Add(-time.Hour), 500)
	r := h.run()
	if _, asked := r.Ask["active_energy"]; asked {
		t.Fatal("the first sync is asked for energy")
	}
	h.apply(r, "steps", steps)
	h.end(r)
	if out := status(); strings.Join(out.Later, " ") != "active_energy" {
		t.Errorf("after the first sync, to come: %v", out.Later)
	}

	_, err := h.store.Sources(t.Context(), []model.Sample{steps})
	h.ok(err)
	h.pass(2 * time.Hour)
	r = h.run()
	h.ok(h.store.Refuse(t.Context(), r.ID, "active_energy", "the next sync reads this again"))
	h.end(r)
	if out := status(); len(out.Later) != 0 || len(out.Refused) != 1 || out.Refused[0].Why != "the next sync reads this again" {
		t.Errorf("after one was refused: to come %v, refused %v", out.Later, out.Refused)
	}
}

func TestHoursOfEnergyLeftOutAreNamed(t *testing.T) {
	for _, days := range []int{1, 3} {
		t.Run(fmt.Sprint(days), func(t *testing.T) {
			h := newHome(t)
			h.ok(h.store.InHealth(t.Context(), "active_energy"))
			var sums []model.Sample
			for day := range days {
				at := start.Add(-time.Duration(day)*24*time.Hour - 2*time.Hour)
				_, err := h.store.Sources(t.Context(), []model.Sample{{Kind: "stand_minutes", Source: "Alex’s Watch", Start: at, End: at, Value: 1}})
				h.ok(err)
				sums = append(sums, reading("active_energy", at, 190))
			}
			r := h.run()
			h.apply(r, "steps", reading("steps", start.Add(-time.Hour), 500))
			h.ok(h.store.ApplySums(t.Context(), r.ID, "active_energy", sums, [][]model.Sample{nil}))
			h.end(r)

			header := h.ask("read_health", map[string]any{"kinds": []string{"active_energy"}, "from": start.Format("2006-01-02")}, nil)
			if !strings.Contains(header, "too low, as these hours are left out: 2026-03-10T11:00+01:00. ") {
				t.Errorf("read_health says %s", header)
			}
			if header := h.ask("read_health", map[string]any{"kinds": []string{"active_energy"}, "from": "2026-03-01", "to": "2026-03-07"}, nil); strings.Contains(header, "left out") {
				t.Errorf("of the days before, read_health says %s", header)
			}
			var out struct {
				Hours []kindTime `json:"hours_left_out"`
			}
			h.ask("health_status", map[string]any{}, &out)
			if len(out.Hours) != 1 || out.Hours[0].Kind != "active_energy" {
				t.Fatalf("health_status names %+v", out.Hours)
			}
			// Only days of it show that the Watch's name is most likely another.
			said := out.Hours[0].Why
			if strings.Contains(said, "(Alex’s Watch)") != (days == 3) || strings.Contains(said, "2026-03-09T") != (days == 3) {
				t.Errorf("health_status says %s", said)
			}
		})
	}
}

func TestHoursOfAnAppAreNotSaidToBeAWatchs(t *testing.T) {
	h := newHome(t)
	h.ok(h.store.InHealth(t.Context(), "active_energy"))
	r := h.run()
	var sums []model.Sample
	for day := range 3 {
		at := start.Add(-time.Duration(day)*24*time.Hour - 2*time.Hour)
		step := reading("steps", at, 500)
		step.Source = "Walk App"
		_, err := h.store.Sources(t.Context(), []model.Sample{step})
		h.ok(err)
		sums = append(sums, reading("active_energy", at, 90))
	}
	h.end(r)
	r = h.run()
	// A second app wrote for the first time, so that no sync has asked for it by its name.
	for _, sum := range sums {
		sum.Kind, sum.Source = "walking_running_distance", "Run App"
		_, err := h.store.Sources(t.Context(), []model.Sample{sum})
		h.ok(err)
	}
	h.ok(h.store.ApplySums(t.Context(), r.ID, "active_energy", sums, [][]model.Sample{nil}))
	h.end(r)
	var out struct {
		Hours []kindTime `json:"hours_left_out"`
	}
	h.ask("health_status", map[string]any{}, &out)
	if len(out.Hours) != 1 || strings.Contains(out.Hours[0].Why, "A Watch was worn") || strings.Contains(out.Hours[0].Why, "plain name") {
		t.Errorf("says %+v", out.Hours)
	}
}

func TestAKindWhoseOnlyReadingIsBelowZeroIsNotPutDownToAccess(t *testing.T) {
	h := newHome(t)
	r := h.run()
	h.apply(r, "heart_rate", reading("heart_rate", start.Add(-time.Hour), 60))
	h.end(r)
	h.pass(12 * time.Hour)
	r = h.run()
	// Weight never had another reading, and heart rate had one before.
	for _, kind := range []string{"weight", "heart_rate"} {
		h.ok(h.store.Empty(t.Context(), r.ID, kind, h.now.Add(-time.Hour)))
	}
	h.ok(h.store.Empty(t.Context(), r.ID, "sleep"))
	h.end(r)

	var out struct {
		Unusable []kindTime `json:"no_usable_reading_since_then"`
	}
	header := h.ask("read_health", map[string]any{"kinds": []string{"weight", "heart_rate"}}, nil)
	if strings.Contains(header, "access") || strings.Count(header, "no usable reading after that, only below zero") != 2 {
		t.Errorf("above the answer:\n%s", header)
	}
	h.ask("health_status", map[string]any{}, &out)
	if len(out.Unusable) != 2 || out.Unusable[0].Kind != "heart_rate" || out.Unusable[1].Kind != "weight" ||
		out.Unusable[0].Since != h.svc.local(start) {
		t.Errorf("no usable reading: %+v", out.Unusable)
	}
	_, body, _ := h.call("health_status", map[string]any{})
	if _, rest, _ := strings.Cut(body, "access_not_allowed"); !strings.Contains(rest, "sleep") || strings.Count(body, "access_not_allowed") != 1 {
		t.Errorf("access is in question for sleep alone: %s", body)
	}
	if header := h.ask("read_sleep", map[string]any{}, nil); !strings.Contains(header, "access not allowed") {
		t.Errorf("above sleep:\n%s", header)
	}
}

func TestAnOldReadingBelowZeroDoesNotHideThatAccessMayBeOff(t *testing.T) {
	for name, held := range map[string]func(*home){
		"from an export two months back, with nothing weighed since": func(h *home) {
			_, err := h.store.Import(t.Context(), start, func(add func(model.Sample) error) error {
				for i, value := range []float64{82, -5} {
					if err := add(reading("weight", start.AddDate(0, 0, i-60), value)); err != nil {
						return err
					}
				}
				return nil
			}, nil)
			h.ok(err)
		},
		"from a sync, before access was switched off": func(h *home) {
			r := h.run()
			h.ok(h.store.Apply(t.Context(), r.ID, "weight", []model.Sample{reading("weight", start.Add(-time.Hour), 82)}, start.Add(-60*time.Hour)))
			h.end(r)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t)
			held(h)
			for range 3 {
				h.pass(24 * time.Hour)
				r := h.run()
				h.ok(h.store.Empty(t.Context(), r.ID, "weight"))
				h.end(r)
			}
			f, err := h.store.Freshness(t.Context())
			h.ok(err)
			if f.ByKind["weight"].Skipped != 1 {
				t.Fatal("no reading is left out, so this shows nothing")
			}
			_, body, _ := h.call("health_status", map[string]any{})
			if strings.Contains(body, "no_usable_reading") {
				t.Errorf("the status: %s", body)
			}
			header := h.ask("read_health", map[string]any{"kinds": []string{"weight"}}, nil)
			if !strings.Contains(header, "or access not allowed") || strings.Contains(header, "no usable") {
				t.Errorf("above the answer:\n%s", header)
			}
		})
	}
}

type answer struct {
	Entries []entryView `json:"entries"`
	Say     string      `json:"say"`
}

func TestWrongSleepQueuesNothingAndSaysWhatToDo(t *testing.T) {
	h := newHome(t)
	sleep := func(parts ...string) map[string]any {
		var stretches list
		for i := 0; i < len(parts); i += 3 {
			stretches = append(stretches, map[string]any{"from": parts[i], "to": parts[i+1], "stage": parts[i+2]})
		}
		return map[string]any{"stretches": stretches}
	}
	const seven = "2026-03-10T07:00"
	for what, c := range map[string]struct {
		args map[string]any
		says string
	}{
		"no sleep":                 {sleep(), "stretches"},
		"a stage Health lacks":     {sleep("2026-03-09T23:00", seven, "Light"), "Core"},
		"an end before the start":  {sleep("2026-03-10T11:00", seven, ""), "after from"},
		"a night of two days":      {sleep("2026-03-08T06:00", seven, ""), "24 hours"},
		"awake while asleep":       {sleep("2026-03-09T23:00", seven, "", "2026-03-10T03:00", "2026-03-10T03:30", "Awake"), "overlap"},
		"one wrong stretch of two": {sleep("2026-03-09T23:00", "2026-03-10T03:00", "", "2026-03-10T03:00", "2026-03-10T14:00", ""), "Stretch 2"},
	} {
		if _, body, failed := h.call("add_sleep", c.args); !failed || !strings.Contains(body, c.says) {
			t.Errorf("%s: failed %v, %q, want %q", what, failed, body, c.says)
		}
	}
	if n := len(h.entries()); n != 0 {
		t.Errorf("%d entries queued from refused calls", n)
	}
}

func TestAddingSleepCanBeSwitchedOff(t *testing.T) {
	h := newHome(t, func(p *Parts) { p.Settings.OffLog = map[string]bool{"sleep": true} })
	_, body, failed := h.call("add_sleep", map[string]any{"stretches": list{{"from": "2026-03-09T23:00", "to": "2026-03-10T07:00"}}})
	if !failed || !strings.Contains(body, "switched off") || len(h.entries()) != 0 {
		t.Error(body)
	}
}

func TestSleepAddedOverTheWatchsIsSaidAndFillsOnlyWhatItLeftOpen(t *testing.T) {
	h := newHome(t)
	evening := time.Date(2026, 3, 9, 23, 30, 0, 0, time.UTC)
	watch := model.Sample{Start: evening, End: evening.Add(7 * time.Hour), Text: "Core"}
	r := h.run()
	h.apply(r, "sleep", watch)
	h.end(r)
	h.pass(time.Minute)

	night := map[string]any{"stretches": list{{"from": "2026-03-09T23:00", "to": "2026-03-10T07:00"}}}
	var out answer
	h.ask("add_sleep", night, &out)
	if e := h.entries()[0]; e.Stage != "Asleep" || out.Entries[0].End == "" || !strings.Contains(out.Say, "already sleep at that time") {
		t.Fatalf("queued %q and said %q", e.Stage, out.Say)
	}
	h.ask("add_sleep", night, &out)
	if len(h.entries()) != 1 || strings.Contains(out.Say, "at that time") {
		t.Errorf("%d entries; the repeat is taken for other sleep: %q", len(h.entries()), out.Say)
	}

	r = h.run()
	e, err := h.store.Next(t.Context(), r.ID, "")
	h.ok(err)
	_, err = h.store.Next(t.Context(), r.ID, e.ID)
	h.ok(err)
	h.apply(r, "sleep", watch, model.Sample{Start: e.At, End: e.End, Text: "Asleep"})
	h.end(r)
	var read struct {
		Nights []struct {
			Asleep int `json:"asleep_min"`
			Core   int `json:"core_min"`
			InBed  int `json:"in_bed_min"`
		}
		Left []string `json:"added_through_claude_and_counted_only_where_no_other_sleep_was_recorded"`
	}
	h.ask("read_sleep", map[string]any{}, &read)
	if len(read.Nights) != 1 || read.Nights[0].Asleep != 510 || read.Nights[0].Core != 420 || read.Nights[0].InBed != 510 || len(read.Left) != 1 {
		t.Errorf("read as %+v", read)
	}
}

func TestSleepThereAlreadyIsToldOf(t *testing.T) {
	at := func(hour, minute int) time.Time { return time.Date(2026, 3, 10, hour-1, minute, 0, 0, time.UTC) }
	held := func(stage string, from, to time.Time) model.Sample {
		return model.Sample{Start: from, End: to, Text: stage}
	}
	bed := held("In Bed", at(0, 0), at(7, 0))
	stretch := func(from, to, stage string) map[string]any {
		return map[string]any{"from": "2026-03-10T" + from, "to": "2026-03-10T" + to, "stage": stage}
	}
	arrive := func(h *home) {
		r := h.run()
		e, err := h.store.Next(t.Context(), r.ID, "")
		h.ok(err)
		_, err = h.store.Next(t.Context(), r.ID, e.ID)
		h.ok(err)
	}
	for name, c := range map[string]struct {
		held   []model.Sample
		before list
		then   func(h *home)
		add    list
		told   bool
	}{
		"time in bed":                  {held: []model.Sample{bed}, add: list{stretch("00:30", "06:30", "")}},
		"time in bed over time in bed": {held: []model.Sample{bed}, add: list{stretch("00:30", "06:30", "In Bed")}},
		"sleep and the time in bed around it, over time in bed": {held: []model.Sample{bed},
			add: list{stretch("00:10", "06:30", "In Bed"), stretch("00:30", "06:30", "")}},
		"a night said twice": {before: list{stretch("00:00", "07:00", "")}, add: list{stretch("00:00", "07:00", "")}, told: true},
		"sleep between two naps": {held: []model.Sample{held("Core", at(3, 0), at(4, 0))},
			add: list{stretch("01:00", "02:00", ""), stretch("05:00", "06:00", "")}},
		"sleep in one of two naps": {held: []model.Sample{held("Core", at(5, 30), at(6, 30))},
			add: list{stretch("01:00", "02:00", ""), stretch("05:00", "06:00", "")}, told: true},
		"a night put right while it waits": {before: list{stretch("00:00", "07:00", "")},
			add: list{stretch("00:30", "06:30", "")}, told: true},
		"a night put right once the phone has it": {before: list{stretch("00:00", "07:00", "")}, then: arrive, add: list{stretch("00:30", "06:30", "")}, told: true},
		"a night put right once it was deleted in Health": {before: list{stretch("00:00", "07:00", "")}, then: func(h *home) {
			arrive(h)
			for _, inHealth := range [][]model.Sample{{held("Asleep", at(0, 0), at(7, 0))}, {held("Core", at(9, 0), at(10, 0))}} {
				h.pass(10 * time.Minute)
				r := h.run()
				h.apply(r, "sleep", inHealth...)
				h.end(r)
			}
		}, add: list{stretch("00:30", "06:30", "")}},
		"time in bed around an added night": {before: list{stretch("00:00", "07:00", "")},
			add: list{stretch("00:00", "07:00", "In Bed")}},
		"a night put right that was cancelled": {before: list{stretch("00:00", "07:00", "")}, then: func(h *home) {
			h.ask("cancel_entry", map[string]any{"id": h.entries()[0].ID}, nil)
		}, add: list{stretch("00:30", "06:30", "")}},
		"both the Watch's and an added night": {held: []model.Sample{held("Core", at(0, 0), at(7, 0))}, before: list{stretch("00:00", "07:00", "")},
			add: list{stretch("00:30", "06:30", "")}, told: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t)
			if c.held != nil {
				r := h.run()
				h.apply(r, "sleep", c.held...)
				h.end(r)
				h.pass(time.Minute)
			}
			if c.before != nil {
				h.ask("add_sleep", map[string]any{"stretches": c.before}, nil)
				h.pass(5 * time.Minute)
			}
			if c.then != nil {
				c.then(h)
			}
			var out answer
			h.ask("add_sleep", map[string]any{"stretches": c.add}, &out)
			_, said, told := strings.Cut(out.Say, "already sleep at that time")
			if told != c.told || told && !strings.Contains(said, "tell the person") {
				t.Errorf("said %q", out.Say)
			}
		})
	}
}

func TestSleepAddedTwiceIsNotTakenForOtherSleep(t *testing.T) {
	h := newHome(t)
	var out answer
	for range 2 {
		h.ask("add_sleep", map[string]any{"stretches": list{{"from": "2026-03-10T00:00", "to": "2026-03-10T07:00"}}}, &out)
	}
	if len(h.entries()) != 1 || strings.Contains(out.Say, "at that time") {
		t.Errorf("%d entries, said %q", len(h.entries()), out.Say)
	}
}

func TestSleepAddedBeforeAnyWasReadIsNotCalledNoData(t *testing.T) {
	h := newHome(t)
	h.ask("add_sleep", map[string]any{"stretches": list{{"from": "2026-03-10T00:00", "to": "2026-03-10T07:00"}}}, nil)
	r := h.run()
	e, err := h.store.Next(t.Context(), r.ID, "")
	h.ok(err)
	_, err = h.store.Next(t.Context(), r.ID, e.ID)
	h.ok(err)
	var out struct{ Nights []json.RawMessage }
	header := h.ask("read_sleep", map[string]any{}, &out)
	if len(out.Nights) != 1 || strings.Contains(header, "no data") || !strings.Contains(header, "sleep: nothing read from Health yet") {
		t.Errorf("%d nights below:\n%s", len(out.Nights), header)
	}
}

func TestOnlyTheStatusSaysWhichReadingsMayStayMissing(t *testing.T) {
	h := newHome(t)
	var out struct {
		Late string `json:"readings_that_come_late"`
	}
	if header := h.ask("health_status", map[string]any{}, &out); strings.Contains(header, "days late") || !strings.Contains(out.Late, "days late") {
		t.Errorf("says %q, and in the header %q", out.Late, header)
	}
}

// A few years of heart rate held at once end a server of 256 MB, so what an
// answer takes must not grow with the readings it is made of.
func TestAnAnswerOverManyReadingsHoldsNoneOfThem(t *testing.T) {
	// Not beside another test, which would be measured with it.
	homes := map[int]*home{1000: aloneHome(t), 21000: aloneHome(t)}
	for n, h := range homes {
		_, err := h.store.Import(t.Context(), start, func(add func(model.Sample) error) error {
			for i := range n {
				if err := add(reading("heart_rate", start.Add(-time.Duration(i+1)*time.Minute), 60)); err != nil {
					return err
				}
			}
			return nil
		}, nil)
		h.ok(err)
	}
	for _, by := range []string{"reading", "month"} {
		taken := func(n int) int {
			h := homes[n]
			args := map[string]any{"kinds": []string{"heart_rate"}, "by": by, "from": "2026-01-01"}
			// The first call also connects.
			h.ask("read_health", args, nil)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			h.ask("read_health", args, nil)
			runtime.ReadMemStats(&after)
			return int(after.TotalAlloc - before.TotalAlloc)
		}
		// A reading held takes some hundreds of bytes, one only passed over a few dozen.
		if each := (taken(21000) - taken(1000)) / 20000; each > 100 {
			t.Errorf("by %s takes %d bytes of memory for each reading", by, each)
		}
	}
}

func TestOfMoreWeeksThanAreGivenEachCountsItsOwnDays(t *testing.T) {
	h := newHome(t)
	_, err := h.store.Import(t.Context(), start, func(add func(model.Sample) error) error {
		// A reading a week, and one more in each week, for more weeks than one answer holds.
		for i := range 1100 {
			monday := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC).AddDate(0, 0, -7*i)
			if err := errors.Join(add(reading("food_energy", monday, 100)), add(reading("food_energy", monday.AddDate(0, 0, 1), 200))); err != nil {
				return err
			}
		}
		return nil
	}, nil)
	h.ok(err)
	var out struct {
		Series []series `json:"series"`
	}
	h.ask("read_health", map[string]any{"kinds": []string{"food_energy"}, "by": "week", "from": "2000-01-01", "to": "2026-03-08"}, &out)
	rows := out.Series[0].Rows
	if len(rows) != maxRows || rows[0].Days != 2 || *rows[0].Total != 300 || *rows[0].PerDay != 150 || rows[maxRows-1].At != "2026-03-02" {
		t.Errorf("%d rows, the first %+v", len(rows), rows[0])
	}
}

// A refused kind is caught up from its first sync, so no few days are promised.
func TestNoFewDaysAreSaidOfAKindThatIsRefused(t *testing.T) {
	h := newHome(t)
	r := h.run()
	h.ok(h.store.Refuse(t.Context(), r.ID, "weight", "the phone sent a unit this kind does not have"))
	var out struct {
		Say string `json:"say"`
	}
	h.ask("read_from_now_on", map[string]any{"kinds": []string{"weight"}}, &out)
	if strings.Contains(out.Say, "three days") || strings.Contains(out.Say, "nothing older") {
		t.Errorf("said of a refused kind: %s", out.Say)
	}
}
