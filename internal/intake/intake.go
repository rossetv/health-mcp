// Package intake takes the export of Apple's Health app from the person's
// phone, a piece at a time, and reads it into the store. The zip is deleted as
// soon as it is read, when reading fails and at every start.
//
// No log line and no answer holds a value or a name from the file.
package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/rossetv/health-mcp/internal/access"
	"github.com/rossetv/health-mcp/internal/export"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/store"
	"github.com/rossetv/health-mcp/internal/totals"
)

const (
	maxPiece = 25 << 20
	maxTotal = 4 << 30

	none    = "none"
	sending = "sending"
	reading = "reading"
	done    = "done"
	failed  = "failed"
	older   = "older" // the copy already holds a newer export

	restarted = "the server restarted before the export was read: send it again"
)

// Parts is what the intake is made of. Dir is the data folder; the upload is
// kept in its folder "import", which a backup must leave out.
type Parts struct {
	Store *store.Store
	Check *access.Checker
	Log   *slog.Logger
	Dir   string
}

// Intake holds the one upload there is at a time.
type Intake struct {
	p    Parts
	dir  string
	path string
	// kept holds last, outside the import folder, as that is emptied at a start.
	kept string

	mu sync.Mutex
	// state.At and state.Size are the upload's bytes while sending, and the
	// unpacked export's while reading.
	state model.ExportState

	// last is the last upload that arrived whole.
	last arrival
	// got is when the last piece of the upload was kept.
	got time.Time

	work sync.WaitGroup
	// beforeRead, where a test sets it, runs while the export is being read.
	beforeRead func()
}

// arrival is an upload that arrived whole. The page gives each one an id, as two
// exports can have the same size.
type arrival struct {
	ID   string
	Size int64
	// Ended is how reading it went, and reading until that is known.
	Ended model.ExportState
}

// New deletes whatever an earlier start left of an upload, and takes up how the
// last one that arrived whole had ended.
func New(p Parts) *Intake {
	dir := filepath.Join(p.Dir, "import")
	in := &Intake{p: p, dir: dir, path: filepath.Join(dir, "export.zip"), kept: filepath.Join(p.Dir, "export.json"), state: model.ExportState{State: none}}
	if err := os.RemoveAll(dir); err != nil {
		p.Log.Error("an earlier upload could not be removed", "error", err)
	}
	in.recall()
	return in
}

func (in *Intake) recall() {
	data, err := os.ReadFile(in.kept)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err == nil {
		err = json.Unmarshal(data, &in.last)
	}
	if err != nil {
		in.p.Log.Error("how the last export went could not be read", "error", err)
		return
	}
	if in.last.Ended.State == reading {
		in.last.Ended = model.ExportState{State: failed, Problem: restarted}
		in.keep()
	}
	in.state = in.last.Ended
}

// keep writes down last, so that a restart does not lose how it ended.
func (in *Intake) keep() {
	data, err := json.Marshal(in.last)
	if err == nil {
		err = os.WriteFile(in.kept, data, 0o600)
	}
	if err != nil {
		in.p.Log.Error("how the last export went could not be kept", "error", err)
	}
}

// Handler serves PUT /setup/export and GET /setup/state.
func (in *Intake) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /setup/export", in.put)
	mux.HandleFunc("GET /setup/state", in.get)
	return mux
}

// State says how far the upload has come, and when the last sync that could read
// Health began.
func (in *Intake) State() model.ExportState {
	in.mu.Lock()
	s := in.state
	in.mu.Unlock()
	fresh, err := in.p.Store.Freshness(context.Background())
	if err != nil {
		in.p.Log.Error("the last sync could not be read", "error", err)
	}
	s.LastSync = fresh.AsOf
	return s
}

func (in *Intake) get(w http.ResponseWriter, r *http.Request) {
	if !in.person(w, r) {
		return
	}
	s := in.State()
	in.mu.Lock()
	arrived := in.last.ID
	in.mu.Unlock()
	var until, lastSync string
	if !s.Until.IsZero() {
		until = s.Until.Format(time.DateOnly)
	}
	if !s.LastSync.IsZero() {
		lastSync = s.LastSync.UTC().Format(time.RFC3339)
	}
	reply(w, http.StatusOK, struct {
		State    string `json:"state"`
		At       int64  `json:"at"`
		Size     int64  `json:"size"`
		Readings int    `json:"readings"`
		Until    string `json:"until"`
		LastSync string `json:"last_sync"`
		Arrived  string `json:"arrived"`
		// Restarted says it failed for the restart alone, and the file is fine.
		Restarted bool `json:"restarted,omitempty"`
	}{s.State, s.At, s.Size, s.Readings, until, lastSync, arrived, s.Problem == restarted})
}

