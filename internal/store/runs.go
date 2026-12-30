package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/totals"
)

const (
	day = 24 * time.Hour
	// A look back, once every deepEvery, picks up late readings and deletions: up
	// to deepLook back where one window holds that.
	deepLook  = 3 * day
	deepEvery = 20 * time.Hour
	// lateBy is how long after its time a reading may reach Health and still be
	// sure to be read, however long no sync ran. With deepEvery it has to stay
	// under the 3 days of the shortest usual window, or a look back moves nothing on.
	lateBy = 42 * time.Hour
	// What is read of a kind after a sync stopped at it. With a sync a day it has to
	// be more than one, or a phone that gets through no more falls ever further behind.
	windowAfterStop = 36 * time.Hour
	// How old an entry still being checked may be to widen what is read.
	checkedReach = 3 * day
	// sumsReach is how far energy may stay behind the steps, as where its reading was
	// switched off. What is older is not read any more.
	sumsReach = 60 * day
	// keepRuns is how many runs stay, half a year of ten a day. Of the older ones
	// only an export made before them would still need to know.
	keepRuns = 2000
	// What a hand-out needs to reach Health before its absence means anything.
	checkAfter = 3 * time.Minute
)

// Run is what a sync is told at its start.
type Run struct {
	ID string
	// Entries is how many entries the run is promised.
	Entries int
	// Ask holds the kinds to read.
	Ask map[string]Window
}

// Window is what the phone is to read of a kind. Its filter takes whole days of
// its own zone: it begins with the day From is in, and ends before the day To is
// in, so that it reads at least what the run replaces.
type Window struct {
	From, To time.Time
	// Watches names the sources to read on their own, of a kind read as hourly sums.
	Watches []string
}

// ErrNotAsked says the run was not to read that kind.
var ErrNotAsked = errors.New("the sync was not asked for this kind")

type coverage struct {
	coveredTo, knownFrom, emptySince time.Time
	// All before lateTo was read at least lateBy after its time.
	lateTo time.Time
	// exported is when the newest export taken in was made.
	exported  time.Time
	delivered bool
	lastRun   int64
	refused   string
	// said is the person's word that Health holds the kind.
	said bool
	// stops counts the runs that stopped at the kind since it last came through,
	// and rests says that the next run leaves it out.
	stops int
	rests bool
	// longStops counts the runs that stopped at a window of more than
	// windowAfterStop, the last being tooLong, since a look back came through.
	// Before longAgain only shorter ones are asked for.
	longStops int
	tooLong   time.Duration
	longAgain time.Time
	// skipped counts the readings left out as unusable where any were met last, and
	// skippedAt is the time of the newest.
	skipped   int
	skippedAt time.Time
	// From emptyFrom to before emptyTo two reads in a row found nothing, and
	// emptied says that the copy lost readings to that.
	emptyFrom, emptyTo time.Time
	emptied            bool
	// farIn is the week in which it was last read as far back as syncs look, below
	// zero where that came empty and nothing has come since.
	farIn int64
}

// believe notes a stretch that is taken to be empty.
func (c *coverage) believe(since, until time.Time, emptied bool) {
	if c.emptyFrom.IsZero() {
		c.emptyFrom = since
	}
	c.emptyFrom, c.emptyTo, c.emptied = earlier(c.emptyFrom, since), later(c.emptyTo, until), c.emptied || emptied
}

// doubtEmpty has a stretch that was taken to be empty read again, now that readings
// come: one of them lies in it, so the phone had kept them back, or the copy lost
// some to it. Else the kind had none then, as with a Watch that nobody wore.
func (c *coverage) doubtEmpty(rows []model.Sample) {
	if c.emptied || slices.ContainsFunc(rows, func(r model.Sample) bool { return !r.Start.Before(c.emptyFrom) && r.Start.Before(c.emptyTo) }) {
		c.lateTo = earlier(c.lateTo, c.emptyFrom)
	}
	c.emptyFrom, c.emptyTo, c.emptied = time.Time{}, time.Time{}, false
}

// skip notes which readings from since to before until were left out as unusable.
func (c *coverage) skip(since, until time.Time, dates []time.Time) {
	if !c.skippedAt.Before(since) && c.skippedAt.Before(until) {
		c.skipped, c.skippedAt = 0, time.Time{}
	}
	dates = slices.DeleteFunc(slices.Clone(dates), func(t time.Time) bool { return t.Before(since) || !t.Before(until) })
	if len(dates) > 0 {
		c.skipped, c.skippedAt = len(dates), slices.MaxFunc(dates, time.Time.Compare)
	}
}

// longWait is how many days pass before a long window is tried again, by how many
// in a row stopped. A stop can have any cause, so the first waits for nothing; a
// phone that never gets through one is stopped by it once a month.
var longWait = [...]int{0, 0, 2, 8, 32}

