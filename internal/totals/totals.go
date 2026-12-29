// Package totals adds up readings without counting two devices twice.
package totals

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/rossetv/health-mcp/internal/model"
)

// quarter is the stretch of the clock in which Health counts one source alone.
const quarter = 15 * time.Minute

// Hourly gives the totals of the hours from from to to, of each kind among the
// readings, which must be all that touch that time. It counts as Health does: in
// each quarter hour of the clock only the first source that has a reading there,
// where what was typed in by hand comes first, then the Watch, the iPhone and
// other apps. A reading over several quarters is shared out by time. An hour
// begins on the hour of the reading's own offset and lasts an hour of real time,
// so a clock change neither adds nor loses one. known names the sources whose name
// need not say what they are.
func Hourly(readings []model.Sample, from, to time.Time, known map[string]model.Device) []model.Sample {
	byKind := map[string][]model.Sample{}
	for _, r := range readings {
		byKind[r.Kind] = append(byKind[r.Kind], r)
	}
	var out []model.Sample
	for _, kind := range slices.Sorted(maps.Keys(byKind)) {
		rows := byKind[kind]
		slices.SortStableFunc(rows, func(a, b model.Sample) int { return bySource(a, b, known) })
		hours := map[int64]float64{}
		// taken and own hold quarters by when they begin.
		taken, own := map[int64]bool{}, map[int64]bool{}
		for i, r := range rows {
			length := r.End.Sub(r.Start)
			counted := map[int64]time.Duration{}
			q := r.Start.Truncate(quarter)
			// Health takes a reading of no length between two quarters for one of both.
			if length == 0 && q.Equal(r.Start) {
				own[q.Add(-quarter).Unix()] = true
			}
			for first := true; first || q.Before(r.End); first, q = false, q.Add(quarter) {
				own[q.Unix()] = true
				if taken[q.Unix()] || q.Before(from) || !q.Before(to) {
					continue
				}
				start, end := later(q, r.Start), q.Add(quarter)
				if r.End.Before(end) {
					end = r.End
				}
				counted[HourOf(q).Unix()] += end.Sub(start)
			}
			for hour, part := range counted {
				share := 1.0
				if length > 0 {
					share = float64(part) / float64(length)
				}
				hours[hour] += r.Value * share
			}
			if i == len(rows)-1 || rows[i+1].Source != r.Source {
				maps.Copy(taken, own)
				clear(own)
			}
		}
		for _, hour := range slices.Sorted(maps.Keys(hours)) {
			start := time.Unix(hour, 0).In(from.Location())
			out = append(out, model.Sample{Kind: kind, Start: start, End: start.Add(time.Hour), Value: hours[hour]})
		}
	}
	return out
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// Groups takes Shortcuts' own hourly sums of one kind, over all sources, over the
// Watch alone and over each other source that may be a Watch. In a sum of all
// sources, the iPhone and the Watch are added up. So each hour is the Watch's where
// it has one, and else the largest of what each of the others and the rest have.
func Groups(all, watch []model.Sample, others ...[]model.Sample) []model.Sample {
	worn := byHour(watch)
	apart := make([]map[int64]model.Sample, len(others))
	for i, other := range others {
		apart[i] = byHour(other)
	}
	hours := byHour(all)
	for hour, sum := range hours {
		if w := worn[hour]; w.Value > 0 {
			sum.Value = w.Value
		} else {
			largest := 0.0
			for _, other := range apart {
				largest = max(largest, other[hour].Value)
				sum.Value -= other[hour].Value
			}
			sum.Value = max(sum.Value, largest)
		}
		hours[hour] = sum
	}
	return slices.SortedFunc(maps.Values(hours), func(a, b model.Sample) int { return a.Start.Compare(b.Start) })
}

// byHour cuts groups to the hour, adding up two of the same one.
func byHour(groups []model.Sample) map[int64]model.Sample {
	hours := map[int64]model.Sample{}
	for _, g := range groups {
		g.Start = HourOf(g.Start)
		g.End = g.Start.Add(time.Hour)
		g.Value += hours[g.Start.Unix()].Value
		hours[g.Start.Unix()] = g
	}
	return hours
}

// HourOf cuts t to the hour in its own offset. Truncate would cut to the hours
// of UTC, which begin at half past in a zone like +05:30.
func HourOf(t time.Time) time.Time {
	return t.Add(-time.Duration(t.Minute())*time.Minute - time.Duration(t.Second())*time.Second - time.Duration(t.Nanosecond()))
}

// DayStart gives the first moment of a day in zone. Where the clocks go forward
// at midnight there is no 00:00, and time.Date would give 23:00 of the day before.
func DayStart(year int, month time.Month, day int, zone *time.Location) time.Time {
	t := time.Date(year, month, day, 0, 0, 0, 0, zone)
	if t.Hour() == 23 {
		t = t.Add(time.Hour)
	}
	return t
}

func rank(source string, known map[string]model.Device) int {
	s := strings.ToLower(source)
	switch {
	case s == "health": // what the Health app calls what was typed into it
		return 0
	case known[source] == model.Watch, strings.Contains(s, "watch"):
		return 1
	case strings.Contains(s, "iphone"), strings.Contains(s, "ipad"):
		return 2
	case known[source] == model.Phone: // an app can write with the iPhone's hardware too
		return 3
	}
	return 4
}

func bySource(a, b model.Sample, known map[string]model.Device) int {
	return cmp.Or(cmp.Compare(rank(a.Source, known), rank(b.Source, known)), cmp.Compare(a.Source, b.Source))
}
