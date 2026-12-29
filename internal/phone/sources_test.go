package phone

import (
	"cmp"
	"context"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/totals"
)

const (
	aWatch  = "Alex’s Apple Watch"
	anPhone = "Alex’s iPhone"
)

// health is what an iPhone holds, which sums hours as Shortcuts does: of all
// sources together.
type health struct {
	*home
	all []model.Sample
	// silent are the sources it gives no sum for by their names.
	silent []string
	// stopsAt is a kind that the Shortcut does not get past.
	stopsAt string
}

func newHealth(t *testing.T) *health { return &health{home: newHome(t)} }

// takes has a source count over minutes from the time ago.
func (h *health) takes(kind, source string, ago time.Duration, minutes int, value float64) {
	at := h.ago(ago)
	h.all = append(h.all, model.Sample{Kind: kind, Source: source, Start: at, End: at.Add(time.Duration(minutes) * time.Minute), Value: value})
}

// withinOneHour moves ten minutes back, as sums put a reading into the hour it begins in.
func (h *health) withinOneHour(ago time.Duration) time.Duration {
	if over := h.ago(ago).Minute() + 10 - 60; over > 0 {
		ago += time.Duration(over) * time.Minute
	}
	return ago
}

// wears has a source count steps, energy, flights and stand minutes for ten minutes;
// the iPhone in the pocket counts nine tenths of the first two.
func (h *health) wears(watch string, ago time.Duration, energy float64) {
	ago = h.withinOneHour(ago)
	h.takes("steps", watch, ago, 10, 10*energy)
	h.takes("steps", anPhone, ago, 10, 9*energy)
	h.takes("active_energy", watch, ago, 10, energy)
	h.takes("active_energy", anPhone, ago, 10, 0.9*energy)
	h.takes("flights_climbed", watch, ago, 1, 1)
	h.takes("stand_minutes", watch, ago, 1, 1)
}

func (h *health) columns(rows []model.Sample) columns {
	k, _ := kinds.ByName(rows[0].Kind)
	var c columns
	for i, r := range rows {
		end := "\n"
		if i == len(rows)-1 {
			end = ""
		}
		c.Kind += k.Find + end
		c.Value += strconv.FormatFloat(r.Value, 'f', -1, 64) + end
		c.Unit += k.Unit + end
		c.Start += h.stamp(r.Start) + end
		c.End += h.stamp(r.End) + end
		c.Source += r.Source + end
	}
	return c
}

// sums gives the hours of one source, or of all where it is empty.
func (h *health) sums(rows []model.Sample, source string) columns {
	hours := map[time.Time]model.Sample{}
	for _, r := range rows {
		if source == "" || r.Source == source {
			hour := r.Start.Truncate(time.Hour)
			hours[hour] = model.Sample{Kind: r.Kind, Start: hour, End: hour, Value: hours[hour].Value + r.Value}
		}
	}
	if len(hours) == 0 {
		return columns{}
	}
	return h.columns(slices.SortedFunc(maps.Values(hours), func(a, b model.Sample) int { return a.Start.Compare(b.Start) }))
}

// syncs is one whole run. It gives what was asked of active energy.
func (h *health) syncs() ask {
	h.t.Helper()
	r := h.start()
	h.next(r.Run, "")
	for _, k := range kinds.All {
		one := r.Ask[k.Name]
		from, _ := time.Parse(time.RFC3339, one.From)
		to, _ := time.Parse(time.RFC3339, one.To)
		var rows []model.Sample
		for _, s := range h.all {
			if s.Kind == k.Name && !s.Start.Before(from) && s.Start.Before(to) {
				rows = append(rows, s)
			}
		}
		if cmp.Or(one.How, "no") == "no" || !slices.ContainsFunc(h.all, func(s model.Sample) bool { return s.Kind == k.Name }) {
			continue
		}
		if k.Name == h.stopsAt {
			h.now = h.now.Add(time.Minute)
			return r.Ask["active_energy"]
		}
		var c columns
		if len(rows) > 0 && one.How == "readings" {
			c = h.columns(rows)
		} else if len(rows) > 0 {
			c = h.sums(rows, "")
			for _, w := range []struct {
				name string
				into **columns
			}{{one.Watch, &c.Watch}, {one.Watch2, &c.Watch2}} {
				if w.name != "" {
					part := h.sums(rows, w.name)
					if slices.Contains(h.silent, w.name) {
						part = columns{}
					}
					*w.into = &part
				}
			}
		}
		if refused := h.samples(r.Run, k.Name, c).Refused; len(refused) > 0 {
			h.t.Errorf("refused: %v", refused)
		}
	}
	h.end(r.Run)
	h.now = h.now.Add(time.Minute)
	return r.Ask["active_energy"]
}

