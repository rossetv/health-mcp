package totals

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
)

// Night is the sleep of one night, naps of the day included.
type Night struct {
	// Date is the day the night ends on, as 2026-01-02.
	Date     string
	From, To time.Time
	// Asleep is Core, Deep, REM and the sleep no stage is known of.
	Asleep, Awake, InBed time.Duration
	Core, Deep, REM      time.Duration
}

// Nights makes nights out of sleep readings, the earliest first. A night runs
// from 18:00 to 18:00 in zone and a reading belongs to the one it ends in. Where
// sources overlap, the same order counts as for totals.
func Nights(samples []model.Sample, zone *time.Location) []Night {
	n := NewNightly(zone)
	for _, s := range samples {
		n.Add(s)
	}
	return n.Nights()
}

const (
	// Readings closer together than this are one stretch of sleep, which a move
	// does not part.
	stretchGap = 30 * time.Minute
	// The first sync after waking says where a stretch was slept, as after a long
	// flight none may come before it.
	wakingSync = 3 * time.Hour
)

// SleptIn gives the zone a stretch of sleep that ended at end is dated in, by at,
// which says where the person was at a time.
func SleptIn(at func(time.Time) *time.Location, end time.Time) *time.Location {
	return at(end.Add(wakingSync))
}

// Nightly makes the nights of sleep that comes roughly in the order it begins,
// and holds the readings of those only that may still get more.
type Nightly struct {
	// zoneAt gives where the person was at a time, and no zone it gives is further
	// behind UTC than behind.
	zoneAt func(time.Time) *time.Location
	behind *time.Location
	// pending holds the readings whose stretch may not have ended.
	pending []model.Sample
	open    map[string][]model.Sample
	done    []Night
}

// NewNightly starts with no night, of a person who stays in zone.
func NewNightly(zone *time.Location) *Nightly {
	return &Nightly{zoneAt: func(time.Time) *time.Location { return zone }, behind: zone, open: map[string][]model.Sample{}}
}

// Travelled has sleep dated, and its times given, where at says the person was.
// It is called before any reading is added.
func (n *Nightly) Travelled(at func(time.Time) *time.Location) {
	n.zoneAt, n.behind = at, time.FixedZone("", -12*3600)
}

func until(t time.Time, zone *time.Location) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 18, 0, 0, 0, zone)
}

// Add takes a reading in.
func (n *Nightly) Add(s model.Sample) {
	n.pending = append(n.pending, s)
}

// date puts the readings of each stretch of sleep that over says has ended into
// their nights. Each goes by its own end, but those of a stretch over a move all
// go by the end of the stretch, so that the night is not parted.
func (n *Nightly) date(over func(end time.Time) bool) {
	slices.SortStableFunc(n.pending, func(a, b model.Sample) int { return a.Start.Compare(b.Start) })
	for len(n.pending) > 0 {
		end, count := n.pending[0].End, 1
		for ; count < len(n.pending) && !n.pending[count].Start.After(end.Add(stretchGap)); count++ {
			if n.pending[count].End.After(end) {
				end = n.pending[count].End
			}
		}
		if !over(end) {
			return
		}
		zone := SleptIn(n.zoneAt, end)
		_, offset := end.In(zone).Zone()
		_, offsetBefore := end.In(n.zoneAt(n.pending[0].Start)).Zone()
		for _, r := range n.pending[:count] {
			r.Start, r.End = r.Start.In(zone), r.End.In(zone)
			day := r.End
			if offset != offsetBefore {
				day = end.In(zone)
			}
			if day.After(until(day, zone)) {
				day = day.AddDate(0, 0, 1)
			}
			date := day.Format(time.DateOnly)
			n.open[date] = append(n.open[date], r)
		}
		n.pending = n.pending[count:]
	}
}

// Passed says that no reading still to come begins before t, and makes the
// nights that are over by then.
func (n *Nightly) Passed(t time.Time) {
	last := t.Add(-stretchGap)
	n.date(func(end time.Time) bool { return end.Before(last) })
	// A reading still held may be of any night that was not over when it began.
	if len(n.pending) > 0 && n.pending[0].Start.Before(last) {
		last = n.pending[0].Start
	}
	n.close(func(date string) bool {
		// Not in the zone: where the clocks go forward at midnight the day has no 00:00, and it would be the day before.
		day, err := time.Parse(time.DateOnly, date)
		return err == nil && until(day, n.behind).Before(last)
	})
}

