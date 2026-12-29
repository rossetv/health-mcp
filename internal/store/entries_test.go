package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
)

func TestTwoRunsAtOnceGetOneEntryOnce(t *testing.T) {
	h := newHarness(t)
	// One race can go well by chance.
	for range 20 {
		h.add("weight", 80, time.Time{})
		runs := []Run{h.run(proof), h.run(proof)}
		if runs[0].Entries != 1 || runs[1].Entries != 1 {
			t.Fatalf("both runs see it waiting: %d and %d", runs[0].Entries, runs[1].Entries)
		}
		got := make([]model.Entry, 2)
		var wait sync.WaitGroup
		for i, r := range runs {
			wait.Go(func() {
				e, err := h.s.Next(context.Background(), r.ID, "")
				if err != nil {
					t.Error(err)
				}
				got[i] = e
			})
		}
		wait.Wait()
		if (got[0].ID == "") == (got[1].ID == "") {
			t.Fatalf("want exactly one of the two to get it: %q and %q", got[0].ID, got[1].ID)
		}
		for i, r := range runs {
			h.next(r, got[i].ID)
		}
		h.pass(time.Hour)
	}
}

func TestTheCallThatOnlyReportsHandsOutNothing(t *testing.T) {
	h := newHarness(t)
	first := h.add("weight", 80, time.Time{})
	r := h.run(proof)
	if e := h.next(r, ""); e.ID != first {
		t.Fatalf("got %q", e.ID)
	}
	later := h.add("water", 250, time.Time{})
	if e := h.next(r, first); e.ID != "" {
		t.Errorf("the last call was handed %q", e.ID)
	}
	h.status(later, model.StatusWaiting)
}

// The phone does not report on what its last call answers, so a run that found
// less than promised still gets nothing on that call.
func TestTheLastCallHandsOutNothingWhereAnotherRunTookAnEntry(t *testing.T) {
	h := newHarness(t)
	h.add("weight", 80, time.Time{})
	h.add("weight", 81, time.Time{})
	a, b := h.run(proof), h.run(proof)
	h.next(b, "")
	h.next(a, "")
	if e := h.next(a, ""); e.ID != "" {
		t.Fatalf("got %q", e.ID)
	}
	later := h.add("water", 250, time.Time{})
	if e := h.next(a, ""); e.ID != "" {
		t.Errorf("the reporting call was handed %q", e.ID)
	}
	h.status(later, model.StatusWaiting)
}

func TestDoneIsTakenFromTheRunTheEntryWasHandedTo(t *testing.T) {
	h := newHarness(t)
	id := h.add("weight", 80, time.Time{})
	a := h.run(proof)
	h.next(a, "")
	b := h.run(proof)
	h.next(b, id)
	if h.entry(id).Done {
		t.Fatal("done taken from another run")
	}
	h.pass(time.Hour)
	h.next(a, id)
	if !h.entry(id).Done {
		t.Error("done of its own run not taken after another run began")
	}
}

func TestABreakAfterTheHandOutHoldsUpOneRunOnly(t *testing.T) {
	h := newHarness(t)
	first := h.add("weight", 80, time.Time{})
	h.pass(time.Second)
	second := h.add("water", 250, time.Time{})
	broken := h.run(proof)
	h.next(broken, "")
	// The connection drops here: the run never ends and never says done.
	h.pass(time.Hour)
	held := h.run(proof)
	if e := h.next(held, ""); held.Entries != 0 || e.ID != "" {
		t.Fatalf("the run after a break was promised %d and got %q", held.Entries, e.ID)
	}
	h.pass(time.Hour)
	after := h.run(proof)
	if after.Entries != 1 {
		t.Fatalf("the run after that was promised %d", after.Entries)
	}
	if e := h.next(after, ""); e.ID != second {
		t.Errorf("got %q, want the entry not handed out yet; %q stays handed out", e.ID, first)
	}
}

func TestNoProofNoEntries(t *testing.T) {
	h := newHarness(t)
	id := h.add("weight", 80, time.Time{})
	r := h.run("")
	if e := h.next(r, ""); r.Entries != 0 || e.ID != "" {
		t.Errorf("a locked phone was promised %d and got %q", r.Entries, e.ID)
	}
	h.status(id, model.StatusWaiting)
}