// lacks checks how many hours of active energy are said to be left out.
func (h *health) lacks(want int) model.KindState {
	h.t.Helper()
	f, err := h.s.Freshness(context.Background())
	h.ok(err)
	state := f.ByKind["active_energy"]
	if len(state.MissingHours) != want {
		h.t.Errorf("said to lack %v, want %d hours", state.MissingHours, want)
	}
	return state
}

func TestEnergyIsTheWatchsWhereItWasWornAndElseThePhones(t *testing.T) {
	h := newHealth(t)
	h.wears(aWatch, 4*time.Hour, 100)
	h.takes("active_energy", anPhone, 2*time.Hour, 10, 30)
	// Until it is known whether there is a Watch, sums could hold it twice.
	if asked := h.syncs(); asked.How != "no" {
		t.Errorf("the first sync asks for %+v", asked)
	}
	if asked := h.syncs(); asked.How != "watch" || asked.Watch != aWatch {
		t.Errorf("asked %+v", asked)
	}
	h.holds("active_energy", 100, 30)
	h.holds("steps", 1000)
}

func TestWithoutAWatchEnergyIsReadOnce(t *testing.T) {
	h := newHealth(t)
	h.takes("steps", anPhone, 2*time.Hour, 10, 300)
	h.takes("active_energy", anPhone, 2*time.Hour, 10, 30)
	h.syncs()
	if asked := h.syncs(); asked.How != "hours" || asked.Watch != "" {
		t.Errorf("asked %+v", asked)
	}
	h.holds("active_energy", 30)
}

func TestAnotherWatchNeverMakesEnergyCountTwice(t *testing.T) {
	for name, next := range map[string]struct {
		watch  string
		rename bool
	}{
		"a new one":                                {"Alex’s Ultra Watch", false},
		"a new one with a name of its own":         {"Blue", false},
		"renamed":                                  {"Alex’s Watch", true},
		"renamed to what does not say it is one":   {"Blue", true},
		"renamed, with an app that says it is one": {"Blue", true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHealth(t)
			h.wears(aWatch, 4*time.Hour, 100)
			if name == "renamed, with an app that says it is one" {
				h.takes("steps", "Watch Steps", 4*time.Hour, 10, 1000)
				h.takes("active_energy", "Watch Steps", 4*time.Hour, 10, 100)
			}
			h.syncs()
			h.syncs()
			h.holds("active_energy", 100)

			h.now = h.now.Add(3 * time.Hour)
			if next.rename {
				for i := range h.all {
					if h.all[i].Source == aWatch {
						h.all[i].Source = next.watch
					}
				}
			}
			h.wears(next.watch, time.Hour, 50)
			h.syncs()
			h.holds("active_energy", 100)
			h.lacks(1)
			h.syncs()
			h.holds("active_energy", 100, 50)
			h.lacks(0)
		})
	}
}

