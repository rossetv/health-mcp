package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
)

// health is what an iPhone holds, by kind.
type health map[string][]model.Sample

// steps is an iPhone that holds steps, which every one does.
func steps() health { return health{"steps": {at(start.Add(-2*time.Hour), 500)}} }

// read answers a run's question as Shortcuts does: whole days of the phone's zone.
func (have health) read(w Window, kind string) []model.Sample {
	from, to := readBy(w, time.UTC)
	var out []model.Sample
	for _, r := range have[kind] {
		if !r.Start.Before(from) && r.Start.Before(to) {
			out = append(out, r)
		}
	}
	return out
}

// every gives a reading at each step of the time from from to before to.
func every(step time.Duration, from, to time.Time) (rows []model.Sample) {
	for t := from; t.Before(to); t = t.Add(step) {
		rows = append(rows, at(t, float64(t.Unix())))
	}
	return rows
}

// phoneOf is a whole sync of an iPhone that stops at a kind it finds more than
// limit readings of. It gives the kind at which it stopped, empty where it ended.
func (h *harness) phoneOf(have health, limit int) (Run, string) {
	h.t.Helper()
	r := h.run(proof)
	h.next(r, "")
	tooMany := ""
	for _, k := range kinds.All {
		if w, asked := r.Ask[k.Name]; asked && tooMany == "" && len(have.read(w, k.Name)) > limit {
			tooMany = k.Name
		}
	}
	stopped := h.reads(r, have, tooMany)
	if stopped == "" {
		h.end(r, proof)
	}
	return r, stopped
}

// reads goes through what the run is asked, in the Shortcut's order, and stops at
// a kind that Health holds nothing of, or at the kind stopAt. It gives that kind.
func (h *harness) reads(r Run, have health, stopAt string) string {
	h.t.Helper()
	for _, k := range kinds.All {
		w, asked := r.Ask[k.Name]
		if !asked {
			continue
		}
		if len(have[k.Name]) == 0 || k.Name == stopAt {
			return k.Name
		}
		h.apply(r, k.Name, have.read(w, k.Name)...)
	}
	return ""
}

// phone is a whole sync of an iPhone with no entries waiting. It gives the kind
// at which it stopped, empty where it ended.
func (h *harness) phone(have health) (Run, string) {
	h.t.Helper()
	r := h.run(proof)
	h.next(r, "")
	stopped := h.reads(r, have, "")
	if stopped == "" {
		h.end(r, proof)
	}
	return r, stopped
}

func (h *harness) asked(want ...string) {
	h.t.Helper()
	r := h.run("")
	h.end(r, "")
	if len(r.Ask) != 0 {
		h.t.Errorf("a locked phone is asked for %v", r.Ask)
	}
	f, err := h.s.Freshness(context.Background())
	h.ok(err)
	var got []string
	for _, k := range kinds.All {
		if s := f.ByKind[k.Name]; s.Known && !s.LeftOut {
			got = append(got, k.Name)
		}
	}
	if !slices.Equal(got, want) {
		h.t.Errorf("reads %v, want %v", got, want)
	}
}

func (h *harness) says(kind string) {
	h.t.Helper()
	h.ok(h.s.InHealth(context.Background(), kind))
}

func TestASyncReadsOnlyWhatHealthIsKnownToHold(t *testing.T) {
	h := newPhone(t)
	r := h.run(proof)
	if _, asked := r.Ask["steps"]; !asked || len(r.Ask) != 1 {
		t.Fatalf("a new store asks for %v", r.Ask)
	}
	h.end(r, proof)

	h.export(h.ago(time.Hour), 30)
	h.asked("steps", "weight")
	h.says("sleep")
	h.asked("steps", "sleep", "weight")

	low := 76.0
	_, _, err := h.s.AddEntries(context.Background(), []model.Entry{{Kind: kinds.BloodPressure, Value: 118, Value2: &low}})
	h.ok(err)
	r = h.run(proof)
	e := h.next(r, "")
	h.asked("steps", "sleep", "weight")
	h.next(r, e.ID)
	h.asked("steps", "sleep", "weight", "systolic", "diastolic")
}

func TestAKindSwitchedOffIsNeitherReadNorBlamed(t *testing.T) {
	h := newPhone(t)
	h.says("weight")
	h.says("water")
	h.s.SetReading(map[string]bool{"weight": true})
	if _, stopped := h.phone(steps()); stopped != "water" {
		t.Fatalf("stopped at %q", stopped)
	}
	h.phone(steps())
	h.phone(steps())
	h.run("")
	h.asked("steps", "weight")
}

func TestAKindTwoSyncsStoppedAtIsReadNoMore(t *testing.T) {
	h := newPhone(t)
	h.says("sleep")
	h.export(h.ago(time.Hour), 30)
	have := steps()
	have["weight"] = []model.Sample{at(h.ago(30*day), 30)}

	if _, stopped := h.phone(have); stopped != "sleep" {
		t.Fatalf("stopped at %q", stopped)
	}
	h.pass(time.Hour)
	// A locked phone is no sync that goes without the kind.
	h.end(h.run(""), "")
	r, stopped := h.phone(have)
	if _, asked := r.Ask["sleep"]; asked || stopped != "" {
		t.Fatalf("the sync after a stop asks for it: %v, stopped at %q", r.Ask, stopped)
	}
	h.pass(time.Hour)
	r, stopped = h.phone(have)
	if w := r.Ask["sleep"]; stopped != "sleep" || w.To.Sub(w.From) > windowAfterStop+longestDay {
		t.Fatalf("stopped at %q, asked for %v", stopped, w)
	}
	for range 4 {
		h.pass(time.Hour)
		if _, stopped := h.phone(have); stopped != "" {
			t.Fatalf("stopped again at %q", stopped)
		}
	}
	h.asked("steps", "weight")
	h.holds([]float64{30})
}

func TestStepsAreNeverLeftOutForGood(t *testing.T) {
	h := newPhone(t)
	var asked []bool
	for range 6 {
		r := h.run(proof)
		h.next(r, "")
		_, one := r.Ask["steps"]
		asked = append(asked, one)
		if !one {
			h.end(r, proof)
		}
	}
	if !slices.Equal(asked, []bool{true, false, true, false, true, false}) {
		t.Errorf("asked for steps: %v", asked)
	}
}

