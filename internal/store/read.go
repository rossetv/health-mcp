package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/totals"
)

func insertSample(ctx context.Context, tx *sql.Tx, s model.Sample) error {
	return exec(ctx, tx, `INSERT INTO samples (kind, start, "end", value, text, source) VALUES (?, ?, ?, ?, ?, ?)`,
		s.Kind, toMicros(s.Start), toMicros(s.End), s.Value, s.Text, s.Source)
}

func scanSample(scan func(...any) error) (s model.Sample, err error) {
	var start, end int64
	err = scan(&s.Kind, &start, &end, &s.Value, &s.Text, &s.Source)
	s.Start, s.End = fromMicros(start), fromMicros(end)
	return s, err
}

func samplesOf(ctx context.Context, tx *sql.Tx, kind string, from, to time.Time, limit int) ([]model.Sample, error) {
	return list(ctx, tx, scanSample, `SELECT kind, start, "end", value, text, source
		FROM samples WHERE kind = ? AND start >= ? AND start < ? ORDER BY start, id LIMIT ?`,
		kind, toMicros(from), toMicros(to), limit)
}

// Samples gives the readings of a kind that start from from to before to, the
// earliest first, limit of them at most; a negative limit is none.
func (s *Store) Samples(ctx context.Context, kind string, from, to time.Time, limit int) ([]model.Sample, error) {
	var out []model.Sample
	err := s.write(ctx, func(tx *sql.Tx) (err error) {
		out, err = samplesOf(ctx, tx, kind, from, to, limit)
		return err
	})
	return out, err
}

// Newest gives the last limit readings of a kind that start from from to before
// to, the earliest of them first, and how many there are in all.
func (s *Store) Newest(ctx context.Context, kind string, from, to time.Time, limit int) (newest []model.Sample, all int, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM samples WHERE kind = ? AND start >= ? AND start < ?`,
			kind, toMicros(from), toMicros(to)).Scan(&all); err != nil {
			return err
		}
		newest, err = list(ctx, tx, scanSample, `SELECT kind, start, "end", value, text, source
			FROM samples WHERE kind = ? AND start >= ? AND start < ? ORDER BY start DESC, id DESC LIMIT ?`,
			kind, toMicros(from), toMicros(to), limit)
		slices.Reverse(newest)
		return err
	})
	return newest, all, err
}

// walk hands do the start and value of each reading of a kind that starts from
// from to before to, the earliest first, and holds none of them.
func (s *Store) walk(ctx context.Context, kind string, from, to time.Time, do func(start time.Time, value float64)) error {
	for next, end := toMicros(from), toMicros(to); next < end; {
		err := s.write(ctx, func(tx *sql.Tx) error {
			// A piece is a stretch of time, so readings that start together are never parted.
			var until int64
			err := tx.QueryRowContext(ctx, `SELECT start FROM samples WHERE kind = ? AND start >= ? AND start < ?
				ORDER BY start LIMIT 1 OFFSET ?`, kind, next, end, s.piece).Scan(&until)
			if errors.Is(err, sql.ErrNoRows) {
				until = end
			} else if err != nil {
				return err
			}
			until = max(until, next+1)
			rows, err := tx.QueryContext(ctx, `SELECT start, value FROM samples
				WHERE kind = ? AND start >= ? AND start < ? ORDER BY start, id`, kind, next, until)
			if err != nil {
				return err
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var start int64
				var value float64
				if err := rows.Scan(&start, &value); err != nil {
					return err
				}
				do(fromMicros(start), value)
			}
			next = until
			return rows.Err()
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Bucket is the readings of one hour, day, week or month taken together.
type Bucket struct {
	Start time.Time
	// Value is the sum for a kind that adds up, and the average for another.
	Value, Min, Max float64
	Count           int
}

// Daily takes the readings of a kind that start from from to before to together
// by "hour", "day", "week" or "month" of zone.
func (s *Store) Daily(ctx context.Context, kind string, from, to time.Time, by string, zone *time.Location) ([]Bucket, error) {
	k, ok := kinds.ByName(kind)
	if !ok {
		return nil, model.ErrNotFound
	}
	// The hours of an hourly kind are kept as the home zone's, which in a zone
	// like +05:30 do not begin where zone's do.
	if by == "hour" && k.Hourly {
		zone = s.zone
	}
	startOf := map[string]func(time.Time) time.Time{
		// Not time.Date, which would make one of the two hours a clock change repeats.
		"hour": totals.HourOf,
		"day":  func(t time.Time) time.Time { return totals.DayStart(t.Year(), t.Month(), t.Day(), zone) },
		"week": func(t time.Time) time.Time {
			return totals.DayStart(t.Year(), t.Month(), t.Day()-(int(t.Weekday())+6)%7, zone)
		},
		"month": func(t time.Time) time.Time { return totals.DayStart(t.Year(), t.Month(), 1, zone) },
	}[by]
	if startOf == nil {
		return nil, errors.New("readings are taken together by hour, day, week or month")
	}
	var out []Bucket
	err := s.walk(ctx, kind, from, to, func(at time.Time, value float64) {
		start := startOf(at.In(zone))
		if len(out) == 0 || !out[len(out)-1].Start.Equal(start) {
			out = append(out, Bucket{Start: start, Min: value, Max: value})
		}
		b := &out[len(out)-1]
		b.Value += value
		b.Min, b.Max = min(b.Min, value), max(b.Max, value)
		b.Count++
	})
	if err != nil {
		return nil, err
	}
	if !k.Total {
		for i := range out {
			out[i].Value /= float64(out[i].Count)
		}
	}
	return out, nil
}

// Slept gives from when to when the sleep reaches that starts from since on and
// lies over any of the time from from to to; time in bed is no sleep. Zero times
// say that there is none.
func (s *Store) Slept(ctx context.Context, since, from, to time.Time) (first, last time.Time, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		var a, b sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT min(start), max("end") FROM samples
			WHERE kind = 'sleep' AND start >= ? AND start < ? AND "end" > ? AND text != ?`,
			toMicros(since), toMicros(to), toMicros(from), inBed).Scan(&a, &b)
		first, last = fromMicros(a.Int64), fromMicros(b.Int64)
		return err
	})
	return first, last, err
}