func TestAWatchTakenUpAgainAfterMonthsDoesNotCountTwice(t *testing.T) {
	h := newHealth(t)
	// Without its stand minutes, only the time it was away tells.
	h.wears(aWatch, 4*time.Hour, 100)
	h.all = h.all[:4]
	h.syncs()
	h.syncs()
	for range 18 {
		h.now = h.now.Add(48 * time.Hour)
		h.takes("steps", anPhone, time.Hour, 10, 300)
		h.takes("active_energy", anPhone, time.Hour, 10, 30)
		h.syncs()
	}
	if asked := h.syncs(); asked.How != "hours" {
		t.Errorf("still asks for %+v", asked)
	}
	h.now = h.now.Add(12 * time.Hour)
	h.wears(aWatch, time.Hour, 100)
	h.all = h.all[:len(h.all)-1]
	h.syncs()
	h.lacks(1)
	h.syncs()
	if got := h.held("active_energy"); got[len(got)-1] != 100 {
		t.Errorf("the last hour is %v", got[len(got)-1])
	}
}

// Read ahead of the steps, the sums of a Watch bought in the gap would be taken.
func TestAWatchBoughtInALongGapDoesNotCountTwice(t *testing.T) {
	h := newHealth(t)
	h.wears(aWatch, 4*time.Hour, 100)
	h.syncs()
	h.syncs()
	h.now = h.now.Add(40 * 24 * time.Hour)
	want := []float64{100}
	for ago := 39; ago > 0; ago-- {
		watch := aWatch
		if ago < 20 {
			watch = "Blue"
		}
		h.wears(watch, time.Duration(ago)*24*time.Hour, 100)
		want = append(want, 100)
	}
	for range 20 {
		h.syncs()
	}
	// Its first days are past by the time its name is known.
	h.lacks(2)
	h.holds("active_energy", want[2:]...)
}

func TestAnHourWithoutTheWatchsOwnSumIsLeftOutAloneAndSaid(t *testing.T) {
	h := newHealth(t)
	h.wears(aWatch, 9*time.Hour, 100)
	h.syncs()
	h.syncs()
	h.wears(aWatch, 4*time.Hour, 50)
	h.takes("active_energy", anPhone, 2*time.Hour, 10, 30)
	h.silent = []string{aWatch}
	h.syncs()
	// The first hour was right before, and stays.
	h.holds("active_energy", 100, 30)
	if left := h.lacks(1); len(left.MissingHours) == 1 && !left.MissingHours[0].Equal(h.ago(4*time.Hour).Truncate(time.Hour)) {
		t.Errorf("said to lack %v", left.MissingHours)
	}
	h.silent = nil
	h.syncs()
	h.holds("active_energy", 100, 50, 30)
	h.lacks(0)
}

func TestAnExportFillsTheHoursLeftOut(t *testing.T) {
	h := newHealth(t)
	h.wears(aWatch, 9*time.Hour, 100)
	h.silent = []string{aWatch}
	h.syncs()
	h.syncs()
	h.lacks(1)
	h.exports(nil)
	h.holds("active_energy", 100)
	h.lacks(0)
}

func TestTenDaysWithoutTheWatchsOwnSumHarmsNothingElse(t *testing.T) {
	h := newHealth(t)
	h.silent = []string{aWatch}
	var alone, steps []float64
	for day := range 10 {
		h.now = h.now.Add(12 * time.Hour)
		h.takes("active_energy", anPhone, time.Hour, 10, float64(day+1))
		h.syncs()
		h.now = h.now.Add(12 * time.Hour)
		h.wears(aWatch, time.Hour, 100)
		h.syncs()
		alone, steps = append(alone, float64(day+1)), append(steps, 1000)
	}
	h.holds("active_energy", alone...)
	h.holds("steps", steps...)
	if asked := h.lacks(10).WatchesAsked; !slices.Equal(asked, []string{aWatch}) {
		t.Errorf("says the names asked for are %v", asked)
	}
	h.silent = nil
	for range 3 {
		h.syncs()
		h.now = h.now.Add(12 * time.Hour)
	}
	if state := h.lacks(7); state.WatchesAsked != nil || !state.CoveredTo.After(h.now.Add(-25*time.Hour)) {
		t.Errorf("once the sums came again: %+v", state)
	}
}

