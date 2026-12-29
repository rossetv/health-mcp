package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
)

var (
	// ErrHandedOut says the phone has the entry, so it can no longer be cancelled.
	ErrHandedOut = errors.New("the phone already has this entry")
	// ErrNotHandedOut says there is nothing to settle about an entry the phone never got.
	ErrNotHandedOut = errors.New("the phone has not collected this entry: cancel it instead")
	// ErrStillChecking says it is too early to add an entry again.
	ErrStillChecking = errors.New("the entry is still on its way or being checked")
	// ErrAlreadyAgain says the entry has been added again once.
	ErrAlreadyAgain = errors.New("this entry has already been added again")
)

// repeatWithin is how soon the same entry again is taken for the same one.
const repeatWithin = 2 * time.Minute

// entry is a row of entries.
type entry struct {
	model.Entry
	atLeftOut bool
	again     string
}

func queryEntries(ctx context.Context, tx *sql.Tx, where string, args ...any) ([]entry, error) {
	return list(ctx, tx, func(scan func(...any) error) (e entry, err error) {
		var at, end, made, cancelled, handed int64
		var value2 sql.NullFloat64
		err = scan(&e.ID, &e.Kind, &e.Value, &value2, &e.Unit, &at, &e.atLeftOut, &e.Meal, &made,
			&cancelled, &handed, &e.Run, &e.Done, &e.Look, &e.Settled, &e.again, &end, &e.Stage)
		if value2.Valid {
			e.Value2 = &value2.Float64
		}
		e.At, e.End, e.Made, e.Cancelled, e.Handed = fromMicros(at), fromMicros(end), fromMicros(made), fromMicros(cancelled), fromMicros(handed)
		return e, err
	}, `SELECT id, kind, value, value2, unit, at, at_left_out, meal, made, cancelled, handed, run, done, look, settled, again, "end", stage
		FROM entries `+where, args...)
}

func oneEntry(ctx context.Context, tx *sql.Tx, id string) (entry, error) {
	found, err := queryEntries(ctx, tx, `WHERE id = ?`, id)
	if err != nil {
		return entry{}, err
	}
	if len(found) == 0 {
		return entry{}, model.ErrNotFound
	}
	return found[0], nil
}

