package totals

import (
	"math"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/model"
)

const (
	watch = "Alex’s Apple\u00a0Watch"
	phone = "Alex’s iPhone"
)

// at is a time of 10 March 2026; hours past 23 run into the next days.
func at(hour, minute int) time.Time {
	return time.Date(2026, 3, 10, hour, minute, 0, 0, time.UTC)
}

func steps(source string, start, end time.Time, value float64) model.Sample {
	return model.Sample{Kind: "steps", Source: source, Start: start, End: end, Value: value}
}

func total(kind string, start time.Time, value float64) model.Sample {
	return model.Sample{Kind: kind, Start: start, End: start.Add(time.Hour), Value: value}
}

func check[T any](t *testing.T, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestHourlyCountsAWalkOnceWhenWatchAndPhoneBothSawIt(t *testing.T) {
	t.Parallel()
	got := Hourly([]model.Sample{
		steps(phone, at(10, 0), at(10, 30), 580),
		steps(watch, at(10, 0), at(10, 30), 600),
	}, at(0, 0), at(24, 0), nil)
	check(t, got, []model.Sample{total("steps", at(10, 0), 600)})
}

func TestHourlyTakesThePhoneForTheTimeTheWatchWasOff(t *testing.T) {
	t.Parallel()
	got := Hourly([]model.Sample{
		steps(watch, at(10, 0), at(10, 30), 600),
		steps(phone, at(10, 0), at(11, 0), 1000),
	}, at(0, 0), at(24, 0), nil)
	check(t, got, []model.Sample{total("steps", at(10, 0), 1100)})
}

func TestHourlyRanksByHandThenWatchThenPhoneThenTheRest(t *testing.T) {
	t.Parallel()
	got := Hourly([]model.Sample{
		steps("Walk App", at(10, 30), at(11, 30), 120),
		steps(phone, at(10, 0), at(11, 0), 600),
		steps(watch, at(10, 0), at(10, 30), 600),
		steps("Health", at(10, 0), at(10, 10), 100),
	}, at(0, 0), at(24, 0), nil)
	// By hand 100 for the first quarter, Watch 15 of its 30 minutes, phone 30 of 60, app 30 of 60.
	check(t, got, []model.Sample{total("steps", at(10, 0), 700), total("steps", at(11, 0), 60)})
}

func TestHourlySplitsAReadingOverMidnightAndKeepsToTheWindow(t *testing.T) {
	t.Parallel()
	readings := []model.Sample{steps(watch, at(23, 30), at(24, 30), 100)}
	check(t, Hourly(readings, at(23, 0), at(25, 0), nil),
		[]model.Sample{total("steps", at(23, 0), 50), total("steps", at(24, 0), 50)})
	// The reading began before this window.
	check(t, Hourly(readings, at(24, 0), at(25, 0), nil), []model.Sample{total("steps", at(24, 0), 50)})
}

// What Health itself showed for these readings.
func TestHourlyShowsWhatHealthShows(t *testing.T) {
	t.Parallel()
	got := Hourly([]model.Sample{
		steps(watch, at(10, 0), at(10, 30), 1000), steps(phone, at(10, 0), at(10, 30), 950),
		steps(watch, at(12, 0), at(12, 20), 300),
		steps(watch, at(14, 0), at(14, 20), 400), steps(phone, at(14, 10), at(14, 40), 600),
		steps(phone, at(16, 0), at(16, 10), 70),
	}, at(0, 0), at(24, 0), nil)
	check(t, got, []model.Sample{total("steps", at(10, 0), 1000), total("steps", at(12, 0), 300),
		total("steps", at(14, 0), 600), total("steps", at(16, 0), 70)})
}

func TestHourlyGivesAQuarterToTheFirstSourceThatTouchesIt(t *testing.T) {
	t.Parallel()
	walk := steps(phone, at(8, 0), at(9, 0), 600)
	for name, c := range map[string]struct {
		watch model.Sample
		want  float64
	}{
		"one step of a minute":               {steps(watch, at(8, 20), at(8, 21), 1), 451},
		"over the end of a quarter":          {steps(watch, at(8, 29), at(8, 31), 2), 302},
		"up to the end of a quarter":         {steps(watch, at(8, 20), at(8, 30), 1), 451},
		"of no length":                       {steps(watch, at(8, 20), at(8, 20), 1), 451},
		"of no length, between two quarters": {steps(watch, at(8, 30), at(8, 30), 1), 301},
		"of no length, at the hour's end":    {steps(watch, at(9, 0), at(9, 0), 0), 450},
	} {
		got := Hourly([]model.Sample{walk, c.watch}, at(8, 0), at(9, 0), nil)
		if len(got) != 1 || got[0].Value != c.want {
			t.Errorf("%s: %+v, want %v", name, got, c.want)
		}
	}
}

// plainly says the rule once more, a quarter at a time.
func plainly(readings []model.Sample, from, to time.Time) map[time.Time]float64 {
	hours := map[time.Time]float64{}
	for q := from; q.Before(to); q = q.Add(15 * time.Minute) {
		end := q.Add(15 * time.Minute)
		for _, source := range []string{"Health", watch, phone, "Walk App"} {
			sum, touched := 0.0, false
			for _, r := range readings {
				switch {
				case r.Source != source:
				case r.Start.Equal(r.End):
					touched = touched || !r.Start.Before(q) && !r.Start.After(end)
					if !r.Start.Before(q) && r.Start.Before(end) {
						sum += r.Value
					}
				case r.Start.Before(end) && r.End.After(q):
					touched = true
					in := min(r.End.Unix(), end.Unix()) - max(r.Start.Unix(), q.Unix())
					sum += r.Value * float64(in) / r.End.Sub(r.Start).Seconds()
				}
			}
			if touched {
				hours[q.Truncate(time.Hour)] += sum
				break
			}
		}
	}
	return hours
}

func TestHourlyKeepsToTheRuleOnAnyDay(t *testing.T) {
	t.Parallel()
	for seed := range uint64(50) {
		rnd := rand.New(rand.NewPCG(seed, 1))
		var readings []model.Sample
		for range 60 {
			source := []string{"Health", watch, phone, "Walk App"}[rnd.IntN(4)]
			// Every fifth minute, so that many begin or end on a quarter.
			start := at(0, 5*rnd.IntN(24*12))
			readings = append(readings, steps(source, start, start.Add(time.Duration(5*rnd.IntN(6))*time.Minute), float64(rnd.IntN(500))))
		}
		got := map[time.Time]float64{}
		for _, hour := range Hourly(readings, at(0, 0), at(27, 0), nil) {
			got[hour.Start] = hour.Value
		}
		for hour, want := range plainly(readings, at(0, 0), at(27, 0)) {
			if math.Abs(got[hour]-want) > 1e-6 {
				t.Errorf("day %d, %s: %v, want %v", seed, hour.Format("15:04"), got[hour], want)
			}
			delete(got, hour)
		}
		if len(got) > 0 {
			t.Errorf("day %d: made up %v", seed, got)
		}
	}
}

func TestHourlyKeepsKindsApart(t *testing.T) {
	t.Parallel()
	got := Hourly([]model.Sample{
		steps(watch, at(10, 0), at(10, 30), 600),
		{Kind: "walking_running_distance", Source: phone, Start: at(10, 0), End: at(10, 30), Value: 0.5},
	}, at(0, 0), at(24, 0), nil)
	check(t, got, []model.Sample{total("steps", at(10, 0), 600), total("walking_running_distance", at(10, 0), 0.5)})
}

func TestHourlyGivesADayTheSameInOneWindowAndInTwentyFour(t *testing.T) {
	t.Parallel()
	readings := []model.Sample{
		steps(watch, at(-1, 50), at(0, 20), 90),
		steps(watch, at(9, 40), at(11, 5), 333),
		steps(phone, at(9, 0), at(12, 0), 1000),
		steps("Walk App", at(23, 45), at(24, 15), 30),
	}
	var byHour []model.Sample
	for h := range 24 {
		byHour = append(byHour, Hourly(readings, at(h, 0), at(h+1, 0), nil)...)
	}
	check(t, byHour, Hourly(readings, at(0, 0), at(24, 0), nil))
}

func TestHourlyGoesByRealTimeOverAClockChange(t *testing.T) {
	t.Parallel()
	summer := time.FixedZone("", 3600)
	// 00:30 in winter time to 02:30 in summer time is one hour.
	got := Hourly([]model.Sample{steps(watch,
		time.Date(2026, 3, 29, 0, 30, 0, 0, time.UTC),
		time.Date(2026, 3, 29, 2, 30, 0, 0, summer), 60),
	}, time.Date(2026, 3, 29, 0, 0, 0, 0, time.UTC), time.Date(2026, 3, 29, 23, 0, 0, 0, time.UTC), nil)
	check(t, got, []model.Sample{
		total("steps", time.Date(2026, 3, 29, 0, 0, 0, 0, time.UTC), 30),
		total("steps", time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC), 30),
	})
}