func TestAnEntryNotSaidDoneIsFoundEarlyButMissedOnlyAfterThreeMinutes(t *testing.T) {
	h := newHarness(t)
	found := h.add("weight", 80, h.ago(time.Hour))
	missing := h.add("weight", 90, h.ago(time.Hour))
	r := h.run(proof)
	h.next(r, "")
	h.next(r, "")
	h.pass(time.Minute)
	h.sync("weight", at(start.Add(-time.Hour+2*time.Second), 80.05))
	h.status(found, model.StatusAdded)
	h.status(missing, model.StatusOnItsWay)
	h.pass(3 * time.Minute)
	h.status(missing, model.StatusChecking)
	h.sync("weight", at(start.Add(-time.Hour), 80))
	h.status(found, model.StatusAdded)
	h.status(missing, model.StatusNotInHealth)
}

func TestAReadingTooFarOffIsNotTheEntry(t *testing.T) {
	h := newHarness(t)
	id := h.add("weight", 80, h.ago(time.Hour))
	h.next(h.run(proof), "")
	h.pass(4 * time.Minute)
	h.sync("weight", at(start.Add(-time.Hour+3*time.Second), 80), at(start.Add(-time.Hour), 80.2))
	h.status(id, model.StatusNotInHealth)
}

func TestDoneButNotInHealthIsInDoubt(t *testing.T) {
	h := newHarness(t)
	id := h.add("weight", 80, h.ago(time.Hour))
	r := h.run(proof)
	h.next(r, "")
	h.next(r, id)
	h.pass(4 * time.Minute)
	h.sync("weight", at(h.ago(2*time.Hour), 70))
	h.status(id, model.StatusInDoubt)
}

func TestAKindThatCameEmptyCannotTell(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(h.ago(time.Hour), 70))
	id := h.add("weight", 80, time.Time{})
	h.next(h.run(proof), "")
	h.pass(4 * time.Minute)
	r := h.run(proof)
	h.empty(r, "weight")
	h.end(r, proof)
	h.status(id, model.StatusInDoubt)
}

func TestAnEntryFromBeforeWhatIsReadCannotBeToldAbout(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(h.ago(time.Hour), 70))
	id := h.add("weight", 80, h.ago(30*day))
	h.next(h.run(proof), "")
	h.pass(4 * time.Minute)
	h.sync("weight", at(h.ago(time.Hour), 70))
	h.status(id, model.StatusInDoubt)
}

func TestKindsThatCannotBeLookedUpAreInDoubtOnceARunHasEnded(t *testing.T) {
	for name, kind := range map[string]string{"hourly": "steps", "never delivered": "weight"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			if kind == "steps" {
				h.sync(kind, at(h.ago(time.Hour), 100))
			}
			id := h.add(kind, 80, time.Time{})
			h.next(h.run(proof), "")
			h.pass(time.Minute)
			h.end(h.run(proof), proof)
			h.status(id, model.StatusOnItsWay)
			h.pass(3 * time.Minute)
			h.end(h.run(proof), proof)
			h.status(id, model.StatusInDoubt)
		})
	}
}

func TestABloodPressureIsLookedUpByItsUpperValue(t *testing.T) {
	h := newHarness(t)
	low := 76.0
	entries, _, err := h.s.AddEntries(context.Background(), []model.Entry{{Kind: kinds.BloodPressure, Value: 118, Value2: &low, At: h.ago(time.Hour)}})
	h.ok(err)
	h.next(h.run(proof), "")
	h.pass(4 * time.Minute)
	h.sync("systolic", at(start.Add(-time.Hour), 118))
	h.status(entries[0].ID, model.StatusAdded)
}

func TestOneReadingVouchesForOneOfTwoEqualEntries(t *testing.T) {
	h := newHarness(t)
	when := h.ago(time.Hour)
	first := h.add("water", 250, when)
	h.pass(3 * time.Minute)
	second := h.add("water", 250, when)
	r := h.run(proof)
	h.next(r, "")
	h.next(r, "")
	h.pass(4 * time.Minute)
	h.sync("water", at(when, 250))
	h.pass(time.Hour)
	// The same reading read again must not vouch for the other one now.
	h.sync("water", at(when, 250))
	h.status(first, model.StatusAdded)
	h.status(second, model.StatusNotInHealth)
}

