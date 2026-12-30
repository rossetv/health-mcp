package mcp

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/store"
	"github.com/rossetv/health-mcp/internal/totals"
)

// maxRows keeps one answer within what a model reads well.
const maxRows = 1000

// cut says beside rows that were left out where those given begin.
func cut(given, all int, from string) string {
	return fmt.Sprintf("Only the newest %d of %d are given, from %s on. For what is older, ask for earlier dates", given, all, from)
}

// newest gives the last rows of those in order of time, limit of them at most.
func newest[T any](rows []T, limit int) []T { return rows[max(0, len(rows)-limit):] }

// share parts maxRows between series of these lengths: what a short one leaves
// goes to the longer ones.
func share(lengths []int) []int {
	order := make([]int, len(lengths))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return lengths[a] - lengths[b] })
	out, left := make([]int, len(lengths)), maxRows
	for n, i := range order {
		out[i] = min(lengths[i], left/(len(order)-n))
		left -= out[i]
	}
	return out
}

type readIn struct {
	Kinds []string `json:"kinds" jsonschema:"names of kinds, as the tool's description lists them"`
	From  string   `json:"from,omitempty" jsonschema:"first date or time, such as 2026-01-31"`
	To    string   `json:"to,omitempty" jsonschema:"last date, included, or end time; now if left out"`
	By    string   `json:"by,omitempty" jsonschema:"reading, hour, day, week or month; day if left out"`
}

type series struct {
	Kind string `json:"kind"`
	Unit string `json:"unit"`
	Cut  string `json:"cut,omitempty"`
	Rows []row  `json:"rows"`
}

type row struct {
	At     string   `json:"at"`
	Value  *float64 `json:"value,omitempty"`
	Total  *float64 `json:"total,omitempty"`
	Days   int      `json:"days_with_data,omitempty"`
	PerDay *float64 `json:"average_a_day,omitempty"`
	// NotIn is the first day that is not in PerDay, as the data may end within it.
	NotIn  string   `json:"not_in_average_from,omitempty"`
	Avg    *float64 `json:"average,omitempty"`
	Min    *float64 `json:"lowest,omitempty"`
	Max    *float64 `json:"highest,omitempty"`
	Count  int      `json:"readings,omitempty"`
	Source string   `json:"source,omitempty"`
}

func round(v float64) *float64 {
	v = math.Round(v*1000) / 1000
	return &v
}

func (s *service) read(ctx context.Context, in readIn) (any, error) {
	var want []kinds.Kind
	for _, name := range in.Kinds {
		names := []string{name}
		if name == kinds.BloodPressure {
			names = []string{"systolic", "diastolic"}
		}
		for _, name := range names {
			k, ok := kinds.ByName(name)
			switch {
			case !ok:
				return nil, notCopied("The kinds are", readable())
			case name == "sleep":
				return nil, refusal("Use read_sleep for sleep.")
			}
			if !slices.ContainsFunc(want, func(w kinds.Kind) bool { return w.Name == name }) {
				want = append(want, k)
			}
		}
	}
	if len(want) == 0 {
		return nil, refusal("Name at least one kind in kinds.")
	}
	by := in.By
	switch by {
	case "":
		by = "day"
	case "reading", "hour", "day", "week", "month":
	default:
		return nil, refusal("by is reading, hour, day, week or month.")
	}
	from, to, err := s.span(in.From, in.To, 7)
	if err != nil {
		return nil, err
	}
	from, to = s.whole(from, to, by)

	var out struct {
		From   string   `json:"from"`
		To     string   `json:"to"`
		By     string   `json:"by"`
		Series []series `json:"series"`
	}
	out.From, out.To, out.By = s.local(from), s.local(to), by
	var lengths []int
	for _, k := range want {
		ask(ctx, from, to, k.Name)
		rows, all, err := s.rows(ctx, k, from, to, by)
		if err != nil {
			return nil, err
		}
		lengths = append(lengths, all)
		out.Series = append(out.Series, series{Kind: k.Name, Unit: k.Unit, Rows: rows})
	}
	for i, limit := range share(lengths) {
		one := &out.Series[i]
		one.Rows = newest(one.Rows, limit)
		if limit < lengths[i] {
			one.Cut = cut(limit, lengths[i], one.Rows[0].At) + ", for fewer kinds or by something coarser."
		}
	}
	return out, nil
}

// whole widens a range to the weeks or months it touches, so that none is counted
// in part. It does not widen past now, where there is nothing yet.
func (s *service) whole(from, to time.Time, by string) (time.Time, time.Time) {
	var start func(time.Time) time.Time
	var months, days int
	switch by {
	case "week":
		days, start = 7, func(t time.Time) time.Time {
			return totals.DayStart(t.Year(), t.Month(), t.Day()-(int(t.Weekday())+6)%7, s.Settings.Zone)
		}
	case "month":
		months, start = 1, func(t time.Time) time.Time { return totals.DayStart(t.Year(), t.Month(), 1, s.Settings.Zone) }
	default:
		return from, to
	}
	last := start(to.Add(-time.Nanosecond).In(s.Settings.Zone))
	end := totals.DayStart(last.Year(), last.Month()+time.Month(months), last.Day()+days, s.Settings.Zone)
	if now := s.now(); end.After(now) {
		end = now
	}
	if end.Before(to) {
		end = to
	}
	return start(from.In(s.Settings.Zone)), end
}