func TestAnHourCountsTheWatchAloneWhereItWasWorn(t *testing.T) {
	t.Parallel()
	got := Groups([]model.Sample{
		steps("", at(9, 0), at(9, 0), 70),
		steps("", at(10, 7), at(10, 7), 1950),
		steps("", at(11, 0), at(11, 0), 20), steps("", at(11, 40), at(11, 40), 30),
		steps("", at(12, 0), at(12, 0), 900),
	}, []model.Sample{
		steps("", at(9, 0), at(9, 0), 0),
		steps("", at(10, 0), at(10, 0), 1000),
		// Two Watches changed over within the hour.
		steps("", at(12, 0), at(12, 0), 300), steps("", at(12, 0), at(12, 0), 200),
	})
	check(t, got, []model.Sample{total("steps", at(9, 0), 70), total("steps", at(10, 0), 1000),
		total("steps", at(11, 0), 50), total("steps", at(12, 0), 500)})
}

func TestAWatchCountsFirstWhateverItIsCalled(t *testing.T) {
	t.Parallel()
	readings := []model.Sample{steps(phone, at(10, 0), at(10, 10), 90), steps("Blue", at(10, 0), at(10, 10), 100)}
	check(t, Hourly(readings, at(0, 0), at(24, 0), map[string]model.Device{"Blue": model.Watch}), []model.Sample{total("steps", at(10, 0), 100)})
}

