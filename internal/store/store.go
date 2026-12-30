// Package store keeps the copy of the person's health data, the entries waiting
// to go into Health and the blood tests in one SQLite file.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // the database driver
)

const databaseFile = "health.db"

// Store is the open database.
type Store struct {
	db        *sql.DB
	now       func() time.Time
	zone      *time.Location
	offRead   map[string]bool
	importing sync.Mutex
	// work is the folder of an import's working tables.
	work string
	// piece is how many readings a walk over a span reads before syncs and other
	// questions get their turn.
	piece int
}

// Open opens the data folder, creating what is missing.
func Open(ctx context.Context, dir string) (*Store, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, databaseFile)
	if err := private(path); err != nil {
		return nil, err
	}
	// The journal mode stays SQLite's default and not WAL, whose side file
	// outlives a crash and would be played into a copy put back in its place.
	// Temporary files would land outside the data folder.
	query := url.Values{
		"_txlock": {"immediate"},
		"_pragma": {"busy_timeout(10000)", "foreign_keys(1)", "temp_store(memory)", "secure_delete(1)"},
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}).String())
	if err != nil {
		return nil, err
	}
	// One connection makes callers queue, where several would poll for the lock.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now, zone: time.UTC, piece: 20_000, work: filepath.Join(dir, "import", "work")}
	// What an import that was broken off left behind goes first.
	err = errors.Join(os.RemoveAll(s.work), s.migrate(ctx))
	if err == nil {
		err = removeSuperJournals(dir)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open the database: %w", err), db.Close())
	}
	return s, nil
}

// removeSuperJournals clears what a kill during an import's commit can leave for good.
// Only once the database is recovered: until then one says whether the commit is undone.
func removeSuperJournals(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), databaseFile+"-mj") {
			err = errors.Join(err, os.Remove(filepath.Join(dir, e.Name())))
		}
	}
	return err
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// SetClock puts another clock in place of the machine's, before the store is used.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// SetZone says in which zone the person's hours begin, before the store is used.
func (s *Store) SetZone(zone *time.Location) { s.zone = zone }

// SetReading says which kinds the phone is not to read, before the store is used.
func (s *Store) SetReading(off map[string]bool) { s.offRead = off }

// private creates an empty file only its owner can read, or makes an existing one so.
func private(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return os.Chmod(path, 0o600)
	}
	if err != nil {
		return err
	}
	return f.Close()
}

