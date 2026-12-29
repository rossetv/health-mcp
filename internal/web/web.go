// Package web is the page that guides the person through the set-up on their
// iPhone, with the Shortcut it hands out and the set-up code it asks for.
//
// The phone's key is in the set-up code alone: not in the page, not in the log.
package web

import (
	"bytes"
	"embed"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"

	"github.com/rossetv/health-mcp/internal/access"
	"github.com/rossetv/health-mcp/internal/model"
)

//go:embed page.html page.css page.js
var files embed.FS

var page = template.Must(template.ParseFS(files, "page.html"))

// The page runs nothing but its own files, and nobody may frame it.
const policy = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// Parts is what the page is made of. Shortcut is the path of the signed
// Shortcut.
type Parts struct {
	Settings model.Settings
	Check    *access.Checker
	Log      *slog.Logger
	// PhoneKey is read at each use. Its error never holds the key.
	PhoneKey func() (id, secret string, err error)
	Shortcut string
}

type web struct{ p Parts }

// New serves /, /setup and what the page asks for under it, to the signed-in
// person alone.
func New(p Parts) http.Handler {
	s := &web{p}
	mux := http.NewServeMux()
	mux.Handle("GET /{$}", http.RedirectHandler("/setup", http.StatusFound))
	mux.HandleFunc("GET /setup", s.page)
	mux.HandleFunc("GET /setup/page.css", asset("page.css", "text/css; charset=utf-8"))
	mux.HandleFunc("GET /setup/page.js", asset("page.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /setup/code", s.code)
	mux.HandleFunc("GET /setup/shortcut", s.shortcut)

	// The person is checked before the path, so a stranger learns nothing of it.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", policy)
		h.Set("X-Content-Type-Options", "nosniff")
		if err := p.Check.Person(r.Header, model.Site); err != nil {
			p.Log.Warn("refused at the set-up page", "why", err.Error())
			w.WriteHeader(http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func asset(name, kind string) http.HandlerFunc {
	content, err := files.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return func(w http.ResponseWriter, _ *http.Request) { send(w, kind, content) }
}

func send(w http.ResponseWriter, kind string, content []byte) {
	w.Header().Set("Content-Type", kind)
	// A caller that has gone cannot be told.
	_, _ = w.Write(content)
}

func (s *web) page(w http.ResponseWriter, _ *http.Request) {
	site, err := url.Parse(s.p.Settings.Site)
	var html bytes.Buffer
	if err == nil {
		shortcut := "ready"
		if !s.ready() {
			shortcut = "missing"
		}
		err = page.Execute(&html, struct{ Shortcut, Host, Connector string }{shortcut, site.Host, s.p.Settings.Site + "/mcp"})
	}
	if err != nil {
		s.p.Log.Error("the set-up page could not be made", "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	send(w, "text/html; charset=utf-8", html.Bytes())
}

// ready says whether both the Shortcut and the phone's key are there.
func (s *web) ready() bool {
	_, _, noKey := s.p.PhoneKey()
	f, _, noShortcut := s.open()
	if noShortcut == nil {
		_ = f.Close()
	}
	if err := errors.Join(noKey, noShortcut); err != nil {
		s.p.Log.Warn("the set-up is not ready", "why", err.Error())
		return false
	}
	return true
}

// open gives the signed Shortcut and its size. A folder is none: a container
// makes one where it is told to mount a file that does not exist.
func (s *web) open() (*os.File, fs.FileInfo, error) {
	f, err := os.Open(s.p.Shortcut)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("the Shortcut is not a file")
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// code gives the three words the Shortcut asks for when it is added.
func (s *web) code(w http.ResponseWriter, _ *http.Request) {
	id, secret, err := s.p.PhoneKey()
	if err != nil {
		s.p.Log.Warn("no set-up code", "why", err.Error())
		http.Error(w, "The set-up code is not there yet: the phone's key has to be put on the server.", http.StatusServiceUnavailable)
		return
	}
	send(w, "text/plain; charset=utf-8", []byte(s.p.Settings.Site+" "+id+" "+secret))
}

func (s *web) shortcut(w http.ResponseWriter, _ *http.Request) {
	f, info, err := s.open()
	if err != nil {
		s.p.Log.Warn("no Shortcut", "why", err.Error())
		http.Error(w, "The Shortcut is not there yet: it has to be put on the server.", http.StatusServiceUnavailable)
		return
	}
	defer func() { _ = f.Close() }()
	// Shortcuts names the Shortcut after the file, and the page calls it so.
	w.Header().Set("Content-Disposition", `attachment; filename="Health Sync.shortcut"`)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	_, _ = io.Copy(w, f)
}
