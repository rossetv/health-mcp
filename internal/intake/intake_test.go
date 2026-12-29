package intake

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/rossetv/health-mcp/internal/access"
	"github.com/rossetv/health-mcp/internal/devaccess"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/store"
	"github.com/rossetv/health-mcp/internal/totals"
)

const owner = "person@example.com"

var settings = model.Settings{
	Team:      "example.cloudflareaccess.com",
	Audiences: map[model.Part]string{model.Site: "site", model.MCP: "mcp", model.Sync: "sync"},
	Owners:    []string{owner},
}

var pretend *devaccess.Access

func TestMain(m *testing.M) {
	var err error
	if pretend, err = devaccess.New(settings, "phone", "secret"); err != nil {
		panic(err)
	}
	http.DefaultTransport = pretend
	os.Exit(m.Run())
}

type door struct {
	t     *testing.T
	in    *Intake
	store *store.Store
	dir   string
	log   *bytes.Buffer
}

func open(t *testing.T) *door {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	d := &door{t: t, store: s, dir: dir, log: &bytes.Buffer{}}
	d.in = New(Parts{
		Store: s,
		Check: access.New(settings, func() (string, error) { return "phone", nil }),
		Log:   slog.New(slog.NewTextHandler(d.log, nil)),
		Dir:   dir,
	})
	t.Cleanup(func() {
		d.in.work.Wait()
		_ = s.Close()
	})
	return d
}

// ask sends r through the pretend Access, signed in with email.
func (d *door) ask(email string, r *http.Request) (int, map[string]any) {
	d.t.Helper()
	w := httptest.NewRecorder()
	pretend.Front(d.in.Handler(), email).ServeHTTP(w, r)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		d.t.Fatalf("answer %q: %v", w.Body.String(), err)
	}
	return w.Code, body
}

func piece(at, size int, body io.Reader) *http.Request {
	r := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/setup/export?at=%d&size=%d", at, size), body)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	return r
}

// put sends file[from:to] and checks the answer.
func (d *door) put(file []byte, from, to, wantStatus, wantAt int) {
	d.t.Helper()
	d.answers(owner, piece(from, len(file), bytes.NewReader(file[from:to])), wantStatus, wantAt)
}

func (d *door) answers(email string, r *http.Request, wantStatus, wantAt int) {
	d.t.Helper()
	status, body := d.ask(email, r)
	if status != wantStatus || len(body) != 1 || body["at"] != float64(wantAt) {
		d.t.Fatalf("answered %d %v, want %d and at %d", status, body, wantStatus, wantAt)
	}
}

func (d *door) state() map[string]any {
	d.t.Helper()
	status, body := d.ask(owner, httptest.NewRequest(http.MethodGet, "/setup/state", nil))
	if status != http.StatusOK {
		d.t.Fatalf("state answered %d", status)
	}
	return body
}

func (d *door) noZip() {
	d.t.Helper()
	if _, err := os.Stat(filepath.Join(d.dir, "import", "export.zip")); !os.IsNotExist(err) {
		d.t.Errorf("the zip is still there: %v", err)
	}
}

const stamp = "2006-01-02 15:04:05 -0700"

func record(source string, start time.Time, value int) string {
	return fmt.Sprintf(`<Record type="HKQuantityTypeIdentifierStepCount" sourceName="%s" unit="count" value="%d" startDate="%s" endDate="%s"/>`+"\n",
		source, value, start.Format(stamp), start.Add(30*time.Minute).Format(stamp))
}

var day = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

// zipped writes an export with what body writes between the date and the end.
func zipped(t *testing.T, body func(io.Writer)) []byte {
	t.Helper()
	return zippedAt(t, "2026-03-01", body)
}

func zippedAt(t *testing.T, made string, body func(io.Writer)) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	f, err := z.Create("apple_health_export/export.xml")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(f, "<HealthData "+"locale=\"en_GB\"><ExportDate value=\""+made+` 12:00:00 +0100"/>`)
	body(f)
	_, _ = io.WriteString(f, `</HealthData>`)
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func small(t *testing.T) []byte {
	return zipped(t, func(w io.Writer) {
		_, _ = io.WriteString(w, record("Test Watch", day, 100)+record("Test Watch", day.Add(time.Hour), 50))
	})
}