func insertEntry(ctx context.Context, tx *sql.Tx, e model.Entry, atLeftOut bool) error {
	return exec(ctx, tx, `INSERT INTO entries (id, kind, value, value2, unit, at, at_left_out, meal, made, "end", stage) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.Kind, e.Value, e.Value2, e.Unit, toMicros(e.At), atLeftOut, e.Meal, toMicros(e.Made), toMicros(e.End), e.Stage)
}

// AddEntries queues entries, all or none; a zero At means now. One that repeats
// an entry of an earlier call of the last two minutes is not queued again:
// repeated says so, and the entry given back is the earlier one.
func (s *Store) AddEntries(ctx context.Context, add []model.Entry) (entries []model.Entry, repeated []bool, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		now := s.now().UTC().Truncate(time.Microsecond)
		before, err := queryEntries(ctx, tx, `WHERE made > ? AND cancelled = 0 AND settled = ''`, toMicros(now.Add(-repeatWithin)))
		if err != nil {
			return err
		}
		used := map[string]bool{}
		for _, e := range add {
			leftOut := e.At.IsZero()
			if leftOut {
				e.At = now
			}
			end := e.End
			e = model.Entry{ID: newID(), Kind: e.Kind, Value: e.Value, Value2: e.Value2, Unit: e.Unit,
				At: e.At.UTC().Truncate(time.Microsecond), Meal: e.Meal, Made: now, Stage: e.Stage}
			if !end.IsZero() {
				e.End = end.UTC().Truncate(time.Microsecond)
			}
			again := false
			for _, b := range before {
				if used[b.ID] || b.Kind != e.Kind || b.Value != e.Value || b.Unit != e.Unit || !strings.EqualFold(b.Meal, e.Meal) || !equal(b.Value2, e.Value2) ||
					b.Stage != e.Stage || !b.End.Equal(e.End) {
					continue
				}
				if leftOut && b.atLeftOut || !leftOut && !b.atLeftOut && b.At.Equal(e.At) {
					used[b.ID], again, e = true, true, b.Entry
					break
				}
			}
			entries, repeated = append(entries, e), append(repeated, again)
			if !again {
				if err := insertEntry(ctx, tx, e, leftOut); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return entries, repeated, nil
}

func equal(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// Cancel takes back an entry the phone has not collected.
func (s *Store) Cancel(ctx context.Context, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		e, err := oneEntry(ctx, tx, id)
		if err != nil {
			return err
		}
		if !e.Handed.IsZero() {
			return ErrHandedOut
		}
		if !e.Cancelled.IsZero() {
			return nil
		}
		return exec(ctx, tx, `UPDATE entries SET cancelled = ? WHERE id = ?`, toMicros(s.now()), id)
	})
}

// Settle takes the person's word about an entry the phone has had: one of the
// model.Settled values. It gives the settled entry back, or, for add_again, the
// new one.
func (s *Store) Settle(ctx context.Context, id, how string) (model.Entry, error) {
	var out model.Entry
	err := s.write(ctx, func(tx *sql.Tx) error {
		e, err := oneEntry(ctx, tx, id)
		if err != nil {
			return err
		}
		if e.Handed.IsZero() {
			return ErrNotHandedOut
		}
		now := s.now().UTC().Truncate(time.Microsecond)
		out = e.Entry
		out.Settled = how
		switch how {
		case model.SettledArrived, model.SettledLeave:
		case model.SettledAgain:
			if e.again != "" {
				return ErrAlreadyAgain
			}
			// Whatever was said of it since, the phone may still be logging it.
			unsettled := e.Entry
			unsettled.Settled = ""
			if status := unsettled.Status(now); status == model.StatusOnItsWay || status == model.StatusChecking {
				return ErrStillChecking
			}
			out = model.Entry{ID: newID(), Kind: e.Kind, Value: e.Value, Value2: e.Value2, Unit: e.Unit, At: e.At, Meal: e.Meal, Made: now, End: e.End, Stage: e.Stage}
			if err := insertEntry(ctx, tx, out, false); err != nil {
				return err
			}
			if err := exec(ctx, tx, `UPDATE entries SET again = ? WHERE id = ?`, out.ID, id); err != nil {
				return err
			}
		default:
			return errors.New("an entry is settled with it_arrived, leave_it or add_again")
		}
		if err := exec(ctx, tx, `UPDATE entries SET settled = ? WHERE id = ?`, how, id); err != nil {
			return err
		}
		if how != model.SettledArrived {
			return nil
		}
		if err := bringBack(ctx, tx, e); err != nil {
			return err
		}
		for _, reading := range e.readings() {
			c, err := readCoverage(ctx, tx, reading.Kind)
			if err != nil {
				return err
			}
			k, _ := kinds.ByName(reading.Kind)
			if !k.Hourly || c.coveredTo.IsZero() || reading.Start.Before(c.coveredTo.Add(-k.Recent)) {
				if err := putIn(ctx, tx, reading); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return model.Entry{}, err
	}
	return out, nil
}

// Entries gives every entry, the newest first.
func (s *Store) Entries(ctx context.Context) ([]model.Entry, error) {
	var out []model.Entry
	err := s.write(ctx, func(tx *sql.Tx) error {
		all, err := queryEntries(ctx, tx, `ORDER BY made DESC, rowid DESC`)
		for _, e := range all {
			out = append(out, e.Entry)
		}
		return err
	})
	return out, err
}

// Unsettled gives the entries the person has to be told about, the oldest first.
func (s *Store) Unsettled(ctx context.Context) ([]model.Entry, error) {
	var out []model.Entry
	err := s.write(ctx, func(tx *sql.Tx) error {
		all, err := queryEntries(ctx, tx, `WHERE handed != 0 AND settled = '' ORDER BY handed, rowid`)
		for _, e := range all {
			switch e.Status(s.now()) {
			case model.StatusAdded, model.StatusOnItsWay:
			default:
				out = append(out, e.Entry)
			}
		}
		return err
	})
	return out, err
}

// readings is what the entry is in Health, the value it is looked up by first.
func (e entry) readings() []model.Sample {
	if e.Kind == "sleep" {
		return []model.Sample{{Kind: e.Kind, Start: e.At, End: e.End, Text: e.Stage, Source: "health-mcp"}}
	}
	kind, values := e.Kind, []float64{e.Value}
	if e.Kind == kinds.BloodPressure {
		kind = "systolic"
		if e.Value2 != nil {
			values = append(values, *e.Value2)
		}
	}
	var all []model.Sample
	for _, value := range values {
		k, _ := kinds.ByName(kind)
		if converted, ok := kinds.Convert(value, e.Unit, k.Unit); ok {
			value = converted
		}
		all = append(all, model.Sample{Kind: kind, Start: e.At, End: e.At, Value: value, Source: "health-mcp"})
		kind = k.Pair
	}
	return all
}

// Sleep hands add the sleep that starts from from to before to, in the order it
// begins: of each reading what counts of it, and when the reading itself began,
// before which no later one begins. A stretch that came from an entry counts only
// for the time no other sleep was recorded, as a night the Watch recorded would
// else count twice. cut are those that lost time to that.
func (s *Store) Sleep(ctx context.Context, from, to time.Time, add func(began time.Time, parts []model.Sample)) (cut []model.Sample, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		ours, err := fromEntries(ctx, tx, toMicros(from), toMicros(to))
		if err != nil {
			return err
		}
		left, err := uncovered(ctx, tx, ours, toMicros(from), toMicros(to))
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, kind, start, "end", value, text, source FROM samples
			WHERE kind = 'sleep' AND start >= ? AND start < ? ORDER BY start, id`, toMicros(from), toMicros(to))
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			row, err := scanRow(rows.Scan)
			if err != nil {
				return err
			}
			parts, cutShort := left[row.id]
			if cutShort {
				cut = append(cut, row.Sample)
			} else {
				parts = []model.Sample{row.Sample}
			}
			add(row.Start, parts)
		}
		return rows.Err()
	})
	return cut, err
}

