package main

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAnAddressAPhoneCannotCallIsRefused(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"-listen", ":8080"}, {"-listen", "0.0.0.0:8080"}, {"-listen", "[::]:8080"}, {"-listen", "192.0.2.10"}, {"serve"}} {
		if _, _, err := parse(args, io.Discard); err == nil {
			t.Errorf("%q was taken", args)
		}
	}
}

// started is the program as it runs, with what it printed.
type started struct {
	t *testing.T
	// code is the set-up code split as the Shortcut splits it.
	code      []string
	mcp, link string
	client    *http.Client
	cancel    context.CancelFunc
	ended     chan error
}

// start runs the program. It changes the environment, the default transport and
// local, so its callers run alone.
func start(t *testing.T, args ...string) *started {
	t.Helper()
	t.Setenv("HEALTH_TIME_ZONE", "")
	for _, name := range []string{"HEALTH_SITE", "HEALTH_ACCESS_TEAM", "HEALTH_AUDIENCE_SITE", "HEALTH_AUDIENCE_MCP",
		"HEALTH_AUDIENCE_SYNC", "HEALTH_OWNER", "HEALTH_OFF"} {
		t.Setenv(name, "")
	}
	before := local
	local = "127.0.0.1:0"
	t.Cleanup(func() { local = before })

	// This test's own requests must not go through what the program puts in place.
	p := &started{t: t, client: &http.Client{Transport: &http.Transport{}}, ended: make(chan error, 1)}
	var ctx context.Context
	ctx, p.cancel = context.WithCancel(t.Context())
	t.Cleanup(p.cancel)
	out, in := io.Pipe()
	go func() {
		err := run(ctx, args, in, io.Discard)
		_ = in.Close()
		p.ended <- err
	}()
	for lines := bufio.NewScanner(out); lines.Scan() && !strings.HasPrefix(lines.Text(), "Ctrl+C"); {
		switch line := strings.TrimSpace(lines.Text()); {
		case strings.HasSuffix(line, "/mcp"):
			p.mcp = line
		case strings.Contains(line, "/labs/"):
			p.link = line
		case strings.HasPrefix(line, "http://"):
			p.code = strings.Fields(line)
		}
	}
	if len(p.code) != 3 {
		select {
		case err := <-p.ended:
			t.Fatal(err)
		case <-time.After(time.Minute):
			t.Fatalf("no set-up code: %q", p.code)
		}
	}
	return p
}

func (p *started) stop() {
	p.t.Helper()
	p.cancel()
	if err := <-p.ended; err != nil {
		p.t.Error(err)
	}
}

func (p *started) do(method, address, body string, headers ...string) (int, string) {
	p.t.Helper()
	req, err := http.NewRequestWithContext(p.t.Context(), method, address, strings.NewReader(body))
	if err != nil {
		p.t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := p.client.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(answer)
}

const syncStart = `{"v":1,"proof":"2026-01-02T08:15:00+01:00","number":"1,234.5"}`

// sync starts a run as the Shortcut uses the code: the address, the id and the secret.
func (p *started) sync() (int, string) {
	p.t.Helper()
	return p.do(http.MethodPost, p.code[0]+"/sync/start", syncStart,
		"CF-Access-Client-Id", p.code[1], "CF-Access-Client-Secret", p.code[2])
}

func (p *started) ask(tool, args string) string {
	p.t.Helper()
	status, got := p.do(http.MethodPost, p.mcp,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`,
		"Content-Type", "application/json", "Accept", "application/json, text/event-stream")
	if status != http.StatusOK || strings.Contains(got, `"isError":true`) {
		p.t.Errorf("%s answered %d %s", tool, status, got)
	}
	return got
}

func TestItShowsMadeUpDataLetsTheShortcutInAndLeavesNothingBehind(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	p := start(t, "-listen", "127.0.0.1:0")

	// A browser leaves Sec-Fetch-Site off over plain http, as a phone here is served.
	if status, got := p.do(http.MethodPut, p.code[0]+"/setup/export?at=0&size=10", "12345"); status != http.StatusOK {
		t.Errorf("a piece of an export got %d %s", status, got)
	}
	if status, got := p.sync(); status != http.StatusOK || !strings.Contains(got, `"run"`) {
		t.Errorf("the set-up code got %d %s", status, got)
	}
	if status, _ := p.do(http.MethodPost, p.code[0]+"/sync/start", syncStart); status != http.StatusForbidden {
		t.Errorf("no key at all got %d", status)
	}
	if status, _ := p.do(http.MethodGet, p.link, ""); status != http.StatusOK {
		t.Errorf("the blood test link got %d", status)
	}
	if got := p.ask("read_blood_tests", `{}`); strings.Count(got, `\"date\"`) != 3 {
		t.Errorf("not three blood tests: %s", got)
	}
	if got := p.ask("list_entries", `{}`); !strings.Contains(got, "being checked") {
		t.Errorf("no entry being checked: %s", got)
	}
	year := time.Now().AddDate(0, 0, -360).Format(time.DateOnly)
	if got := p.ask("read_health", `{"kinds":["steps","weight","heart_rate"],"by":"month","from":"`+year+`"}`); strings.Count(got, `\"at\"`) < 36 {
		t.Errorf("no year of data: %.600s", got)
	}
	if got := p.ask("read_sleep", `{}`); !strings.Contains(got, `deep_min\":60`) {
		t.Errorf("no sleep: %.600s", got)
	}

	p.stop()
	if left, err := os.ReadDir(temp); err != nil || len(left) != 0 {
		t.Errorf("%d folders are left behind (%v)", len(left), err)
	}
}

func TestEmptyGivesAPhoneARealFirstSync(t *testing.T) {
	p := start(t, "-empty")

	// Before anything is known of what Health holds, only steps are read.
	if _, got := p.sync(); !strings.Contains(got, `"entries":0`) || !strings.Contains(got, `"steps":{"how":"readings"`) ||
		!strings.Contains(got, `"weight":{"how":"no"}`) {
		t.Errorf("not a first sync: %s", got)
	}
	if got := p.ask("read_blood_tests", `{}`); !strings.Contains(got, `\"tests\":[]`) || p.link != "" {
		t.Errorf("there is a blood test: %q %s", p.link, got)
	}
	if got := p.ask("list_entries", `{}`); !strings.Contains(got, `\"entries\":[]`) {
		t.Errorf("there is an entry: %s", got)
	}
	p.stop()
}
