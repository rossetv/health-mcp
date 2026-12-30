package totals

import (
	"maps"
	"slices"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/rossetv/health-mcp/internal/model"
)

func sleep(source, stage string, start, end time.Time) model.Sample {
	return model.Sample{Kind: "sleep", Source: source, Text: stage, Start: start, End: end}
}

func london(t *testing.T) *time.Location {
	t.Helper()
	zone, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Fatal(err)
	}
	return zone
}

func TestNightsTakesTheWatchsStagesAndThePhoneOnlyForTheRest(t *testing.T) {
	t.Parallel()
	got := Nights([]model.Sample{
		sleep(phone, "In Bed", at(22, 30), at(31, 0)),
		sleep(phone, "Asleep", at(22, 45), at(30, 45)),
		sleep(watch, "Core", at(23, 0), at(25, 0)),
		sleep(watch, "Deep", at(25, 0), at(26, 0)),
		sleep(watch, "Awake", at(26, 0), at(26, 15)),
		sleep(watch, "REM", at(26, 15), at(27, 0)),
		sleep(watch, "HKCategoryValueSleepAnalysisAsleepCore", at(27, 0), at(30, 30)),
	}, time.UTC)
	check(t, got, []Night{{
		Date: "2026-03-11", From: at(22, 30), To: at(31, 0),
		InBed:  8*time.Hour + 30*time.Minute,
		Asleep: 7*time.Hour + 45*time.Minute,
		Awake:  15 * time.Minute,
		Core:   5*time.Hour + 30*time.Minute,
		Deep:   time.Hour,
		REM:    45 * time.Minute,
	}})
}

func TestNightsRunFromSixInTheEveningToSix(t *testing.T) {
	t.Parallel()
	got := Nights([]model.Sample{
		sleep(watch, "Core", at(43, 0), at(44, 0)), // the next evening
		sleep(watch, "Core", at(23, 0), at(31, 0)),
		sleep(watch, "Core", at(37, 0), at(37, 30)), // nap
		sleep(watch, "Core", at(41, 30), at(42, 0)), // ends at 18:00 sharp
	}, time.UTC)
	check(t, got, []Night{
		{Date: "2026-03-11", From: at(23, 0), To: at(42, 0), InBed: 9 * time.Hour, Asleep: 9 * time.Hour, Core: 9 * time.Hour},
		{Date: "2026-03-12", From: at(43, 0), To: at(44, 0), InBed: time.Hour, Asleep: time.Hour, Core: time.Hour},
	})
}

func TestNightsCountOverlappingReadingsOfOneSourceOnce(t *testing.T) {
	t.Parallel()
	got := Nights([]model.Sample{
		sleep(watch, "Core", at(1, 0), at(3, 0)),
		sleep(watch, "Core", at(2, 0), at(4, 0)),
	}, time.UTC)
	check(t, got, []Night{{Date: "2026-03-10", From: at(1, 0), To: at(4, 0), InBed: 3 * time.Hour, Asleep: 3 * time.Hour, Core: 3 * time.Hour}})
}

func TestAKnownStageWinsOverSleepOfNone(t *testing.T) {
	t.Parallel()
	want := []Night{{Date: "2026-03-11", From: at(23, 0), To: at(31, 0), InBed: 8 * time.Hour,
		Asleep: 7*time.Hour + 30*time.Minute, Awake: 30 * time.Minute, Deep: time.Hour}}
	for _, source := range []string{"health-mcp", "Shortcuts"} {
		night := []model.Sample{
			sleep("Shortcuts", "Asleep", at(23, 0), at(31, 0)),
			sleep(source, "Awake", at(27, 0), at(27, 30)),
			sleep(source, "Deep", at(28, 0), at(29, 0)),
		}
		check(t, Nights(night, time.UTC), want)
		slices.Reverse(night)
		check(t, Nights(night, time.UTC), want)
	}
}