// put takes the piece that starts at ?at= of a file of ?size= bytes. ?upload= is the
// page's id for this upload. Every answer says how many bytes of that file are held, for the page to go on from.
func (in *Intake) put(w http.ResponseWriter, r *http.Request) {
	if !in.person(w, r) {
		return
	}
	if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
		in.refuse(w, http.StatusForbidden, 0, "not from the set-up page")
		return
	}
	at, err1 := strconv.ParseInt(r.URL.Query().Get("at"), 10, 64)
	size, err2 := strconv.ParseInt(r.URL.Query().Get("size"), 10, 64)
	if err1 != nil || err2 != nil || at < 0 || size <= 0 {
		in.refuse(w, http.StatusBadRequest, 0, "no offset or size")
		return
	}
	upload := r.URL.Query().Get("upload")
	if len(upload) > 64 {
		in.refuse(w, http.StatusBadRequest, 0, "the upload's id is too long")
		return
	}
	if size > maxTotal {
		in.refuse(w, http.StatusRequestEntityTooLarge, 0, "the file is too large")
		return
	}

	// The piece is read whole before the lock is taken, so that a connection
	// that hangs holds up neither the state nor the phone's next try.
	var piece bytes.Buffer
	// Grown by itself it would hold a piece about three times over.
	piece.Grow(int(max(0, min(r.ContentLength, maxPiece))) + bytes.MinRead)
	_, readErr := piece.ReadFrom(io.LimitReader(r.Body, maxPiece+1))

	in.mu.Lock()
	defer in.mu.Unlock()
	var held int64
	same := size == in.state.Size
	switch in.state.State {
	case reading:
		// The upload's own size is gone from the state once reading starts.
		in.refuse(w, http.StatusConflict, in.heldOf(size, upload), "an export is being read")
		return
	case sending:
		if same {
			held = in.state.At
		} else if time.Since(in.got) < time.Minute {
			// Two pages would otherwise throw each other's upload away without end.
			in.refuse(w, http.StatusConflict, 0, "another export is being sent")
			return
		}
	case done, older:
		// A first piece that hung on a dead connection, ending long after the
		// whole file went in: it would open the upload again.
		if readErr != nil && size == in.last.Size {
			in.refuse(w, http.StatusBadRequest, 0, "a late piece broke off")
			return
		}
		// A piece of the file just read, sent twice.
		if at > 0 && in.heldOf(size, upload) == size {
			in.refuse(w, http.StatusConflict, size, "already read")
			return
		}
	}
	switch {
	case piece.Len() > maxPiece:
		in.refuse(w, http.StatusRequestEntityTooLarge, held, "the piece is too large")
		return
	// A file of another size starts over, from its beginning alone.
	case at != held && (at != 0 || same):
		in.refuse(w, http.StatusConflict, held, "not the next piece")
		return
	case int64(piece.Len()) > size-at:
		in.refuse(w, http.StatusRequestEntityTooLarge, held, "more than the file's size")
		return
	case piece.Len() == 0:
		reply(w, http.StatusOK, offset{held})
		return
	}
	if err := in.write(piece.Bytes(), at); err != nil {
		in.p.Log.Error("a piece could not be kept", "error", err)
		reply(w, http.StatusInternalServerError, offset{held})
		return
	}
	held = at + int64(piece.Len())
	in.state = model.ExportState{State: sending, At: held, Size: size}
	in.got = time.Now()
	// What arrived of a piece that broke off is kept: the page goes on after it.
	if readErr != nil {
		in.refuse(w, http.StatusBadRequest, held, "the piece broke off")
		return
	}
	if held == size {
		in.p.Log.Info("the export has arrived", "bytes", size)
		in.state = model.ExportState{State: reading}
		in.last = arrival{upload, size, in.state}
		in.keep()
		in.work.Go(in.read)
	}
	reply(w, http.StatusOK, offset{held})
}

// heldOf is what is held of a file once it has all arrived. A page from before
// uploads had ids is known by the size alone.
func (in *Intake) heldOf(size int64, upload string) int64 {
	if size == in.last.Size && (upload == "" || upload == in.last.ID) {
		return size
	}
	return 0
}

func (in *Intake) write(piece []byte, at int64) (err error) {
	if err := os.MkdirAll(in.dir, 0o700); err != nil {
		return err
	}
	flags := os.O_WRONLY | os.O_CREATE
	if at == 0 {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(in.path, flags, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteAt(piece, at)
	return errors.Join(err, f.Close())
}

// read takes the whole zip into the store, and deletes it before it says how
// that went.
func (in *Intake) read() {
	began := time.Now()
	ctx := context.Background()
	var until time.Time
	var readings int
	left := 0
	err := func() error {
		f, err := export.Open(in.path)
		if err != nil {
			return err
		}
		until = f.Date()
		readings, err = in.p.Store.Import(ctx, until, func(add func(model.Sample) error) error {
			if in.beforeRead != nil {
				in.beforeRead()
			}
			byType, err := f.Read(ctx, add, in.progress)
			for _, n := range byType {
				left += n
			}
			return err
		}, totals.Hourly)
		return err
	}()
	if err := os.Remove(in.path); err != nil {
		in.p.Log.Error("the export could not be removed", "error", err)
	}

	// A store that no longer answers, as when the program is stopping, says nothing
	// about the file: the next start then finds it still being read.
	unanswered := false
	if err != nil {
		_, _, storeErr := in.p.Store.LastRun(ctx)
		unanswered = storeErr != nil
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	defer func() {
		if !unanswered {
			in.last.Ended = in.state
			in.keep()
		}
	}()
	if errors.Is(err, store.ErrOlderExport) {
		in.p.Log.Info("the export is older than what is held", "took", time.Since(began))
		in.state = model.ExportState{State: older}
		return
	}
	if err != nil {
		in.p.Log.Error("the export could not be read", "error", err, "took", time.Since(began))
		in.state = model.ExportState{State: failed, Problem: err.Error()}
		return
	}
	in.p.Log.Info("the export is read", "readings", readings, "left", left, "took", time.Since(began))
	in.state = model.ExportState{State: done, Readings: readings, Until: until}
}

func (in *Intake) progress(at, size int64) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.state.At, in.state.Size = at, size
}

func (in *Intake) person(w http.ResponseWriter, r *http.Request) bool {
	if err := in.p.Check.Person(r.Header, model.Site); err != nil {
		in.refuse(w, http.StatusForbidden, 0, err.Error())
		return false
	}
	return true
}

func (in *Intake) refuse(w http.ResponseWriter, status int, at int64, why string) {
	in.p.Log.Warn("refused at the export's door", "why", why)
	reply(w, status, offset{at})
}

type offset struct {
	At int64 `json:"at"`
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	// A caller that has gone cannot be told.
	_ = json.NewEncoder(w).Encode(body)
}