// leaveOut has two syncs stop at the weights, which the copy holds one of.
func leaveOut(t *testing.T) *harness {
	h := newPhone(t)
	h.export(h.ago(20*day), 30)
	h.says("weight")
	for range 4 {
		h.phone(steps())
		h.pass(time.Hour)
	}
	h.asked("steps")
	return h
}

func TestAKindLeftOutComesBack(t *testing.T) {
	ctx := context.Background()
	for name, bring := range map[string]func(h *harness){
		"by a newer export":      func(h *harness) { h.export(h.ago(time.Hour), 30, 3) },
		"by the person's word":   func(h *harness) { h.says("weight") },
		"by an entry it logged":  func(h *harness) { h.add("weight", 80, time.Time{}); r := h.run(proof); h.next(r, h.next(r, "").ID) },
		"by an entry they found": func(h *harness) { settle(h, model.SettledArrived) },
	} {
		t.Run(name, func(t *testing.T) {
			h := leaveOut(t)
			bring(h)
			h.asked("steps", "weight")
			w := h.run(proof).Ask["weight"]
			if w.To.Sub(w.From) <= windowAfterStop+longestDay {
				t.Errorf("the mark is still there: asked for %v", w)
			}
		})
	}
	for name, bring := range map[string]func(h *harness){
		"the same export again":    func(h *harness) { h.export(start.Add(-20*day), 30) },
		"an entry they gave up on": func(h *harness) { settle(h, model.SettledLeave) },
		"a newer export without it": func(h *harness) {
			_, err := h.s.Import(ctx, h.now, feed(sample("sleep", h.ago(day), 0)), nil)
			h.ok(err)
		},
	} {
		t.Run("not by "+name, func(t *testing.T) {
			h := leaveOut(t)
			bring(h)
			if _, asked := h.run(proof).Ask["weight"]; asked {
				t.Error("it is read again")
			}
		})
	}
}

// settle has a sync break off with a weight, of which the person then says how it went.
func settle(h *harness, how string) {
	h.t.Helper()
	id := h.add("weight", 80, time.Time{})
	h.next(h.run(proof), "")
	_, err := h.s.Settle(context.Background(), id, how)
	h.ok(err)
}

func TestComingThroughClearsTheMark(t *testing.T) {
	for name, send := range map[string]func(h *harness, r Run){
		"with readings": func(h *harness, r Run) { h.apply(r, "weight", at(h.ago(time.Hour), 80)) },
		"empty":         func(h *harness, r Run) { h.empty(r, "weight") },
		"refused":       func(h *harness, r Run) { h.ok(h.s.Refuse(context.Background(), r.ID, "weight", "unit")) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newPhone(t)
			h.says("weight")
			for range 3 {
				h.phone(steps())
				h.phone(steps())
				// The sync that reads a day of it gets it through.
				r := h.run(proof)
				h.next(r, "")
				h.apply(r, "steps", at(h.ago(time.Hour), 1))
				send(h, r)
				h.end(r, proof)
			}
			h.asked("steps", "weight")
		})
	}
}

// So does one that waits for the person to allow a kind to be read, however many
// syncs have stopped at it since.
func TestAKindThatComesThroughLateIsReadAgain(t *testing.T) {
	h := newPhone(t)
	h.says("weight")
	have := steps()
	waits := h.run(proof)
	h.next(waits, "")
	h.apply(waits, "steps", have["steps"]...)
	for range 3 {
		h.phone(have)
	}
	h.asked("steps")
	have["weight"] = []model.Sample{at(h.ago(time.Hour), 80)}
	h.apply(waits, "weight", have["weight"]...)
	h.end(waits, proof)
	h.asked("steps", "weight")
	if _, stopped := h.phone(have); stopped != "" {
		t.Errorf("stopped at %q", stopped)
	}
	h.holds([]float64{80})
}

func TestTheKindBlamedIsTheOneAskedAfterTheLastThatCame(t *testing.T) {
	for want, came := range map[string][]string{"steps": nil, "weight": {"steps", "heart_rate"}, "water": {"steps", "weight"}} {
		t.Run(want, func(t *testing.T) {
			h := newPhone(t)
			for _, kind := range []string{"heart_rate", "weight", "water"} {
				h.says(kind)
			}
			r := h.run(proof)
			h.next(r, "")
			for _, kind := range came {
				h.empty(r, kind)
			}
			h.pass(time.Hour)
			f, err := h.s.Freshness(context.Background())
			h.ok(err)
			if f.Stopped == nil || f.Stopped.Kind != want {
				t.Errorf("stopped %+v", f.Stopped)
			}
			ask := h.run(proof).Ask
			for _, kind := range []string{"steps", "heart_rate", "weight", "water"} {
				if _, asked := ask[kind]; asked == (kind == want) {
					t.Errorf("%s is asked for: %v", kind, asked)
				}
			}
		})
	}
}

// Two syncs can overlap: the first was only slow.
func TestASlowSyncTakenForStoppedClearsItsKind(t *testing.T) {
	h := newPhone(t)
	h.says("weight")
	for range 3 {
		slow := h.run(proof)
		h.next(slow, "")
		h.apply(slow, "steps", at(h.ago(time.Hour), 1))
		h.end(h.run(proof), proof)
		h.apply(slow, "weight", at(h.ago(time.Hour), 80))
		h.end(slow, proof)
	}
	if _, asked := h.run(proof).Ask["weight"]; !asked {
		t.Error("the kind is not read")
	}
}

