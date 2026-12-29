package web

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/rossetv/health-mcp/internal/access"
	"github.com/rossetv/health-mcp/internal/config"
	"github.com/rossetv/health-mcp/internal/devaccess"
	"github.com/rossetv/health-mcp/internal/model"
)

const (
	owner  = "person@example.com"
	id     = "made-up-id.access"
	secret = "made-up-secret"
	signed = "made-up bytes of a signed Shortcut"
)

var (
	settings = model.Settings{
		Site: "https://health.example.com", Team: "example.cloudflareaccess.com",
		Audiences: map[model.Part]string{model.Site: "site", model.MCP: "mcp", model.Sync: "sync"},
		Owners:    []string{owner},
	}
	pretend   *devaccess.Access
	addresses = []string{"/", "/setup", "/setup/page.css", "/setup/page.js", "/setup/code", "/setup/shortcut", "/nowhere"}
)

func TestMain(m *testing.M) {
	var err error
	if pretend, err = devaccess.New(settings, id, secret); err != nil {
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
	handler           http.Handler
	log               *logBuffer
	secrets, shortcut string
}

// newHome has the key file and the Shortcut in place.
func newHome(t *testing.T) home {
	t.Helper()
	dir := t.TempDir()
	h := home{log: &logBuffer{}, secrets: dir, shortcut: filepath.Join(dir, "health.shortcut")}
	write(t, filepath.Join(dir, "phone-key"), id+" "+secret+"\n")
	write(t, h.shortcut, signed)
	h.handler = New(Parts{
		Settings: settings,
		Check:    access.New(settings, func() (string, error) { return id, nil }),
		Log:      slog.New(slog.NewTextHandler(h.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		PhoneKey: func() (string, string, error) { return config.PhoneKey(h.secrets) },
		Shortcut: h.shortcut,
	})
	return h
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func ask(h http.Handler, path string, headers http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	for name, values := range headers {
		r.Header[name] = values
	}
	answer := httptest.NewRecorder()
	h.ServeHTTP(answer, r)
	return answer
}

// get asks as the person with this email, signed in at the site.
func (h home) get(path, email string) *httptest.ResponseRecorder {
	return ask(pretend.Front(h.handler, email), path, nil)
}

// proofFor is what Access puts on a request to path.
func proofFor(path string, headers map[string]string) http.Header {
	var got http.Header
	r := httptest.NewRequest(http.MethodGet, path, nil)
	for name, value := range headers {
		r.Header.Set(name, value)
	}
	pretend.Front(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = http.Header{access.Header: {r.Header.Get(access.Header)}}
	}), owner).ServeHTTP(httptest.NewRecorder(), r)
	return got
}

func TestAStrangerGetsNothingAtAnyAddress(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	mcp := proofFor("/mcp", nil)
	phone := proofFor("/sync/start", map[string]string{"CF-Access-Client-Id": id, "CF-Access-Client-Secret": secret})
	for _, path := range addresses {
		for name, answer := range map[string]*httptest.ResponseRecorder{
			"no proof":          ask(h.handler, path, nil),
			"another person":    h.get(path, "stranger@example.com"),
			"the MCP proof":     ask(h.handler, path, mcp),
			"the phone's proof": ask(h.handler, path, phone),
		} {
			if answer.Code != http.StatusForbidden || answer.Body.Len() != 0 || answer.Header().Get("Location") != "" {
				t.Errorf("%s at %s: %d with %d bytes", name, path, answer.Code, answer.Body.Len())
			}
		}
	}
}

func TestEveryAnswerIsNotStoredAndAllowsNothingFromElsewhere(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	want := "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	for _, path := range addresses {
		for _, email := range []string{owner, "stranger@example.com"} {
			head := h.get(path, email).Header()
			if head.Get("Cache-Control") != "no-store" || head.Get("Content-Security-Policy") != want {
				t.Errorf("%s as %s: %v", path, email, head)
			}
		}
	}
}

func TestTheRootLeadsToTheSetUpAndOtherPathsAreNotThere(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	if answer := h.get("/", owner); answer.Code != http.StatusFound || answer.Header().Get("Location") != "/setup" {
		t.Errorf("/: %d to %q", answer.Code, answer.Header().Get("Location"))
	}
	for _, path := range []string{"/nowhere", "/setup/", "/setup/demo.js", "/setup/page.html", "/page.js"} {
		if answer := h.get(path, owner); answer.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, answer.Code)
		}
	}
}