func TestAPhoneCountsBeforeAppsWhateverItIsCalled(t *testing.T) {
	t.Parallel()
	readings := []model.Sample{steps("Kim", at(10, 0), at(10, 10), 90), steps("A Walk App", at(10, 0), at(10, 10), 100)}
	known := map[string]model.Device{"Kim": model.Phone}
	check(t, Hourly(readings, at(0, 0), at(24, 0), known), []model.Sample{total("steps", at(10, 0), 90)})
	// The iPhone's own name says more than hardware that an app shares with it.
	known = map[string]model.Device{"A Walk App": model.Phone}
	readings[0].Source = phone
	check(t, Hourly(readings, at(0, 0), at(24, 0), known), []model.Sample{total("steps", at(10, 0), 90)})
}

func TestAnHourOfWhatMayBeAWatchIsNeverAddedToTheRest(t *testing.T) {
	t.Parallel()
	hour := func(value float64) []model.Sample { return []model.Sample{steps("", at(10, 0), at(10, 0), value)} }
	for name, c := range map[string]struct {
		all    float64
		watch  []model.Sample
		others [][]model.Sample
		want   float64
	}{
		"it has more":                {190, nil, [][]model.Sample{hour(100)}, 100},
		"the rest has more":          {110, nil, [][]model.Sample{hour(20)}, 90},
		"two of them":                {740, nil, [][]model.Sample{hour(200), hour(40)}, 500},
		"beside one that is a Watch": {290, hour(80), [][]model.Sample{hour(120)}, 80},
	} {
		if got := Groups(hour(c.all), c.watch, c.others...); len(got) != 1 || got[0].Value != c.want {
			t.Errorf("%s: %+v, want %v", name, got, c.want)
		}
	}
}

func TestHoursBeginOnTheHourOfAZoneThatIsHalfAnHourOff(t *testing.T) {
	t.Parallel()
	zone := time.FixedZone("", 5*3600+1800)
	midnight := time.Date(2026, 3, 10, 0, 0, 0, 0, zone)
	got := Groups([]model.Sample{steps("", midnight.Add(5*time.Minute), midnight.Add(5*time.Minute), 50)}, nil)
	check(t, got, []model.Sample{total("steps", midnight, 50)})

	got = Hourly([]model.Sample{steps(watch, midnight.Add(40*time.Minute), midnight.Add(80*time.Minute), 40)},
		midnight, midnight.Add(24*time.Hour), nil)
	check(t, got, []model.Sample{total("steps", midnight, 20), total("steps", midnight.Add(time.Hour), 20)})
}