// most is the longest window to ask for, where window is the kind's own.
func (c coverage) most(now time.Time, window time.Duration) time.Duration {
	waits := now.Before(c.longAgain)
	switch {
	case c.stops > 0, waits && c.tooLong <= deepLook:
		return windowAfterStop
	case !waits:
		return window
	}
	return deepLook
}

// leftOut says no run asks for the kind until something shows that Health holds it.
func (c coverage) leftOut() bool { return c.stops > 1 }

func readCoverage(ctx context.Context, tx *sql.Tx, kind string) (c coverage, err error) {
	var covered, known, late, exported, empty, again, skipped, emptyFrom, emptyTo int64
	err = tx.QueryRowContext(ctx, `SELECT covered_to, known_from, delivered, late_to, last_run, exported, empty_since, refused, said, stops, rests, too_long, long_stops, long_again, skipped, skipped_at, empty_from, empty_to, emptied, far_in
		FROM coverage WHERE kind = ?`, kind).Scan(&covered, &known, &c.delivered, &late, &c.lastRun, &exported, &empty, &c.refused, &c.said, &c.stops, &c.rests, &c.tooLong, &c.longStops, &again, &c.skipped, &skipped, &emptyFrom, &emptyTo, &c.emptied, &c.farIn)
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	c.coveredTo, c.knownFrom, c.lateTo, c.emptySince = fromMicros(covered), fromMicros(known), fromMicros(late), fromMicros(empty)
	c.exported, c.longAgain, c.skippedAt = fromMicros(exported), fromMicros(again), fromMicros(skipped)
	c.emptyFrom, c.emptyTo = fromMicros(emptyFrom), fromMicros(emptyTo)
	return c, err
}