func TestPiecesAreTakenInOrderAndTheZipGoesOnceRead(t *testing.T) {
	t.Parallel()
	d := open(t)
	file := small(t)
	n := len(file)

	d.put(file, 0, 100, 200, 100)
	d.put(file, 0, 100, 409, 100) // twice
	d.put(file, 200, n, 409, 100) // out of order
	broken := io.MultiReader(bytes.NewReader(file[100:150]), iotest.ErrReader(io.ErrUnexpectedEOF))
	d.answers(owner, piece(100, n, broken), 400, 150)
	if s := d.state(); s["state"] != "sending" || s["at"] != 150.0 || s["size"] != float64(n) {
		t.Fatalf("state %v", s)
	}
	d.put(file, 150, n, 200, n)
	d.in.work.Wait()

	want := map[string]any{"state": "done", "at": 0.0, "size": 0.0, "readings": 2.0, "until": "2026-03-01", "last_sync": "", "arrived": ""}
	if got := d.state(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("state %v, want %v", got, want)
	}
	d.noZip()
	d.put(file, 150, n, 409, n) // the last piece again
	buckets, err := d.store.Daily(context.Background(), "steps", day, day.AddDate(0, 0, 1), "day", time.UTC)
	if err != nil || len(buckets) != 1 || buckets[0].Value != 150 {
		t.Fatalf("steps %v, %v", buckets, err)
	}
}

func TestAFileOfAnotherSizeStartsOver(t *testing.T) {
	t.Parallel()
	d := open(t)
	old := bytes.Repeat([]byte{'x'}, 500)
	d.put(old, 0, 300, 200, 300)
	file := small(t)
	d.in.got = d.in.got.Add(-time.Minute) // the other has stopped
	d.put(file, 100, 200, 409, 0)         // nothing of this file is held
	d.put(file, 0, len(file), 200, len(file))
	d.in.work.Wait()
	if s := d.state(); s["state"] != "done" {
		t.Fatalf("state %v", s)
	}
}

func TestAnUploadThatIsStillSendingIsNotThrownAwayByAnother(t *testing.T) {
	t.Parallel()
	d := open(t)
	old := bytes.Repeat([]byte{'x'}, 500)
	d.put(old, 0, 100, 200, 100)
	file := small(t)
	d.put(file, 0, len(file), 409, 0)
	d.put(old, 0, 100, 409, 100) // a piece sent twice is still its own
	d.put(old, 100, 200, 200, 200)
}

func TestWhoMayNotSendIsRefusedAndNothingIsKept(t *testing.T) {
	t.Parallel()
	file := []byte("0123456789")
	from := func(site string) *http.Request {
		r := piece(0, len(file), bytes.NewReader(file))
		if r.Header.Del("Sec-Fetch-Site"); site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
		}
		return r
	}
	url := func(query string, body io.Reader) *http.Request {
		r := piece(0, 1, body)
		r.URL.RawQuery = query
		return r
	}
	for name, c := range map[string]struct {
		email  string
		r      *http.Request
		status int
	}{
		"another person":     {"other@example.com", from("same-origin"), 403},
		"another site":       {owner, from("cross-site"), 403},
		"a sibling site":     {owner, from("same-site"), 403},
		"no fetch site":      {owner, from(""), 403},
		"a file too large":   {owner, url("at=0&size="+strconv.Itoa(4<<30+1), strings.NewReader("x")), 413},
		"a piece too large":  {owner, url("at=0&size="+strconv.Itoa(1<<30), bytes.NewReader(make([]byte, 25<<20+1))), 413},
		"more than the file": {owner, url("at=0&size=3", strings.NewReader("abcd")), 413},
		"no size":            {owner, url("at=0", strings.NewReader("x")), 400},
		"a negative offset":  {owner, url("at=-1&size=3", strings.NewReader("x")), 400},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := open(t)
			d.answers(c.email, c.r, c.status, 0)
			d.noZip()
		})
	}
	t.Run("the state", func(t *testing.T) {
		t.Parallel()
		d := open(t)
		d.answers("other@example.com", httptest.NewRequest(http.MethodGet, "/setup/state", nil), 403, 0)
	})
}