func TestTheEntryTheRunSaidDoneIsTheOneAReadingVouchesFor(t *testing.T) {
	h := newHarness(t)
	when := h.ago(time.Hour)
	lost := h.add("water", 250, when)
	a := h.run(proof)
	h.next(a, "")
	h.pass(4 * time.Minute)
	h.sync("water", at(h.ago(2*time.Hour), 100))
	again, err := h.s.Settle(context.Background(), lost, model.SettledAgain)
	h.ok(err)
	b := h.run(proof)
	h.next(b, "")
	h.next(b, again.ID)
	h.pass(4 * time.Minute)
	h.sync("water", at(when, 250))
	h.status(again.ID, model.StatusAdded)
}

func TestAddAgainWaitsUntilTheOldOneIsKnownAndWorksOnce(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	id := h.add("weight", 80, h.ago(time.Hour))
	refused := func(want error) {
		t.Helper()
		if _, err := h.s.Settle(ctx, id, model.SettledAgain); !errors.Is(err, want) {
			t.Fatalf("add_again: %v, want %v", err, want)
		}
	}
	refused(ErrNotHandedOut)
	h.next(h.run(proof), "")
	refused(ErrStillChecking)
	_, err := h.s.Settle(ctx, id, model.SettledLeave)
	h.ok(err)
	refused(ErrStillChecking)
	h.pass(5 * time.Minute)
	refused(ErrStillChecking)
	h.sync("weight", at(h.ago(2*time.Hour), 70))
	again, err := h.s.Settle(ctx, id, model.SettledAgain)
	h.ok(err)
	h.status(id, model.StatusAddedAgain)
	h.status(again.ID, model.StatusWaiting)
	if again.ID == id || again.Value != 80 || !again.At.Equal(start.Add(-time.Hour)) {
		t.Errorf("the new entry is %+v", again)
	}
	refused(ErrAlreadyAgain)
}

func TestCancelIsRefusedOnceTheEntryIsHandedOut(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	gone := h.add("weight", 80, time.Time{})
	h.ok(h.s.Cancel(ctx, gone))
	h.status(gone, model.StatusCancelled)
	if r := h.run(proof); r.Entries != 0 {
		t.Fatalf("a cancelled entry is promised: %d", r.Entries)
	}
	id := h.add("weight", 81, time.Time{})
	h.next(h.run(proof), "")
	if err := h.s.Cancel(ctx, id); !errors.Is(err, ErrHandedOut) {
		t.Errorf("cancel after the hand-out: %v", err)
	}
	if !h.entry(id).Cancelled.IsZero() {
		t.Error("marked cancelled")
	}
}

func TestNothingIsForgottenWhenTheServiceRestarts(t *testing.T) {
	h := newHarness(t)
	id := h.add("weight", 80, h.ago(time.Hour))
	h.reopen()
	r := h.run(proof)
	h.reopen()
	if e := h.next(r, ""); e.ID != id {
		t.Fatalf("got %q", e.ID)
	}
	h.reopen()
	if held := h.run(proof); held.Entries != 0 {
		t.Fatalf("promised %d", held.Entries)
	}
	h.reopen()
	h.next(r, id)
	h.reopen()
	h.apply(r, "weight", at(start.Add(-time.Hour), 80))
	h.reopen()
	h.end(r, proof)
	h.reopen()
	h.status(id, model.StatusAdded)
	if again := h.run(proof); h.next(again, "").ID != "" {
		t.Error("handed out again")
	}
}

func TestAnAddedEntryTheSyncNeverReadsAgainGoesIntoTheCopyOnce(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(h.ago(time.Hour), 70))
	h.pass(time.Hour)
	id := h.add("weight", 80, h.ago(30*day))
	r := h.run(proof)
	h.next(r, "")
	h.next(r, id)
	h.next(r, id)
	if got := h.values("weight"); !slices.Equal(got, []float64{80, 70}) {
		t.Fatalf("copy holds %v", got)
	}
	// An export made before the hand-out replaces that time, without the entry.
	h.pass(time.Hour)
	_, err := h.s.Import(context.Background(), start.Add(-day), feed(sample("weight", start.Add(-40*day), 71)), nil)
	h.ok(err)
	if got := h.values("weight"); !slices.Equal(got, []float64{71, 80, 70}) {
		t.Errorf("after the export the copy holds %v", got)
	}
}