func TestNightsOverAClockChangeLastAsLongAsTheyDid(t *testing.T) {
	t.Parallel()
	zone := london(t)
	from := time.Date(2026, 10, 24, 23, 0, 0, 0, zone)
	to := time.Date(2026, 10, 25, 7, 0, 0, 0, zone)
	got := Nights([]model.Sample{sleep(watch, "Deep", from.UTC(), to.UTC())}, zone)
	check(t, got, []Night{{Date: "2026-10-25", From: from, To: to, InBed: 9 * time.Hour, Asleep: 9 * time.Hour, Deep: 9 * time.Hour}})
}

func TestANightThatIsOverIsNotHeldOn(t *testing.T) {
	n := NewNightly(time.UTC)
	from := time.Date(2026, 1, 1, 23, 0, 0, 0, time.UTC)
	for range 100 {
		n.Passed(from)
		n.Add(model.Sample{Start: from, End: from.Add(8 * time.Hour), Text: "Core"})
		from = from.AddDate(0, 0, 1)
	}
	if len(n.open)+len(n.pending) != 1 {
		t.Errorf("%d nights and %d readings held", len(n.open), len(n.pending))
	}
	if got := len(n.Nights()); got != 100 {
		t.Errorf("%d nights", got)
	}
}

func TestANightStaysWholeWhereTheClocksGoForwardAtMidnight(t *testing.T) {
	t.Parallel()
	zone, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	n := NewNightly(zone)
	from := time.Date(2026, 9, 5, 22, 0, 0, 0, zone)
	for i := range 7 {
		start := from.Add(time.Duration(i) * time.Hour)
		n.Passed(start)
		n.Add(sleep(watch, "Core", start, start.Add(time.Hour)))
	}
	to := from.Add(7 * time.Hour)
	check(t, n.Nights(), []Night{{Date: "2026-09-06", From: from, To: to, InBed: 7 * time.Hour, Asleep: 7 * time.Hour, Core: 7 * time.Hour}})
}

// deep is a stretch of one stage, from an hour of 2026-03-10 counted on past midnight.
func deep(from, to int, minutes ...int) model.Sample {
	start, end := at(from, 0), at(to, 0)
	if len(minutes) == 2 {
		start, end = at(from, minutes[0]), at(to, minutes[1])
	}
	return sleep(watch, "Deep", start, end)
}

// streamed makes the nights as readings come from the copy: one by one, in the order they begin.
func streamed(rows []model.Sample) []Night {
	n := NewNightly(time.UTC)
	for _, r := range rows {
		n.Passed(r.Start)
		n.Add(r)
	}
	return n.Nights()
}

func TestSleepThroughSixInTheEveningIsPartedThereWhereNobodyMoved(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		rows []model.Sample
		// minutes asleep by date
		want map[string]int
	}{
		"a day sleeper who wakes now before six and now after": {
			[]model.Sample{deep(9, 17, 50, 50), deep(34, 41, 10, 40), deep(41, 42, 40, 10), deep(57, 65, 50, 50)},
			map[string]int{"2026-03-10": 480, "2026-03-11": 450, "2026-03-12": 510},
		},
		"34 hours asleep": {
			[]model.Sample{deep(22, 42), deep(42, 56)},
			map[string]int{"2026-03-11": 1200, "2026-03-12": 840},
		},
		"in bed over two nights": {
			[]model.Sample{sleep(phone, "In Bed", at(22, 0), at(56, 0)), deep(23, 31), deep(47, 55)},
			map[string]int{"2026-03-11": 480, "2026-03-12": 480},
		},
		"a nap and then sleep that begins before six": {
			[]model.Sample{deep(8, 9), deep(13, 14), deep(14, 44), deep(44, 45)},
			map[string]int{"2026-03-10": 120, "2026-03-12": 1860},
		},
	} {
		for way, nights := range map[string][]Night{"at once": Nights(c.rows, time.UTC), "one by one": streamed(c.rows)} {
			got := map[string]int{}
			for _, n := range nights {
				got[n.Date] += int(n.Asleep / time.Minute)
			}
			if len(nights) != len(c.want) || !maps.Equal(got, c.want) {
				t.Errorf("%s, %s: %d nights of %v minutes, want %v", name, way, len(nights), got, c.want)
			}
		}
	}
}