func TestAStopThatIsNoKindsFaultBlamesNone(t *testing.T) {
	for name, sync := range map[string]func(h *harness){
		"at an entry": func(h *harness) {
			h.add("water", 250, time.Time{})
			h.pass(3 * time.Minute)
			h.next(h.run(proof), "")
			h.end(h.run(proof), proof) // the one an unreported entry holds up
		},
		"before the last report": func(h *harness) { h.run(proof) },
		"a locked phone":         func(h *harness) { h.next(h.run(""), "") },
		"a request lost in a sync that ended": func(h *harness) {
			r := h.run(proof)
			h.next(r, "")
			h.apply(r, "steps", at(h.ago(time.Hour), 1))
			h.end(r, proof)
		},
		"after all is read": func(h *harness) {
			r := h.run(proof)
			h.next(r, "")
			h.apply(r, "steps", at(h.ago(time.Hour), 1))
			h.empty(r, "weight")
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newPhone(t)
			h.says("weight")
			for range 4 {
				sync(h)
			}
			// Now the look days back is due, which a kind that is blamed goes without.
			h.pass(21 * time.Hour)
			r := h.run(proof)
			for _, kind := range []string{"steps", "weight"} {
				if w, asked := r.Ask[kind]; !asked || w.To.Sub(w.From) <= windowAfterStop+longestDay {
					t.Errorf("%s is blamed: asked %v, for %v", kind, asked, w)
				}
			}
		})
	}
}

func TestTheStopIsSaidUntilALaterSyncEnds(t *testing.T) {
	h := newPhone(t)
	h.says("weight")
	stopped := func() *model.StoppedSync {
		t.Helper()
		f, err := h.s.Freshness(context.Background())
		h.ok(err)
		return f.Stopped
	}
	h.phone(steps())
	h.pass(9 * time.Minute)
	if got := stopped(); got != nil {
		t.Errorf("said of a sync that may be running: %+v", got)
	}
	h.pass(time.Minute)
	if got := stopped(); got == nil || got.Kind != "weight" || got.Entry || !got.Started.Equal(start) {
		t.Errorf("got %+v", got)
	}
	r := h.run(proof)
	if got := stopped(); got == nil {
		t.Error("not said while the next one runs")
	}
	h.end(r, proof)
	if got := stopped(); got != nil {
		t.Errorf("still said: %+v", got)
	}
	h.add("water", 250, time.Time{})
	h.next(h.run(proof), "")
	h.pass(time.Hour)
	if got := stopped(); got == nil || !got.Entry || got.Kind != "" {
		t.Errorf("a stop at an entry: %+v", got)
	}
}

// Two weeks of heart rate in one go never arrive.
func TestALongGapComesInPieceByPiece(t *testing.T) {
	h := newPhone(t)
	have := steps()
	for i := range 40 * 24 {
		have["heart_rate"] = append(have["heart_rate"], at(start.Add(time.Duration(i)*time.Hour), float64(i)))
	}
	h.says("heart_rate")
	h.sync("heart_rate", have["heart_rate"][0])
	h.pass(14 * day)
	syncs := 0
	for ; h.coveredTo("heart_rate").Before(h.now); syncs++ {
		if syncs == 10 {
			t.Fatalf("covered to %v only", h.coveredTo("heart_rate"))
		}
		r := h.run(proof)
		if w := r.Ask["heart_rate"]; w.To.Sub(w.From) > 3*day+longestDay {
			t.Fatalf("asks for %v at once", w.To.Sub(w.From))
		}
		h.reads(r, have, "")
		h.end(r, proof)
	}
	if got := len(h.values("heart_rate")); got != 14*24 {
		t.Errorf("the copy holds %d readings after %d syncs, want %d", got, syncs, 14*24)
	}
}

// Without a gap, the look for late readings goes as far back as one window does.
func TestADenseKindIsStillReadAgainDaysBack(t *testing.T) {
	h := newHarness(t)
	h.sync("heart_rate", at(h.ago(time.Hour), 60))
	h.pass(21 * time.Hour)
	r := h.run(proof)
	if n := h.hours(r, "heart_rate"); n != 72 {
		t.Errorf("asks %v hours back", n)
	}
	h.apply(r, "heart_rate", at(h.ago(time.Hour), 61))
	if got := h.coveredTo("heart_rate"); !got.Equal(h.now) {
		t.Errorf("covered to %v", got)
	}
}

func TestAKindWithFewReadingsGetsPastALongTimeWithoutOne(t *testing.T) {
	h := newPhone(t)
	have := steps()
	first, last := at(start.Add(-time.Hour), 70), at(start.Add(199*day), 71)
	have["weight"] = []model.Sample{first}
	h.says("weight")
	h.phone(have)
	h.pass(200 * day)
	have["weight"] = append(have["weight"], last)
	have["steps"] = append(have["steps"], at(h.ago(time.Hour), 1))
	// Two for each month.
	for range 15 {
		h.phone(have)
		h.pass(time.Minute)
	}
	h.holds([]float64{70, 71})
	if got := h.coveredTo("weight"); got.Before(start.Add(200 * day)) {
		t.Errorf("covered to %v", got)
	}
}

// Its last reading is old when the person names it, and the next comes long before
// the next sync.
func TestAKindThatFirstComesEmptyMissesNoReadingAfterThat(t *testing.T) {
	h := newPhone(t)
	have := steps()
	have["weight"] = []model.Sample{at(h.ago(30*day), 70)}
	h.says("weight")
	h.phone(have)
	h.pass(10 * day)
	have["weight"] = append(have["weight"], at(h.ago(8*day), 71))
	h.phone(have)
	h.holds([]float64{71})
}

func TestAnEmptyWindowOfAPhoneThatLockedIsReadAgain(t *testing.T) {
	h := newPhone(t)
	h.says("weight")
	h.sync("weight", at(h.ago(time.Hour), 70))
	h.pass(100 * day)
	r := h.run(proof)
	h.empty(r, "weight")
	h.end(r, "")
	if got := h.coveredTo("weight"); !got.Equal(start) {
		t.Errorf("covered to %v", got)
	}
}

