package mcp

import (
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/rossetv/health-mcp/internal/model"
)

func TestADayIsAskedForWholeWhereTheClocksGoForwardAtMidnight(t *testing.T) {
	t.Parallel()
	zone, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	s := &service{Parts: Parts{Settings: model.Settings{Zone: zone}}, now: func() time.Time { return time.Date(2026, 10, 1, 12, 0, 0, 0, zone) }}
	first := time.Date(2026, 9, 6, 1, 0, 0, 0, zone) // that day begins at 01:00
	next := time.Date(2026, 9, 7, 0, 0, 0, 0, zone)
	for _, c := range []struct {
		from, to   string
		start, end time.Time
	}{
		{"2026-09-06", "2026-09-06", first, next},
		{"2026-09-05", "2026-09-05", first.Add(-24 * time.Hour), first},
		{"", "2026-09-07", first, next.AddDate(0, 0, 1)},
	} {
		start, end, err := s.span(c.from, c.to, 2)
		if err != nil || !start.Equal(c.start) || !end.Equal(c.end) {
			t.Errorf("from %q to %q: %v to %v, %v", c.from, c.to, start, end, err)
		}
	}
	if start, end := s.whole(first, next, "week"); !start.Equal(time.Date(2026, 8, 31, 0, 0, 0, 0, zone)) || !end.Equal(next) {
		t.Errorf("the week is %v to %v", start, end)
	}
}