// runningFor is how long a run that never ended is still taken to be running.
const runningFor = 10 * time.Minute

// Freshness says how old the copy is. AsOf is when the last finished sync that
// could read Health started.
func (s *Store) Freshness(ctx context.Context) (model.Freshness, error) {
	f := model.Freshness{ByKind: map[string]model.KindState{}}
	err := s.write(ctx, func(tx *sql.Tx) error {
		var asOf, running int64
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(started), 0) FROM runs WHERE ended != 0 AND first_proof != ''`).Scan(&asOf); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT started FROM runs WHERE seq = (SELECT max(seq) FROM runs) AND ended = 0 AND started > ?`,
			toMicros(s.now().Add(-runningFor))).Scan(&running)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		f.AsOf, f.RunningSince = fromMicros(asOf), fromMicros(running)
		if f.Stopped, err = s.stopped(ctx, tx); err != nil {
			return err
		}
		for _, k := range kinds.All {
			c, err := readCoverage(ctx, tx, k.Name)
			if err != nil {
				return err
			}
			isKnown, err := known(ctx, tx, k.Name, c)
			if err != nil {
				return err
			}
			hours, watches, err := missing(ctx, tx, k.Name)
			if err != nil {
				return err
			}
			// Where syncs have only begun to look, nothing is covered yet. Of energy, where
			// that was is told even so.
			if (!k.ByHour || c.refused != "") && !c.delivered && c.emptySince.IsZero() && c.coveredTo.Equal(c.knownFrom) {
				c.coveredTo, c.knownFrom = time.Time{}, time.Time{}
			}
			f.ByKind[k.Name] = model.KindState{Known: isKnown, LeftOut: c.leftOut(), CoveredTo: c.coveredTo, KnownFrom: c.knownFrom, Delivered: c.delivered, EmptySince: c.emptySince, Refused: c.refused,
				Skipped: c.skipped, SkippedAt: c.skippedAt, MissingHours: hours, WatchesAsked: watches}
		}
		return nil
	})
	return f, err
}

// stopped gives the last run that is too old to be running and never ended,
// where none after it has.
func (s *Store) stopped(ctx context.Context, tx *sql.Tx) (*model.StoppedSync, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM runs WHERE ended = 0 AND started <= ?
		AND seq > (SELECT coalesce(max(seq), 0) FROM runs WHERE ended != 0) ORDER BY seq DESC LIMIT 1`,
		toMicros(s.now().Add(-runningFor))).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r, err := readRun(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	kind, err := stoppedAt(ctx, tx, r)
	return &model.StoppedSync{Started: r.started, Kind: kind, Entry: r.promised > 0 && r.calls <= r.promised}, err
}

// LastRun gives when the last finished sync started and ended, zero before one has.
func (s *Store) LastRun(ctx context.Context) (started, ended time.Time, err error) {
	var a, b int64
	err = s.write(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT started, ended FROM runs WHERE ended != 0 ORDER BY seq DESC LIMIT 1`).Scan(&a, &b)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, time.Time{}, nil
	}
	return fromMicros(a), fromMicros(b), err
}
