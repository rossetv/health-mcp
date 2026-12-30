package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
)

// week gives the copy a week of one weight a day from a sync, and an older one from an export.
func (h *harness) week() []model.Sample {
	h.t.Helper()
	var rows []model.Sample
	for i := 6; i >= 0; i-- {
		rows = append(rows, at(h.ago(time.Duration(i)*day+time.Hour), float64(76-i)))
	}
	h.sync("weight", rows...)
	_, err := h.s.Import(context.Background(), h.ago(10*day), feed(sample("weight", h.ago(20*day), 60)), nil)
	h.ok(err)
	h.sync("weight", rows...)
	return rows
}

var weekOfWeights = []float64{60, 70, 71, 72, 73, 74, 75, 76}

// nothing is a whole run that gets no reading of the kind.
func (h *harness) nothing(kind string) {
	h.t.Helper()
	r := h.run(proof)
	h.empty(r, kind)
	h.end(r, proof)
}

func (h *harness) holds(want []float64) {
	h.t.Helper()
	if got := h.values("weight"); !slices.Equal(got, want) {
		h.t.Errorf("copy holds %v, want %v", got, want)
	}
}

func TestAPhoneLockedAtTheStartErasesNothingAndGetsNoEntry(t *testing.T) {
	h := newHarness(t)
	h.week()
	id := h.add("weight", 80, time.Time{})
	h.pass(day)
	r := h.run("")
	if h.next(r, "").ID != "" {
		t.Error("handed an entry")
	}
	// Unlocked from here on, but asked for nothing.
	if err := h.s.Empty(context.Background(), r.ID, "weight"); !errors.Is(err, ErrNotAsked) {
		t.Errorf("the empty read of a locked phone: %v", err)
	}
	h.end(r, proof)
	h.holds(weekOfWeights)
	h.status(id, model.StatusWaiting)
}

func TestAPhoneLockedInTheMiddleErasesNothing(t *testing.T) {
	h := newHarness(t)
	h.week()
	h.pass(day)
	r := h.run(proof)
	h.empty(r, "weight")
	h.end(r, "")
	h.holds(weekOfWeights)
}

func TestARunThatNeverEndsErasesNothing(t *testing.T) {
	h := newHarness(t)
	h.week()
	h.pass(day)
	h.empty(h.run(proof), "weight")
	h.holds(weekOfWeights)
}

func TestTheOnlyReadingOfTheLastDaysDeletedInHealthGoes(t *testing.T) {
	h := newHarness(t)
	h.week()
	h.pass(day)
	// The first may be a phone that was locked just then.
	for _, want := range [][]float64{weekOfWeights, weekOfWeights[:6]} {
		h.nothing("weight")
		h.holds(want)
	}
}

func TestAPermissionTakenAwayCostsTheLastDaysAndTheyComeBack(t *testing.T) {
	h := newHarness(t)
	rows := append([]model.Sample{sample("weight", h.ago(20*day), 60)}, h.week()...)
	covered := h.coveredTo("weight")
	for range 10 {
		h.pass(21 * time.Hour)
		h.nothing("weight")
	}
	h.holds(weekOfWeights[:5])
	if got := h.coveredTo("weight"); !got.Equal(covered) {
		t.Errorf("covered to %v, was %v", got, covered)
	}
	r := h.run(proof)
	// The stretch asked for again reaches the days that went.
	if from := r.Ask["weight"].From; from.After(covered.Add(-lateBy)) {
		t.Fatalf("asks from %v", from)
	}
	h.apply(r, "weight", rows...)
	h.end(r, proof)
	h.sync("weight", rows...)
	h.holds(weekOfWeights)
}

func TestAKindNeverDeliveredThatComesEmptyErasesNothing(t *testing.T) {
	h := newHarness(t)
	_, err := h.s.Import(context.Background(), h.ago(time.Hour), feed(sample("weight", h.ago(day), 60)), nil)
	h.ok(err)
	r := h.run(proof)
	h.empty(r, "weight")
	h.end(r, proof)
	h.holds([]float64{60})
}

func TestAnOlderRunThanTheLastAppliedIsIgnored(t *testing.T) {
	h := newHarness(t)
	h.week()
	h.pass(time.Hour)
	older := h.run(proof)
	h.pass(time.Minute)
	newer := h.run(proof)
	h.apply(newer, "weight", at(h.ago(time.Hour), 99))
	h.end(newer, proof)
	want := h.values("weight")
	h.apply(older, "weight", at(h.ago(time.Hour), 11))
	h.empty(older, "weight")
	h.end(older, proof)
	h.holds(want)
}

