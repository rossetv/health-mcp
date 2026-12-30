package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/totals"
)

// askedAfter is how long after its last reading a source is still read by name.
const askedAfter = 30 * day

// mostWatches is how many a Shortcut can read by name.
const mostWatches = 2

// worn is one hour in which a source has a reading of a kind.
type worn struct {
	kind, source string
	hour         int64
}

// evidence is where sources have readings of the kinds kept by the hour.
type evidence map[worn]bool

func (all evidence) add(r model.Sample, zone *time.Location) {
	if r.Source != "" {
		all[worn{r.Kind, r.Source, toMicros(totals.HourOf(r.Start.In(zone)))}] = true
	}
}

// Sources notes which source has readings in which hour, and gives those known to
// be a Watch or an iPhone whatever they are called.
func (s *Store) Sources(ctx context.Context, readings []model.Sample) (known map[string]model.Device, err error) {
	if len(readings) == 0 {
		return nil, nil
	}
	seen := evidence{}
	since := readings[0].Start
	for _, r := range readings {
		seen.add(r, s.zone)
		since = earlier(since, r.Start)
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		if err := noteSources(ctx, tx, seen); err != nil {
			return err
		}
		phones, err := list(ctx, tx, func(scan func(...any) error) (name string, err error) {
			return name, scan(&name)
		}, `SELECT name FROM phones`)
		if err != nil {
			return err
		}
		known = map[string]model.Device{}
		for _, name := range phones {
			known[name] = model.Phone
		}
		all, err := readSources(ctx, tx, since)
		for _, one := range all {
			if one.watch {
				known[one.name] = model.Watch
			} else if one.climbs {
				known[one.name] = model.Phone
			}
		}
		return err
	})
	return known, err
}

// noteSources puts what was seen in place of what was known of that time, as a
// device that is renamed has its new name on its old readings too.
func noteSources(ctx context.Context, tx *sql.Tx, seen evidence) error {
	type span struct{ first, last int64 }
	spans := map[string]span{}
	for at := range seen {
		one, ok := spans[at.kind]
		if !ok {
			one = span{at.hour, at.hour}
		}
		spans[at.kind] = span{min(one.first, at.hour), max(one.last, at.hour)}
	}
	for kind, one := range spans {
		if err := exec(ctx, tx, `DELETE FROM source_hours WHERE kind = ? AND hour BETWEEN ? AND ?`, kind, one.first, one.last); err != nil {
			return err
		}
	}
	for at := range seen {
		if err := exec(ctx, tx, `INSERT INTO source_hours (hour, kind, source) VALUES (?, ?, ?)`, at.hour, at.kind, at.source); err != nil {
			return err
		}
	}
	return nil
}

type source struct {
	name string
	// watch says that it wrote stand minutes, which only a Watch does, and beside
	// that it wrote none though another source did in an hour that it has readings in.
	watch, beside, phone bool
	// climbs says that it wrote flights climbed, as an iPhone or a Watch does and an
	// app hardly ever. It ranks the source and does not tell which of the two it is.
	climbs bool
	// hours is how many readings' hours it has since the time asked for.
	hours int
	last  time.Time
}

// readSources gives the sources with readings since then or up to askedAfter before.
func readSources(ctx context.Context, tx *sql.Tx, since time.Time) ([]source, error) {
	return list(ctx, tx, func(scan func(...any) error) (one source, err error) {
		var last int64
		err = scan(&one.name, &one.watch, &one.beside, &one.phone, &one.climbs, &one.hours, &last)
		one.last = fromMicros(last)
		return one, err
	}, `WITH near AS (SELECT * FROM source_hours WHERE hour >= ?)
		SELECT source, max(kind = 'stand_minutes'), max(hour IN (SELECT hour FROM near WHERE kind = 'stand_minutes')),
			source IN (SELECT name FROM phones), max(kind = 'flights_climbed'),
			sum(hour >= ?), max(hour)
		FROM near GROUP BY source`, toMicros(since.Add(-askedAfter)), toMicros(since))
}

func (s source) named() bool { return strings.Contains(strings.ToLower(s.name), "watch") }

