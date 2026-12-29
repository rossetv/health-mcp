package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os/exec"
	"strings"
	"testing"

	"github.com/rossetv/health-mcp/cmd/health-mcp/app"
)

func TestTheRealProgramCannotSignAnyoneIn(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "/internal/access\n") || strings.Contains(string(out), "devaccess") {
		t.Error("the program depends on the pretend sign-in, or the list is not its own")
	}
}

func TestItServesSaysItIsWellAndStops(t *testing.T) {
	t.Parallel()
	listen := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	site, well := listen(), listen()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ended := make(chan error, 1)
	go func() {
		ended <- serve(ctx, app.Parts{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Data: t.TempDir(), Secrets: t.TempDir()}, site, well)
	}()

	if err := health(t.Context(), "http://"+well.Addr().String()+"/health"); err != nil {
		t.Error(err)
	}
	stop()
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if err := health(t.Context(), "http://"+well.Addr().String()+"/health"); err == nil {
		t.Error("it still answers")
	}
}