func writeCoverage(ctx context.Context, tx *sql.Tx, kind string, c coverage) error {
	return exec(ctx, tx, `INSERT OR REPLACE INTO coverage
		(kind, covered_to, known_from, delivered, late_to, last_run, exported, empty_since, refused, said, stops, rests, too_long, long_stops, long_again, skipped, skipped_at, empty_from, empty_to, emptied, far_in)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		kind, toMicros(c.coveredTo), toMicros(c.knownFrom), c.delivered, toMicros(c.lateTo), c.lastRun, toMicros(c.exported), toMicros(c.emptySince), c.refused, c.said, c.stops, c.rests, c.tooLong, c.longStops, toMicros(c.longAgain), c.skipped, toMicros(c.skippedAt), toMicros(c.emptyFrom), toMicros(c.emptyTo), c.emptied, c.farIn)
}

// StartRun opens a sync. proof is the start of the newest steps reading, empty
// where the phone could read none: it is then locked, and asked for nothing. An
// entry of a kind in off is not promised.
func (s *Store) StartRun(ctx context.Context, proof string, off ...string) (Run, error) {
	run := Run{ID: newID(), Ask: map[string]Window{}}
	err := s.write(ctx, func(tx *sql.Tx) error {
		now := s.now()
		if err := judgeLast(ctx, tx); err != nil {
			return err
		}
		if proof != "" {
			var held bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM entries
				WHERE done = 0 AND run = (SELECT id FROM runs ORDER BY seq DESC LIMIT 1))`).Scan(&held)
			if err != nil {
				return err
			}
			if !held {
				waiting, err := waitingEntries(ctx, tx, off)
				if err != nil {
					return err
				}
				run.Entries = len(waiting)
			}
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO runs (id, started, first_proof, promised) VALUES (?, ?, ?, ?)`,
			run.ID, toMicros(now), proof, run.Entries)
		if err != nil {
			return err
		}
		seq, err := result.LastInsertId()
		if err != nil {
			return err
		}
		if err := exec(ctx, tx, `DELETE FROM runs WHERE seq <= ?`, seq-keepRuns); err != nil || proof == "" {
			return err
		}
		if err := s.notePlace(ctx, tx, now, proof); err != nil {
			return err
		}
		var worn int64
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(late_to), 0) FROM coverage WHERE kind IN ('steps', 'walking_running_distance')`).Scan(&worn); err != nil {
			return err
		}
		// Energy is read from here at the earliest, by what sources did up to askedAfter before.
		sumsFrom := totals.HourOf(fromMicros(worn).In(s.zone).Add(-sumsReach))
		if err := exec(ctx, tx, `DELETE FROM source_hours WHERE hour < ?`, sumsFrom.Add(-askedAfter-deepLook).UnixMicro()); err != nil {
			return err
		}
		entries, err := queryEntries(ctx, tx, `WHERE handed != 0 AND done = 0 AND look = '' AND settled = ''`)
		if err != nil {
			return err
		}
		var sourcesKnown bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM source_hours)`).Scan(&sourcesKnown); err != nil {
			return err
		}
		// wornTo is how far the run reads what every Watch writes, before it reads sums.
		var wornTo time.Time
		for place, k := range kinds.All {
			c, err := readCoverage(ctx, tx, k.Name)
			if err != nil {
				return err
			}
			asked, err := s.readsAgain(ctx, tx, k, c)
			if err != nil {
				return err
			}
			if !asked {
				continue
			}
			if c.rests {
				c.rests = false
				if err := writeCoverage(ctx, tx, k.Name, c); err != nil {
					return err
				}
				continue
			}
			if k.ByHour && !c.coveredTo.IsZero() && c.lateTo.Before(sumsFrom) {
				c.lateTo = sumsFrom
				if c.coveredTo.Before(sumsFrom) {
					c.coveredTo, c.knownFrom = sumsFrom, sumsFrom
				}
				if err := writeCoverage(ctx, tx, k.Name, c); err != nil {
					return err
				}
			}
			since, until := s.stretch(now, k, c, entries)
			if k.ByHour {
				// Sums do not show that a Watch is in them, so none are read further than what
				// does. The next run reads on from here, however late it comes.
				if until = earlier(until, wornTo); !sourcesKnown || !until.After(since) {
					c.begin(runKind{since: since})
					if err := writeCoverage(ctx, tx, k.Name, c); err != nil {
						return err
					}
					continue
				}
			}
			if _, steps := run.Ask["steps"]; k.Name == "steps" || !steps && c.delivered && k.Name == "walking_running_distance" {
				wornTo = until
			}
			if far := totals.HourOf(now.In(s.zone).Add(-k.LookBack)); c.farIn != 0 && max(c.farIn, -c.farIn) != farWeek(k.Name, now) &&
				until.Equal(now) && now.Sub(far) <= c.most(now, k.Window) {
				since = earlier(since, far)
			}
			w := Window{From: since, To: until.Add(longestDay)}
			switch {
			case k.ByHour:
				sources, err := readSources(ctx, tx, since)
				if err != nil {
					return err
				}
				w.Watches = watchNames(sources)
			case k.Hourly:
				// What began before the first hour can run into it.
				w.From = since.Add(-time.Hour)
			}
			run.Ask[k.Name] = w
			if err := exec(ctx, tx, `INSERT INTO run_kinds (run, kind, place, since, until, watches) VALUES (?, ?, ?, ?, ?, ?)`,
				seq, k.Name, place, toMicros(since), toMicros(until), strings.Join(w.Watches, "\n")); err != nil {
				return err
			}
		}
		return nil
	})
	return run, err
}

// farWeek counts the weeks of a kind, in each of which it is once read as far back
// as syncs look. They begin on a day of its own, as a month of all is much to read.
func farWeek(kind string, t time.Time) int64 {
	place := slices.IndexFunc(kinds.All, func(k kinds.Kind) bool { return k.Name == kind })
	return (t.Unix()/int64(day/time.Second) + int64(place)) / 7
}

// longestDay is one on which the clocks go back: a day of 24 hours further is
// then still the same one, which the phone would leave out.
const longestDay = 25 * time.Hour

// stretch works out what a run reads of a kind: all from since to before until.
// Every one that comes through moves on what is covered, or what was read late
// enough, or both, whatever the length of the window.
func (s *Store) stretch(now time.Time, k kinds.Kind, c coverage, checked []entry) (since, until time.Time) {
	most := c.most(now, k.Window)
	hourOf := func(t time.Time) time.Time { return totals.HourOf(t.In(s.zone)) }
	// The first hour of the last days a look back reads, if one window reaches now from it.
	first := hourOf(now.Add(-deepLook))
	if now.Sub(first) > most {
		first = first.Add(time.Hour)
	}
	if c.coveredTo.IsZero() {
		c.coveredTo, c.lateTo = first, first
	}
	since = later(c.coveredTo.Add(-k.Recent), c.lateTo)
	if most == windowAfterStop {
		// It has to reach past what is covered; the look back reads the rest.
		since = later(since, c.coveredTo.Add(-most/2))
	}
	stopped := c.stops > 0
	for _, e := range checked {
		if !stopped && lookedUpAs(e.Kind, k.Name) && now.Sub(e.At) <= checkedReach {
			since = earlier(since, e.At)
		}
	}
	look := !stopped && now.Sub(c.lateTo) >= lateBy+deepEvery
	if look {
		// This is what a long time without a sync must not leave behind, so it is
		// read first, even if the window then ends before now.
		since = earlier(since, c.lateTo)
	}
	since = hourOf(since)
	if now.Sub(since) > most {
		return since, hourOf(since.Add(most))
	}
	if look {
		since = earlier(since, first)
	}
	return since, now
}

// entryKind is the kind of the entries that bring a reading of kind.
func entryKind(kind string) string {
	if kind == "systolic" || kind == "diastolic" {
		return kinds.BloodPressure
	}
	return kind
}

// known says whether Health is known to hold a reading of the kind: a Find of
// one that it does not hold stops the Shortcut. Of steps the first proof is one.
func known(ctx context.Context, tx *sql.Tx, kind string, c coverage) (is bool, err error) {
	if kind == "steps" || c.delivered || c.said {
		return true, nil
	}
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM samples WHERE kind = ?)
		OR EXISTS (SELECT 1 FROM entries WHERE kind = ? AND handed != 0 AND (done = 1 OR look = ? OR settled = ?))`,
		kind, entryKind(kind), model.LookFound, model.SettledArrived).Scan(&is)
	if err != nil || is || !slices.Contains([]string{"stand_minutes", "exercise_minutes", "resting_energy"}, kind) {
		return is, err
	}
	// A Watch writes these. It is one if it is called so and has energy all day long:
	// an app has that of its workouts.
	err = tx.QueryRowContext(ctx, `SELECT count(*) >= 3 FROM (SELECT 1 FROM source_hours
		WHERE kind = 'active_energy' AND source LIKE '%watch%'
		GROUP BY source, hour / ? HAVING count(*) >= 8)`, day.Microseconds()).Scan(&is)
	return is, err
}