// One iPhone and one Watch, which is renamed on the way, and a Shortcut that stops
// at energy now and then.
func TestSixtyOrdinaryDaysOfEnergyAllComeIn(t *testing.T) {
	h := newHealth(t)
	var want []float64
	watch := aWatch
	for day := range 60 {
		if day == 20 {
			watch = "Blue"
			for i := range h.all {
				if h.all[i].Source == aWatch {
					h.all[i].Source = watch
				}
			}
		}
		h.stopsAt = ""
		if day%9 == 5 {
			h.stopsAt = "active_energy"
		}
		h.now = h.now.Add(12 * time.Hour)
		h.takes("steps", anPhone, time.Hour, 10, 300)
		h.takes("active_energy", anPhone, time.Hour, 10, 30)
		h.syncs()
		h.stopsAt = ""
		h.now = h.now.Add(12 * time.Hour)
		h.wears(watch, time.Hour, float64(100+day))
		h.syncs()
		want = append(want, 30, float64(100+day))
	}
	h.syncs()
	h.holds("active_energy", want...)
	h.lacks(0)
}

func TestAnAppWithoutEnergyHoldsNoneBack(t *testing.T) {
	h := newHealth(t)
	var want []float64
	for range 10 {
		h.now = h.now.Add(12 * time.Hour)
		h.takes("steps", anPhone, 2*time.Hour, 10, 900)
		h.takes("active_energy", anPhone, 2*time.Hour, 10, 90)
		h.takes("steps", "Walk App", 2*time.Hour, 10, 900)
		want = append(want, 90)
		h.syncs()
	}
	h.holds("active_energy", want...)
	h.lacks(0)
}

// A Watch can write no active energy in a quiet hour, though it was worn.
func TestAnHourInWhichTheWatchWroteNoEnergyIsTaken(t *testing.T) {
	h := newHealth(t)
	h.wears(aWatch, 9*time.Hour, 100)
	h.takes("stand_minutes", aWatch, 5*time.Hour, 1, 1)
	h.takes("active_energy", anPhone, 5*time.Hour, 10, 30)
	h.syncs()
	h.syncs()
	h.holds("active_energy", 100, 30)
	h.lacks(0)
}

func TestASumOfTheSecondSourceIsNotTakenForTheFirsts(t *testing.T) {
	h := newHealth(t)
	h.wears(aWatch, 5*time.Hour, 80)
	h.wears("Blue", 2*time.Hour, 100)
	h.syncs()
	r := h.start()
	asked := r.Ask["active_energy"]
	if asked.Watch2 == "" {
		t.Fatalf("asked %+v", asked)
	}
	var energy []model.Sample
	for _, one := range h.all {
		if one.Kind == "active_energy" {
			energy = append(energy, one)
		}
	}
	c, second := h.sums(energy, ""), h.sums(energy, asked.Watch2)
	c.Watch2 = &second
	h.samples(r.Run, "active_energy", c)
	// The first gave nothing, so only the hour of the second is certain.
	h.holds("active_energy", map[string]float64{aWatch: 80, "Blue": 100}[asked.Watch2])
	h.lacks(1)
}

// exports takes in a Health export made now.
func (h *health) exports(hardware map[string]string) {
	h.t.Helper()
	_, err := h.s.Import(context.Background(), h.now, func(add func(model.Sample) error) error {
		for _, r := range h.all {
			r.Hardware = hardware[r.Source]
			if err := add(r); err != nil {
				return err
			}
		}
		return nil
	}, totals.Hourly)
	h.ok(err)
}

func (h *health) without(kind string) {
	h.all = slices.DeleteFunc(h.all, func(r model.Sample) bool { return r.Kind == kind })
}

