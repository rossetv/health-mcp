// Package app joins the parts of the service and serves them. The real program
// and the pretend one are both made of it.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rossetv/health-mcp/internal/access"
	"github.com/rossetv/health-mcp/internal/card"
	"github.com/rossetv/health-mcp/internal/config"
	"github.com/rossetv/health-mcp/internal/intake"
	"github.com/rossetv/health-mcp/internal/labs"
	"github.com/rossetv/health-mcp/internal/mcp"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/phone"
	"github.com/rossetv/health-mcp/internal/store"
	"github.com/rossetv/health-mcp/internal/web"
)

const (
	headerTimeout = 10 * time.Second
	// A piece of the export is 20 MB and may come over a slow phone connection.
	readTimeout = 10 * time.Minute
	// It runs from the end of the headers, so it covers reading the body and
	// the half minute a tool may wait for a sync.
	writeTimeout = readTimeout + time.Minute
	idleTimeout  = 2 * time.Minute
	// shutdownWait stays under the 10 seconds docker stop allows.
	shutdownWait = 8 * time.Second
)

// Parts is what the program is made of. Data is the folder that is kept, Secrets
// the one with the phone's key and the person's details.
type Parts struct {
	Store         *store.Store
	Settings      model.Settings
	Log           *slog.Logger
	Data, Secrets string
}

// Handler serves every route of the service.
func Handler(p Parts) (http.Handler, error) {
	p.Store.SetZone(p.Settings.Zone)
	phoneKey := func() (string, string, error) { return config.PhoneKey(p.Secrets) }
	check := access.New(p.Settings, func() (string, error) {
		id, _, err := phoneKey()
		return id, err
	})
	key, err := card.LoadOrCreateKey(p.Data)
	if err != nil {
		return nil, fmt.Errorf("the key that signs blood tests: %w", err)
	}
	upload := intake.New(intake.Parts{Store: p.Store, Check: check, Log: p.Log, Dir: p.Data})
	tests := labs.New(labs.Parts{Store: p.Store, Settings: p.Settings, Check: check, Log: p.Log, Key: key,
		Patient: func() (model.Patient, error) { return config.Patient(p.Secrets) }})

	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.New(mcp.Parts{Store: p.Store, Settings: p.Settings, Check: check, Log: p.Log,
		Export: upload.State, More: []func(*sdk.Server){tests.Register}, Instructions: labs.Instructions}))
	mux.Handle("/sync/", phone.New(phone.Parts{Store: p.Store, Settings: p.Settings, Check: check, Log: p.Log}))
	mux.Handle("/labs/", tests.Handler())
	files := upload.Handler()
	mux.Handle("/setup/export", files)
	mux.Handle("/setup/state", files)
	mux.Handle("/", web.New(web.Parts{Settings: p.Settings, Check: check, Log: p.Log, PhoneKey: phoneKey,
		Shortcut: filepath.Join(p.Data, "health.shortcut")}))
	return mux, nil
}

// NewServer gives a server with the service's time limits.
func NewServer(h http.Handler, log *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: headerTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelError),
	}
}

// Serve runs each server on the listener of the same place until ctx is done or
// one of them stops, and closes them all.
func Serve(ctx context.Context, servers []*http.Server, listeners []net.Listener) (err error) {
	served := make(chan error, len(servers))
	for i, one := range servers {
		go func() { served <- one.Serve(listeners[i]) }()
	}
	select {
	case <-ctx.Done():
	case err = <-served:
		err = fmt.Errorf("a server stopped: %w", err)
	}
	closing, done := context.WithTimeout(context.Background(), shutdownWait)
	defer done()
	for _, one := range servers {
		if one.Shutdown(closing) != nil {
			_ = one.Close()
		}
	}
	return err
}