// It was unlocked again before the run ended.
func TestAWindowThatCameEmptyOnceIsReadAgain(t *testing.T) {
	for _, kind := range []string{"heart_rate", "weight"} {
		t.Run(kind, func(t *testing.T) {
			h := newPhone(t)
			h.says(kind)
			have := steps()
			have[kind] = every(6*time.Hour, start.Add(-3*day), start.Add(40*day))
			h.phone(have)
			h.pass(40 * day)
			// Once at the first window, and once more after one that came.
			for range 2 {
				h.nothing(kind)
				h.phone(have)
			}
			for n := 0; h.coveredTo(kind).Before(h.now); n++ {
				if n == 20 {
					t.Fatalf("covered to %v only", h.coveredTo(kind))
				}
				h.phone(have)
			}
			if got, want := len(h.values(kind)), len(have[kind]); got != want {
				t.Errorf("the copy holds %d readings, Health %d", got, want)
			}
		})
	}
}

// Nothing was there at the first sync; the second logs an entry, and the phone locks.
func TestAnEntryLoggedBetweenTwoEmptyReadsStaysInTheCopy(t *testing.T) {
	h := newPhone(t)
	h.sync("steps", at(h.ago(time.Hour), 1))
	h.says("weight")
	h.sync("weight", at(h.ago(60*time.Hour), 70))
	h.pass(day)
	h.nothing("weight")
	h.add("weight", 80, h.ago(2*time.Hour))
	r := h.run(proof)
	h.next(r, h.next(r, "").ID)
	h.empty(r, "weight")
	h.end(r, proof)
	h.holds([]float64{70, 80})
}

func TestOnlyTheWindowIsReplaced(t *testing.T) {
	for name, rows := range map[string][]model.Sample{
		"by readings": {at(start.Add(-70*day), 1), at(start.Add(-55*day), 55), at(start.Add(-2*day), 2)}, "by none": nil,
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			// The hole between an old export and the first syncs is read a month at a time.
			h.sync("weight", at(start.Add(-time.Hour), 100))
			h.export(start.Add(-60*day), 90, 61)
			for range 2 {
				r := h.run(proof)
				h.apply(r, "weight", rows...)
				h.end(r, proof)
				if rows != nil {
					break
				}
			}
			// What came late to the export is read again.
			want := []float64{90, 100}
			if rows != nil {
				want = []float64{90, 55, 100}
			}
			h.holds(want)
			if got, end := h.coveredTo("weight"), start.Add(-60*day-lateBy+31*day); !got.Equal(end) {
				t.Errorf("covered to %v, want %v", got, end)
			}
		})
	}
}

// The catch-up has not reached the date of the export, which it so knows less of.
func TestAnExportTakenInDuringACatchUpFillsAllBeforeIt(t *testing.T) {
	h := newPhone(t)
	have := steps()
	h.says("weight")
	have["weight"] = []model.Sample{at(start.Add(-time.Hour), 0)}
	h.phone(have)
	for _, d := range []int{20, 45, 70, 99} {
		have["weight"] = append(have["weight"], at(start.Add(time.Duration(d)*day), float64(1000+d)))
	}
	h.pass(100 * day)
	made := h.now
	h.pass(time.Hour)
	h.phone(have)
	h.holds([]float64{0, 1020})
	h.export(made, 0, -20, -45, -70, -99)
	if got := h.coveredTo("weight"); !got.Equal(made) {
		t.Errorf("covered to %v", got)
	}
	got := h.values("weight")
	if !slices.Equal(got, []float64{0, 1020, 1045, 1070, 1099}) {
		t.Errorf("copy holds %v", got)
	}
}

func TestAnEntryLaterThanTheWindowIsLeftToALaterSync(t *testing.T) {
	for name, rows := range map[string][]model.Sample{"with readings": {at(start.Add(day), 71)}, "empty": nil} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.sync("weight", at(h.ago(time.Hour), 70))
			h.pass(100 * day)
			id := h.add("weight", 80, h.ago(time.Hour))
			h.next(h.run(proof), "")
			h.pass(4 * time.Minute)
			r := h.run(proof)
			h.apply(r, "weight", rows...)
			h.end(r, proof)
			h.status(id, model.StatusChecking)
		})
	}
}

// So it is too for a kind that only an export has brought.
func TestAnEntryOfAKindNoSyncHasBroughtWaitsForItsWindow(t *testing.T) {
	h := newPhone(t)
	h.export(start.Add(-100*day), 101)
	id := h.add("weight", 80, h.ago(time.Hour))
	h.next(h.run(proof), "")
	h.pass(4 * time.Minute)
	r := h.run(proof)
	h.empty(r, "weight")
	h.end(r, proof)
	h.status(id, model.StatusChecking)
}

// The run that logs the first entry of a kind does not read it, and the next may
// come so late that it begins after the entry.
func TestTheFirstEntryOfAKindIsInTheCopyWheneverTheNextSyncComes(t *testing.T) {
	for name, land := range map[string]func(h *harness){
		"logged": func(h *harness) {
			h.add("weight", 80, time.Time{})
			r := h.run(proof)
			h.next(r, h.next(r, "").ID)
		},
		"said to be there": func(h *harness) { settle(h, model.SettledArrived) },
		"logged by a run that broke off before it read the kind": func(h *harness) {
			h.says("weight")
			h.add("weight", 80, time.Time{})
			r := h.run(proof)
			h.next(r, h.next(r, "").ID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newPhone(t)
			have := steps()
			have["weight"] = []model.Sample{at(h.now, 80)}
			land(h)
			h.holds([]float64{80})
			h.phone(have)
			h.phone(have)
			h.holds([]float64{80})
			h.pass(10 * day)
			h.phone(have)
			h.holds([]float64{80})
		})
	}
}

// A run into the first hour has begun before it, which only readings one by one show.
func TestHourlyKindsReadOneByOneBeginAnHourEarlier(t *testing.T) {
	h := newHarness(t)
	h.run(proof)
	_, err := h.s.Sources(context.Background(), []model.Sample{{Source: "Alex’s iPhone", Start: h.now, End: h.now}})
	h.ok(err)
	r := h.run(proof)
	for kind, early := range map[string]time.Duration{"steps": time.Hour, "active_energy": 0} {
		if got := start.Add(-3 * day).Sub(r.Ask[kind].From); got != early {
			t.Errorf("%s begins %v earlier, want %v", kind, got, early)
		}
	}
}