// Whatever is known of the Watch, each hour comes out as the Watch's where it was
// worn and as the iPhone's elsewhere, or is said to be left out.
func TestEnergyComesOutRightWhateverIsKnownOfTheWatch(t *testing.T) {
	const own = "Blue"
	for name, c := range map[string]struct {
		do   func(h *health)
		want []float64
		left int
	}{
		"no Watch": {func(h *health) {
			h.takes("steps", anPhone, 2*time.Hour, 10, 900)
			h.takes("active_energy", anPhone, 2*time.Hour, 10, 90)
		}, []float64{90}, 0},
		"no Watch, and an app that counts steps": {func(h *health) {
			h.takes("steps", anPhone, 2*time.Hour, 10, 900)
			h.takes("active_energy", anPhone, 2*time.Hour, 10, 90)
			h.takes("steps", "Walk App", 2*time.Hour, 10, 900)
		}, []float64{90}, 0},
		"no Watch, and an app that counts energy": {func(h *health) {
			h.takes("steps", anPhone, 2*time.Hour, 10, 900)
			h.takes("active_energy", anPhone, 2*time.Hour, 10, 90)
			h.takes("steps", "Run App", 2*time.Hour, 10, 100)
			h.takes("active_energy", "Run App", 2*time.Hour, 10, 20)
		}, []float64{90}, 0},
		"one": {func(h *health) { h.wears(aWatch, 2*time.Hour, 100) },
			[]float64{100}, 0},
		"one, and an app that names it": {func(h *health) {
			h.wears(aWatch, 2*time.Hour, 100)
			h.takes("steps", "Watch Steps", 2*time.Hour, 10, 1000)
		}, []float64{100}, 0},
		"one, and an entry of Shortcuts": {func(h *health) {
			h.wears(aWatch, 2*time.Hour, 100)
			h.syncs()
			h.syncs()
			h.takes("steps", "Shortcuts", time.Hour, 0, 200)
		}, []float64{100}, 0},
		"with a name of its own": {func(h *health) { h.wears(own, 2*time.Hour, 100) },
			[]float64{100}, 0},
		"with a name of its own, without stand minutes": {func(h *health) {
			h.wears(own, 2*time.Hour, 100)
			h.without("stand_minutes")
		}, []float64{100}, 0},
		"by its name alone": {func(h *health) {
			h.wears(aWatch, 2*time.Hour, 100)
			h.without("stand_minutes")
		}, []float64{100}, 0},
		"by its name alone, locked while its sum was read": {func(h *health) {
			h.wears(aWatch, 2*time.Hour, 100)
			h.without("stand_minutes")
			h.syncs()
			h.silent = []string{aWatch}
			h.syncs()
			h.lacks(1)
			h.silent = nil
		}, []float64{100}, 0},
		"with a name of its own, locked while its sum was read": {func(h *health) {
			h.wears(own, 2*time.Hour, 100)
			h.without("stand_minutes")
			h.syncs()
			h.silent = []string{own}
			h.syncs()
			h.lacks(1)
			h.silent = nil
		}, []float64{100}, 0},
		"renamed, without stand minutes": {func(h *health) {
			h.wears(aWatch, 9*time.Hour, 100)
			h.without("stand_minutes")
			h.syncs()
			h.syncs()
			h.wears(own, 2*time.Hour, 50)
			h.without("stand_minutes")
		}, []float64{100, 50}, 0},
		"two": {func(h *health) {
			h.wears(aWatch, 9*time.Hour, 100)
			h.wears(own, 2*time.Hour, 50)
		}, []float64{100, 50}, 0},
		"two, one of them without a sum": {func(h *health) {
			h.wears(aWatch, 9*time.Hour, 100)
			h.wears(own, 2*time.Hour, 50)
			h.silent = []string{own}
		}, []float64{100}, 1},
		"three": {func(h *health) {
			h.wears(aWatch, 9*time.Hour, 100)
			h.wears(own, 5*time.Hour, 50)
			h.wears("Red", 2*time.Hour, 60)
		}, []float64{100, 50, 60}, 0},
		"three within a few hours": {func(h *health) {
			h.wears(aWatch, 4*time.Hour, 100)
			h.wears(own, 3*time.Hour, 50)
			h.wears("Red", 2*time.Hour, 60)
		}, []float64{100, 60}, 1},
		"two apps and no Watch": {func(h *health) {
			h.takes("active_energy", anPhone, 2*time.Hour, 15, 500)
			h.takes("active_energy", "Run App", 2*time.Hour-15*time.Minute, 15, 200)
			h.takes("active_energy", "Swim App", 2*time.Hour+15*time.Minute, 15, 40)
			h.takes("steps", anPhone, 2*time.Hour, 15, 500)
			h.takes("steps", "Run App", 2*time.Hour-15*time.Minute, 15, 200)
			h.takes("steps", "Swim App", 2*time.Hour+15*time.Minute, 15, 40)
		}, []float64{500}, 0},
		"by its name alone, whose sum never comes": {func(h *health) {
			h.wears(aWatch, 2*time.Hour, 100)
			h.without("stand_minutes")
			h.silent = []string{aWatch}
		}, nil, 1},
		"not worn for part of the day": {func(h *health) {
			h.wears(aWatch, 9*time.Hour, 100)
			h.takes("active_energy", anPhone, 2*time.Hour, 10, 30)
		}, []float64{100, 30}, 0},
		"an export first": {func(h *health) {
			h.wears(own, 9*time.Hour, 100)
			h.exports(nil)
			h.now = h.now.Add(4 * time.Hour)
			h.wears(own, 2*time.Hour, 50)
		}, []float64{100, 50}, 0},
		"an export first, then without stand minutes": {func(h *health) {
			h.wears(own, 9*time.Hour, 100)
			h.exports(nil)
			h.now = h.now.Add(4 * time.Hour)
			h.wears(own, 2*time.Hour, 50)
			h.without("stand_minutes")
		}, []float64{100, 50}, 0},
		"an export first, then without stand minutes and a sum": {func(h *health) {
			h.wears(own, 9*time.Hour, 100)
			h.exports(nil)
			h.now = h.now.Add(24 * time.Hour)
			h.wears(own, 2*time.Hour, 50)
			h.without("stand_minutes")
			h.syncs()
			h.now = h.now.Add(24 * time.Hour)
			h.wears(own, 2*time.Hour, 50)
			h.without("stand_minutes")
			h.silent = []string{own}
		}, []float64{100, 50}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHealth(t)
			c.do(h)
			for range 3 {
				h.syncs()
			}
			h.holds("active_energy", c.want...)
			h.lacks(c.left)
		})
	}
}

