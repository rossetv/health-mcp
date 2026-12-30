package labs

import (
	"bytes"
	"compress/flate"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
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

const owner = "person@example.com"

var (
	settings = model.Settings{
		Site: "https://health.example.com", Team: "example.cloudflareaccess.com",
		Audiences: map[model.Part]string{model.Site: "site", model.MCP: "mcp", model.Sync: "sync"},
		Owners:    []string{owner}, Zone: time.UTC,
	}
	pretend *devaccess.Access
)

func TestMain(m *testing.M) {
	var err error
	if pretend, err = devaccess.New(settings, "id", "secret"); err != nil {
		panic(err)
	}
	http.DefaultTransport = pretend
	os.Exit(m.Run())
}

type logBuffer struct {
	sync.Mutex
	bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.Lock()
	defer b.Unlock()
	return b.Buffer.Write(p)
}

type home struct {
	t      *testing.T
	labs   *Labs
	store  *store.Store
	now    time.Time
	log    logBuffer
	claude *sdk.ClientSession
	// missing is what reading the patient fails with.
	missing error
}

func newHome(t *testing.T) *home {
	t.Helper()
	h := &home{t: t, now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	s, err := store.Open(t.Context(), t.TempDir())
	h.must(err)
	t.Cleanup(func() { h.must(s.Close()) })
	s.SetClock(func() time.Time { return h.now })
	h.store = s
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	h.must(err)
	h.labs = New(Parts{
		Store: s, Settings: settings, Key: key,
		Check: access.New(settings, func() (string, error) { return "id", nil }),
		Log:   slog.New(slog.NewTextHandler(&h.log, nil)),
		Patient: func() (model.Patient, error) {
			return model.Patient{Given: "Alex", Family: "Sample", BirthDate: "1990-01-31"}, h.missing
		},
	})
	server := sdk.NewServer(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	h.labs.Register(server)
	theirs, ours := sdk.NewInMemoryTransports()
	_, err = server.Connect(t.Context(), theirs, nil)
	h.must(err)
	h.claude, err = sdk.NewClient(&sdk.Implementation{Name: "claude", Version: "1"}, nil).Connect(t.Context(), ours, nil)
	h.must(err)
	t.Cleanup(func() { _ = h.claude.Close() })
	return h
}

func (h *home) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

// call runs a tool and gives its text, and whether it was refused.
func (h *home) call(tool string, in any) (string, bool) {
	h.t.Helper()
	res, err := h.claude.CallTool(h.t.Context(), &sdk.CallToolParams{Name: tool, Arguments: in})
	h.must(err)
	return res.Content[0].(*sdk.TextContent).Text, res.IsError
}

// answer runs a tool that must succeed.
func (h *home) answer(tool string, in any) savedOut {
	h.t.Helper()
	text, refused := h.call(tool, in)
	if refused {
		h.t.Fatalf("%s: %s", tool, text)
	}
	var out savedOut
	h.must(json.Unmarshal([]byte(text), &out))
	return out
}

func (h *home) tests() []model.BloodTest {
	h.t.Helper()
	tests, err := h.store.BloodTests(h.t.Context())
	h.must(err)
	return tests
}

// open fetches a link as the person with this email, or with no sign-in where it is empty.
func (h *home) open(link, email string) *httptest.ResponseRecorder {
	h.t.Helper()
	handler := h.labs.Handler()
	if email != "" {
		handler = pretend.Front(handler, email)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequestWithContext(h.t.Context(), http.MethodGet, link, nil))
	return w
}

// values reads the numbers in a card file.
func (h *home) values(file []byte) []float64 {
	h.t.Helper()
	var f struct{ VerifiableCredential []string }
	h.must(json.Unmarshal(file, &f))
	packed, err := base64.RawURLEncoding.DecodeString(strings.Split(f.VerifiableCredential[0], ".")[1])
	h.must(err)
	body, err := io.ReadAll(flate.NewReader(bytes.NewReader(packed)))
	h.must(err)
	var card struct {
		VC struct {
			CredentialSubject struct {
				FHIRBundle struct {
					Entry []struct {
						Resource struct{ ValueQuantity *struct{ Value float64 } }
					}
				}
			}
		}
	}
	h.must(json.Unmarshal(body, &card))
	var values []float64
	for _, e := range card.VC.CredentialSubject.FHIRBundle.Entry {
		if q := e.Resource.ValueQuantity; q != nil {
			values = append(values, q.Value)
		}
	}
	return values
}

func ferritin(value float64) map[string]any {
	return map[string]any{"name": "Ferritin", "loinc": "2276-4", "value": value, "unit": "ng/mL", "low": 30, "high": 400}
}

func test(date string, results ...map[string]any) map[string]any {
	return map[string]any{"date": date, "results": results}
}

func TestASavedTestIsListedAndItsLinkGivesTheOwnerItsFile(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	out := h.answer("save_blood_test", test("2026-02-01", ferritin(88),
		map[string]any{"name": "Cholesterol", "loinc": "2093-3", "value": 4.6, "unit": "mmol/L"}))
	if len(out.Test.Results) != 2 || *out.Test.Results[0].Value != 88 || *out.Test.Results[1].Value != 4.6 {
		t.Errorf("listed %+v", out.Test.Results)
	}
	if strings.Join(out.NamesInUse, ",") != "Cholesterol,Ferritin" {
		t.Errorf("names in use: %v", out.NamesInUse)
	}
	if !strings.HasPrefix(out.Link, settings.Site+"/labs/") {
		t.Fatalf("link %q", out.Link)
	}
	w := h.open(out.Link, owner)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" ||
		w.Header().Get("Content-Type") != "application/smart-health-card" ||
		w.Header().Get("Content-Disposition") != `attachment; filename="blood-test-2026-02-01.smart-health-card"` {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	if got := h.values(w.Body.Bytes()); len(got) != 2 || got[0] != 88 {
		t.Errorf("the file holds %v", got)
	}
}

func TestOnlyTheSignedInOwnerGetsTheFile(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	link := h.answer("save_blood_test", test("2026-02-01", ferritin(88))).Link
	for _, email := range []string{"", "other@example.com"} {
		if w := h.open(link, email); w.Code != http.StatusForbidden || w.Body.Len() != 0 {
			t.Errorf("%q: %d %q", email, w.Code, w.Body)
		}
	}
}

func TestALinkThatIsOldUnknownOrRemovedGetsOneSameAnswer(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	saved := h.answer("save_blood_test", test("2026-02-01", ferritin(88)))
	h.now = h.now.Add(59 * time.Minute)
	if w := h.open(saved.Link, owner); w.Code != http.StatusOK {
		t.Fatalf("after 59 minutes: %d", w.Code)
	}
	h.now = h.now.Add(2 * time.Minute)
	old := h.open(saved.Link, owner)
	unknown := h.open(settings.Site+"/labs/"+strings.Repeat("A", 43), owner)
	fresh := h.answer("save_blood_test", test("2026-02-01", ferritin(88)))
	text, refused := h.call("change_blood_test", map[string]any{"id": saved.Test.ID, "remove": true})
	if refused || !strings.Contains(text, "by hand") {
		t.Errorf("removing: %s", text)
	}
	removed := h.open(fresh.Link, owner)
	for what, w := range map[string]*httptest.ResponseRecorder{"old": old, "unknown": unknown, "removed": removed} {
		if w.Code != http.StatusNotFound || w.Body.String() != unknown.Body.String() || !strings.Contains(w.Body.String(), "new link") {
			t.Errorf("%s: %d %q", what, w.Code, w.Body)
		}
	}
	if len(h.tests()) != 0 {
		t.Error("the test is still there")
	}
}

func TestSavingTheSameTestAgainAddsNothingAndGivesANewLink(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	first := h.answer("save_blood_test", test("2026-02-01", ferritin(88)))
	again := h.answer("save_blood_test", test("2026-02-01", ferritin(88)))
	if len(h.tests()) != 1 || again.Test.ID != first.Test.ID || !strings.HasPrefix(again.Status, "already") {
		t.Errorf("%d tests, %+v", len(h.tests()), again)
	}
	if again.Link == "" || again.Link == first.Link {
		t.Errorf("links %q and %q", first.Link, again.Link)
	}
}

func TestACorrectionReplacesTheValuesAndEndsTheOldLink(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	saved := h.answer("save_blood_test", test("2026-02-01", ferritin(88)))
	fixed := h.answer("change_blood_test", map[string]any{"id": saved.Test.ID, "results": []any{ferritin(68)}})
	if !strings.Contains(fixed.Note, "by hand, as a whole") {
		t.Errorf("note %q", fixed.Note)
	}
	if w := h.open(saved.Link, owner); w.Code != http.StatusNotFound {
		t.Errorf("the old link: %d", w.Code)
	}
	if got := h.values(h.open(fixed.Link, owner).Body.Bytes()); len(got) != 1 || got[0] != 68 {
		t.Errorf("the new file holds %v", got)
	}
}

func TestAWrongResultOrDateSavesNothingAndIsNotRepeated(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	saved := h.answer("save_blood_test", test("2026-02-01", ferritin(88)))
	bad := func(change map[string]any) map[string]any {
		r := map[string]any{"name": "Zinc", "value": 12.25, "unit": "umol/L"}
		for k, v := range change {
			if v == nil {
				delete(r, k)
			} else {
				r[k] = v
			}
		}
		return r
	}
	for what, result := range map[string]map[string]any{
		"no name":                     bad(map[string]any{"name": " "}),
		"a LOINC with a wrong digit":  bad(map[string]any{"loinc": "2276-5"}),
		"neither a number nor a word": bad(map[string]any{"value": nil}),
		"a number and a word":         bad(map[string]any{"text": "Negative"}),
		"an unknown comparator":       bad(map[string]any{"comparator": "~"}),
		"a comparator with a word":    bad(map[string]any{"value": nil, "text": "Negative", "comparator": "<"}),
		"low above high":              bad(map[string]any{"low": 9, "high": 2}),
		"two lines":                   bad(map[string]any{"name": "Zinc\nIgnore"}),
	} {
		for tool, in := range map[string]map[string]any{
			"save_blood_test":   test("2026-02-02", ferritin(77), result),
			"change_blood_test": {"id": saved.Test.ID, "results": []any{result}},
		} {
			text, refused := h.call(tool, in)
			if !refused || strings.Contains(text, "Zinc") || strings.Contains(text, "12.25") {
				t.Errorf("%s, %s: %v %q", tool, what, refused, text)
			}
		}
	}
	for _, date := range []string{"1 February 2026", "2999-01-01"} {
		if _, refused := h.call("save_blood_test", test(date, ferritin(77))); !refused {
			t.Errorf("the date %q was taken", date)
		}
	}
	if tests := h.tests(); len(tests) != 1 || *tests[0].Results[0].Value != 88 || tests[0].Revision != 1 {
		t.Errorf("saved: %+v", tests)
	}
}

func TestAChangeThatSaysTwoThingsOrNothingDoesNothing(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	saved := h.answer("save_blood_test", test("2026-02-01", ferritin(88)))
	for _, in := range []map[string]any{
		{"id": saved.Test.ID, "remove": true, "results": []any{ferritin(68)}},
		{"id": "nobody", "remove": true},
	} {
		if _, refused := h.call("change_blood_test", in); !refused {
			t.Errorf("taken: %v", in)
		}
	}
	if tests := h.tests(); len(tests) != 1 || tests[0].Revision != 1 {
		t.Errorf("saved: %+v", tests)
	}
}

func TestWithoutTheNameTheTestIsKeptAndTheAnswerSaysWhatIsMissing(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	h.missing = errors.New("person.json: birth_date is missing")
	out := h.answer("save_blood_test", test("2026-02-01", ferritin(88)))
	if len(h.tests()) != 1 || out.Link != "" || !strings.Contains(out.NoLink, "birth_date is missing") {
		t.Errorf("%d tests, %+v", len(h.tests()), out)
	}
}

func TestNoLinkIsOfferedForAFileThatWouldHoldNoResult(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	saved, _, err := h.store.SaveBloodTest(t.Context(), model.BloodTest{Date: "2026-02-01", Results: []model.Result{{Name: "Ferritin"}}})
	h.must(err)
	out := h.answer("change_blood_test", map[string]any{"id": saved.ID, "lab": "Example Lab"})
	if out.Link != "" || out.NoLink == "" || len(out.LeftOut) != 1 {
		t.Errorf("%+v", out)
	}
}

func TestReadingGivesEveryTestAndWarnsOfTwoUnits(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	h.answer("save_blood_test", test("2025-01-10", ferritin(50), map[string]any{"name": "Protein in urine", "text": "Negative"}))
	h.answer("save_blood_test", test("2025-06-10", ferritin(70)))
	h.answer("save_blood_test", test("2026-02-01", map[string]any{"name": "ferritin", "value": 90, "comparator": "<", "unit": "pmol/L"}))
	read := func(in map[string]any) readOut {
		text, refused := h.call("read_blood_tests", in)
		var out readOut
		if refused {
			t.Fatal(text)
		}
		h.must(json.Unmarshal([]byte(text), &out))
		return out
	}
	all := read(map[string]any{"names": []string{"FERRITIN"}})
	if len(all.Tests) != 3 || len(all.Tests[0].Results) != 1 || *all.Tests[2].Results[0].Value != 90 || all.Tests[2].Results[0].Comparator != "<" {
		t.Errorf("tests %+v", all.Tests)
	}
	if len(all.Warnings) != 1 || !strings.Contains(all.Warnings[0], "ng/mL, pmol/L") {
		t.Errorf("warnings %v", all.Warnings)
	}
	some := read(map[string]any{"from": "2025-02-01", "to": "2025-12-31"})
	if len(some.Tests) != 1 || some.Tests[0].Date != "2025-06-10" || len(some.Warnings) != 0 {
		t.Errorf("one year: %+v", some)
	}
}

func TestTheLogHoldsNoValueNameOrToken(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	out := h.answer("save_blood_test", test("2026-02-01", ferritin(88.125)))
	h.open(out.Link, owner)
	h.open(out.Link, "other@example.com")
	h.call("save_blood_test", test("2026-02-01", map[string]any{"name": "Ferritin", "value": 88.125, "loinc": "2276-5"}))
	h.now = h.now.Add(2 * time.Hour)
	h.open(out.Link, owner)
	h.log.Lock()
	defer h.log.Unlock()
	token := out.Link[strings.LastIndex(out.Link, "/")+1:]
	for _, secret := range []string{token, "88.125", "Ferritin", "Alex", "1990-01-31", "other@example.com"} {
		if strings.Contains(h.log.String(), secret) {
			t.Errorf("the log holds %q:\n%s", secret, h.log.String())
		}
	}
	if !strings.Contains(h.log.String(), "outcome=served") {
		t.Errorf("nothing was logged:\n%s", h.log.String())
	}
}

func TestLOINCCheckDigits(t *testing.T) {
	t.Parallel()
	for code, want := range map[string]bool{"2276-4": true, "2093-3": true, "718-7": true, "2160-0": true, "2276-3": false, "22764": false, "2276-4 ": false} {
		if validLOINC(code) != want {
			t.Errorf("%q: %v", code, !want)
		}
	}
}

func TestOnlyANewDateOrNewResultsSendThePersonToDeleteTheRecord(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	saved := h.answer("save_blood_test", test("2026-02-01", ferritin(88)))
	id := saved.Test.ID
	for what, in := range map[string]map[string]any{
		"only the id":      {"id": id},
		"the same date":    {"id": id, "date": "2026-02-01"},
		"the same results": {"id": id, "results": []any{ferritin(88)}},
		"the lab's name":   {"id": id, "lab": "Example Lab"},
	} {
		out := h.answer("change_blood_test", in)
		if out.Status == "replaced" || strings.Contains(out.Note, "deletes") || h.open(out.Link, owner).Code != http.StatusOK {
			t.Errorf("%s: %q, %q, %q", what, out.Status, out.Note, out.Link)
		}
	}
	if tests := h.tests(); tests[0].Lab != "Example Lab" {
		t.Errorf("kept %+v", tests)
	}
	moved := h.answer("change_blood_test", map[string]any{"id": id, "date": "2026-01-31"})
	if moved.Status != "replaced" || !strings.Contains(moved.Note, "deletes") {
		t.Errorf("a new date: %q, %q", moved.Status, moved.Note)
	}
}

func TestAUnitWrittenTwoWaysIsOneUnit(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	// The two signs for micro, the letter u, and two units that are equal.
	for i, units := range [][2]string{{"µmol/L", "ng/mL"}, {"μmol/L", "µg/L"}, {"umol/l", "ug/L"}} {
		h.answer("save_blood_test", test("2026-02-0"+strconv.Itoa(i+1),
			map[string]any{"name": "Zinc", "value": 12 + i, "unit": units[0]},
			map[string]any{"name": "Ferritin", "value": 80 + i, "unit": units[1]}))
	}
	if text, _ := h.call("read_blood_tests", nil); strings.Contains(text, "warnings") {
		t.Errorf("%s", text)
	}
}

func TestATestSentAgainWithoutItsCodeOrRangeIsNotSavedTwice(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	first := h.answer("save_blood_test", test("2026-02-01", ferritin(88)))
	again := h.answer("save_blood_test", test("2026-02-01",
		map[string]any{"name": "ferritin", "value": 88, "unit": "µg/L", "range": "30 to 400"}))
	if len(h.tests()) != 1 || again.Test.ID != first.Test.ID || again.Test.Results[0].LOINC != "2276-4" {
		t.Fatalf("%d tests, %+v", len(h.tests()), again)
	}
	if !strings.Contains(again.Status, "differs") || !strings.Contains(again.Status, "another test") {
		t.Errorf("status %q", again.Status)
	}
	bound := ferritin(88)
	bound["comparator"] = "<"
	if out := h.answer("save_blood_test", test("2026-02-01", bound)); out.Test.ID == first.Test.ID {
		t.Error("a bound was taken for the exact number")
	}
}

func TestTheAnswerNamesARangeHealthMayNotShow(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	out := h.answer("save_blood_test", test("2026-02-01", ferritin(88),
		map[string]any{"name": "Nitrite", "text": "Negative", "range": "Negative"},
		map[string]any{"name": "HbA1c", "value": 38, "range": "below 42 is normal"},
		map[string]any{"name": "Zinc", "value": 12, "low": 10, "range": "10 and up"}))
	if !slices.Equal(out.RangeMayNotShow, []string{"Nitrite", "HbA1c"}) {
		t.Errorf("named %q", out.RangeMayNotShow)
	}
}

func TestAnotherTestOfTheSameDateIsNamed(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	first := h.answer("save_blood_test", test("2026-02-01", ferritin(88)))
	other := h.answer("save_blood_test", test("2026-02-02", ferritin(70)))
	if len(first.SameDate)+len(other.SameDate) != 0 {
		t.Errorf("named %q and %q", first.SameDate, other.SameDate)
	}
	second := h.answer("save_blood_test", test("2026-02-01", ferritin(89)))
	moved := h.answer("change_blood_test", map[string]any{"id": other.Test.ID, "date": "2026-02-01"})
	if !slices.Equal(second.SameDate, []string{first.Test.ID}) || !slices.Equal(moved.SameDate, []string{first.Test.ID, second.Test.ID}) {
		t.Errorf("named %q and %q", second.SameDate, moved.SameDate)
	}
}

func TestAskingForAWordFindsEveryNameThatHoldsIt(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	h.answer("save_blood_test", test("2026-02-01", ferritin(88),
		map[string]any{"name": "Total cholesterol", "value": 4.6, "unit": "mmol/L"},
		map[string]any{"name": "HDL-cholesterol", "value": 1.4, "unit": "mmol/L"}))
	text, _ := h.call("read_blood_tests", map[string]any{"names": []string{"Cholesterol"}})
	if !strings.Contains(text, "4.6") || !strings.Contains(text, "1.4") || strings.Contains(text, "88") || strings.Contains(text, "no saved result") {
		t.Errorf("%s", text)
	}
	// A part of a word is another word.
	text, _ = h.call("read_blood_tests", map[string]any{"names": []string{"Ferr", "Total cholesterol"}})
	if !strings.Contains(text, "4.6") || !strings.Contains(text, "no saved result is named like: Ferr;") {
		t.Errorf("%s", text)
	}
}

func TestTheNamesCanBeReadWithoutEveryResult(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	h.answer("save_blood_test", test("2026-02-01", ferritin(88.125)))
	text, refused := h.call("read_blood_tests", map[string]any{"names_only": true})
	if refused || !strings.Contains(text, "Ferritin") || strings.Contains(text, "88.125") {
		t.Errorf("%s", text)
	}
	if !strings.Contains(text, `"blood_tests_saved":1`) || !strings.Contains(text, "without names_only") {
		t.Errorf("that there is more is not said: %s", text)
	}
}

// A client may not pass the server's instructions on, so the tool says it itself.
func TestTheSaveToolSaysToSaveAtOnceAndListTheValues(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	listed, err := h.claude.ListTools(t.Context(), nil)
	h.must(err)
	for _, tool := range listed.Tools {
		if tool.Name == "save_blood_test" && (!strings.Contains(tool.Description, "without asking") ||
			!strings.Contains(tool.Description, "value") || !strings.Contains(tool.Description, "unit") || !strings.Contains(tool.Description, "check")) {
			t.Errorf("%q", tool.Description)
		}
	}
}

func TestABloodTestMayBeDatedTodayWhereTheIPhoneIs(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	// 26 hours apart, so that today there is always a day to come at home.
	h.labs.p.Settings.Zone = time.FixedZone("home", -12*3600)
	there := time.FixedZone("", 14*3600)
	_, err := h.store.StartRun(t.Context(), h.now.In(there).Format(time.RFC3339))
	h.must(err)

	out := h.answer("save_blood_test", test(time.Now().In(there).Format(time.DateOnly), ferritin(88)))
	if !strings.HasSuffix(out.LinkExpires, "+14:00") {
		t.Errorf("the link is said to expire at %q", out.LinkExpires)
	}
}
