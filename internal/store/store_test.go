package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
)

// start is the moment every test begins at.
var start = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)

const proof = "2026-03-10T11:00:00Z"

// harness is a store with a clock the test moves. Its methods fail the test on
// any error.
type harness struct {
	t   *testing.T
	s   *Store
	dir string
	now time.Time
}

// newHarness is a store that knows Health to hold every kind.
func newHarness(t *testing.T) *harness {
	h := newPhone(t)
	for _, k := range kinds.All {
		h.ok(h.s.InHealth(context.Background(), k.Name))
	}
	return h
}

// newPhone is an empty store, which knows of steps only.
func newPhone(t *testing.T) *harness {
	t.Parallel()
	h := &harness{t: t, dir: t.TempDir(), now: start}
	h.open()
	t.Cleanup(func() { h.ok(h.s.Close()) })
	return h
}

func (h *harness) open() {
	s, err := Open(context.Background(), h.dir)
	h.ok(err)
	// Nothing here has to outlive the machine, and waiting for its disk takes most of the time.
	_, err = s.db.ExecContext(context.Background(), `PRAGMA synchronous = OFF`)
	h.ok(err)
	s.SetClock(func() time.Time { return h.now })
	h.s = s
}

func (h *harness) reopen() {
	h.ok(h.s.Close())
	h.open()
}

func (h *harness) ok(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) pass(d time.Duration) { h.now = h.now.Add(d) }

// ago is the time d before the clock's.
func (h *harness) ago(d time.Duration) time.Time { return h.now.Add(-d) }

func (h *harness) run(proof string) Run {
	h.t.Helper()
	r, err := h.s.StartRun(context.Background(), proof)
	h.ok(err)
	return r
}

func (h *harness) next(r Run, done string) model.Entry {
	h.t.Helper()
	e, err := h.s.Next(context.Background(), r.ID, done)
	h.ok(err)
	return e
}

func (h *harness) apply(r Run, kind string, rows ...model.Sample) {
	h.t.Helper()
	h.ok(h.s.Apply(context.Background(), r.ID, kind, rows))
}

func (h *harness) empty(r Run, kind string) {
	h.t.Helper()
	h.ok(h.s.Empty(context.Background(), r.ID, kind))
}

func (h *harness) end(r Run, proof string) {
	h.t.Helper()
	h.ok(h.s.EndRun(context.Background(), r.ID, proof))
}

// sync is a whole run that reads one kind.
func (h *harness) sync(kind string, rows ...model.Sample) Run {
	h.t.Helper()
	r := h.run(proof)
	h.apply(r, kind, rows...)
	h.end(r, proof)
	return r
}

func (h *harness) add(kind string, value float64, at time.Time) string {
	h.t.Helper()
	entries, _, err := h.s.AddEntries(context.Background(), []model.Entry{{Kind: kind, Value: value, At: at}})
	h.ok(err)
	return entries[0].ID
}

func (h *harness) entry(id string) model.Entry {
	h.t.Helper()
	all, err := h.s.Entries(context.Background())
	h.ok(err)
	for _, e := range all {
		if e.ID == id {
			return e
		}
	}
	h.t.Fatalf("no entry %s", id)
	return model.Entry{}
}

func (h *harness) status(id string, want model.Status) {
	h.t.Helper()
	if got := h.entry(id).Status(h.now); got != want {
		h.t.Errorf("status %q, want %q", got, want)
	}
}

// values gives every value the copy holds of a kind, in the order of time.
func (h *harness) values(kind string) []float64 {
	h.t.Helper()
	all, err := h.s.Samples(context.Background(), kind, time.Unix(0, 0), h.now.Add(1000*day), -1)
	h.ok(err)
	var out []float64
	for _, s := range all {
		out = append(out, s.Value)
	}
	return out
}

func (h *harness) coveredTo(kind string) time.Time {
	h.t.Helper()
	f, err := h.s.Freshness(context.Background())
	h.ok(err)
	return f.ByKind[kind].CoveredTo
}