func TestASensorWornAllDayCatchesUpWithoutAStop(t *testing.T) {
	h := newPhone(t)
	h.says("blood_glucose")
	have := steps()
	have["blood_glucose"] = every(5*time.Minute, start.Add(-3*day), start.Add(16*day))
	h.phoneOf(have, 2000)
	h.pass(14 * day)
	for range 12 {
		if _, stopped := h.phoneOf(have, 2000); stopped != "" {
			t.Fatalf("stopped at %q", stopped)
		}
		h.pass(time.Hour)
	}
	if behind := h.now.Sub(h.coveredTo("blood_glucose")); behind > time.Hour {
		t.Errorf("still %v behind", behind)
	}
}

// A Watch that was away from the iPhone for a night hands over its readings after
// the last sync there was for days.
func TestAReadingThatCameLateBeforeAGapIsRead(t *testing.T) {
	for _, gap := range []time.Duration{day, 2 * day, 3 * day, 4 * day, 6 * day, 20 * day, 40 * day} {
		for _, kind := range []string{"heart_rate", "weight"} {
			t.Run(kind+" after "+gap.String(), func(t *testing.T) {
				h := newPhone(t)
				h.says(kind)
				have := steps()
				usual := every(6*time.Hour, start.Add(-3*day), start.Add(gap))
				have[kind] = usual
				h.phone(have)
				late := at(h.ago(40*time.Hour), -1)
				have[kind] = append(slices.Clone(usual), late)
				h.pass(gap)
				before := h.coveredTo(kind)
				for h.coveredTo(kind).Before(h.now) {
					h.phone(have)
					if got := h.coveredTo(kind); !got.After(before) {
						t.Fatalf("a sync moved nothing on from %v", before)
					}
					before = h.coveredTo(kind)
				}
				if !slices.Contains(h.values(kind), late.Value) {
					t.Error("the late reading is missing, and the copy says it knows all")
				}
			})
		}
	}
}

func TestTheShortWindowAfterAStopReachesPastWhatIsCovered(t *testing.T) {
	for _, kind := range []string{"heart_rate", "sleep", "weight", "blood_glucose"} {
		t.Run(kind, func(t *testing.T) {
			h := newPhone(t)
			h.says(kind)
			have := steps()
			have[kind] = every(6*time.Hour, start.Add(-3*day), start.Add(10*day))
			h.phone(have)
			covered := h.coveredTo(kind)
			h.pass(10 * day)
			r := h.run(proof)
			h.next(r, "")
			h.reads(r, have, kind)
			h.phone(have)
			r, _ = h.phone(have)
			if w := r.Ask[kind]; w.To.Sub(w.From) > windowAfterStop+longestDay {
				t.Errorf("asks for %v after a stop", w)
			}
			if got := h.coveredTo(kind); !got.After(covered) {
				t.Errorf("covered to %v, as before the sync", got)
			}
		})
	}
}

// Three days of it are more than the iPhone gets through, and one is not.
func TestALookBackThatIsTooMuchStopsSyncsEverMoreSeldom(t *testing.T) {
	for name, c := range map[string]struct {
		kind string
		gap  time.Duration
	}{
		"without a gap":                   {"heart_rate", 3 * time.Hour},
		"after a gap":                     {"heart_rate", 9 * day},
		"of a kind that is dated further": {"blood_glucose", 9 * day},
	} {
		t.Run(name, func(t *testing.T) {
			h := newPhone(t)
			h.says(c.kind)
			have := steps()
			have[c.kind] = every(time.Hour, start.Add(-4*day), start)
			h.phone(have)
			have[c.kind] = append(have[c.kind], every(time.Minute, start, start.Add(25*day))...)
			h.pass(c.gap)
			stops, late := 0, model.Sample{}
			for n := range 80 {
				if n == 50 {
					late = at(h.ago(40*time.Hour+time.Second), -1)
					have[c.kind] = append(have[c.kind], late)
				}
				if _, stopped := h.phoneOf(have, 5000); stopped != "" {
					stops++
				}
				h.pass(3 * time.Hour)
			}
			if stops != 3 {
				t.Errorf("%d of 80 syncs stopped, want two in a row and one two days after", stops)
			}
			if behind := h.now.Sub(h.coveredTo(c.kind)); behind > 6*time.Hour {
				t.Errorf("%v behind", behind)
			}
			if !slices.Contains(h.values(c.kind), late.Value) {
				t.Error("a reading that came late is missing")
			}
		})
	}
}

// The phone locked early, twice in a row, at the look back.
func TestTwoStopsLeaveAKindBehindForSomeDaysOnly(t *testing.T) {
	h := newPhone(t)
	h.says("heart_rate")
	have := steps()
	have["heart_rate"] = every(time.Hour, start.Add(-3*day), start.Add(60*day))
	h.phone(have)
	stops := 0
	for n := range 14 {
		h.pass(day)
		r := h.run(proof)
		h.next(r, "")
		w, asked := r.Ask["heart_rate"]
		if stops < 2 && asked && w.To.Sub(w.From) > windowAfterStop+longestDay {
			h.reads(r, have, "heart_rate")
			stops++
			continue
		}
		h.reads(r, have, "")
		h.end(r, proof)
		if n >= 9 && !h.coveredTo("heart_rate").Equal(h.now) {
			t.Errorf("day %d: covered to %v only", n, h.coveredTo("heart_rate"))
		}
	}
	if stops != 2 {
		t.Errorf("%d stops", stops)
	}
}

// A month of it is more than the iPhone gets through, and three days are not.
func TestAKindReadAMonthAtATimeFallsBackToThreeDaysAndNotToOne(t *testing.T) {
	h := newPhone(t)
	h.says("sleep")
	have := steps()
	have["sleep"] = every(6*time.Hour, start.Add(-3*day), start.Add(70*day))
	h.phone(have)
	h.pass(60 * day)
	stops, syncs := 0, 0
	for ; h.now.Sub(h.coveredTo("sleep")) > time.Hour; syncs++ {
		if syncs == 40 {
			t.Fatalf("covered to %v only", h.coveredTo("sleep"))
		}
		if _, stopped := h.phoneOf(have, 40); stopped != "" {
			stops++
		}
		h.pass(time.Hour)
	}
	if stops != 2 {
		t.Errorf("%d of %d syncs stopped, want 2", stops, syncs)
	}
}