// rows gives the newest rows, maxRows of them at most, and how many there are in all.
func (s *service) rows(ctx context.Context, k kinds.Kind, from, to time.Time, by string) (out []row, all int, err error) {
	out = []row{}
	if by == "reading" {
		samples, all, err := s.Store.Newest(ctx, k.Name, from, to, maxRows)
		for _, sample := range samples {
			out = append(out, row{At: s.local(sample.Start), Value: round(sample.Value), Source: sample.Source})
		}
		return out, all, err
	}
	buckets, err := s.Store.Daily(ctx, k.Name, from, to, by, s.Settings.Zone)
	if err != nil {
		return nil, 0, err
	}
	var days []store.Bucket
	var ends string
	if k.Total && (by == "week" || by == "month") {
		if days, err = s.Store.Daily(ctx, k.Name, from, to, "day", s.Settings.Zone); err != nil {
			return nil, 0, err
		}
		f, err := s.Store.Freshness(ctx)
		if err != nil {
			return nil, 0, err
		}
		until := f.ByKind[k.Name].CoveredTo
		if until.IsZero() {
			until = s.now()
		}
		ends = until.In(s.Settings.Zone).Format(time.DateOnly)
	}
	// A row is made only of what is given: several kinds by the hour over years
	// would else hold every one.
	first := max(0, len(buckets)-maxRows)
	for first > 0 && len(days) > 0 && days[0].Start.Before(buckets[first].Start) {
		days = days[1:]
	}
	for i := first; i < len(buckets); i++ {
		b := buckets[i]
		r := row{At: b.Start.In(s.Settings.Zone).Format(time.DateOnly), Count: b.Count}
		if by == "hour" {
			r.At = s.local(b.Start)
		}
		if k.Total {
			// The readings of an hourly kind are hours, which say nothing to count.
			r.Total, r.Count = round(b.Value), 0
			over, sum := 0, 0.0
			for len(days) > 0 && (i == len(buckets)-1 || days[0].Start.Before(buckets[i+1].Start)) {
				if days[0].Start.In(s.Settings.Zone).Format(time.DateOnly) >= ends {
					r.NotIn = ends
				} else {
					over, sum = over+1, sum+days[0].Value
				}
				r.Days, days = r.Days+1, days[1:]
			}
			if over > 0 {
				r.PerDay = round(sum / float64(over))
			}
		} else {
			r.Avg, r.Min, r.Max = round(b.Value), round(b.Min), round(b.Max)
		}
		out = append(out, r)
	}
	return out, len(buckets), nil
}

type spanIn struct {
	From string `json:"from,omitempty" jsonschema:"first date, such as 2026-01-31"`
	To   string `json:"to,omitempty" jsonschema:"last date, included; today if left out"`
}

func (s *service) sleepNights(ctx context.Context, in spanIn) (any, error) {
	if in.To == "" {
		in.To = s.now().In(s.Settings.Zone).Format(time.DateOnly)
	}
	from, to, err := s.span(in.From, in.To, 7)
	if err != nil {
		return nil, err
	}
	// A night begins the evening before the day it is dated by.
	ask(ctx, from.AddDate(0, 0, -1), to, "sleep")
	// A night is dated where it was slept, which need not be where the iPhone is now.
	zones, err := s.Store.Zones(ctx, s.home)
	if err != nil {
		return nil, err
	}
	nights := totals.NewNightly(s.Settings.Zone)
	nights.Travelled(zones)
	cutShort, err := s.Store.Sleep(ctx, from.AddDate(0, 0, -2), to.AddDate(0, 0, 1), func(began time.Time, parts []model.Sample) {
		nights.Passed(began)
		for _, part := range parts {
			nights.Add(part)
		}
	})
	if err != nil {
		return nil, err
	}

	type night struct {
		Date   string `json:"date"`
		From   string `json:"from"`
		To     string `json:"to"`
		Asleep int    `json:"asleep_min"`
		Awake  int    `json:"awake_min"`
		InBed  int    `json:"in_bed_min"`
		Core   int    `json:"core_min"`
		Deep   int    `json:"deep_min"`
		REM    int    `json:"rem_min"`
	}
	var out struct {
		Nights []night  `json:"nights"`
		Cut    []string `json:"added_through_claude_and_counted_only_where_no_other_sleep_was_recorded,omitempty"`
		More   string   `json:"more,omitempty"`
	}
	out.Nights = []night{}
	first, end := from.In(s.Settings.Zone).Format(time.DateOnly), to.Add(-time.Nanosecond).In(s.Settings.Zone).Format(time.DateOnly)
	// Sleep is said, and picked by its dates, as it was where it was slept.
	for _, a := range cutShort {
		zone := totals.SleptIn(zones, a.End)
		from, to := a.Start.In(zone), a.End.In(zone)
		if to.Format(time.DateOnly) >= first && from.Format(time.DateOnly) <= end {
			out.Cut = append(out.Cut, a.Text+" from "+stamp(from)+" to "+stamp(to))
		}
	}
	minutes := func(d time.Duration) int { return int(d.Round(time.Minute) / time.Minute) }
	for _, n := range nights.Nights() {
		if n.Date < first || n.Date > end {
			continue
		}
		out.Nights = append(out.Nights, night{n.Date, stamp(n.From), stamp(n.To), minutes(n.Asleep),
			minutes(n.Awake), minutes(n.InBed), minutes(n.Core), minutes(n.Deep), minutes(n.REM)})
	}
	if all := len(out.Nights); all > maxRows {
		out.Nights = newest(out.Nights, maxRows)
		out.More = cut(maxRows, all, out.Nights[0].Date) + "."
	}
	return out, nil
}