// Nights gives them all, the earliest first.
func (n *Nightly) Nights() []Night {
	n.date(func(time.Time) bool { return true })
	n.close(func(string) bool { return true })
	return n.done
}
func (n *Nightly) close(over func(date string) bool) {
	for _, date := range slices.Sorted(maps.Keys(n.open)) {
		if over(date) {
			n.done = append(n.done, night(date, n.open[date]))
			delete(n.open, date)
		}
	}
}

func night(date string, rows []model.Sample) Night {
	// plain puts sleep of no known stage last, so that it takes no time from what is known.
	plain := func(s model.Sample) int {
		if stage := stageOf(s.Text); stage == "" || stage == "unspecified" {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(rows, func(a, b model.Sample) int {
		return cmp.Or(cmp.Compare(rank(a.Source, nil), rank(b.Source, nil)), plain(a)-plain(b), bySource(a, b, nil), a.Start.Compare(b.Start))
	})
	n := Night{Date: date}
	var inBed, told spans
	for _, r := range rows {
		s := span{r.Start, r.End}
		if n.From.IsZero() || r.Start.Before(n.From) {
			n.From = r.Start
		}
		if r.End.After(n.To) {
			n.To = r.End
		}
		// Whatever is said of a time, the person was in bed then.
		inBed = inBed.with(s)

		var stage *time.Duration
		switch stageOf(r.Text) {
		case "awake":
			stage = &n.Awake
		case "core":
			stage = &n.Core
		case "deep":
			stage = &n.Deep
		case "rem":
			stage = &n.REM
		case "", "unspecified":
		default:
			// "In bed" says nothing of sleep, so it must not hide what does.
			continue
		}
		var free time.Duration
		for _, part := range told.without(s) {
			free += part.end.Sub(part.start)
		}
		told = told.with(s)
		if stage != nil {
			*stage += free
		}
		if stage != &n.Awake {
			n.Asleep += free
		}
	}
	for _, s := range inBed {
		n.InBed += s.end.Sub(s.start)
	}
	return n
}

// stageOf takes a stage as Shortcuts words it ("Core") or as an export does
// ("HKCategoryValueSleepAnalysisAsleepCore"). Plain "asleep" comes out empty.
func stageOf(text string) string {
	s := strings.ToLower(strings.ReplaceAll(text, " ", ""))
	s = strings.TrimPrefix(s, "hkcategoryvaluesleepanalysis")
	return strings.TrimPrefix(s, "asleep")
}

// KnownStage says whether a word for sleep is one that nights are made of.
func KnownStage(text string) bool {
	stage := stageOf(text)
	return stage == "unspecified" || slices.ContainsFunc(kinds.SleepStages, func(word string) bool { return stageOf(word) == stage })
}

type span struct{ start, end time.Time }

// spans are in order and do not overlap.
type spans []span

// without gives the parts of s that c does not cover.
func (c spans) without(s span) []span {
	i, _ := slices.BinarySearchFunc(c, s.start, func(x span, t time.Time) int {
		if x.end.After(t) {
			return 1
		}
		return -1
	})
	var free []span
	for ; i < len(c) && c[i].start.Before(s.end); i++ {
		if c[i].start.After(s.start) {
			free = append(free, span{s.start, c[i].start})
		}
		s.start = c[i].end
	}
	if s.start.Before(s.end) {
		free = append(free, s)
	}
	return free
}

func (c spans) with(more ...span) spans {
	all := append(slices.Clone(c), more...)
	slices.SortFunc(all, func(a, b span) int { return a.start.Compare(b.start) })
	var out spans
	for _, s := range all {
		switch n := len(out); {
		case !s.end.After(s.start):
		case n > 0 && !s.start.After(out[n-1].end):
			if s.end.After(out[n-1].end) {
				out[n-1].end = s.end
			}
		default:
			out = append(out, s)
		}
	}
	return out
}
