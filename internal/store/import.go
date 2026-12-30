package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/totals"
)

// batch is how many readings of an export go in at once, so that answers and
// syncs go on between them.
const batch = 5000

// daysAtOnce is how many days of hourly totals go in at once, for the same reason:
// each time costs a wait for the disk.
const daysAtOnce = 30

// longestReading is the most Health takes of a kind that is kept by the hour.
const longestReading = 4 * day

// ErrOlderExport says that all an export could fill is held as a later one had it.
var ErrOlderExport = errors.New("the copy already holds a newer export, so nothing of this one was used")

// Import takes in a Health export made at date. It replaces what the copy holds
// before date, but leaves what a sync read after it, and the kinds that a newer
// export filled. readings counts those of the kinds it filled.
func (s *Store) Import(ctx context.Context, date time.Time, read model.ReadFunc, hourly model.HourlyFunc) (readings int, err error) {
	if date.IsZero() {
		return 0, errors.New("the export has no date")
	}
	// Two clocks may differ by some minutes.
	if date.After(s.now().Add(time.Hour)) {
		return 0, errors.New("the export's date is ahead of the server's clock: check the date and time on the iPhone, then make a new export")
	}
	s.importing.Lock()
	defer s.importing.Unlock()
	var fill []kinds.Kind
	fills := map[string]bool{}
	if err := s.write(ctx, func(tx *sql.Tx) error {
		for _, k := range kinds.All {
			c, err := readCoverage(ctx, tx, k.Name)
			if err != nil {
				return err
			}
			if !c.exported.After(date) {
				fill, fills[k.Name] = append(fill, k), true
			}
		}
		return nil
	}); err != nil {
		return 0, err
	}
	if len(fill) == 0 {
		return 0, ErrOlderExport
	}
	// What the runs since then read would be overwritten, with nothing to tell it by.
	var forgotten bool
	if err := s.db.QueryRowContext(ctx, `SELECT coalesce(min(seq) > 1 AND min(started) > ?, 0) FROM runs`, toMicros(date)).Scan(&forgotten); err != nil {
		return 0, err
	}
	if forgotten {
		return 0, errors.New("the export was made too long ago to fit what syncs have read since: make a new one")
	}
	detach, err := s.attachWork(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, detach()) }()

	var held []model.Sample
	seen, known := evidence{}, map[string]model.Device{}
	skipped := map[string][]time.Time{}
	flush := func() error {
		err := s.write(ctx, func(tx *sql.Tx) error {
			for _, sample := range held {
				if err := exec(ctx, tx, `INSERT INTO work.samples VALUES (?, ?, ?, ?, ?, ?)`, sample.Kind,
					toMicros(sample.Start), toMicros(sample.End), sample.Value, sample.Text, sample.Source); err != nil {
					return err
				}
			}
			return nil
		})
		held = held[:0]
		return err
	}
	if err := read(func(sample model.Sample) error {
		if !fills[sample.Kind] {
			return nil
		}
		// No kind can be below zero, but Health takes it from any app.
		if sample.Value < 0 {
			skipped[sample.Kind] = append(skipped[sample.Kind], sample.Start)
			return nil
		}
		if k, _ := kinds.ByName(sample.Kind); k.Hourly {
			switch {
			case sample.Kind == "stand_minutes":
				known[sample.Source] = model.Watch
			case known[sample.Source] == 0 && (strings.HasPrefix(sample.Hardware, "iPhone") || strings.HasPrefix(sample.Hardware, "iPad")):
				known[sample.Source] = model.Phone
			}
			// Syncs go on from the export's date.
			if date.Sub(sample.Start) <= 2*askedAfter {
				seen.add(sample, s.zone)
			}
		}
		held = append(held, sample)
		readings++
		if len(held) < batch {
			return nil
		}
		return flush()
	}); err != nil {
		return 0, err
	}
	if err := flush(); err != nil {
		return 0, err
	}
	// Taking this for "Health holds nothing" would empty the copy.
	if readings == 0 {
		if len(fill) < len(kinds.All) {
			return 0, ErrOlderExport
		}
		return 0, errors.New("the export holds no readings")
	}
	if err := s.write(ctx, func(tx *sql.Tx) error {
		for name, is := range known {
			if is != model.Phone {
				continue
			}
			if err := exec(ctx, tx, `INSERT OR IGNORE INTO phones (name) VALUES (?)`, name); err != nil {
				return err
			}
		}
		return noteSources(ctx, tx, seen)
	}); err != nil {
		return 0, err
	}
	for _, k := range fill {
		if k.Hourly {
			if err := s.importHours(ctx, k.Name, hourly, known); err != nil {
				return 0, err
			}
		}
	}
	for _, k := range fill {
		if err := s.write(ctx, func(tx *sql.Tx) error { return swap(ctx, tx, k, date, skipped[k.Name]) }); err != nil {
			return 0, err
		}
	}
	return readings, nil
}