func TestStopsThatCameFromSomethingElseLeaveTheWindowsAsTheyWere(t *testing.T) {
	h := newPhone(t)
	h.says("heart_rate")
	have := steps()
	have["heart_rate"] = every(time.Hour, start.Add(-3*day), start.Add(60*day))
	h.phone(have)
	for range 3 {
		h.pass(9 * day)
		r := h.run(proof)
		h.next(r, "")
		h.reads(r, have, "heart_rate")
		for range 5 {
			h.phone(have)
		}
	}
	h.pass(9 * day)
	if w := h.run(proof).Ask["heart_rate"]; w.To.Sub(w.From) != 3*day+longestDay {
		t.Errorf("asks for %v only", w.To.Sub(w.From)-longestDay)
	}
}

// A locked iPhone sends nothing of a kind, as one does that holds none of it.
func TestAKindThatCameEmptyFromALockedPhoneKeepsItsMark(t *testing.T) {
	h := newPhone(t)
	h.says("weight")
	stops := 0
	for n := range 12 {
		if n%3 != 2 {
			if _, stopped := h.phone(steps()); stopped != "" {
				stops++
			}
			continue
		}
		r := h.run(proof)
		h.next(r, "")
		h.apply(r, "steps", steps()["steps"]...)
		if _, asked := r.Ask["weight"]; asked {
			h.empty(r, "weight")
		}
		h.end(r, "")
	}
	if stops != 2 {
		t.Errorf("%d syncs stopped, want 2", stops)
	}
}

// The phone sends whole days, so more than the window it was asked for.
func TestAnEntryFoundAfterTheWindowsEndGoesIntoTheCopy(t *testing.T) {
	h := newPhone(t)
	h.says("weight")
	h.sync("weight", at(h.ago(time.Hour), 70))
	h.pass(100 * day)
	r := h.run(proof)
	when := r.Ask["weight"].To.Add(-longestDay + time.Hour)
	h.end(r, proof)
	id := h.add("weight", 80, when)
	h.next(h.run(proof), "")
	h.apply(h.run(proof), "weight", at(start.Add(-time.Hour), 70), at(when, 80))
	h.status(id, model.StatusAdded)
	h.holds([]float64{70, 80})
}

func TestAReadingThatCameLateToAnExportIsRead(t *testing.T) {
	h := newPhone(t)
	h.export(h.ago(time.Hour), 30)
	have := steps()
	have["weight"] = []model.Sample{at(h.ago(41*time.Hour), 71), at(h.ago(2*time.Hour), 72)}
	for range 15 {
		h.pass(5 * time.Hour)
		have["weight"] = append(have["weight"], at(h.ago(time.Hour), 73))
		h.phone(have)
	}
	if got := h.values("weight"); !slices.Contains(got, 71) {
		t.Errorf("copy holds %v", got)
	}
}

func TestAnEntryBeingCheckedDoesNotHoldBackTheWindowAfterAStop(t *testing.T) {
	h := newPhone(t)
	h.says("weight")
	have := steps()
	have["weight"] = every(6*time.Hour, start.Add(-3*day), start.Add(day))
	h.phone(have)
	h.add("weight", 80, h.ago(2*day))
	h.pass(10 * time.Hour)
	h.next(h.run(proof), "")
	r := h.run(proof)
	h.next(r, "")
	h.reads(r, have, "weight")
	h.phone(have)
	h.phone(have)
	if got := h.coveredTo("weight"); !got.Equal(h.now) {
		t.Errorf("covered to %v", got)
	}
}

// away has a phone that syncs every two hours give nothing of a kind for a time in
// which Health gets readings of it all along, and then all of them again.
func away(t *testing.T, kind string, step, gone time.Duration) (h *harness, have health, syncs int) {
	h = newPhone(t)
	h.says(kind)
	have = steps()
	have[kind] = every(step, start.Add(-3*day), start.Add(60*day))
	soFar := func() health {
		now := health{"steps": have["steps"]}
		for _, r := range have[kind] {
			if !r.Start.After(h.now) {
				now[kind] = append(now[kind], r)
			}
		}
		return now
	}
	h.phone(soFar())
	for h.now.Before(start.Add(gone)) {
		h.pass(2 * time.Hour)
		h.nothing(kind)
	}
	for ; syncs < 40 && (syncs == 0 || len(h.values(kind)) != len(soFar()[kind])); syncs++ {
		h.pass(2 * time.Hour)
		h.phone(soFar())
	}
	return h, soFar(), syncs
}

func TestReadingsThatHealthDidNotGiveForATimeComeBack(t *testing.T) {
	for _, c := range []struct {
		kind       string
		step, gone time.Duration
	}{
		{"heart_rate", 3 * time.Hour, day}, {"heart_rate", 3 * time.Hour, 5 * day}, {"heart_rate", 3 * time.Hour, 20 * day},
		{"weight", 5 * day, 40 * day},
	} {
		t.Run(c.kind+" after "+c.gone.String(), func(t *testing.T) {
			h, have, syncs := away(t, c.kind, c.step, c.gone)
			if got, want := len(h.values(c.kind)), len(have[c.kind]); got != want {
				t.Errorf("after %d syncs the copy holds %d readings, Health %d", syncs, got, want)
			}
		})
	}
}

// A Watch left in a drawer is no reason to read the time without it once more.
func TestATimeWithoutReadingsIsNotReadAgainOnceTheyGoOn(t *testing.T) {
	h := newPhone(t)
	h.says("heart_rate")
	have := steps()
	have["heart_rate"] = every(3*time.Hour, start.Add(-3*day), start)
	h.phone(have)
	for h.now.Before(start.Add(30 * day)) {
		h.pass(12 * time.Hour)
		h.phone(have)
	}
	have["heart_rate"] = append(have["heart_rate"], every(time.Hour, h.now, h.now.Add(12*time.Hour))...)
	h.pass(12 * time.Hour)
	h.phone(have)
	h.phone(have)
	if got := h.coveredTo("heart_rate"); !got.Equal(h.now) {
		t.Errorf("covered to %v, now is %v", got, h.now)
	}
}