// readsAgain says whether runs still ask for the kind.
func (s *Store) readsAgain(ctx context.Context, tx *sql.Tx, k kinds.Kind, c coverage) (bool, error) {
	if s.offRead[k.Name] || c.leftOut() {
		return false, nil
	}
	return known(ctx, tx, k.Name, c)
}

// InHealth takes the person's word that Health holds a kind, so that the next
// run asks for it, whatever stopped at it before.
func (s *Store) InHealth(ctx context.Context, kind string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		c, err := readCoverage(ctx, tx, kind)
		if err != nil {
			return err
		}
		c.said, c.stops, c.rests = true, 0, false
		return writeCoverage(ctx, tx, kind, c)
	})
}

// bringBack has runs ask again for what they left out, now that an entry of it
// has reached Health.
func bringBack(ctx context.Context, tx *sql.Tx, e entry) error {
	for _, reading := range e.readings() {
		c, err := readCoverage(ctx, tx, reading.Kind)
		if err != nil {
			return err
		}
		if !c.leftOut() {
			continue
		}
		c.stops = 0
		if err := writeCoverage(ctx, tx, reading.Kind, c); err != nil {
			return err
		}
	}
	return nil
}

// judgeLast marks the kind at which the run before this one stopped. Each run is
// the one before only once.
func judgeLast(ctx context.Context, tx *sql.Tx) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM runs ORDER BY seq DESC LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	r, err := readRun(ctx, tx, id)
	if err != nil || !r.ended.IsZero() {
		return err
	}
	kind, err := stoppedAt(ctx, tx, r)
	if err != nil || kind == "" {
		return err
	}
	c, err := readCoverage(ctx, tx, kind)
	if err != nil {
		return err
	}
	// Every run shows that Health holds steps, so they are never left out for good:
	// where syncs keep stopping at them, every other one goes without.
	if c.stops == 0 || kind != "steps" {
		c.stops++
	}
	c.rests = c.stops == 1
	rk, err := readRunKind(ctx, tx, r.seq, kind)
	if err != nil {
		return err
	}
	if long := rk.until.Sub(rk.since); long > windowAfterStop {
		c.tooLong = long
		c.longStops++
		c.longAgain = r.started.AddDate(0, 0, longWait[min(c.longStops, len(longWait)-1)])
	}
	return writeCoverage(ctx, tx, kind, c)
}