func TestAnExportAndASyncOfTheSameHoursAgree(t *testing.T) {
	// An export knows the hardware, a sync only the name; one is called what no Watch is.
	hardware := map[string]string{"Blue": "Watch7,1", anPhone: "iPhone14,2", "Walk App": "Watch7,1"}
	h := newHealth(t)
	h.takes("stand_minutes", "Blue", 9*time.Hour, 1, 1)
	// The Watch's one step at midnight takes the quarter before it too.
	h.takes("steps", anPhone, 13*time.Hour, 30, 200)
	h.takes("steps", "Blue", 12*time.Hour+30*time.Minute, 0, 1)
	h.takes("steps", "Blue", 9*time.Hour, 25, 700)
	h.takes("steps", anPhone, 9*time.Hour, 50, 1500)
	h.takes("steps", "Walk App", 9*time.Hour, 60, 6000)
	h.takes("steps", anPhone, 5*time.Hour, 20, 333)
	h.syncs()
	h.holds("steps", 100, 1, 700, 600, 333)
	h.exports(hardware)
	h.holds("steps", 100, 1, 700, 600, 333)
	// The export shows the Watch by the name that the phone knows.
	if asked := h.start().Ask["active_energy"]; asked.Watch != "Blue" || asked.How != "watch" {
		t.Errorf("asked %+v", asked)
	}
}

func TestAnExportShowsWhichSourceIsThePhone(t *testing.T) {
	h := newHealth(t)
	h.takes("steps", "Kim", 9*time.Hour, 10, 900)
	h.takes("steps", "A Walk App", 9*time.Hour, 10, 1000)
	h.exports(map[string]string{"Kim": "iPhone14,2"})
	h.holds("steps", 900)
	h.now = h.now.Add(4 * time.Hour)
	h.takes("steps", "Kim", time.Hour, 10, 90)
	h.takes("steps", "A Walk App", time.Hour, 10, 100)
	h.syncs()
	h.holds("steps", 900, 90)
}