// sampleRow is a reading with its row's id.
type sampleRow struct {
	id int64
	model.Sample
}

func scanRow(scan func(...any) error) (row sampleRow, err error) {
	row.Sample, err = scanSample(func(into ...any) error { return scan(append([]any{&row.id}, into...)...) })
	return row, err
}

// fromEntries gives the sleep among from to to that an entry brought, by its id.
func fromEntries(ctx context.Context, tx *sql.Tx, from, to int64) (map[int64]model.Sample, error) {
	entries, err := queryEntries(ctx, tx, `WHERE kind = 'sleep' AND handed != 0`)
	if err != nil {
		return nil, err
	}
	ours := map[int64]model.Sample{}
	for _, e := range entries {
		reading := e.readings()[0]
		near, err := list(ctx, tx, scanRow, `SELECT id, kind, start, "end", value, text, source FROM samples
			WHERE kind = 'sleep' AND start >= ? AND start < ? AND start BETWEEN ? AND ? ORDER BY start, id`,
			from, to, toMicros(reading.Start.Add(-sameStart)), toMicros(reading.Start.Add(sameStart)))
		if err != nil {
			return nil, err
		}
		// Each entry claims one reading that none before it has.
		for _, row := range near {
			if _, taken := ours[row.id]; !taken && same(row.Sample, reading) {
				ours[row.id] = row.Sample
				break
			}
		}
	}
	return ours, nil
}

// uncovered gives, for each of ours that other sleep lies over, the parts of it
// that none does.
func uncovered(ctx context.Context, tx *sql.Tx, ours map[int64]model.Sample, from, to int64) (map[int64][]model.Sample, error) {
	if len(ours) == 0 {
		return nil, nil
	}
	// No reading that lies over another began longer before it than the longest lasts.
	var longest int64
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(max("end" - start), 0) FROM samples
		WHERE kind = 'sleep' AND start >= ? AND start < ?`, from, to).Scan(&longest); err != nil {
		return nil, err
	}
	left := map[int64][]model.Sample{}
	for id, row := range ours {
		// Time in bed says nothing of sleep, so neither cuts the other.
		if row.Text == inBed {
			continue
		}
		others, err := list(ctx, tx, scanRow, `SELECT id, kind, start, "end", value, text, source FROM samples
			WHERE kind = 'sleep' AND start >= ? AND start < ? AND "end" > ? AND text != ?`,
			max(from, toMicros(row.Start)-longest), min(to, toMicros(row.End)), toMicros(row.Start), inBed)
		if err != nil {
			return nil, err
		}
		parts, whole := []model.Sample{row}, true
		for _, other := range others {
			if _, mine := ours[other.id]; mine {
				continue
			}
			whole = false
			var rest []model.Sample
			for _, part := range parts {
				before, after := part, part
				before.End, after.Start = earlier(part.End, other.Start), later(part.Start, other.End)
				for _, half := range []model.Sample{before, after} {
					if half.Start.Before(half.End) {
						rest = append(rest, half)
					}
				}
			}
			parts = rest
		}
		if !whole {
			left[id] = parts
		}
	}
	return left, nil
}

const inBed = "In Bed"

// Health gives a logged entry back to the second and the digit; these allow for
// what a phone rounds.
const (
	sameStart = 2 * time.Second
	sameValue = 0.001
)

func same(row, reading model.Sample) bool {
	// All sleep has the value 0, and In Bed often begins with the sleep in it.
	if reading.Kind == "sleep" && (row.Text != reading.Text || row.End.Sub(reading.End).Abs() > sameStart) {
		return false
	}
	return row.Start.Sub(reading.Start).Abs() <= sameStart && math.Abs(row.Value-reading.Value) <= sameValue*math.Abs(reading.Value)
}

// putIn adds the reading of an added entry to the copy, unless each entry like
// it already has its reading there.
func putIn(ctx context.Context, tx *sql.Tx, reading model.Sample) error {
	held, err := samplesOf(ctx, tx, reading.Kind, reading.Start.Add(-sameStart), reading.Start.Add(sameStart+time.Microsecond), -1)
	if err != nil {
		return err
	}
	held = slices.DeleteFunc(held, func(row model.Sample) bool { return !same(row, reading) })
	near, err := queryEntries(ctx, tx, `WHERE handed != 0 AND at BETWEEN ? AND ?`,
		toMicros(reading.Start.Add(-sameStart)), toMicros(reading.Start.Add(sameStart)))
	if err != nil {
		return err
	}
	added := 0
	for _, e := range near {
		if !e.inHealth() {
			continue
		}
		for _, other := range e.readings() {
			if other.Kind == reading.Kind && same(other, reading) {
				added++
			}
		}
	}
	if len(held) >= added {
		return nil
	}
	return insertSample(ctx, tx, reading)
}

// inHealth says whether the entry is known to be in Health. It does not depend
// on the time, so none is given.
func (e entry) inHealth() bool {
	status := e.Status(time.Time{})
	return !e.Handed.IsZero() && (status == model.StatusAdded || status == model.StatusArrived)
}