func TestAnExportOlderThanTheCopysIsSaidToBeSoAndANewerOneStillGoesIn(t *testing.T) {
	t.Parallel()
	d := open(t)
	send := func(file []byte, want string) {
		t.Helper()
		d.put(file, 0, len(file), 200, len(file))
		d.in.work.Wait()
		if s := d.state(); s["state"] != want {
			t.Fatalf("state %v, want %s", s, want)
		}
		d.noZip()
	}
	file := small(t) // made on 1 March
	_, err := d.store.Import(context.Background(), day.AddDate(1, 3, 0), func(add func(model.Sample) error) error {
		return add(model.Sample{Kind: "steps", Start: day, End: day.Add(time.Hour), Value: 1})
	}, totals.Hourly)
	if err != nil {
		t.Fatal(err)
	}
	send(file, "older")
	d.put(file, 100, len(file), 409, len(file)) // the last piece again
	newer := zippedAt(t, "2026-06-01", func(w io.Writer) { _, _ = io.WriteString(w, record("Test Watch", day, 100)) })
	send(newer, "done")
}

func TestAFileThatIsNoZipFailsAndGoes(t *testing.T) {
	t.Parallel()
	d := open(t)
	file := []byte("SecretName is no zip")
	d.put(file, 0, len(file), 200, len(file))
	d.in.work.Wait()
	if s := d.state(); s["state"] != "failed" {
		t.Fatalf("state %v", s)
	}
	if got := d.in.State(); got.Problem == "" {
		t.Error("no problem is named")
	}
	d.noZip()
	if strings.Contains(d.log.String(), "SecretName") {
		t.Error("the log holds what the file held")
	}
}

func TestAStartRemovesAnUnfinishedUpload(t *testing.T) {
	t.Parallel()
	d := open(t)
	d.put([]byte("0123456789"), 0, 5, 200, 5)
	New(d.in.p)
	d.noZip()
}