func TestTwoEqualAddedEntriesBothGoIntoTheCopy(t *testing.T) {
	h := newHarness(t)
	h.sync("water", at(h.ago(time.Hour), 100))
	when := h.ago(30 * day)
	a := h.add("water", 250, when)
	h.pass(3 * time.Minute)
	b := h.add("water", 250, when)
	r := h.run(proof)
	h.next(r, "")
	h.next(r, a)
	h.next(r, b)
	if got := h.values("water"); !slices.Equal(got, []float64{250, 250, 100}) {
		t.Errorf("copy holds %v", got)
	}
}

func TestAnEntryFoundOutsideTheStretchGoesIntoTheCopy(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(h.ago(time.Hour), 70))
	when := h.ago(5 * day)
	h.add("weight", 80, when)
	h.next(h.run(proof), "")
	h.pass(time.Minute)
	h.sync("weight", at(when, 80), at(h.ago(time.Hour), 70))
	if got := h.values("weight"); !slices.Equal(got, []float64{80, 70}) {
		t.Errorf("copy holds %v", got)
	}
}

func TestTheSameEntryTwiceWithinTwoMinutesIsQueuedOnce(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	add := func(entries ...model.Entry) []bool {
		t.Helper()
		_, repeated, err := h.s.AddEntries(ctx, entries)
		h.ok(err)
		return repeated
	}
	weight := model.Entry{Kind: "weight", Value: 80, Unit: "kg"}
	// Two equal items of one meal are two entries.
	if got := add(weight, weight); !slices.Equal(got, []bool{false, false}) {
		t.Fatalf("one call: %v", got)
	}
	h.pass(time.Minute)
	if got := add(weight, weight, weight); !slices.Equal(got, []bool{true, true, false}) {
		t.Errorf("a repeated call: %v", got)
	}
	dated := weight
	dated.At = h.ago(time.Hour)
	if got := add(dated); got[0] {
		t.Error("an entry for a time taken for one for now")
	}
	if got := add(dated); !got[0] {
		t.Error("the same kind, value and time queued twice")
	}
	eggs := model.Entry{Kind: "energy_in", Value: 200, Unit: "kcal", Meal: "Eggs"}
	add(eggs)
	toast := eggs
	toast.Meal = "Toast"
	if got := add(toast); got[0] {
		t.Error("another meal of the same amount taken for a repeat")
	}
	eggs.Meal = "eggs"
	if got := add(eggs); !got[0] {
		t.Error("the same meal with a small letter queued twice")
	}
	h.pass(3 * time.Minute)
	if got := add(weight); got[0] {
		t.Error("taken for a repeat after two minutes")
	}
}

func TestUnsettledHoldsWhatThePersonHasToHear(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	quiet := h.add("weight", 80, time.Time{})
	h.pass(time.Second)
	h.add("weight", 81, time.Time{})
	r := h.run(proof)
	h.next(r, "")
	h.next(r, "")
	h.next(r, quiet)
	h.add("weight", 82, time.Time{})
	list := func() (values []float64) {
		t.Helper()
		entries, err := h.s.Unsettled(ctx)
		h.ok(err)
		for _, e := range entries {
			values = append(values, e.Value)
		}
		return values
	}
	if got := list(); got != nil {
		t.Fatalf("told of %v while it is on its way", got)
	}
	h.pass(5 * time.Minute)
	if got := list(); !slices.Equal(got, []float64{81}) {
		t.Fatalf("told of %v", got)
	}
	_, err := h.s.Settle(ctx, h.entryOf(81), model.SettledLeave)
	h.ok(err)
	if got := list(); got != nil {
		t.Errorf("told of %v after the person's word", got)
	}
}

func (h *harness) entryOf(value float64) string {
	h.t.Helper()
	all, err := h.s.Entries(context.Background())
	h.ok(err)
	for _, e := range all {
		if e.Value == value {
			return e.ID
		}
	}
	h.t.Fatalf("no entry of %v", value)
	return ""
}

