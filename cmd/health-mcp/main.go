// Command health-mcp keeps a copy of one person's Apple Health for Claude.
//
//	health-mcp           serves, with every setting in the environment
//	health-mcp health    asks the running program whether it is well, and exits 0 or 1
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // the image has no zone files

	"github.com/rossetv/health-mcp/cmd/health-mcp/app"
	"github.com/rossetv/health-mcp/internal/config"
	"github.com/rossetv/health-mcp/internal/store"
)

const (
	dataFolder    = "/data"
	siteAddress   = ":8080"
	healthAddress = "127.0.0.1:8081"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(ctx, os.Args[1:], log); err != nil {
		log.Error("health-mcp stopped", "err", err)
		stop()
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, log *slog.Logger) error {
	switch {
	case len(args) == 0:
		return start(ctx, log)
	case len(args) == 1 && args[0] == "health":
		return health(ctx, "http://"+healthAddress+"/health")
	}
	return errors.New("health-mcp takes no arguments, or health")
}

func start(ctx context.Context, log *slog.Logger) error {
	settings, err := config.Load()
	if err != nil {
		return fmt.Errorf("the settings are not all right:\n%w", err)
	}
	site, err := net.Listen("tcp", siteAddress)
	if err != nil {
		return err
	}
	well, err := net.Listen("tcp", healthAddress)
	if err != nil {
		return errors.Join(err, site.Close())
	}
	return serve(ctx, app.Parts{Settings: settings, Log: log, Data: dataFolder, Secrets: config.SecretsDir}, site, well)
}

// serve runs the service on these listeners until ctx is done, and closes them.
func serve(ctx context.Context, p app.Parts, site, well net.Listener) (err error) {
	defer func() {
		_ = site.Close()
		_ = well.Close()
	}()
	s, err := store.Open(ctx, p.Data)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	p.Store = s
	handler, err := app.Handler(p)
	if err != nil {
		return err
	}
	p.Log.Info("serving")
	err = app.Serve(ctx,
		[]*http.Server{app.NewServer(handler, p.Log), app.NewServer(healthHandler(s), p.Log)},
		[]net.Listener{site, well})
	p.Log.Info("stopped")
	return err
}

// healthHandler is well while the database answers.
func healthHandler(s *store.Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if _, _, err := s.LastRun(ctx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ok\n")
	})
	return mux
}

// health asks the running program, for the image's health check, which has no
// shell to do it with.
func health(ctx context.Context, address string) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the program answered %d", resp.StatusCode)
	}
	return nil
}