func TestASyncGoesOnWhileTheExportIsRead(t *testing.T) {
	t.Parallel()
	d := open(t)
	entered, release := make(chan struct{}), make(chan struct{})
	d.in.beforeRead = func() {
		close(entered)
		<-release
	}
	free := func() { close(release) }
	defer func() {
		if free != nil {
			free()
		}
	}()
	file := small(t)
	d.put(file, 0, len(file), 200, len(file))
	<-entered

	if s := d.state(); s["state"] != "reading" {
		t.Fatalf("state %v", s)
	}
	d.put(file, 0, 10, 409, len(file)) // one export at a time
	d.answers(owner, piece(0, 10, strings.NewReader("0123456789")), 409, 0)

	ctx := context.Background()
	run, err := d.store.StartRun(ctx, "2026-03-10T11:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.EndRun(ctx, run.ID, "2026-03-10T11:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if s := d.state(); s["last_sync"] == "" {
		t.Errorf("no last sync in %v", s)
	}
	free()
	free = nil
	d.in.work.Wait()
	if s := d.state(); s["state"] != "done" {
		t.Fatalf("state %v", s)
	}
}

// The reading runs in a process of its own, whose peak of memory is then its alone.
func TestAYearOfTwoDevicesIsReadInLittleMemory(t *testing.T) {
	if os.Getenv("INTAKE_CHILD") != "" {
		readAYear(t)
		return
	}
	t.Parallel()
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	// On a busy machine the collector falls behind and the dead pile up in the peak.
	// The limit makes it keep up, and frees nothing that is still held.
	cmd.Env = append(os.Environ(), "INTAKE_CHILD=1", "GOMEMLIMIT=64MiB")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	peak := cmd.ProcessState.SysUsage().(*syscall.Rusage).Maxrss
	if runtime.GOOS != "darwin" {
		peak <<= 10 // Linux counts in KiB
	}
	t.Logf("peak %d MB", peak>>20)
	if peak > 100<<20 {
		t.Errorf("reading took %d MB", peak>>20)
	}
}

func readAYear(t *testing.T) {
	const days = 365
	file := zipped(t, func(w io.Writer) {
		for i := range days * 48 {
			at := day.Add(time.Duration(i) * 30 * time.Minute)
			_, _ = io.WriteString(w, record("Test Watch", at, 100)+record("Test iPhone", at, 60))
		}
		// Bulk that packs to nothing, so a reader that holds the file would show.
		filler := `<Me x="` + strings.Repeat("a", 60_000) + `"/>`
		for range 2500 {
			_, _ = io.WriteString(w, filler)
		}
	})
	d := open(t)
	d.put(file, 0, len(file), 200, len(file))
	d.in.work.Wait()
	if s := d.state(); s["state"] != "done" || s["readings"] != float64(days*96) {
		t.Fatalf("state %v", s)
	}
	buckets, err := d.store.Daily(context.Background(), "steps", day, day.AddDate(0, 0, days), "day", time.UTC)
	if err != nil || len(buckets) != days {
		t.Fatalf("%d days, %v", len(buckets), err)
	}
	for _, b := range buckets {
		if b.Value != 48*100 {
			t.Fatalf("%v: %v steps, want the Watch's alone", b.Start, b.Value)
		}
	}
}

// named is a piece the page sends under the id it gave the upload.
func named(upload string, at, size int, body io.Reader) *http.Request {
	r := piece(at, size, body)
	r.URL.RawQuery += "&upload=" + upload
	return r
}

func TestOnlyTheUploadThatArrivedIsSaidToHaveArrived(t *testing.T) {
	t.Parallel()
	d := open(t)
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	defer free()
	d.in.beforeRead = func() { <-release }
	file := small(t)
	n := len(file)
	d.answers(owner, named("first", 0, n, bytes.NewReader(file)), 200, n)
	// Another export of the very same size is not held.
	d.answers(owner, named("second", 0, n, bytes.NewReader(file)), 409, 0)
	d.answers(owner, named("first", 0, n, bytes.NewReader(file)), 409, n)
	if s := d.state(); s["arrived"] != "first" {
		t.Errorf("state %v", s)
	}
	free()
	d.in.work.Wait()
	d.answers(owner, named(strings.Repeat("x", 65), 0, n, bytes.NewReader(file)), 400, 0)
}

func TestAPieceThatHungAndBreaksOffLateDoesNotReopenAReadExport(t *testing.T) {
	t.Parallel()
	d := open(t)
	file := small(t)
	d.put(file, 0, len(file), 200, len(file))
	d.in.work.Wait()
	broken := io.MultiReader(bytes.NewReader(file[:10]), iotest.ErrReader(io.ErrUnexpectedEOF))
	d.answers(owner, piece(0, len(file), broken), 400, 0)
	if s := d.state(); s["state"] != "done" {
		t.Fatalf("state %v", s)
	}
}

func TestARestartKeepsHowTheUploadEnded(t *testing.T) {
	t.Parallel()
	d := open(t)
	file := small(t)
	n := len(file)
	d.answers(owner, named("first", 0, n, bytes.NewReader(file)), 200, n)
	d.in.work.Wait()
	d.in = New(d.in.p)
	want := map[string]any{"state": "done", "at": 0.0, "size": 0.0, "readings": 2.0, "until": "2026-03-01", "last_sync": "", "arrived": "first"}
	if got := d.state(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("state %v, want %v", got, want)
	}
}

func TestARestartWhileTheExportIsReadSaysItHasToBeSentAgain(t *testing.T) {
	t.Parallel()
	d := open(t)
	entered, release := make(chan struct{}), make(chan struct{})
	d.in.beforeRead = func() {
		close(entered)
		<-release
	}
	before := d.in
	defer before.work.Wait()
	defer close(release)
	file := small(t)
	n := len(file)
	d.answers(owner, named("first", 0, n, bytes.NewReader(file)), 200, n)
	<-entered

	// Twice, as the next restart must not lose it either.
	for range 2 {
		d.in = New(before.p)
		if s := d.state(); s["state"] != "failed" || s["restarted"] != true || s["arrived"] != "first" {
			t.Fatalf("state %v", s)
		}
	}
	if got := d.in.State(); !strings.Contains(got.Problem, "send it again") {
		t.Errorf("the problem is %q", got.Problem)
	}
}

func TestASyncThatCouldNotReadHealthIsNotTheLastSync(t *testing.T) {
	t.Parallel()
	d := open(t)
	ctx := context.Background()
	run, err := d.store.StartRun(ctx, "") // a locked phone proves nothing
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.EndRun(ctx, run.ID, ""); err != nil {
		t.Fatal(err)
	}
	if s := d.state(); s["last_sync"] != "" {
		t.Fatalf("state %v", s)
	}
}

func TestAStopWhileTheExportIsReadIsNotTheExportsFailure(t *testing.T) {
	t.Parallel()
	d := open(t)
	entered, release := make(chan struct{}), make(chan struct{})
	d.in.beforeRead = func() {
		close(entered)
		<-release
	}
	free := sync.OnceFunc(func() { close(release) })
	defer free()
	file := small(t)
	d.put(file, 0, len(file), 200, len(file))
	<-entered

	// A stopping program closes the database under the reader.
	if err := d.store.Close(); err != nil {
		t.Fatal(err)
	}
	free()
	d.in.work.Wait()
	d.in = New(d.in.p)
	if s := d.state(); s["restarted"] != true {
		t.Fatalf("state %v, problem %q", s, d.in.State().Problem)
	}
}