// Whether the kind was delivered before or never, a locked phone saw nothing.
func TestALockedPhonesEmptyReadLeavesTheEntryBeingChecked(t *testing.T) {
	for name, delivered := range map[string]bool{"delivered": true, "never delivered": false} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			if delivered {
				h.sync("weight", at(h.ago(time.Hour), 70))
			}
			id := h.add("weight", 80, time.Time{})
			h.next(h.run(proof), "")
			h.pass(4 * time.Minute)
			for _, proofs := range [][2]string{{"", ""}, {proof, ""}, {"", proof}} {
				r := h.run(proofs[0])
				if proofs[0] != "" {
					h.empty(r, "weight")
				}
				h.end(r, proofs[1])
				h.status(id, model.StatusChecking)
			}
		})
	}
}

func TestAnEntryNeverLookedUpIsInDoubtAfterADayAndCanBeAddedAgain(t *testing.T) {
	h := newHarness(t)
	id := h.add("weight", 80, time.Time{})
	h.next(h.run(proof), "")
	h.pass(25 * time.Hour)
	h.status(id, model.StatusInDoubt)
	_, err := h.s.Settle(context.Background(), id, model.SettledAgain)
	h.ok(err)
}

func TestAnEntryOfAKindSwitchedOffWaitsAndCountsForNothing(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	held := h.add("water", 250, time.Time{})
	other := h.add("weight", 80, time.Time{})
	r, err := h.s.StartRun(ctx, proof, "water")
	h.ok(err)
	if r.Entries != 1 {
		t.Errorf("promised %d entries", r.Entries)
	}
	// Switched off only after the run began: still held back.
	later := h.run(proof)
	for run, off := range map[string][]string{r.ID: {"water"}, later.ID: {"water", "weight"}} {
		e, err := h.s.Next(ctx, run, "", off...)
		h.ok(err)
		if run == r.ID && e.ID != other || run == later.ID && e.ID != "" {
			t.Errorf("handed out %q", e.Kind)
		}
	}
	h.status(held, model.StatusWaiting)
}

// The run that hands out the first water ever does not read it, and no later one
// will: only the person can look.
func TestAnEntryOfAKindThatIsNotReadIsInDoubtOnceARunHasEnded(t *testing.T) {
	h := newPhone(t)
	id := h.add("water", 250, time.Time{})
	h.next(h.run(proof), "")
	h.pass(4 * time.Minute)
	h.status(id, model.StatusChecking)
	h.end(h.run(proof), proof)
	h.status(id, model.StatusInDoubt)
}

// The older of two runs reads the hour after the newer one logged the entry into
// it, and before the newer one says so.
func TestAnHourReadSinceTheEntryWasLoggedIsNotAddedToAgain(t *testing.T) {
	for name, read := range map[string]bool{"read since": true, "not read since": false} {
		t.Run(name, func(t *testing.T) {
			h := newPhone(t)
			hour := h.ago(45 * time.Hour)
			h.sync("steps", at(hour, 100), at(h.ago(time.Hour), 7))
			h.pass(day)
			older := h.run(proof)
			h.add("steps", 500, hour.Add(20*time.Minute))
			// The newer one no longer reads so far back.
			h.pass(day)
			newer := h.run(proof)
			id := h.next(newer, "").ID
			want := []float64{100, 500, 7}
			if read {
				h.pass(time.Second)
				want = []float64{600, 7}
				h.apply(older, "steps", at(hour, 600), at(start.Add(-time.Hour), 7))
			}
			h.next(newer, id)
			if got := h.values("steps"); !slices.Equal(got, want) {
				t.Errorf("steps %v, want %v", got, want)
			}
		})
	}
}

func (h *harness) queue(entries ...model.Entry) []string {
	h.t.Helper()
	made, _, err := h.s.AddEntries(context.Background(), entries)
	h.ok(err)
	var ids []string
	for _, e := range made {
		ids = append(ids, e.ID)
	}
	return ids
}

func slept(stage string, from, to time.Time) model.Entry {
	return model.Entry{Kind: "sleep", Stage: stage, At: from, End: to}
}

func TestSleepAddedAgainKeepsItsStageAndEnd(t *testing.T) {
	h := newPhone(t)
	want := slept("REM", h.ago(10*time.Hour), h.ago(9*time.Hour))
	id := h.queue(want)[0]
	h.next(h.run(proof), "")
	h.pass(2 * day)
	h.reopen()
	again, err := h.s.Settle(context.Background(), id, model.SettledAgain)
	h.ok(err)
	if got := h.entry(again.ID); got.Stage != want.Stage || !got.End.Equal(want.End) {
		t.Errorf("added again as %+v", got)
	}
}

