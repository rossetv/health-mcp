// Command dev runs the service on this machine with made-up data. It plays the
// sign-in, so that the program runs with all its checks and calls nobody outside.
//
//	go run ./cmd/dev                          on 127.0.0.1:8080
//	go run ./cmd/dev -empty                   with no data, for a first sync
//	go run ./cmd/dev -listen 192.0.2.10:8080  there as well, for a phone
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/rossetv/health-mcp/cmd/health-mcp/app"
	"github.com/rossetv/health-mcp/internal/config"
	"github.com/rossetv/health-mcp/internal/devaccess"
	"github.com/rossetv/health-mcp/internal/store"
)

const owner = "person@example.com"

// local is where it always listens; tests take a free port.
var local = "127.0.0.1:8080"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func parse(args []string, errs io.Writer) (other string, empty bool, err error) {
	flags := flag.NewFlagSet("dev", flag.ContinueOnError)
	flags.SetOutput(errs)
	flags.StringVar(&other, "listen", "", "one more address to listen on, such as this machine's own on the network and a port; the set-up code then points there")
	flags.BoolVar(&empty, "empty", false, "start with no readings, blood tests or entries, so that the first sync is a real first one")
	if err := flags.Parse(args); err != nil {
		return "", false, err
	}
	if flags.NArg() > 0 {
		return "", false, fmt.Errorf("%q means nothing here", flags.Arg(0))
	}
	if other == "" {
		return "", empty, nil
	}
	// The set-up code holds this address, and "every address" is none a phone can call.
	host, _, err := net.SplitHostPort(other)
	if ip := net.ParseIP(host); err != nil || host == "" || ip != nil && ip.IsUnspecified() {
		return "", false, fmt.Errorf("-listen is one address of this machine and a port, such as 192.0.2.10:8080, not %q", other)
	}
	return other, empty, nil
}

// settings are read as the real program reads them, so that HEALTH_OFF and
// HEALTH_TIME_ZONE work here too.
func settings() error {
	for name, value := range map[string]string{
		"HEALTH_SITE":          "https://health.example.com",
		"HEALTH_ACCESS_TEAM":   "example.cloudflareaccess.com",
		"HEALTH_AUDIENCE_SITE": strings.Repeat("a", 64),
		"HEALTH_AUDIENCE_MCP":  strings.Repeat("b", 64),
		"HEALTH_AUDIENCE_SYNC": strings.Repeat("c", 64),
		"HEALTH_OWNER":         owner,
	} {
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	if os.Getenv("HEALTH_TIME_ZONE") == "" {
		return os.Setenv("HEALTH_TIME_ZONE", "Europe/London")
	}
	return nil
}

// overHTTP says what a browser leaves unsaid over plain http on any address but
// this machine's own: that a request with no Sec-Fetch-Site is the page's own.
// Without it no export could be sent from a phone.
func overHTTP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Sec-Fetch-Site") == "" {
			r.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		next.ServeHTTP(w, r)
	})
}

// run serves until ctx is done, and then removes all it made.
func run(ctx context.Context, args []string, out, errs io.Writer) (err error) {
	other, empty, err := parse(args, errs)
	if err != nil {
		return err
	}
	addresses := []string{local}
	if other != "" {
		addresses = append(addresses, other)
	}
	var listeners []net.Listener
	defer func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	}()
	for _, a := range addresses {
		l, err := net.Listen("tcp", a)
		if err != nil {
			return err
		}
		listeners = append(listeners, l)
	}
	// What the phone and the person are told to open is the last one.
	site := "http://" + listeners[len(listeners)-1].Addr().String()

	dir, err := os.MkdirTemp("", "health-mcp-dev-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	data, secrets := filepath.Join(dir, "data"), filepath.Join(dir, "secrets")
	id, secret := rand.Text()+".access", rand.Text()
	if err := os.Mkdir(secrets, 0o700); err != nil {
		return err
	}
	for name, content := range map[string]string{
		"phone-key":   id + " " + secret,
		"person.json": `{"given":"Alex","family":"Sample","birth_date":"1990-01-31"}`,
	} {
		if err := os.WriteFile(filepath.Join(secrets, name), []byte(content), 0o600); err != nil {
			return err
		}
	}

	if err := settings(); err != nil {
		return err
	}
	s, err := config.Load()
	if err != nil {
		return err
	}
	s.Site = site
	signIn, err := devaccess.New(s, id, secret)
	if err != nil {
		return err
	}
	// The program fetches the sign-in's public keys through this, as it always does.
	before := http.DefaultTransport
	http.DefaultTransport = signIn
	defer func() { http.DefaultTransport = before }()

	held, err := store.Open(ctx, data)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, held.Close()) }()
	var blood string
	if !empty {
		test, err := seed(ctx, held, s.Zone, time.Now())
		if err != nil {
			return fmt.Errorf("the made-up data: %w", err)
		}
		token, _, err := held.NewLink(ctx, test.ID)
		if err != nil {
			return err
		}
		blood = "A blood test link, for one hour:\n  " + site + "/labs/" + token + "\n"
	}

	log := slog.New(slog.NewTextHandler(errs, nil))
	handler, err := app.Handler(app.Parts{Store: held, Settings: s, Log: log, Data: data, Secrets: secrets})
	if err != nil {
		return err
	}
	var servers []*http.Server
	for range listeners {
		servers = append(servers, app.NewServer(overHTTP(signIn.Front(handler, owner)), log))
	}

	_, _ = fmt.Fprintf(out, `Signed in as %[1]s. All it holds is removed when this ends; what it starts with is made up.
Claude's tools:
  %[2]s/mcp
%[3]sSet-up code for the Shortcut:
  %[2]s %[4]s %[5]s
Whoever reaches these addresses is signed in. A real phone that syncs here sends
its own Health data, and what is added here goes into its Health.
Ctrl+C ends it.
`, owner, site, blood, id, secret)

	return app.Serve(ctx, servers, listeners)
}