// schema holds one step for each version; a step, once released, never changes.
var schema = []string{`
CREATE TABLE samples (
	id INTEGER PRIMARY KEY, kind TEXT NOT NULL, start INTEGER NOT NULL, "end" INTEGER NOT NULL,
	value REAL NOT NULL, text TEXT NOT NULL, source TEXT NOT NULL);
CREATE INDEX samples_kind_start ON samples (kind, start);
CREATE TABLE coverage (
	kind TEXT PRIMARY KEY, covered_to INTEGER NOT NULL DEFAULT 0, known_from INTEGER NOT NULL DEFAULT 0,
	delivered INTEGER NOT NULL DEFAULT 0, deep_at INTEGER NOT NULL DEFAULT 0, last_run INTEGER NOT NULL DEFAULT 0,
	exported INTEGER NOT NULL DEFAULT 0, empty_since INTEGER NOT NULL DEFAULT 0, refused TEXT NOT NULL DEFAULT '',
	said INTEGER NOT NULL DEFAULT 0, stops INTEGER NOT NULL DEFAULT 0, rests INTEGER NOT NULL DEFAULT 0);
CREATE TABLE runs (
	seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, started INTEGER NOT NULL,
	first_proof TEXT NOT NULL, promised INTEGER NOT NULL, calls INTEGER NOT NULL DEFAULT 0,
	ended INTEGER NOT NULL DEFAULT 0);
CREATE TABLE run_kinds (
	run INTEGER NOT NULL REFERENCES runs (seq) ON DELETE CASCADE, kind TEXT NOT NULL,
	place INTEGER NOT NULL, since INTEGER NOT NULL, until INTEGER NOT NULL, deep INTEGER NOT NULL,
	came INTEGER NOT NULL DEFAULT 0, applied INTEGER NOT NULL DEFAULT 0, empty INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (run, kind));
CREATE TABLE entries (
	id TEXT PRIMARY KEY, kind TEXT NOT NULL, value REAL NOT NULL, value2 REAL, unit TEXT NOT NULL,
	at INTEGER NOT NULL, at_left_out INTEGER NOT NULL, meal TEXT NOT NULL, made INTEGER NOT NULL,
	cancelled INTEGER NOT NULL DEFAULT 0, handed INTEGER NOT NULL DEFAULT 0, run TEXT NOT NULL DEFAULT '',
	done INTEGER NOT NULL DEFAULT 0, look TEXT NOT NULL DEFAULT '', settled TEXT NOT NULL DEFAULT '',
	again TEXT NOT NULL DEFAULT '');
CREATE TABLE blood_tests (id TEXT PRIMARY KEY, date TEXT NOT NULL, lab TEXT NOT NULL, revision INTEGER NOT NULL);
CREATE TABLE results (
	test TEXT NOT NULL REFERENCES blood_tests (id) ON DELETE CASCADE, n INTEGER NOT NULL,
	name TEXT NOT NULL, loinc TEXT NOT NULL, value REAL, comparator TEXT NOT NULL, text TEXT NOT NULL,
	unit TEXT NOT NULL, low REAL, high REAL, range TEXT NOT NULL,
	PRIMARY KEY (test, n));
CREATE TABLE links (
	token_hash BLOB PRIMARY KEY, test TEXT NOT NULL REFERENCES blood_tests (id) ON DELETE CASCADE,
	expires INTEGER NOT NULL);
CREATE TABLE import_samples (
	kind TEXT NOT NULL, start INTEGER NOT NULL, "end" INTEGER NOT NULL, value REAL NOT NULL,
	text TEXT NOT NULL, source TEXT NOT NULL);
CREATE INDEX import_samples_kind_start ON import_samples (kind, start);
CREATE TABLE import_hours (
	kind TEXT NOT NULL, start INTEGER NOT NULL, "end" INTEGER NOT NULL, value REAL NOT NULL,
	text TEXT NOT NULL, source TEXT NOT NULL);
CREATE INDEX import_hours_kind_start ON import_hours (kind, start);
`, `
ALTER TABLE coverage RENAME COLUMN deep_at TO late_to;
UPDATE coverage SET late_to = max(0, covered_to - 151200000000);
ALTER TABLE coverage ADD COLUMN too_long INTEGER NOT NULL DEFAULT 0;
ALTER TABLE coverage ADD COLUMN long_stops INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run_kinds DROP COLUMN deep;
`, `
UPDATE coverage SET late_to = max(iif(late_to > covered_to, 0, late_to), exported - 151200000000);
ALTER TABLE runs ADD COLUMN proven INTEGER NOT NULL DEFAULT 0;
ALTER TABLE coverage ADD COLUMN long_again INTEGER NOT NULL DEFAULT 0;
ALTER TABLE coverage ADD COLUMN skipped INTEGER NOT NULL DEFAULT 0;
ALTER TABLE coverage ADD COLUMN skipped_at INTEGER NOT NULL DEFAULT 0;
`, `
CREATE TABLE sources (
	name TEXT PRIMARY KEY, last INTEGER NOT NULL, stands INTEGER NOT NULL, learnt INTEGER NOT NULL);
ALTER TABLE run_kinds ADD COLUMN skipped INTEGER NOT NULL DEFAULT 0;
`, `
ALTER TABLE entries ADD COLUMN "end" INTEGER NOT NULL DEFAULT 0;
ALTER TABLE entries ADD COLUMN stage TEXT NOT NULL DEFAULT '';
`, `
DROP TABLE sources;
CREATE TABLE source_hours (
	hour INTEGER NOT NULL, kind TEXT NOT NULL, source TEXT NOT NULL,
	PRIMARY KEY (hour, kind, source)) WITHOUT ROWID;
CREATE TABLE phones (name TEXT PRIMARY KEY);
ALTER TABLE run_kinds ADD COLUMN watches TEXT NOT NULL DEFAULT '';
ALTER TABLE run_kinds ADD COLUMN silent TEXT NOT NULL DEFAULT '';
`, `
ALTER TABLE coverage ADD COLUMN empty_from INTEGER NOT NULL DEFAULT 0;
ALTER TABLE coverage ADD COLUMN empty_to INTEGER NOT NULL DEFAULT 0;
ALTER TABLE coverage ADD COLUMN emptied INTEGER NOT NULL DEFAULT 0;
`, `
ALTER TABLE coverage ADD COLUMN far_in INTEGER NOT NULL DEFAULT 0;
`, `
ALTER TABLE coverage ADD COLUMN each INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run_kinds ADD COLUMN each INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run_kinds DROP COLUMN silent;
CREATE TABLE silent (kind TEXT NOT NULL, source TEXT NOT NULL, PRIMARY KEY (kind, source)) WITHOUT ROWID;
`, `
ALTER TABLE coverage DROP COLUMN each;
ALTER TABLE run_kinds DROP COLUMN each;
DROP TABLE silent;
CREATE TABLE missing_hours (kind TEXT NOT NULL, hour INTEGER NOT NULL, PRIMARY KEY (kind, hour)) WITHOUT ROWID;
`, `
DROP TABLE import_samples;
DROP TABLE import_hours;
`, `
CREATE TABLE places (seq INTEGER PRIMARY KEY, started INTEGER NOT NULL, proof TEXT NOT NULL);
INSERT INTO places (started, proof) SELECT started, first_proof FROM (
	SELECT seq, started, first_proof, away IS NOT lag(away) OVER (ORDER BY seq) AS moved FROM (
		SELECT seq, started, first_proof, iif(first_proof LIKE '%Z', '+00:00', substr(first_proof, -6)) AS away
		FROM runs WHERE first_proof != ''))
	WHERE moved ORDER BY seq;
`}

