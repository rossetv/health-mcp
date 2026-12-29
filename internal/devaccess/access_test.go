package devaccess

import (
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/rossetv/health-mcp/internal/access"
	"github.com/rossetv/health-mcp/internal/model"
)

const (
	id     = "pretend-id.access"
	secret = "pretend-secret"
	owner  = "person@example.com"
)

var (
	settings = model.Settings{
		Team:      "example.cloudflareaccess.com",
		Audiences: map[model.Part]string{model.Site: "tag-site", model.MCP: "tag-mcp", model.Sync: "tag-sync"},
		Owners:    []string{owner},
	}
	pretend *Access
	checker = access.New(settings, func() (string, error) { return id, nil })
)

// The app's checker has no way to fetch keys but the default transport.
func TestMain(m *testing.M) {
	var err error
	if pretend, err = New(settings, id, secret); err != nil {
		panic(err)
	}
	http.DefaultTransport = pretend
	os.Exit(m.Run())
}

// through sends one request past front and says what the app was let see, if anything reached it.
func through(front *Access, path string, headers map[string]string) (reached *http.Request, answer *httptest.ResponseRecorder) {
	app := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { reached = r })
	r := httptest.NewRequest(http.MethodPost, path, nil)
	for name, value := range headers {
		r.Header.Set(name, value)
	}
	answer = httptest.NewRecorder()
	front.Front(app, owner).ServeHTTP(answer, r)
	return reached, answer
}

func TestThePersonIsSignedInAtTheSiteAndAtMCP(t *testing.T) {
	t.Parallel()
	for path, part := range map[string]model.Part{
		"/": model.Site, "/setup": model.Site, "/labs/x": model.Site, "/syncing": model.Site,
		"/mcp": model.MCP, "/mcp/": model.MCP,
	} {
		r, _ := through(pretend, path, map[string]string{access.Header: "a proof of the visitor's own"})
		if r == nil {
			t.Errorf("%s did not reach the app", path)
			continue
		}
		if err := checker.Person(r.Header, part); err != nil {
			t.Errorf("%s: %v", path, err)
		}
		if checker.Phone(r.Header) == nil {
			t.Errorf("%s was signed in as the phone", path)
		}
	}
}

func TestTheServiceTokenIsTurnedIntoTheSyncProofAndTakenOff(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/sync", "/sync/start"} {
		r, _ := through(pretend, path, map[string]string{"CF-Access-Client-Id": id, "CF-Access-Client-Secret": secret})
		if r == nil {
			t.Fatalf("%s did not reach the app", path)
		}
		if err := checker.Phone(r.Header); err != nil {
			t.Errorf("%s: %v", path, err)
		}
		if checker.Person(r.Header, model.Site) == nil || checker.Person(r.Header, model.MCP) == nil {
			t.Errorf("%s was signed in as a person", path)
		}
		if r.Header.Get("CF-Access-Client-Id") != "" || r.Header.Get("CF-Access-Client-Secret") != "" {
			t.Errorf("%s reached the app with the pair still on it", path)
		}
	}
}

func TestSyncWithoutTheRightPairIsForbidden(t *testing.T) {
	t.Parallel()
	for name, headers := range map[string]map[string]string{
		"none":                 {},
		"wrong secret":         {"CF-Access-Client-Id": id, "CF-Access-Client-Secret": "other"},
		"wrong id":             {"CF-Access-Client-Id": "other", "CF-Access-Client-Secret": secret},
		"a person's own proof": {access.Header: "anything"},
	} {
		reached, answer := through(pretend, "/sync/start", headers)
		if reached != nil || answer.Code != http.StatusForbidden {
			t.Errorf("%s: reached the app %v, answer %d", name, reached != nil, answer.Code)
		}
	}
}

func TestAnEmptyPairLetsNobodySync(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{{"", ""}, {id, ""}, {"", secret}} {
		empty, err := New(settings, pair[0], pair[1])
		if err != nil {
			t.Fatal(err)
		}
		reached, _ := through(empty, "/sync/start", map[string]string{"CF-Access-Client-Id": pair[0], "CF-Access-Client-Secret": pair[1]})
		if reached != nil {
			t.Errorf("made with %q, it let a sync through", pair)
		}
	}
}

func TestNobodyOutsideIsCalled(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"https://elsewhere.example/", "http://" + settings.Team + keysPath} {
		if resp, err := http.Get(address); err == nil {
			_ = resp.Body.Close()
			t.Errorf("%s was answered", address)
		}
	}
}

// Whoever can import this package can sign anybody in.
func TestOnlyTheDevelopmentProgramImportsThePretendSignIn(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") || path == filepath.Join(root, "cmd", "dev") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, i := range file.Imports {
			if name, _ := strconv.Unquote(i.Path.Value); strings.HasSuffix(name, "/internal/devaccess") {
				t.Errorf("%s imports the pretend sign-in", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