// hours is how far back a run asks for a kind.
func (h *harness) hours(r Run, kind string) float64 {
	h.t.Helper()
	w, asked := r.Ask[kind]
	if !asked {
		h.t.Fatalf("%s is not asked for", kind)
	}
	return h.now.Sub(w.From).Hours()
}

func at(t time.Time, value float64) model.Sample {
	return model.Sample{Start: t, End: t, Value: value}
}

// Taken for read up to what is covered, the days before it would never be looked at again.
func TestACopyFromAnEarlierVersionIsLookedBackInto(t *testing.T) {
	covered, exported := start.Add(-10*day), start.Add(-12*day)
	for name, c := range map[string]struct {
		version int
		more    string
		from    time.Time
	}{
		"the first": {1, ``, covered},
		"the second, whose export was newer than its look back": {2, `UPDATE coverage SET exported = ?3, late_to = ?2`, exported},
		"the second, whose export moved it back":                {2, `UPDATE coverage SET exported = ?3, late_to = ?1 + 1`, exported},
	} {
		t.Run(name, func(t *testing.T) {
			h := newPhone(t)
			h.ok(h.s.Close())
			h.dir = t.TempDir()
			db, err := sql.Open("sqlite", filepath.Join(h.dir, databaseFile))
			h.ok(err)
			_, err = db.ExecContext(context.Background(), strings.Join(schema[:c.version], "")+fmt.Sprintf(`PRAGMA user_version = %d;
				INSERT INTO coverage (kind, covered_to, known_from, delivered) VALUES ('heart_rate', ?1, ?2, 1);
				INSERT INTO samples (kind, start, "end", value, text, source) VALUES ('heart_rate', ?2, ?3, 60, '', '');`, c.version)+c.more,
				toMicros(covered), toMicros(start.Add(-60*day)), toMicros(exported))
			h.ok(errors.Join(err, db.Close()))
			h.open()
			if got, want := h.run(proof).Ask["heart_rate"].From, c.from.Add(-lateBy); !got.Equal(want) {
				t.Errorf("asks from %v, want %v", got, want)
			}
			if got := h.values("heart_rate"); len(got) != 1 {
				t.Errorf("copy holds %v", got)
			}
		})
	}
}

func TestASuperJournalLeftByAKillGoesAtTheNextStart(t *testing.T) {
	t.Parallel()
	// As a pattern, the folder's name would match its neighbour's and not its own.
	root := t.TempDir()
	dir, neighbour := filepath.Join(root, "data[1]"), filepath.Join(root, "data1")
	write := func(path string) {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	left := filepath.Join(dir, "health.db-mj0A1B2C9D4")
	kept := []string{filepath.Join(dir, "other.db-mj0A1B2C9D4"), filepath.Join(neighbour, "health.db-mj0A1B2C9D4")}
	for _, path := range append(kept, left) {
		write(path)
	}
	for range 2 {
		s, err := Open(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(left); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the super-journal is still there: %v", err)
	}
	for _, path := range kept {
		if _, err := os.Stat(path); err != nil {
			t.Error(err)
		}
	}
}

// Until the database is recovered, a super-journal decides what is undone.
func TestASuperJournalStaysWhereTheDatabaseDoesNotOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	left := filepath.Join(dir, "health.db-mj0A1B2C9D4")
	if err := errors.Join(os.WriteFile(filepath.Join(dir, databaseFile), []byte(strings.Repeat("not a database ", 100)), 0o600),
		os.WriteFile(left, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), dir); err == nil {
		t.Fatal("opened")
	}
	if _, err := os.Stat(left); err != nil {
		t.Error(err)
	}
}

// The program is started again only if the panic gets out.
func TestAPanicInAWriteGetsOutAndTheStoreGoesOnAnswering(t *testing.T) {
	h := newPhone(t)
	out := make(chan any, 1)
	go func() {
		defer func() { out <- recover() }()
		_ = h.s.write(context.Background(), func(*sql.Tx) error { panic("broken") })
	}()
	select {
	case got := <-out:
		if got != "broken" {
			t.Errorf("recovered %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the panic is held")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := h.s.LastRun(ctx)
	h.ok(err)
}