// mayBeWatch goes by what is known, and where nothing is, by the name.
func (s source) mayBeWatch() bool {
	name := strings.ToLower(s.name)
	switch {
	case s.watch:
		return true
	case s.beside, s.phone, name == "health", name == "shortcuts":
		return false
	}
	return s.named() || !strings.Contains(name, "iphone") && !strings.Contains(name, "ipad")
}

// watches gives the sources to read on their own, those to be surest of first: a
// Watch, then what is called one, then what has readings in most hours.
func watches(all []source) []source {
	all = slices.DeleteFunc(slices.Clone(all), func(one source) bool { return !one.mayBeWatch() })
	slices.SortFunc(all, func(a, b source) int {
		return cmp.Or(first(a.watch, b.watch), first(a.hours > 0, b.hours > 0), first(a.named(), b.named()),
			cmp.Compare(b.hours, a.hours), b.last.Compare(a.last), cmp.Compare(a.name, b.name))
	})
	return all
}

func first(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
}

// watchNames names those a run reads on their own.
func watchNames(all []source) (names []string) {
	for _, one := range watches(all) {
		names = append(names, one.name)
	}
	return names[:min(len(names), mostWatches)]
}

// onHours puts the phone's hourly sums onto the hours of the home zone, which the
// copy is kept in wherever the phone is. In a zone like +05:30 a phone's hour
// lies over two of them and is shared out by time, up to now where it has not
// ended: else the move to such a zone and back would lose energy or count it twice.
func (s *Store) onHours(sums []model.Sample) []model.Sample {
	now := s.now()
	var parts []model.Sample
	for _, sum := range sums {
		first := totals.HourOf(sum.Start.In(s.zone))
		next := first.Add(time.Hour)
		share := 1.0
		if end := earlier(sum.Start.Add(time.Hour), now); !first.Equal(sum.Start) && end.After(next) {
			share = float64(next.Sub(sum.Start)) / float64(end.Sub(sum.Start))
		}
		one := sum
		one.Start, one.End, one.Value = first, next, sum.Value*share
		parts = append(parts, one)
		if share < 1 {
			one.Start, one.End, one.Value = next, next.Add(time.Hour), sum.Value*(1-share)
			parts = append(parts, one)
		}
	}
	// With no Watch beside it, this only adds up what falls in the same hour.
	return totals.Groups(parts, nil)
}

// ApplySums takes what a run brought of a kind read by the hour: the sums of all
// sources, and those of each source it was to read by name, in that order. In the
// first, the iPhone and a Watch are added up. So where a Watch gave no sum at all, the
// hours in which it has other readings are left out: the copy keeps what it held of
// them, or notes that they are missing, and later runs ask again.
func (s *Store) ApplySums(ctx context.Context, runID, kind string, all []model.Sample, named [][]model.Sample, skipped ...time.Time) error {
	if len(all) == 0 {
		return s.Empty(ctx, runID, kind, skipped...)
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		r, err := readRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		rk, err := readRunKind(ctx, tx, r.seq, kind)
		if err != nil {
			return err
		}
		seen, given := evidence{}, map[string][]model.Sample{}
		for i, name := range rk.watches[:min(len(rk.watches), len(named))] {
			for _, sum := range named[i] {
				// One that begins before since can still reach into an hour of the stretch.
				if sum.Value > 0 && sum.Start.Add(time.Hour).After(rk.since) && sum.Start.Before(rk.until) {
					sum.Source = name
					given[name] = append(given[name], sum)
					for _, part := range s.onHours([]model.Sample{sum}) {
						if !part.Start.Before(rk.since) && part.Start.Before(rk.until) {
							seen.add(part, s.zone)
						}
					}
				}
			}
		}
		if err := noteSources(ctx, tx, seen); err != nil {
			return err
		}
		sources, err := readSources(ctx, tx, rk.since)
		if err != nil {
			return err
		}
		wornIn, err := list(ctx, tx, func(scan func(...any) error) (one worn, err error) {
			return one, scan(&one.source, &one.hour)
		}, `SELECT DISTINCT source, hour FROM source_hours WHERE hour >= ? AND hour < ?`, toMicros(rk.since), toMicros(rk.until))
		if err != nil {
			return err
		}
		var watch []model.Sample
		var others [][]model.Sample
		// doubt holds the hours whose sum may count a Watch twice, by when they begin.
		has, doubt := map[int64]bool{}, map[int64]bool{}
		for _, one := range watches(sources) {
			sums := given[one.name]
			if one.watch {
				watch = append(watch, sums...)
				for _, part := range s.onHours(sums) {
					has[toMicros(part.Start)] = true
				}
			} else {
				others = append(others, sums)
			}
			// One that gave some of its sums has none in the other hours. An app that is
			// asked for and gives nothing counts no energy: a Watch would be known by its
			// stand minutes, its name or the flights it climbs.
			if len(sums) > 0 || !one.watch && !one.named() && !one.climbs && slices.Contains(rk.watches, one.name) {
				continue
			}
			for _, at := range wornIn {
				if at.source == one.name {
					doubt[at.hour] = true
				}
			}
		}
		var left []model.Sample
		rows := slices.DeleteFunc(s.onHours(totals.Groups(all, watch, others...)), func(sum model.Sample) bool {
			hour := toMicros(sum.Start)
			if !doubt[hour] || has[hour] || sum.Start.Before(rk.since) || !sum.Start.Before(rk.until) {
				return false
			}
			left = append(left, sum)
			return true
		})
		return s.apply(ctx, tx, r, kind, rows, left, skipped)
	})
}

