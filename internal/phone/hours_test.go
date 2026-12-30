package phone

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/totals"
)

// walks is a whole run of a phone in zone that counted one step each minute, and
// sends them in quarters of an hour over whole days of its own clock.
func (h *home) walks(zone *time.Location) {
	h.t.Helper()
	stamp := func(t time.Time) string { return t.In(zone).Format(time.RFC3339) }
	run := h.startAs(stamp(h.now.Add(-time.Hour)), "1,234.5")
	from, err := time.Parse(time.RFC3339, run.Ask["steps"].From)
	h.ok(err)
	from = from.In(zone)
	var kind, value, unit, start, end, device []string
	for at := totals.DayStart(from.Year(), from.Month(), from.Day(), zone); at.Before(h.now); at = at.Add(15 * time.Minute) {
		kind, value, unit = append(kind, "Steps"), append(value, "15"), append(unit, "count")
		start, end = append(start, stamp(at)), append(end, stamp(at.Add(15*time.Minute)))
		device = append(device, source)
	}
	join := func(s []string) string { return strings.Join(s, "\n") }
	h.samples(run.Run, "steps", columns{Kind: join(kind), Value: join(value), Unit: join(unit), Start: join(start), End: join(end), Source: join(device)})
	h.end(run.Run)
}

func TestNoStepIsLostOrCountedTwiceWhereThePhoneMovesByPartOfAnHour(t *testing.T) {
	h := newHome(t)
	h.now = time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	eucla := time.FixedZone("", 8*3600+45*60)
	for i, at := range []*time.Location{zone, zone, zone, eucla, eucla, zone} {
		h.now = h.now.Add(5 * time.Hour)
		h.walks(at)
		// The first syncs are still catching up.
		if i < 2 {
			continue
		}
		rows, err := h.s.Samples(context.Background(), "steps", time.Unix(0, 0), h.now.AddDate(0, 0, 1), -1)
		h.ok(err)
		total := 0.0
		for n, r := range rows {
			total += r.Value
			if n > 0 && !r.Start.Equal(rows[n-1].Start.Add(time.Hour)) {
				t.Errorf("sync %d: the hour at %v follows the one at %v", i, r.Start.UTC(), rows[n-1].Start.UTC())
			}
		}
		if want := h.now.Sub(rows[0].Start).Minutes(); math.Abs(total-want) > 1e-6 {
			t.Errorf("sync %d: %v steps since %v, want %v", i, total, rows[0].Start.UTC(), want)
		}
	}
}