// Nobody sends an export or tells Claude of a Watch bought long after set-up.
func TestAFirstWatchIsLearntFromSyncsAlone(t *testing.T) {
	for name, c := range map[string]struct {
		source string
		energy float64
		want   bool
	}{
		"a Watch":                    {aWatch, 10, true},
		"an app that is named so":    {"Watch Steps", 0, false},
		"a workout app named so":     {"Watch Runs", 10, false},
		"a source with another name": {"Fit App", 10, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := &health{home: emptyHome(t)}
			h.ok(h.s.InHealth(context.Background(), "active_energy"))
			for range 5 {
				h.takes("steps", anPhone, 2*time.Hour, 10, 90)
				h.takes("active_energy", anPhone, 2*time.Hour, 10, 9)
				h.syncs()
				h.now = h.now.Add(12 * time.Hour)
			}
			asked := map[string]int{}
			for range 24 {
				h.now = h.now.Add(12*time.Hour - time.Minute)
				hours := 10
				if c.source == "Watch Runs" {
					hours = 2
				}
				for hour := range hours {
					ago := time.Duration(hour) * time.Hour
					h.takes("steps", c.source, ago+time.Hour, 10, 100)
					if c.energy > 0 {
						h.takes("active_energy", c.source, ago+time.Hour, 10, c.energy)
					}
					if c.want {
						h.takes("stand_minutes", c.source, ago+time.Hour, 1, 1)
						h.takes("resting_energy", c.source, ago+time.Hour, 10, 20)
						h.takes("exercise_minutes", c.source, ago+time.Hour, 1, 1)
					}
				}
				h.takes("steps", anPhone, 2*time.Hour, 10, 90)
				h.takes("active_energy", anPhone, 2*time.Hour, 10, 9)
				h.syncs()
				h.now = h.now.Add(12 * time.Hour)
				r := h.start()
				for _, kind := range []string{"stand_minutes", "resting_energy", "exercise_minutes"} {
					if r.Ask[kind].How != "no" {
						asked[kind]++
					}
				}
				h.end(r.Run)
			}
			for _, kind := range []string{"stand_minutes", "resting_energy", "exercise_minutes"} {
				if (asked[kind] > 0) != c.want {
					t.Errorf("%s asked for %d times, want it %v", kind, asked[kind], c.want)
				}
			}
			if c.want && len(h.held("stand_minutes")) == 0 {
				t.Error("no stand minutes in the copy")
			}
		})
	}
}

func TestThePhoneIsLearntFromTheFlightsItClimbs(t *testing.T) {
	h := newHealth(t)
	h.takes("steps", "Kim", 2*time.Hour, 10, 900)
	h.takes("steps", "A Walk App", 2*time.Hour, 10, 1000)
	h.takes("flights_climbed", "Kim", 2*time.Hour, 10, 1)
	h.syncs()
	h.syncs()
	h.holds("steps", 900)
}

// Energy that is first read during a catch-up can get ahead of the steps, which tell
// that another Watch was worn.
func TestEnergyIsNotSummedWhereStepsAreNotReadYet(t *testing.T) {
	h := &health{home: emptyHome(t)}
	h.wears(aWatch, time.Hour, 100)
	h.syncs()
	h.syncs()
	h.now = h.now.Add(20 * 24 * time.Hour)
	h.ok(h.s.InHealth(context.Background(), "active_energy"))
	h.wears("Blue", time.Hour, 50)
	for range 20 {
		if got := h.held("active_energy"); slices.Contains(got, 95) {
			t.Fatalf("the copy holds %v, the iPhone and the Watch added up", got)
		}
		h.syncs()
	}
	h.holds("active_energy", 50)
}