func TestThePageIsFilledInAndHoldsNothingInline(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	answer := h.get("/setup", owner)
	body := answer.Body.String()
	for _, want := range []string{
		`data-shortcut="ready"`, `<span class="site">health.example.com</span>`, `id="mcp">https://health.example.com/mcp<`,
		`href="/setup/page.css"`, `<script src="/setup/page.js" defer></script>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	inline := regexp.MustCompile(`(?i)<style|\sstyle=|\son[a-z]+=|<script[^>]*>[^<]|demo\.js`)
	if found := inline.FindString(body); found != "" {
		t.Errorf("the page holds %q", found)
	}
	for path, kind := range map[string]string{"/setup/page.css": "text/css", "/setup/page.js": "text/javascript"} {
		if file := h.get(path, owner); file.Code != http.StatusOK || !strings.HasPrefix(file.Header().Get("Content-Type"), kind) || file.Body.Len() == 0 {
			t.Errorf("%s: %d, %v", path, file.Code, file.Header())
		}
	}
}

func TestTheSetUpCodeIsOnItsOwnAddressAloneAndReadAtEachUse(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	for _, key := range [][2]string{{id, secret}, {"second-id.access", "second-secret"}} {
		write(t, filepath.Join(h.secrets, "phone-key"), key[0]+" "+key[1])
		answer := h.get("/setup/code", owner)
		if got, want := answer.Body.String(), "https://health.example.com "+key[0]+" "+key[1]; got != want {
			t.Errorf("the code is %q, want %q", got, want)
		}
		for _, path := range addresses {
			said := h.get(path, owner).Body.String()
			if path != "/setup/code" && (strings.Contains(said, key[0]) || strings.Contains(said, key[1])) {
				t.Errorf("%s holds the key", path)
			}
		}
		h.get("/setup/code", "stranger@example.com")
		if log := h.log.String(); strings.Contains(log, key[0]) || strings.Contains(log, key[1]) {
			t.Errorf("the log holds the key:\n%s", log)
		}
	}
}

func TestAKeyFileOfTheWrongShapeIsNeitherSaidNorLogged(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	write(t, filepath.Join(h.secrets, "phone-key"), id+" "+secret+" more")
	for _, path := range []string{"/setup", "/setup/code"} {
		if said := h.get(path, owner).Body.String(); strings.Contains(said, secret) {
			t.Errorf("%s holds the key", path)
		}
	}
	if strings.Contains(h.log.String(), secret) {
		t.Error("the log holds the key")
	}
}

func TestTheShortcutIsHandedOutAsHealthSync(t *testing.T) {
	t.Parallel()
	answer := newHome(t).get("/setup/shortcut", owner)
	if got := answer.Header().Get("Content-Disposition"); got != `attachment; filename="Health Sync.shortcut"` {
		t.Errorf("Content-Disposition is %q", got)
	}
	if answer.Code != http.StatusOK || answer.Body.String() != signed {
		t.Errorf("%d with %q", answer.Code, answer.Body.String())
	}
}

func TestWhatIsNotThereGivesTheMissingPageAndASaidAnswer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		breakIt        func(*testing.T, home)
		code, shortcut int
	}{
		"no Shortcut": {func(t *testing.T, h home) { remove(t, h.shortcut) }, http.StatusOK, http.StatusServiceUnavailable},
		"a folder where the Shortcut should be": {func(t *testing.T, h home) {
			remove(t, h.shortcut)
			if err := os.Mkdir(h.shortcut, 0o700); err != nil {
				t.Fatal(err)
			}
		}, http.StatusOK, http.StatusServiceUnavailable},
		"no key file": {func(t *testing.T, h home) { remove(t, filepath.Join(h.secrets, "phone-key")) }, http.StatusServiceUnavailable, http.StatusOK},
	} {
		h := newHome(t)
		c.breakIt(t, h)
		if body := h.get("/setup", owner).Body.String(); !strings.Contains(body, `data-shortcut="missing"`) {
			t.Errorf("%s: the page does not say missing", name)
		}
		for path, want := range map[string]int{"/setup/code": c.code, "/setup/shortcut": c.shortcut} {
			answer := h.get(path, owner)
			if answer.Code != want || answer.Body.Len() == 0 {
				t.Errorf("%s: %s gave %d with %d bytes, want %d", name, path, answer.Code, answer.Body.Len(), want)
			}
		}
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