func TestARunThatEndsAfterANewerOneAppliedErasesNothing(t *testing.T) {
	h := newHarness(t)
	h.week()
	older := h.run(proof)
	h.empty(older, "weight")
	h.sync("weight", at(h.ago(time.Hour), 99))
	want := h.values("weight")
	h.end(older, proof)
	h.holds(want)
}

// readBy gives the days the phone's filter lets through: whole ones of its own
// zone, without the last.
func readBy(w Window, zone *time.Location) (from, to time.Time) {
	midnight := func(t time.Time) time.Time {
		t = t.In(zone)
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, zone)
	}
	return midnight(w.From), midnight(w.To)
}

func TestThePhoneReadsTheWholeStretchWhereverItIs(t *testing.T) {
	london, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	for _, now := range []time.Time{start, start.Add(11*time.Hour + 59*time.Minute),
		// The day on which the clocks go back has 25 hours.
		time.Date(2026, 10, 24, 23, 30, 0, 0, time.UTC)} {
		h.now = now
		w := h.run(proof).Ask["weight"]
		for _, zone := range []*time.Location{london, time.FixedZone("", -11*3600), time.FixedZone("", 14*3600)} {
			from, to := readBy(w, zone)
			if from.After(now.Add(-3*day)) || !to.After(now) {
				t.Errorf("at %v a phone in %v reads from %v to %v", now, zone, from, to)
			}
		}
	}
}

func TestAGapIsAskedForUntilARunBringsIt(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(h.ago(time.Hour), 70))
	h.pass(20 * day)
	for range 2 {
		if n := h.hours(h.run(proof), "weight"); n < 20*24+42 {
			t.Fatalf("asks %v hours", n)
		}
		h.pass(time.Hour)
	}
	h.sync("weight", at(h.ago(10*day), 71))
	h.pass(time.Hour)
	if n := h.hours(h.run(proof), "weight"); n > 38 {
		t.Errorf("asks %v hours after the gap came in", n)
	}
}

func TestReadingsBeforeTheStretchAreDroppedAndTheRestReplaced(t *testing.T) {
	h := newHarness(t)
	h.week()
	h.pass(time.Hour)
	r := h.run(proof)
	// The stretch begins the kind's look-back before what is covered, on the hour.
	weight, _ := kinds.ByName("weight")
	since := h.ago(time.Hour + weight.Recent)
	h.apply(r, "weight", at(since.Add(-time.Minute), 1), at(since, 2))
	h.holds([]float64{60, 70, 71, 72, 73, 74, 2})
}

func TestThreeDaysAreReadAgainOnceInTwentyHours(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(h.ago(time.Hour), 70))
	h.pass(19 * time.Hour)
	if n := h.hours(h.sync("weight", at(h.ago(time.Hour), 70)), "weight"); n != 19+36 {
		t.Errorf("after 19 hours %v hours", n)
	}
	h.pass(time.Hour)
	if n := h.hours(h.run(proof), "weight"); n != 72 {
		t.Errorf("20 hours after the last look %v hours", n)
	}
}

func TestAnEntryBeingCheckedWidensTheReadForThreeDays(t *testing.T) {
	for name, c := range map[string]struct {
		old   time.Duration
		hours float64
	}{"two days old": {2 * day, 48}, "four days old": {4 * day, 36}} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.sync("systolic", at(h.ago(time.Hour), 120))
			h.add("blood_pressure", 118, h.ago(c.old))
			h.next(h.run(proof), "")
			if n := h.hours(h.run(proof), "systolic"); n != c.hours {
				t.Errorf("%v hours, want %v", n, c.hours)
			}
		})
	}
}

func TestAKindTheRunDidNotAskForIsRefused(t *testing.T) {
	h := newHarness(t)
	r := h.run(proof)
	if err := h.s.Apply(context.Background(), r.ID, "mood", []model.Sample{at(h.now, 80)}); err == nil {
		t.Error("applied")
	}
	if err := h.s.Apply(context.Background(), "nobody", "weight", []model.Sample{at(h.now, 80)}); err == nil {
		t.Error("applied for no run")
	}
}