func TestEnergyBetweenTheFirstTwoSyncsIsReadHoweverFarApartTheyAre(t *testing.T) {
	h := newHealth(t)
	h.wears(aWatch, time.Hour, 100)
	h.syncs()
	var want []float64
	for day := range 9 {
		h.now = h.now.Add(24 * time.Hour)
		h.wears(aWatch, time.Hour, float64(day+1))
		want = append(want, float64(day+1))
	}
	for range 12 {
		h.syncs()
	}
	h.holds("active_energy", append([]float64{100}, want...)...)
}

// histories is how many lives are tried, each from a number of its own.
const histories = 4

func TestEnergyComesOutRightAfterAnyHistory(t *testing.T) {
	for seed := range uint64(histories) {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			rnd := rand.New(rand.NewPCG(seed, 1))
			h := newHealth(t)
			known := []string{aWatch, "Blue", "Alex’s Ultra Watch", "Alex’s Old Watch"}
			hours, last := 0, known[0]
			right := map[float64]bool{}
			var log []string
			sync := func() {
				asked := h.syncs()
				log = append(log, h.now.Format("01-02 15:04 ")+asked.How+" "+asked.From+" "+asked.To+" silent "+strings.Join(h.silent, ","))
				for _, v := range h.held("active_energy") {
					if !right[v] {
						t.Fatalf("the copy holds %v, which is not in Health\nafter:\n%s", v, strings.Join(log, "\n"))
					}
				}
			}
			h.wears(last, time.Hour, 900)
			right[900] = true
			hours++
			sync()
			for n := range 40 {
				gap := time.Duration(120+rnd.IntN(20*60)) * time.Minute
				if rnd.IntN(12) == 0 {
					gap = time.Duration(2+rnd.IntN(20*24)) * time.Hour
				}
				// The iPhone alone counts some every day.
				for ; gap > 36*time.Hour; gap -= 24 * time.Hour {
					h.now = h.now.Add(24 * time.Hour)
					alone := 10 + float64(hours)/1000
					right[alone] = true
					hours++
					h.takes("steps", anPhone, h.withinOneHour(time.Hour), 5, 100)
					h.takes("active_energy", anPhone, h.withinOneHour(time.Hour), 5, alone)
				}
				h.now = h.now.Add(gap)
				if rnd.IntN(4) == 0 {
					last = known[rnd.IntN(len(known))]
				}
				v := float64(1000 + 10*n)
				right[v] = true
				hours++
				h.wears(last, time.Hour, v)
				if last == "Alex’s Old Watch" {
					h.all = h.all[:len(h.all)-1]
				}
				log = append(log, h.now.Format("01-02 15:04 ")+last+" "+strconv.FormatFloat(v, 'f', -1, 64))
				switch rnd.IntN(8) {
				case 0:
					h.silent = known
				case 1:
					h.silent = known[rnd.IntN(len(known)):]
				case 2, 3:
					h.silent = nil
				}
				if rnd.IntN(3) > 0 {
					sync()
				}
			}
			for range 60 {
				h.now = h.now.Add(12 * time.Hour)
				sync()
			}
			f, err := h.s.Freshness(context.Background())
			h.ok(err)
			if held, left := len(h.held("active_energy")), len(f.ByKind["active_energy"].MissingHours); held+left != hours {
				t.Errorf("the copy holds %d of %d hours, and %d are said to be left out\nafter:\n%s", held, hours, left, strings.Join(log, "\n"))
			}
		})
	}
}

func TestWithStepsSwitchedOffTheDistanceTellsWhoWasWorn(t *testing.T) {
	h := newHealth(t)
	h.s.SetReading(map[string]bool{"steps": true})
	for range 6 {
		h.now = h.now.Add(12 * time.Hour)
		h.wears(aWatch, time.Hour, 100)
		h.takes("walking_running_distance", aWatch, time.Hour, 10, 1)
		h.syncs()
	}
	if asked := h.syncs(); asked.How != "watch" {
		t.Errorf("asked %+v", asked)
	}
	h.holds("active_energy", 100, 100, 100, 100, 100, 100)
}