func TestOnlyTheSameSleepIsTakenForARepeat(t *testing.T) {
	h := newPhone(t)
	night := slept("Asleep", h.ago(10*time.Hour), h.ago(2*time.Hour))
	h.queue(night)
	longer, bed := night, night
	longer.End, bed.Stage = night.End.Add(time.Minute), "In Bed"
	_, repeated, err := h.s.AddEntries(context.Background(), []model.Entry{longer, bed, night})
	h.ok(err)
	if !slices.Equal(repeated, []bool{false, false, true}) {
		t.Errorf("repeated: %v", repeated)
	}
}

// Time in bed and the sleep in it begin at once and both have no value.
func TestAStretchOfSleepIsFoundByItsStageAndEnd(t *testing.T) {
	h := newHarness(t)
	from, to := h.ago(10*time.Hour), h.ago(2*time.Hour)
	ids := h.queue(slept("In Bed", from, to), slept("Asleep", from, to.Add(-time.Hour)), slept("Asleep", from, to))
	r := h.run(proof)
	for range ids {
		h.next(r, "")
	}
	h.pass(5 * time.Minute)
	h.sync("sleep", model.Sample{Text: "Asleep", Start: from, End: to})
	h.status(ids[0], model.StatusNotInHealth)
	h.status(ids[1], model.StatusNotInHealth)
	h.status(ids[2], model.StatusAdded)
}

func TestAddedSleepCountsWhereNoneWasRecorded(t *testing.T) {
	h := newHarness(t)
	// at is so many hours after an evening, 14 hours ago.
	at := func(hours float64) time.Time { return h.now.Add(time.Duration((hours - 14) * float64(time.Hour))) }
	row := func(stage string, from, to float64) model.Sample {
		return model.Sample{Text: stage, Start: at(from), End: at(to)}
	}
	entered := []model.Sample{row("In Bed", 0, 8), row("Asleep", 0, 8), row("Asleep", 10, 11), row("Asleep", 12, 13), row("Asleep", 8.5, 9)}
	var add []model.Entry
	for _, e := range entered {
		add = append(add, slept(e.Text, e.Start, e.End))
	}
	h.queue(add...)
	r := h.run(proof)
	last := ""
	for range entered {
		last = h.next(r, last).ID
	}
	h.next(r, last)
	for _, c := range []struct {
		name                string
		recorded, want, cut []model.Sample
	}{
		{name: "nothing", want: entered},
		{name: "the iPhone's time in bed", recorded: []model.Sample{row("In Bed", 1, 8)}, want: append(slices.Clone(entered), row("In Bed", 1, 8))},
		{name: "the Watch's sleep", recorded: []model.Sample{row("Core", 3, 4), row("Awake", 4, 5), row("Deep", 5, 7), row("Core", 9.5, 10.5), row("Core", 11.5, 13)},
			want: []model.Sample{entered[0], row("Asleep", 0, 3), row("Core", 3, 4), row("Awake", 4, 5), row("Deep", 5, 7), row("Asleep", 7, 8), row("Asleep", 8.5, 9),
				row("Core", 9.5, 10.5), row("Asleep", 10.5, 11), row("Core", 11.5, 13)},
			cut: entered[1:4]},
	} {
		if c.recorded != nil {
			h.apply(r, "sleep", append(slices.Clone(entered), c.recorded...)...)
		}
		var got []model.Sample
		cut, err := h.s.Sleep(context.Background(), h.ago(2*day), h.now, func(_ time.Time, parts []model.Sample) { got = append(got, parts...) })
		h.ok(err)
		if a, b := stretches(got), stretches(c.want); !slices.Equal(a, b) {
			t.Errorf("%s recorded, counted:\n%v, want\n%v", c.name, a, b)
		}
		if a, b := stretches(cut), stretches(c.cut); !slices.Equal(a, b) {
			t.Errorf("%s recorded, cut:\n%v, want\n%v", c.name, a, b)
		}
	}
}

// stretches gives sleep in a form and an order to compare.
func stretches(all []model.Sample) []string {
	var out []string
	for _, s := range all {
		out = append(out, s.Start.UTC().Format("02 15:04")+" to "+s.End.UTC().Format("02 15:04")+" "+s.Text)
	}
	slices.Sort(out)
	return out
}