func TestAKindRefusedFromItsFirstSyncIsCaughtUpButNotTakenAsCovered(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	first := h.run(proof)
	h.ok(h.s.Refuse(ctx, first.ID, "heart_rate", "unit"))
	h.end(first, proof)

	f, err := h.s.Freshness(ctx)
	h.ok(err)
	if state := f.ByKind["heart_rate"]; !state.CoveredTo.IsZero() || !state.KnownFrom.IsZero() {
		t.Errorf("nothing was read, yet covered to %v and known from %v", state.CoveredTo, state.KnownFrom)
	}

	h.pass(6 * 24 * time.Hour)
	want := first.Ask["heart_rate"].From
	if got := h.run(proof).Ask["heart_rate"].From; !got.Equal(want) {
		t.Errorf("asked from %v, want %v, where the first run began", got, want)
	}
}

func TestFreshnessSaysWhatIsRunningEmptyAndRefused(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	freshness := func() model.Freshness {
		t.Helper()
		f, err := h.s.Freshness(ctx)
		h.ok(err)
		return f
	}
	h.sync("weight", at(h.ago(time.Hour), 70))
	h.pass(time.Hour)
	r := h.run(proof)
	if f := freshness(); !f.RunningSince.Equal(h.now) || !f.AsOf.Equal(start) {
		t.Fatalf("while a run is open: %+v", f)
	}
	h.ok(h.s.Refuse(ctx, r.ID, "heart_rate", "unit"))
	h.empty(r, "weight")
	h.end(r, proof)
	f := freshness()
	if !f.RunningSince.IsZero() || !f.AsOf.Equal(h.now) {
		t.Errorf("after it: %+v", f)
	}
	if f.ByKind["heart_rate"].Refused != "unit" || !f.ByKind["weight"].EmptySince.Equal(h.now) || !f.ByKind["weight"].Delivered {
		t.Errorf("by kind: %+v", f.ByKind)
	}
	h.pass(time.Hour)
	h.run(proof)
	h.pass(11 * time.Minute)
	if f := freshness(); !f.RunningSince.IsZero() {
		t.Errorf("a run that broke off still runs: %+v", f)
	}
	started, ended, err := h.s.LastRun(ctx)
	h.ok(err)
	if !started.Equal(start.Add(time.Hour)) || !ended.Equal(started) {
		t.Errorf("last run %v to %v", started, ended)
	}
}

func TestReadingsLeftOutAreCountedUntilHealthHoldsThemNoMore(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	left := func(want int, at time.Time) {
		t.Helper()
		f, err := h.s.Freshness(ctx)
		h.ok(err)
		if got := f.ByKind["weight"]; got.Skipped != want || !got.SkippedAt.Equal(at) {
			t.Errorf("%d left out, the newest at %v, want %d at %v", got.Skipped, got.SkippedAt, want, at)
		}
	}
	sync := func(skipped ...time.Time) {
		t.Helper()
		r := h.run(proof)
		h.ok(h.s.Apply(ctx, r.ID, "weight", []model.Sample{at(h.ago(time.Minute), 80)}, skipped...))
		h.end(r, proof)
	}
	bad := h.ago(50 * time.Hour)
	// The phone sends whole days, so one from before the window too.
	sync(h.ago(100*time.Hour), bad.Add(-time.Hour), bad)
	left(2, bad)
	h.pass(day)
	sync()
	left(2, bad)
	h.pass(time.Hour)
	_, err := h.s.Import(ctx, h.now, feed(sample("weight", h.ago(40*day), 70), sample("weight", h.ago(39*day), -5)), nil)
	h.ok(err)
	left(1, h.ago(39*day))
	if got := h.values("weight"); !slices.Equal(got, []float64{70}) {
		t.Errorf("copy holds %v", got)
	}
	h.export(h.now, 40)
	left(0, time.Time{})
}

func TestTheOnlyReadingLeftOutIsForgottenOnceTwoReadsFindNothing(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	bad := h.ago(2 * time.Hour)
	// sync is one that finds no reading it can use, and those left out as given.
	sync := func(want int, skipped ...time.Time) {
		t.Helper()
		r := h.run(proof)
		h.ok(h.s.Apply(ctx, r.ID, "weight", nil, skipped...))
		h.end(r, proof)
		h.pass(time.Hour)
		f, err := h.s.Freshness(ctx)
		h.ok(err)
		if got := f.ByKind["weight"].Skipped; got != want {
			t.Errorf("%d are said to be left out, want %d", got, want)
		}
	}
	sync(1, bad)
	sync(1, bad)
	// A phone that is locked just then sends nothing too.
	sync(1)
	sync(1, bad)
	// The person deletes it.
	sync(1)
	sync(0)
}