// What is taken for deleted is what two empty reads in a row agree on.
func TestOneEmptyReadIsNoProofWhateverComesBeforeIt(t *testing.T) {
	rows := func(h *harness) []model.Sample { return []model.Sample{at(h.ago(26*time.Hour), 70)} }
	for name, before := range map[string]func(h *harness){
		"one that had readings": func(h *harness) { h.nothing("weight"); h.pass(time.Minute); h.sync("weight", rows(h)...) },
		"one with no steps at its end": func(h *harness) {
			r := h.run(proof)
			h.empty(r, "weight")
			h.end(r, "")
		},
		"one that broke off": func(h *harness) { h.empty(h.run(proof), "weight") },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.sync("weight", rows(h)...)
			h.pass(time.Minute)
			before(h)
			h.pass(time.Minute)
			h.nothing("weight")
			if got := h.values("weight"); len(got) == 0 {
				t.Error("the reading is gone")
			}
		})
	}
}

func TestTwoSyncsAtOnceThatFindNothingAreOneProof(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(h.ago(26*time.Hour), 70))
	h.pass(time.Minute)
	first := h.run(proof)
	h.empty(first, "weight")
	second := h.run(proof)
	h.pass(time.Minute)
	h.end(first, proof)
	h.empty(second, "weight")
	h.end(second, proof)
	h.holds([]float64{70})
}

// No later reading lies in the time in which nothing came.
func TestWhatWasTakenForDeletedComesBackWithTheNextReading(t *testing.T) {
	h := newPhone(t)
	h.says("heart_rate")
	have := steps()
	have["heart_rate"] = []model.Sample{at(h.ago(time.Hour), 60)}
	h.phone(have)
	for range 20 {
		h.pass(12 * time.Hour)
		h.nothing("heart_rate")
	}
	if got := h.values("heart_rate"); len(got) != 0 {
		t.Fatalf("the copy still holds %v", got)
	}
	have["heart_rate"] = append(have["heart_rate"], at(h.now, 61))
	for range 6 {
		h.pass(time.Hour)
		h.phone(have)
	}
	if got := h.values("heart_rate"); !slices.Equal(got, []float64{60, 61}) {
		t.Errorf("copy holds %v", got)
	}
}

func TestOnlyTheTimeThatTwoEmptyReadsShareIsEmptied(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(h.ago(60*time.Hour), 69), at(h.ago(time.Hour), 70))
	h.pass(19 * time.Hour)
	h.nothing("weight")
	// The next one looks three days back.
	h.pass(2 * time.Hour)
	h.nothing("weight")
	h.holds([]float64{69})
}

// The phone gets through the whole days that a day and a half touches, and not
// through those of three days.
func TestAPhoneThatManagesNoLongWindowKeepsUpWithOneSyncADay(t *testing.T) {
	h := newPhone(t)
	h.says("heart_rate")
	have := steps()
	have["heart_rate"] = every(time.Hour, start.Add(-3*day), start.Add(90*day))
	h.phone(have)
	for h.now.Before(start.Add(90 * day)) {
		h.pass(day)
		h.phoneOf(have, 80)
	}
	if behind := h.now.Sub(h.coveredTo("heart_rate")); behind > 2*day {
		t.Errorf("%v behind", behind)
	}
}

// Of an hour's total nobody can tell whether it holds the entry.
func TestAnEntryOfStepsThatAnotherSyncReadPastIsReadAgain(t *testing.T) {
	for name, land := range map[string]func(h *harness){
		"a sync while it was logged": func(h *harness) {
			logs := h.run(proof)
			e := h.next(logs, "")
			h.pass(time.Second)
			reads := h.run(proof)
			h.apply(reads, "steps", at(h.ago(time.Hour), 1))
			h.end(reads, proof)
			h.next(logs, e.ID)
			h.end(logs, proof)
		},
		"an export made just after": func(h *harness) {
			logs := h.run(proof)
			h.next(logs, h.next(logs, "").ID)
			h.end(logs, proof)
			h.pass(time.Second)
			_, err := h.s.Import(context.Background(), h.now, feed(sample("steps", h.ago(time.Hour), 1)), perHour)
			h.ok(err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newPhone(t)
			h.phone(steps())
			h.pass(3 * day)
			h.phone(steps())
			h.pass(time.Hour)
			when := h.ago(60 * time.Hour)
			h.add("steps", 800, when)
			land(h)
			have := health{"steps": {at(when, 800), at(h.ago(time.Hour), 1)}}
			for range 3 {
				h.pass(time.Hour)
				h.phone(have)
			}
			if got := h.values("steps"); !slices.Contains(got, 800) {
				t.Errorf("copy holds %v", got)
			}
		})
	}
}

// An app that hands over its readings weeks after, as a scale's or a sleep app can.
func TestAReadingThatComesWeeksLateIsReadWithinAWeek(t *testing.T) {
	h := newPhone(t)
	long := []string{"sleep", "weight", "water", "protein", "resting_heart_rate"}
	have := steps()
	for _, kind := range long {
		h.says(kind)
		have[kind] = every(12*time.Hour, start.Add(-3*day), start.Add(60*day))
	}
	h.phone(have)
	h.pass(day)
	h.phone(have)
	for _, kind := range long {
		have[kind] = append(have[kind], at(h.ago(20*day), -1))
	}
	most, looks := 0, 0
	for range 2 * 7 {
		h.pass(12 * time.Hour)
		r, _ := h.phone(have)
		far := 0
		for _, kind := range long {
			if h.hours(r, kind) >= 30*24 {
				far++
			}
		}
		most, looks = max(most, far), looks+far
	}
	for _, kind := range long {
		if !slices.Contains(h.values(kind), -1) {
			t.Errorf("%s: the late one is missing", kind)
		}
		if f, err := h.s.Freshness(context.Background()); err != nil || f.ByKind[kind].KnownFrom.After(start.Add(-15*day)) {
			t.Errorf("%s: said to be known from %v only, %v", kind, f.ByKind[kind].KnownFrom, err)
		}
	}
	if looks != len(long) || most > 2 {
		t.Errorf("%d looks a month back in a week, up to %d in one sync", looks, most)
	}
}