func (s *Store) migrate(ctx context.Context) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
			return err
		}
		if version > len(schema) {
			return errors.New("the database was written by a newer version")
		}
		for _, step := range schema[version:] {
			if _, err := tx.ExecContext(ctx, step); err != nil {
				return err
			}
		}
		return exec(ctx, tx, fmt.Sprintf(`PRAGMA user_version = %d`, len(schema)))
	})
}

func (s *Store) write(ctx context.Context, do func(*sql.Tx) error) error {
	// Asked for by itself, so that the wait for it ends with ctx.
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	// Begun with ctx, the COMMIT could be interrupted: an interrupt that lands as it finishes
	// stays on the connection, which is then closed, and what an import had attached with it.
	tx, err := conn.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return err
	}
	// Also for a do that panics: conn.Close would wait for ever for its transaction.
	defer func() { _ = tx.Rollback() }()
	if err := do(tx); err != nil {
		return err
	}
	// Nothing is committed for a caller who has left.
	if err := ctx.Err(); err != nil {
		return err
	}
	return tx.Commit()
}

// list reads every row, as the one connection can't serve a second query meanwhile.
func list[T any](ctx context.Context, tx *sql.Tx, scan func(scan func(...any) error) (T, error), query string, args ...any) ([]T, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var all []T
	for rows.Next() {
		one, err := scan(rows.Scan)
		if err != nil {
			return nil, err
		}
		all = append(all, one)
	}
	return all, rows.Err()
}

func exec(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	_, err := tx.ExecContext(ctx, query, args...)
	return err
}

func newID() string { return rand.Text() }

func toMicros(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMicro()
}

func fromMicros(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.UnixMicro(n).UTC()
}