const deleteStretch = `DELETE FROM samples WHERE kind = ? AND start >= ? AND start < ?`

// clearStretch takes a kind's readings from since to before until out of the copy,
// and the notes of what is missing there, but for the hours in left.
func clearStretch(ctx context.Context, tx *sql.Tx, kind string, since, until int64, left []model.Sample) (gone int64, err error) {
	hours := make([]int64, len(left))
	for i, one := range left {
		hours[i] = toMicros(one.Start)
	}
	keep, err := json.Marshal(hours)
	if err != nil {
		return 0, err
	}
	if err := exec(ctx, tx, `DELETE FROM missing_hours WHERE kind = ? AND hour >= ? AND hour < ? AND hour NOT IN (SELECT value FROM json_each(?))`,
		kind, since, until, string(keep)); err != nil {
		return 0, err
	}
	query, args := deleteStretch, []any{kind, since, until}
	// A subquery has SQLite note every row's id in memory before it deletes the
	// first. Only a sync leaves hours in place, in its stretch of some days.
	if len(left) > 0 {
		query, args = query+` AND start NOT IN (SELECT value FROM json_each(?))`, append(args, string(keep))
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// missing gives the hours of a kind that are left out of the copy. watches names
// what the last run asked for where a Watch was worn on several of the last days and
// no sum of one has come since.
func missing(ctx context.Context, tx *sql.Tx, kind string) (hours []time.Time, watches []string, err error) {
	if hours, err = list(ctx, tx, func(scan func(...any) error) (time.Time, error) {
		var hour int64
		err := scan(&hour)
		return fromMicros(hour), err
	}, `SELECT hour FROM missing_hours WHERE kind = ? ORDER BY hour`, kind); err != nil || len(hours) == 0 {
		return nil, nil, err
	}
	var asked string
	err = tx.QueryRowContext(ctx, `WITH worn AS (SELECT * FROM source_hours WHERE source LIKE '%watch%'
			OR source IN (SELECT source FROM source_hours WHERE kind = 'stand_minutes'))
		SELECT watches FROM run_kinds WHERE kind = ?1 AND applied != 0 AND (
			SELECT count(DISTINCT hour / ?2) FROM missing_hours
			WHERE kind = ?1 AND hour > (SELECT max(started) FROM runs) - ?3 AND hour IN (SELECT hour FROM worn)
				AND hour > (SELECT coalesce(max(hour), 0) FROM worn WHERE kind = ?1)) >= 3
		ORDER BY run DESC LIMIT 1`, kind, day.Microseconds(), askedAfter.Microseconds()).Scan(&asked)
	if errors.Is(err, sql.ErrNoRows) {
		return hours, nil, nil
	}
	return hours, strings.Split(asked, "\n"), err
}