// The iPhone was locked just then, or reading the kind was not allowed.
func TestAMonthsLookThatCameEmptyIsDoneAgainOnceReadingsCome(t *testing.T) {
	h := newPhone(t)
	h.says("weight")
	have := steps()
	have["weight"] = every(12*time.Hour, start.Add(-3*day), start.Add(60*day))
	// syncs gives whether the run looked a month back, to a phone that gives no weight or some.
	syncs := func(locked bool) bool {
		t.Helper()
		h.pass(12 * time.Hour)
		r := h.run(proof)
		h.next(r, "")
		if locked {
			h.empty(r, "weight")
		} else {
			h.reads(r, have, "")
		}
		h.end(r, proof)
		return h.hours(r, "weight") >= 30*24
	}
	syncs(false)
	have["weight"] = append(have["weight"], at(h.ago(20*day), -1))
	for n := 0; !syncs(true); n++ {
		if n == 14 {
			t.Fatal("no look a month back in a week")
		}
	}
	for range 3 {
		if syncs(true) {
			t.Error("looks again without a reading")
		}
	}
	syncs(false)
	if !syncs(false) || !slices.Contains(h.values("weight"), -1) {
		t.Error("the late one is missing")
	}
	if syncs(false) {
		t.Error("looks again though the look brought readings")
	}
}

func TestStopsAreForgottenOnceALongWindowComesThrough(t *testing.T) {
	h := newPhone(t)
	h.says("heart_rate")
	have := steps()
	have["heart_rate"] = every(time.Hour, start.Add(-4*day), start.Add(90*day))
	h.phone(have)
	// long gives after how many syncs a long window is asked for, and stops there or not.
	long := func(stops bool) int {
		t.Helper()
		for n := range 60 {
			h.pass(12 * time.Hour)
			r := h.run(proof)
			h.next(r, "")
			stopAt := ""
			w, asked := r.Ask["heart_rate"]
			is := asked && w.To.Sub(w.From)-longestDay >= lateBy+deepEvery
			if is && stops {
				stopAt = "heart_rate"
			}
			if h.reads(r, have, stopAt) == "" {
				h.end(r, proof)
			}
			if is {
				return n
			}
		}
		t.Fatal("no long window is asked for")
		return 0
	}
	long(true)
	long(true)
	long(false)
	long(true)
	if n := long(false); n > 4 {
		t.Errorf("waits for %d syncs after the first stop since", n)
	}
}

func TestAnExportBetweenTwoEmptyReadsLeavesOneProofAlone(t *testing.T) {
	h := newHarness(t)
	weight := sample("weight", h.ago(time.Hour), 70)
	h.sync("weight", weight)
	h.pass(time.Hour)
	h.nothing("weight")
	h.pass(time.Hour)
	_, err := h.s.Import(context.Background(), h.now, feed(weight), nil)
	h.ok(err)
	h.pass(time.Hour)
	h.nothing("weight")
	h.holds([]float64{70})
}

func TestAnEntryOfAnotherTimeDoesNotKeepWhatHealthNoLongerHolds(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(h.ago(time.Hour), 70))
	id := h.add("weight", 80, h.ago(20*day))
	h.pass(time.Hour)
	r := h.run(proof)
	h.next(r, h.next(r, "").ID)
	h.empty(r, "weight")
	h.end(r, proof)
	h.pass(time.Hour)
	h.nothing("weight")
	h.holds([]float64{80})
	if !h.entry(id).Done {
		t.Error("the entry was not logged")
	}
}

// The first of two empty reads was right, and the second came from a locked phone.
func TestAReadingThatCameBetweenTwoEmptyReadsIsStillRead(t *testing.T) {
	h := newPhone(t)
	h.says("heart_rate")
	have := steps()
	have["heart_rate"] = []model.Sample{at(h.ago(time.Hour), 60)}
	h.phone(have)
	h.pass(35 * time.Hour)
	h.nothing("heart_rate")
	have["heart_rate"] = append(have["heart_rate"], at(h.ago(30*time.Hour), 61))
	h.pass(25 * time.Hour)
	h.nothing("heart_rate")
	for range 6 {
		h.pass(12 * time.Hour)
		h.phone(have)
	}
	if got := h.values("heart_rate"); !slices.Equal(got, []float64{60, 61}) {
		t.Errorf("the copy holds %v", got)
	}
}

func TestACopyIsNotSaidToBeKnownFromBeforeAHole(t *testing.T) {
	t.Parallel()
	hour := func(n int) time.Time { return start.Add(time.Duration(n) * time.Hour) }
	c := coverage{coveredTo: hour(90), lateTo: hour(10), knownFrom: hour(80)}
	c.advance(hour(10), hour(46), hour(200))
	if !c.knownFrom.Equal(hour(80)) {
		t.Errorf("known from %v, with nothing read between hour 46 and 80", c.knownFrom)
	}
	c.advance(hour(46), hour(82), hour(200))
	if !c.knownFrom.Equal(hour(46)) {
		t.Errorf("known from %v once it was read", c.knownFrom)
	}
}

func TestAKindIsNotSaidToBeEmptySinceATimeThatIsNotReadYet(t *testing.T) {
	h := newPhone(t)
	h.says("heart_rate")
	have := steps()
	have["heart_rate"] = []model.Sample{at(h.ago(time.Hour), 60)}
	h.phone(have)
	h.pass(12 * time.Hour)
	h.nothing("heart_rate")
	since := func() time.Time {
		t.Helper()
		f, err := h.s.Freshness(context.Background())
		h.ok(err)
		return f.ByKind["heart_rate"].EmptySince
	}
	if since().IsZero() {
		t.Fatal("not said to be empty")
	}
	// Two reads of a time that ends days ago say nothing of today.
	h.pass(10 * day)
	h.nothing("heart_rate")
	h.nothing("heart_rate")
	if got := since(); !got.IsZero() {
		t.Errorf("said to be empty since %v", got)
	}
}