// attachWork gives an import its working tables. They are in a file of their own
// beside the upload, which backups leave out: in the database they would leave more
// free space behind than all the readings take, and SQLite never gives that back.
func (s *Store) attachWork(ctx context.Context) (detach func() error, err error) {
	if err := os.RemoveAll(s.work); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.work, 0o700); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `ATTACH ? AS work`, filepath.Join(s.work, "work.db")); err != nil {
		return nil, errors.Join(err, os.RemoveAll(s.work))
	}
	detach = func() error {
		_, err := s.db.ExecContext(context.WithoutCancel(ctx), `DETACH work`)
		return errors.Join(err, os.RemoveAll(s.work))
	}
	// Without a journal and waiting for the disk it was faster, but failed far more often
	// in a folder that Docker Desktop shares from a Mac.
	var script string
	for _, table := range []string{"samples", "hours"} {
		script += `CREATE TABLE work.` + table + ` (
			kind TEXT NOT NULL, start INTEGER NOT NULL, "end" INTEGER NOT NULL, value REAL NOT NULL,
			text TEXT NOT NULL, source TEXT NOT NULL);
			CREATE INDEX work.` + table + `_kind_start ON ` + table + ` (kind, start);`
	}
	if _, err := s.db.ExecContext(ctx, script); err != nil {
		return nil, errors.Join(err, detach())
	}
	return detach, nil
}