// stoppedAt gives the kind at which a run that has not ended stopped: the one
// asked right after the last that came through. It is empty where the run was
// still at its entries, or had read all.
func stoppedAt(ctx context.Context, tx *sql.Tx, r run) (kind string, err error) {
	if r.calls <= r.promised {
		return "", nil
	}
	err = tx.QueryRowContext(ctx, `SELECT kind FROM run_kinds WHERE run = ?1
		AND place > (SELECT coalesce(max(place), -1) FROM run_kinds WHERE run = ?1 AND came = 1)
		ORDER BY place LIMIT 1`, r.seq).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return kind, err
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// lookedUpAs says whether an entry of the kind entry is looked for among the
// readings of kind. A blood pressure is looked up by its upper value.
func lookedUpAs(entry, kind string) bool {
	return entry == kind || entry == kinds.BloodPressure && kind == "systolic"
}

type run struct {
	seq             int64
	id, firstProof  string
	started, ended  time.Time
	promised, calls int
}

func readRun(ctx context.Context, tx *sql.Tx, id string) (run, error) {
	r := run{id: id}
	var started, ended int64
	err := tx.QueryRowContext(ctx, `SELECT seq, started, first_proof, promised, calls, ended FROM runs WHERE id = ?`, id).
		Scan(&r.seq, &started, &r.firstProof, &r.promised, &r.calls, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return r, model.ErrNotFound
	}
	r.started, r.ended = fromMicros(started), fromMicros(ended)
	return r, err
}

type runKind struct {
	// The run reads all from since to before until.
	since, until   time.Time
	applied, empty bool
	// skipped says that an empty one held readings, all of them left out.
	skipped bool
	// watches is as in Window.
	watches []string
}

func readRunKind(ctx context.Context, tx *sql.Tx, seq int64, kind string) (runKind, error) {
	var k runKind
	var since, until int64
	var watches string
	err := tx.QueryRowContext(ctx, `SELECT since, until, applied != 0, empty, skipped, watches FROM run_kinds WHERE run = ? AND kind = ?`, seq, kind).
		Scan(&since, &until, &k.applied, &k.empty, &k.skipped, &watches)
	if errors.Is(err, sql.ErrNoRows) {
		return k, ErrNotAsked
	}
	k.since, k.until = fromMicros(since), fromMicros(until)
	if watches != "" {
		k.watches = strings.Split(watches, "\n")
	}
	return k, err
}

// arrived notes that the phone sent a kind, whatever it sent: the Shortcut did
// not stop at it. An empty one clears no stops, as a locked phone sends that too.
func arrived(ctx context.Context, tx *sql.Tx, r run, kind string, empty bool) (rk runKind, c coverage, err error) {
	if rk, err = readRunKind(ctx, tx, r.seq, kind); err != nil {
		return rk, c, err
	}
	if err = exec(ctx, tx, `UPDATE run_kinds SET came = 1 WHERE run = ? AND kind = ?`, r.seq, kind); err != nil {
		return rk, c, err
	}
	if c, err = readCoverage(ctx, tx, kind); err != nil {
		return rk, c, err
	}
	if k, _ := kinds.ByName(kind); c.farIn == 0 || rk.until.Sub(rk.since) >= k.LookBack {
		c.farIn = farWeek(kind, r.started)
		if empty {
			c.farIn = -c.farIn
		}
	} else if !empty && c.farIn < 0 {
		// The phone may have been locked at that look, so the next run looks again.
		c.farIn = 1
	}
	if empty {
		return rk, c, writeCoverage(ctx, tx, kind, c)
	}
	c.stops, c.rests = 0, false
	if rk.until.Sub(rk.since) >= lateBy+deepEvery && !r.started.Before(c.longAgain) {
		c.longStops, c.tooLong, c.longAgain = 0, 0, time.Time{}
	}
	return rk, c, writeCoverage(ctx, tx, kind, c)
}

// begin notes where a kind that was never covered is known from. Runs go on from
// there, even while they get none, or the first readings could be passed over.
func (c *coverage) begin(rk runKind) {
	if c.coveredTo.IsZero() {
		c.knownFrom, c.coveredTo, c.lateTo = rk.since, rk.since, rk.since
	}
}

// advance moves what is covered on to the end of a stretch that was read by a run
// begun at started. An export may have moved it back since the run began; the
// hole between stays to be read.
func (c *coverage) advance(since, until, started time.Time) {
	if !since.After(c.lateTo) {
		c.lateTo = later(c.lateTo, earlier(until, started.Add(-lateBy)))
	}
	if !since.After(c.coveredTo) {
		c.coveredTo = later(c.coveredTo, until)
	}
	if !until.Before(c.knownFrom) {
		c.knownFrom = earlier(c.knownFrom, since)
	}
}

// Next takes the run's word that it logged the entry done, and hands out one
// more entry, of no kind in off, while the run is promised one. An entry without
// an ID means none.
func (s *Store) Next(ctx context.Context, runID, done string, off ...string) (model.Entry, error) {
	var next model.Entry
	err := s.write(ctx, func(tx *sql.Tx) error {
		r, err := readRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		if done != "" {
			if err := markDone(ctx, tx, r, done); err != nil {
				return err
			}
		}
		// Calls are counted, not entries: the call after the last promised one only reports.
		if err := exec(ctx, tx, `UPDATE runs SET calls = calls + 1 WHERE seq = ?`, r.seq); err != nil {
			return err
		}
		if r.calls >= r.promised {
			return nil
		}
		waiting, err := waitingEntries(ctx, tx, off)
		if err != nil || len(waiting) == 0 {
			return err
		}
		next = waiting[0].Entry
		next.Handed, next.Run = s.now().UTC().Truncate(time.Microsecond), r.id
		return exec(ctx, tx, `UPDATE entries SET handed = ?, run = ? WHERE id = ?`, toMicros(next.Handed), r.id, next.ID)
	})
	if err != nil {
		return model.Entry{}, err
	}
	return next, nil
}

// waitingEntries gives what may be handed out, the oldest first.
func waitingEntries(ctx context.Context, tx *sql.Tx, off []string) ([]entry, error) {
	all, err := queryEntries(ctx, tx, `WHERE handed = 0 AND cancelled = 0 ORDER BY made, rowid`)
	return slices.DeleteFunc(all, func(e entry) bool { return slices.Contains(off, e.Kind) }), err
}

// markDone takes the word of the run the entry was handed to, and of no other.
func markDone(ctx context.Context, tx *sql.Tx, r run, id string) error {
	entries, err := queryEntries(ctx, tx, `WHERE id = ? AND run = ?`, id, r.id)
	if err != nil || len(entries) == 0 {
		return err
	}
	e := entries[0]
	if err := exec(ctx, tx, `UPDATE entries SET done = 1 WHERE id = ?`, id); err != nil {
		return err
	}
	if !e.Done {
		if err := bringBack(ctx, tx, e); err != nil {
			return err
		}
	}
	if e.Look == model.LookNotFound {
		return nil
	}
	// A later run replaces it with what it reads. An hour's total may hold it
	// already, so there it goes in only where no run has read that hour since the
	// hand-out or reads it again; else a later run is to read it.
	for _, reading := range e.readings() {
		k, err := readRunKind(ctx, tx, r.seq, reading.Kind)
		if err != nil && !errors.Is(err, ErrNotAsked) {
			return err
		}
		asked := err == nil
		c, err := readCoverage(ctx, tx, reading.Kind)
		if err != nil {
			return err
		}
		row, _ := kinds.ByName(reading.Kind)
		if row.Hourly {
			var read bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM run_kinds WHERE kind = ? AND applied > ? AND since <= ? AND until > ?)`,
				reading.Kind, toMicros(e.Handed), toMicros(reading.Start), toMicros(reading.Start)).Scan(&read); err != nil {
				return err
			}
			if read {
				c.lateTo = earlier(c.lateTo, reading.Start)
				if err := writeCoverage(ctx, tx, reading.Kind, c); err != nil {
					return err
				}
				continue
			}
		}
		if !row.Hourly || !asked || reading.Start.Before(k.since) || c.coveredTo.IsZero() {
			if err := putIn(ctx, tx, reading); err != nil {
				return err
			}
		}
	}
	return nil
}

// Apply replaces the run's stretch of a kind with what the phone read of it.
// skipped dates the readings among them that are of no use and so not in rows.
func (s *Store) Apply(ctx context.Context, runID, kind string, rows []model.Sample, skipped ...time.Time) error {
	if len(rows) == 0 {
		return s.Empty(ctx, runID, kind, skipped...)
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		r, err := readRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		return s.apply(ctx, tx, r, kind, rows, nil, skipped)
	})
}

// apply is Apply with left, the hours that are not to be taken as they came.
func (s *Store) apply(ctx context.Context, tx *sql.Tx, r run, kind string, rows, left []model.Sample, skipped []time.Time) error {
	rk, c, err := arrived(ctx, tx, r, kind, false)
	if err != nil {
		return err
	}
	if r.seq >= c.lastRun {
		if _, err := clearStretch(ctx, tx, kind, toMicros(rk.since), toMicros(rk.until), left); err != nil {
			return err
		}
		for _, row := range rows {
			if row.Start.Before(rk.since) || !row.Start.Before(rk.until) {
				continue
			}
			row.Kind = kind
			if err := insertSample(ctx, tx, row); err != nil {
				return err
			}
		}
		for _, hour := range left {
			if err := exec(ctx, tx, `INSERT OR IGNORE INTO missing_hours SELECT ?1, ?2
				WHERE NOT EXISTS (SELECT 1 FROM samples WHERE kind = ?1 AND start = ?2)`, kind, toMicros(hour.Start)); err != nil {
				return err
			}
		}
		c.begin(rk)
		c.advance(rk.since, rk.until, r.started)
		c.doubtEmpty(slices.Concat(rows, left))
		c.skip(rk.since, rk.until, skipped)
		c.delivered, c.lastRun, c.refused, c.emptySince = true, r.seq, "", time.Time{}
		if err := writeCoverage(ctx, tx, kind, c); err != nil {
			return err
		}
		if err := exec(ctx, tx, `UPDATE run_kinds SET applied = ?, empty = 0 WHERE run = ? AND kind = ?`, toMicros(s.now()), r.seq, kind); err != nil {
			return err
		}
	}
	return lookFor(ctx, tx, r, kind, rk, rows)
}

// lookFor sets what a run's readings show of the entries of a kind.
func lookFor(ctx context.Context, tx *sql.Tx, r run, kind string, rk runKind, rows []model.Sample) error {
	if k, ok := kinds.ByName(kind); !ok || k.Hourly {
		return nil
	}
	// The phone sends whole days, so some hours from before the stretch too. Of an
	// older entry these readings say nothing new.
	all, err := queryEntries(ctx, tx, `WHERE handed != 0 AND (look = '' OR at >= ?) ORDER BY handed, rowid`, toMicros(rk.since.Add(-2*day)))
	if err != nil {
		return err
	}
	entries := slices.DeleteFunc(all, func(e entry) bool { return !lookedUpAs(e.Kind, kind) })
	// A reading vouches for one entry: first for one it has vouched for before,
	// and last for one the person has given up on.
	slices.SortStableFunc(entries, func(a, b entry) int { return claim(a) - claim(b) })
	used := make([]bool, len(rows))
	for _, e := range entries {
		reading := e.readings()[0]
		i := slices.IndexFunc(rows, func(row model.Sample) bool { return same(row, reading) })
		for i >= 0 && used[i] {
			j := slices.IndexFunc(rows[i+1:], func(row model.Sample) bool { return same(row, reading) })
			if j < 0 {
				i = -1
			} else {
				i += 1 + j
			}
		}
		look := e.Look
		switch {
		case i >= 0:
			used[i] = true
			look = model.LookFound
		case e.Look == model.LookFound, r.started.Sub(e.Handed) <= checkAfter:
		// A later run reads the entry's time.
		case !e.At.Before(rk.until):
		case !e.At.Before(rk.since):
			look = model.LookNotFound
		case e.Look == model.LookNone:
			look = model.LookCannotTell
		}
		if look == e.Look {
			continue
		}
		if err := exec(ctx, tx, `UPDATE entries SET look = ? WHERE id = ?`, look, e.ID); err != nil {
			return err
		}
		if look == model.LookFound {
			if err := bringBack(ctx, tx, e); err != nil {
				return err
			}
			// Both values of a blood pressure, where this read did not bring them.
			for _, reading := range e.readings() {
				if reading.Start.Before(rk.since) || !reading.Start.Before(rk.until) {
					if err := putIn(ctx, tx, reading); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func claim(e entry) int {
	switch {
	case e.Look == model.LookFound || e.Settled == model.SettledArrived:
		return 0
	case e.Settled != "":
		return 3
	case e.Done:
		return 1
	}
	return 2
}

// Empty notes that the run read a kind and got nothing. What that means is
// decided when the run ends.
func (s *Store) Empty(ctx context.Context, runID, kind string, skipped ...time.Time) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		r, err := readRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		rk, c, err := arrived(ctx, tx, r, kind, true)
		if err != nil || rk.applied || r.seq < c.lastRun {
			return err
		}
		c.refused = ""
		if len(skipped) > 0 {
			c.skip(rk.since, rk.until, skipped)
		}
		if err := writeCoverage(ctx, tx, kind, c); err != nil {
			return err
		}
		return exec(ctx, tx, `UPDATE run_kinds SET empty = 1, skipped = ? WHERE run = ? AND kind = ?`, len(skipped) > 0, r.seq, kind)
	})
}

// cannotTell gives up on the entries the run cannot look up.
func cannotTell(ctx context.Context, tx *sql.Tx, r run, blind func(entry) (bool, error)) error {
	entries, err := queryEntries(ctx, tx, `WHERE handed != 0 AND handed < ? AND look = ''`, toMicros(r.started.Add(-checkAfter)))
	if err != nil {
		return err
	}
	for _, e := range entries {
		no, err := blind(e)
		if err != nil {
			return err
		}
		if !no {
			continue
		}
		if err := exec(ctx, tx, `UPDATE entries SET look = ? WHERE id = ?`, model.LookCannotTell, e.ID); err != nil {
			return err
		}
	}
	return nil
}

// Refuse notes why a kind the run sent was not taken; the copy stays as it was.
func (s *Store) Refuse(ctx context.Context, runID, kind, reason string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		r, err := readRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		rk, c, err := arrived(ctx, tx, r, kind, false)
		if err != nil || r.seq < c.lastRun {
			return err
		}
		c.begin(rk)
		c.refused = reason
		return writeCoverage(ctx, tx, kind, c)
	})
}

// EndRun closes a sync. proof is the start of the newest steps reading as the
// phone read it again after everything else.
func (s *Store) EndRun(ctx context.Context, runID, proof string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		r, err := readRun(ctx, tx, runID)
		if err != nil || !r.ended.IsZero() {
			return err
		}
		// Without steps on both sides of the reads, the phone may have been locked.
		proven := r.firstProof != "" && proof != ""
		if err := exec(ctx, tx, `UPDATE runs SET ended = ?, proven = ? WHERE seq = ?`, toMicros(s.now()), proven, r.seq); err != nil {
			return err
		}
		if proven {
			if err := emptyStretches(ctx, tx, r); err != nil {
				return err
			}
		}
		return cannotTell(ctx, tx, r, func(e entry) (bool, error) {
			kind := e.Kind
			if kind == kinds.BloodPressure {
				kind = "systolic"
			}
			k, _ := kinds.ByName(kind)
			if k.Hourly {
				return true, nil
			}
			if !proven {
				return false, nil
			}
			c, err := readCoverage(ctx, tx, kind)
			if err != nil {
				return false, err
			}
			rk, err := readRunKind(ctx, tx, r.seq, kind)
			if errors.Is(err, ErrNotAsked) {
				again, err := s.readsAgain(ctx, tx, k, c)
				return !again, err
			}
			return !c.delivered && e.At.Before(rk.until), err
		})
	})
}

func emptyStretches(ctx context.Context, tx *sql.Tx, r run) error {
	empty, err := list(ctx, tx, func(scan func(...any) error) (kind string, err error) {
		return kind, scan(&kind)
	}, `SELECT kind FROM run_kinds WHERE run = ? AND empty = 1 AND applied = 0`, r.seq)
	if err != nil {
		return err
	}
	for _, kind := range empty {
		rk, err := readRunKind(ctx, tx, r.seq, kind)
		if err != nil {
			return err
		}
		c, err := readCoverage(ctx, tx, kind)
		if err != nil {
			return err
		}
		if c.stops > 0 {
			c.stops, c.rests = 0, false
			if err := writeCoverage(ctx, tx, kind, c); err != nil {
				return err
			}
		}
		if r.seq < c.lastRun {
			continue
		}
		if err := cannotTell(ctx, tx, r, func(e entry) (bool, error) {
			return lookedUpAs(e.Kind, kind) && e.At.Before(rk.until), nil
		}); err != nil {
			return err
		}
		c.begin(rk)
		first, err := emptyBefore(ctx, tx, r, kind, c.exported)
		if err != nil {
			return err
		}
		since, until := later(first.since, rk.since), earlier(first.until, rk.until)
		if until.After(since) {
			var emptied bool
			if c.delivered {
				n, err := clearStretch(ctx, tx, kind, toMicros(since), toMicros(until), nil)
				if err != nil {
					return err
				}
				emptied = n > 0
			}
			c.believe(since, until, emptied)
			if !rk.skipped && !first.skipped {
				c.skip(since, until, nil)
			}
			c.lastRun = r.seq
		}
		switch {
		case !rk.until.Before(r.started):
			if c.emptySince.IsZero() {
				c.emptySince = r.started
			}
		case until.After(since):
			// Only so does a kind with few readings get past a long time without one.
			c.advance(since, until, first.started)
			c.emptySince = time.Time{}
		}
		if err := writeCoverage(ctx, tx, kind, c); err != nil {
			return err
		}
	}
	return nil
}

type emptyRead struct {
	since, until, started time.Time
	skipped               bool
}

// emptyBefore gives what the last run before r that could tell found empty too of
// a kind, nothing where it had readings. A phone that locks while it reads a kind
// and is unlocked by the end sends the same as one that holds none, but hardly in
// two runs in a row. One from before an entry was logged there says nothing of it.
func emptyBefore(ctx context.Context, tx *sql.Tx, r run, kind string, exported time.Time) (emptyRead, error) {
	var since, until, started int64
	var empty, skipped bool
	err := tx.QueryRowContext(ctx, `SELECT k.since, k.until, r.started, k.empty, k.skipped FROM run_kinds k JOIN runs r ON r.seq = k.run
		WHERE k.run < ? AND k.kind = ? AND k.came = 1 AND (k.empty = 0 OR r.proven = 1 AND r.ended <= ? AND r.started > ? AND NOT EXISTS (
			SELECT 1 FROM entries WHERE kind = ? AND done = 1 AND handed >= r.started AND at >= k.since AND at < k.until))
		ORDER BY k.run DESC LIMIT 1`, r.seq, kind, toMicros(r.started), toMicros(exported), entryKind(kind)).Scan(&since, &until, &started, &empty, &skipped)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !empty {
		return emptyRead{}, nil
	}
	return emptyRead{fromMicros(since), fromMicros(until), fromMicros(started), skipped}, err
}