// importHours works out the hourly totals of one kind, a day at a time. A day is
// one of UTC, moved back to where an hour of the person's zone begins.
func (s *Store) importHours(ctx context.Context, kind string, hourly model.HourlyFunc, known map[string]model.Device) error {
	days := map[int64]bool{}
	err := s.write(ctx, func(tx *sql.Tx) error {
		spans, err := list(ctx, tx, func(scan func(...any) error) (span [2]int64, err error) {
			return span, scan(&span[0], &span[1])
		}, `SELECT DISTINCT start / ?1, (max(start, "end" - 1) + ?2) / ?1 FROM work.samples WHERE kind = ?3`,
			day.Microseconds(), time.Hour.Microseconds(), kind)
		for _, span := range spans {
			for d := span[0]; d <= span[1]; d++ {
				days[d] = true
			}
		}
		return err
	})
	if err != nil {
		return err
	}
	for some := range slices.Chunk(slices.Sorted(maps.Keys(days)), daysAtOnce) {
		err := s.write(ctx, func(tx *sql.Tx) error {
			for _, d := range some {
				if err := s.importDay(ctx, tx, kind, d, hourly, known); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) importDay(ctx context.Context, tx *sql.Tx, kind string, d int64, hourly model.HourlyFunc, known map[string]model.Device) error {
	midnight := time.UnixMicro(d * day.Microseconds()).In(s.zone)
	from, to := totals.HourOf(midnight), totals.HourOf(midnight.Add(day))
	touching, err := list(ctx, tx, scanSample, `SELECT kind, start, "end", value, text, source FROM work.samples
		WHERE kind = ? AND start >= ? AND start <= ? AND (start >= ? OR "end" > ?) ORDER BY start`,
		kind, toMicros(from.Add(-longestReading)), toMicros(to), toMicros(from), toMicros(from))
	if err != nil {
		return err
	}
	for i := range touching {
		touching[i].Start, touching[i].End = touching[i].Start.In(s.zone), touching[i].End.In(s.zone)
	}
	for _, hour := range hourly(touching, from, to, known) {
		if hour.Start.Before(from) || !hour.Start.Before(to) {
			continue
		}
		if err := exec(ctx, tx, `INSERT INTO work.hours VALUES (?, ?, ?, ?, ?, ?)`, kind,
			toMicros(hour.Start), toMicros(hour.End), hour.Value, hour.Text, hour.Source); err != nil {
			return err
		}
	}
	return nil
}

// unread gives the stretches before date that no run begun after it has read. Such
// a run knows its own at least as well as the export, late readings included.
func unread(ctx context.Context, tx *sql.Tx, kind string, date int64) (gaps [][2]int64, err error) {
	reads, err := list(ctx, tx, func(scan func(...any) error) (read [2]int64, err error) {
		return read, scan(&read[0], &read[1])
	}, `SELECT k.since, k.until FROM run_kinds k JOIN runs r ON r.seq = k.run
		WHERE k.kind = ?1 AND k.applied != 0 AND r.started > ?2 AND k.since < ?2 ORDER BY k.since`, kind, date)
	from := int64(math.MinInt64)
	for _, read := range append(reads, [2]int64{date, date}) {
		if read[0] > from {
			gaps = append(gaps, [2]int64{from, read[0]})
		}
		from = max(from, read[1])
	}
	return gaps, err
}

// moveImported puts a stretch of one kind of a working table among the readings. That
// may be years of them, so nothing may be gathered in memory: the order is the one
// the index has, and OR ROLLBACK does without the journal that could undo this
// statement alone, which temp_store would keep there.
func moveImported(table string) string {
	return `INSERT OR ROLLBACK INTO samples (kind, start, "end", value, text, source)
		SELECT kind, start, "end", value, text, source FROM ` + table + `
		WHERE kind = ? AND start >= ? AND start < ? ORDER BY start, rowid`
}

// swap puts the export's readings of one kind in place of the copy's.
func swap(ctx context.Context, tx *sql.Tx, k kinds.Kind, date time.Time, skipped []time.Time) error {
	c, err := readCoverage(ctx, tx, k.Name)
	if err != nil {
		return err
	}
	gaps, err := unread(ctx, tx, k.Name, toMicros(date))
	if err != nil {
		return err
	}
	table := "work.samples"
	if k.Hourly {
		table = "work.hours"
	}
	for _, gap := range gaps {
		if _, err := clearStretch(ctx, tx, k.Name, gap[0], gap[1], nil); err != nil {
			return err
		}
		if err := exec(ctx, tx, moveImported(table), k.Name, gap[0], gap[1]); err != nil {
			return err
		}
	}
	if c.leftOut() && date.After(c.exported) {
		var holds bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+table+` WHERE kind = ?)`, k.Name).Scan(&holds); err != nil {
			return err
		}
		if holds {
			c.stops = 0
		}
	}
	// Entries the phone got after the export was made are not in it. Of one from just
	// before nobody can tell, which matters only where an hour's total may hold it.
	handed, err := queryEntries(ctx, tx, `WHERE handed > ? AND at < ?`, toMicros(date.Add(-checkAfter)), toMicros(date))
	if err != nil {
		return err
	}
	again := date
	for _, e := range handed {
		at := toMicros(e.At)
		filled := slices.ContainsFunc(gaps, func(gap [2]int64) bool { return at >= gap[0] && at < gap[1] })
		if !filled || !e.inHealth() {
			continue
		}
		for _, reading := range e.readings() {
			switch {
			case reading.Kind != k.Name:
			case k.Hourly && e.Handed.Before(date):
				// Syncs read some days back at no great cost.
				if date.Sub(e.At) <= checkedReach {
					again = earlier(again, e.At)
				}
			default:
				if err := putIn(ctx, tx, reading); err != nil {
					return err
				}
			}
		}
	}
	if !c.delivered || c.knownFrom.After(date) {
		// Syncs read none, or began later: the time between is still to be read.
		c.coveredTo, c.lateTo = time.Time{}, time.Time{}
	}
	// What had been read later than the export would have it came from runs begun
	// after its date, so it is still there.
	c.coveredTo, c.lateTo = later(c.coveredTo, date), earlier(again, later(c.lateTo, date.Add(-lateBy)))
	c.knownFrom, c.exported = time.Time{}, date
	c.skip(time.Time{}, date, skipped)
	return writeCoverage(ctx, tx, k.Name, c)
}
