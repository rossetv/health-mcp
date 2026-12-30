package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/totals"
)

func sample(kind string, t time.Time, value float64) model.Sample {
	return model.Sample{Kind: kind, Start: t, End: t, Value: value}
}

func feed(samples ...model.Sample) model.ReadFunc {
	return func(add func(model.Sample) error) error {
		for _, s := range samples {
			if err := add(s); err != nil {
				return err
			}
		}
		return nil
	}
}

// export imports weights: the value is how many days before start each was taken,
// or 1000 and how many days after.
func (h *harness) export(date time.Time, daysAgo ...int) {
	h.t.Helper()
	var all []model.Sample
	for _, d := range daysAgo {
		value := float64(d)
		if d < 0 {
			value = 1000 - value
		}
		all = append(all, sample("weight", start.Add(-time.Duration(d)*day), value))
	}
	_, err := h.s.Import(context.Background(), date, feed(all...), nil)
	h.ok(err)
}

func TestAnExportBeforeTheFirstSync(t *testing.T) {
	h := newHarness(t)
	h.export(start.Add(-2*day), 30, 3)
	if got := h.coveredTo("weight"); !got.Equal(start.Add(-2 * day)) {
		t.Fatalf("covered to %v", got)
	}
	r := h.run(proof)
	if n := h.hours(r, "weight"); n != 48+42 {
		t.Errorf("the first sync asks %v hours, want back to the export and what may have come late to it", n)
	}
	h.apply(r, "weight", at(start.Add(-3*day), 33))
	h.holds([]float64{30, 33})
}

func TestAnExportOlderThanTheFirstSyncKeepsWhatItRead(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(start.Add(-2*day), 100))
	h.export(start.Add(-time.Hour), 30, 4, 2, 1)
	h.holds([]float64{30, 4, 100})
	if got := h.coveredTo("weight"); !got.Equal(start) {
		t.Errorf("covered to %v", got)
	}
}

// The first sync brought the last three days only; the export is older still.
func TestAnExportOlderThanTheFirstSyncsReachHasTheHoleReadAgain(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(start.Add(-day), 100))
	h.export(start.Add(-10*day), 30, 12)
	h.holds([]float64{30, 12, 100})
	if got := h.coveredTo("weight"); !got.Equal(start.Add(-10 * day)) {
		t.Fatalf("covered to %v, want the export's date", got)
	}
	r := h.run(proof)
	h.apply(r, "weight", at(start.Add(-12*day), 12), at(start.Add(-8*day), 8), at(start.Add(-day), 100))
	h.holds([]float64{30, 12, 8, 100})
}

func TestALaterExportClosesAHoleAndAGap(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(start.Add(-day), 100))
	h.export(start.Add(-10*day), 30, 12)
	h.pass(40 * day)
	h.export(start.Add(35*day), 30, 12, 8, -20)
	h.holds([]float64{30, 12, 8, 1020})
	if got := h.coveredTo("weight"); !got.Equal(start.Add(35 * day)) {
		t.Errorf("covered to %v", got)
	}
}

// A run asked for its days before the export moved what is covered back.
func TestASyncDuringTheSwapDoesNotSkipTheHole(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(start.Add(-day), 100))
	h.pass(time.Hour)
	r := h.run(proof)
	h.export(start.Add(-10*day), 30)
	h.apply(r, "weight", at(start.Add(-time.Hour), 101))
	h.holds([]float64{30, 101})
	if got := h.coveredTo("weight"); !got.Equal(start.Add(-10 * day)) {
		t.Errorf("covered to %v: the days after the export would never be read", got)
	}
}

func TestSyncsGoOnWhileAnExportIsRead(t *testing.T) {
	h := newHarness(t)
	_, err := h.s.Import(context.Background(), start.Add(-time.Hour), func(add func(model.Sample) error) error {
		h.sync("weight", at(start.Add(-2*time.Hour), 100))
		return add(sample("weight", start.Add(-30*day), 30))
	}, nil)
	h.ok(err)
	h.holds([]float64{30, 100})
}

func TestAnExportThatFailsOrHoldsNothingLeavesTheCopy(t *testing.T) {
	h := newHarness(t)
	h.export(start, 30)
	broken := errors.New("broken")
	_, err := h.s.Import(context.Background(), start, func(add func(model.Sample) error) error {
		h.ok(add(sample("weight", start.Add(-day), 1)))
		return broken
	}, nil)
	if !errors.Is(err, broken) {
		t.Fatalf("got %v", err)
	}
	if _, err := h.s.Import(context.Background(), start, feed(), nil); err == nil {
		t.Error("an export with nothing in it was taken")
	}
	h.holds([]float64{30})
	h.export(start, 3)
	h.holds([]float64{3})
}

func TestAnExportsHourlyKindsAreWorkedOutDayByDay(t *testing.T) {
	h := newHarness(t)
	midnight := start.Truncate(day)
	over := model.Sample{Kind: "steps", Start: midnight.Add(-time.Hour), End: midnight.Add(time.Hour), Value: 1000}
	calls := map[time.Time]int{}
	// Stands for the real one: one total an hour for each reading that touches the window.
	hourly := func(readings []model.Sample, from, to time.Time, _ map[string]model.Device) []model.Sample {
		calls[from] = len(readings)
		var out []model.Sample
		for hour := from; hour.Before(to); hour = hour.Add(time.Hour) {
			for _, r := range readings {
				if r.Start.Before(hour.Add(time.Hour)) && r.End.After(hour) {
					out = append(out, model.Sample{Kind: r.Kind, Start: hour, End: hour.Add(time.Hour), Value: r.Value / 2})
				}
			}
		}
		return out
	}
	n, err := h.s.Import(context.Background(), start, feed(over, sample("weight", midnight, 70)), hourly)
	h.ok(err)
	if n != 2 || len(calls) != 2 || calls[midnight] != 1 {
		t.Errorf("%d readings, windows %v", n, calls)
	}
	if got := h.values("steps"); !slices.Equal(got, []float64{500, 500}) {
		t.Errorf("steps %v", got)
	}
	if got := h.values("weight"); !slices.Equal(got, []float64{70}) {
		t.Errorf("weights %v", got)
	}
}

// The export is made on day 10 and uploaded more than a month later. The sync
// after it closed a gap that began before it.
func TestAnOldExportKeepsWhatLaterSyncsBrought(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(h.ago(time.Hour), 60))
	h.sync("steps", at(h.ago(time.Hour), 7))
	made := start.Add(10*day + 2*time.Hour + 23*time.Minute)
	hour := made.Truncate(time.Hour)

	// Each sync sends all that Health holds; the copy takes what its stretch covers.
	weights := []model.Sample{at(start.Add(-5*day), 62), at(start.Add(-time.Hour), 60),
		at(made.Add(-8*day), 72), // reached Health late
		at(made.Add(-time.Hour), 77), at(made.Add(2*time.Hour), 78)}
	h.pass(11 * day)
	for range 9 {
		r := h.run(proof)
		h.apply(r, "weight", weights...)
		h.apply(r, "steps", at(hour, 1000))
		h.end(r, proof)
		h.pass(5 * day)
	}
	// A run more than a month after the first one past the export.
	h.run(proof)

	_, err := h.s.Import(context.Background(), made, feed(
		sample("weight", start.Add(-30*day), 50),
		sample("weight", start.Add(-5*day), 62),
		sample("weight", start.Add(-time.Hour), 60),
		sample("steps", start.Add(-20*day), 5),
		sample("steps", hour, 380),
	), func(readings []model.Sample, _, _ time.Time, _ map[string]model.Device) []model.Sample {
		return readings
	})
	h.ok(err)

	h.holds([]float64{50, 62, 60, 72, 77, 78})
	if got := h.values("steps"); !slices.Equal(got, []float64{5, 1000}) {
		t.Errorf("steps %v", got)
	}
}

func TestARunThatBroughtNothingDoesNotHoldBackAnExport(t *testing.T) {
	h := newHarness(t)
	h.sync("weight", at(h.ago(time.Hour), 100))
	h.pass(10 * day)
	h.run(proof) // and the phone locks before it sends a reading
	h.export(start.Add(9*day), -5)
	h.holds([]float64{1005})
}

// held gives all the copy holds of the kinds these tests export.
func (h *harness) held() map[string][]model.Sample {
	h.t.Helper()
	out := map[string][]model.Sample{}
	for _, kind := range []string{"cycling_distance", "waist", "sleep", "weight"} {
		all, err := h.s.Samples(context.Background(), kind, time.Unix(0, 0), h.now.Add(1000*day), -1)
		h.ok(err)
		if len(all) == 0 {
			h.t.Fatalf("the copy holds no %s", kind)
		}
		out[kind] = all
	}
	return out
}

// perHour stands for the real totals, for readings that are one hour's each.
func perHour(readings []model.Sample, _, _ time.Time, _ map[string]model.Device) []model.Sample {
	return readings
}

// twoExports gives the export of the morning and the one ten days later, which
// also holds what reached Health late: readings from before the first was made.
func twoExports() (madeA, madeB time.Time, a, b model.ReadFunc) {
	madeA = start.Add(23 * time.Minute)
	madeB = madeA.Add(10 * day)
	night := func(t time.Time, stage string) model.Sample {
		return model.Sample{Kind: "sleep", Start: t, End: t.Add(time.Hour), Text: stage}
	}
	a = feed(sample("cycling_distance", start, 380), sample("waist", start.Add(-9*day), 90),
		night(start.Add(-10*time.Hour), "Core"), sample("weight", start.Add(-9*day), 70))
	b = feed(sample("cycling_distance", start, 1000), sample("waist", start.Add(-9*day), 90), sample("waist", start.Add(-day), 89),
		night(start.Add(-10*time.Hour), "Core"), night(start.Add(-9*time.Hour), "Deep"),
		sample("weight", start.Add(-9*day), 70), sample("weight", start.Add(-8*day), 71))
	return madeA, madeB, a, b
}

func TestAnExportOlderThanTheOneHeldChangesNothingAndSaysSo(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	madeA, madeB, a, b := twoExports()
	h.sync("weight", at(h.ago(time.Hour), 72))
	h.pass(11 * day)
	_, err := h.s.Import(ctx, madeA, a, perHour)
	h.ok(err)
	_, err = h.s.Import(ctx, madeB, b, perHour)
	h.ok(err)
	h.sync("weight", at(h.ago(time.Hour), 73))
	before, covered := h.held(), h.coveredTo("weight")

	n, err := h.s.Import(ctx, madeA, a, perHour)
	if n != 0 || !errors.Is(err, ErrOlderExport) {
		t.Errorf("%d readings and error %v", n, err)
	}
	for kind, all := range h.held() {
		if !reflect.DeepEqual(all, before[kind]) {
			t.Errorf("%s: %+v, was %+v", kind, all, before[kind])
		}
	}
	if got := h.coveredTo("weight"); !got.Equal(covered) {
		t.Errorf("covered to %v, was %v", got, covered)
	}
}

func TestTheSameExportTwiceIsTheSameAsOnce(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	_, madeB, _, b := twoExports()
	h.pass(11 * day)
	_, err := h.s.Import(ctx, madeB, b, perHour)
	h.ok(err)
	h.sync("weight", at(h.ago(time.Hour), 73))
	before := h.held()
	n, err := h.s.Import(ctx, madeB, b, perHour)
	h.ok(err)
	if n != 7 {
		t.Errorf("%d readings", n)
	}
	for kind, all := range h.held() {
		if !reflect.DeepEqual(all, before[kind]) {
			t.Errorf("%s: %+v, was %+v", kind, all, before[kind])
		}
	}
}

// So it is where a newer export broke off half way, or a kind is new to the table.
func TestAnOlderExportFillsOnlyTheKindsNoNewerOneHas(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	madeA, madeB, a, b := twoExports()
	h.pass(11 * day)
	_, err := h.s.Import(ctx, madeB, b, perHour)
	h.ok(err)
	before := h.held()
	h.ok(h.s.write(ctx, func(tx *sql.Tx) error {
		return exec(ctx, tx, `DELETE FROM coverage WHERE kind = 'waist'; DELETE FROM samples WHERE kind = 'waist'`)
	}))

	if _, err := h.s.Import(ctx, madeA, feed(sample("weight", start, 70)), perHour); !errors.Is(err, ErrOlderExport) {
		t.Errorf("an older export without the kind: %v", err)
	}
	n, err := h.s.Import(ctx, madeA, a, perHour)
	h.ok(err)
	if n != 1 {
		t.Errorf("%d readings said to be taken, want the one waist", n)
	}
	if got := h.values("waist"); !slices.Equal(got, []float64{90}) {
		t.Errorf("waist %v", got)
	}
	for kind, all := range h.held() {
		if kind != "waist" && !reflect.DeepEqual(all, before[kind]) {
			t.Errorf("%s: %+v, was %+v", kind, all, before[kind])
		}
	}
}

// What a sync and an export bring of the same time has to fit together to the hour.
func TestHoursFromASyncAndAnExportJoinWithoutLossOrRepeat(t *testing.T) {
	for name, offset := range map[string]time.Duration{
		"a whole hour off": time.Hour, "half an hour off": 5*time.Hour + 30*time.Minute, "half an hour off, west": -3*time.Hour - 30*time.Minute,
	} {
		zone := time.FixedZone("", int(offset.Seconds()))
		// What Health holds: steps in every half hour, and the last ones of a day of UTC with none after them.
		health := []model.Sample{{Kind: "steps", Start: start.Add(-20*day - 20*time.Minute + 12*time.Hour), Value: 5}}
		for t := start.Add(-10 * day); t.Before(start.Add(2 * day)); t = t.Add(30 * time.Minute) {
			health = append(health, model.Sample{Kind: "steps", Start: t.Add(10 * time.Minute), Value: float64(100 + len(health))})
		}
		for i := range health {
			health[i].End = health[i].Start.Add(10 * time.Minute)
		}
		// hours are Health's own, up to a time.
		hours := func(until time.Time) []model.Sample {
			var out []model.Sample
			for _, r := range health {
				if r.End.After(until) {
					break
				}
				local := r.Start.In(zone)
				hour := time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), 0, 0, 0, zone).UTC()
				if n := len(out); n > 0 && out[n-1].Start.Equal(hour) {
					out[n-1].Value += r.Value
					continue
				}
				out = append(out, model.Sample{Kind: "steps", Start: hour, End: hour.Add(time.Hour), Value: r.Value})
			}
			return out
		}
		export := func(h *harness, made time.Time) {
			h.t.Helper()
			_, err := h.s.Import(context.Background(), made, func(add func(model.Sample) error) error {
				for _, r := range health {
					if !r.End.After(made) {
						h.ok(add(r))
					}
				}
				return nil
			}, totals.Hourly)
			h.ok(err)
		}
		for order, bring := range map[string]func(h *harness){
			"the export first": func(h *harness) {
				export(h, start.Add(-time.Hour))
				h.sync("steps", hours(h.now)...)
			},
			"the sync first": func(h *harness) {
				h.sync("steps", hours(h.now)...)
				export(h, start.Add(-time.Hour))
			},
			"an export between syncs": func(h *harness) {
				h.sync("steps", hours(h.now)...)
				h.pass(day)
				export(h, h.ago(time.Hour))
				h.sync("steps", hours(h.now)...)
				h.pass(7 * time.Hour)
				h.sync("steps", hours(h.now)...)
			},
		} {
			t.Run(name+", "+order, func(t *testing.T) {
				h := newHarness(t)
				h.s.SetZone(zone)
				bring(h)
				got, err := h.s.Samples(context.Background(), "steps", time.Unix(0, 0), h.now, -1)
				h.ok(err)
				want := hours(h.now)
				if len(got) != len(want) {
					t.Errorf("%d hours, want %d", len(got), len(want))
				}
				for i := range min(len(got), len(want)) {
					if !reflect.DeepEqual(got[i], want[i]) {
						t.Fatalf("hour %d is %+v, Health held %+v", i, got[i], want[i])
					}
				}
			})
		}
	}
}

// The Watch comes back to the iPhone once the export is made, a catch-up window
// that ends before the export's date brings what it held, and then the export is sent.
func TestAnExportSentAfterACatchUpLosesNoReadingThatCameLate(t *testing.T) {
	h := newPhone(t)
	h.says("heart_rate")
	have := steps()
	have["heart_rate"] = every(time.Hour, start.Add(-3*day), start)
	h.phone(have)
	h.pass(2 * day)
	made := h.now
	var exported []model.Sample
	for _, r := range have["heart_rate"] {
		exported = append(exported, sample("heart_rate", r.Start, r.Value))
	}
	have["heart_rate"] = append(have["heart_rate"], every(time.Hour, start, made)...)
	h.pass(day)
	h.phone(have)
	if got := h.coveredTo("heart_rate"); !got.Before(made) {
		t.Fatalf("covered to %v, not short of the export", got)
	}
	_, err := h.s.Import(context.Background(), made, feed(exported...), nil)
	h.ok(err)
	// The look back a day later brings what no window had reached yet.
	h.pass(day)
	h.phone(have)
	if got, want := len(h.values("heart_rate")), len(have["heart_rate"]); got != want {
		t.Errorf("the copy holds %d readings, Health %d", got, want)
	}
}

func TestOldRunsGoAndAnExportFromBeforeThemIsRefused(t *testing.T) {
	h := newPhone(t)
	h.says("weight")
	made := h.ago(time.Hour)
	h.sync("weight", at(h.ago(2*time.Hour), 80))
	h.pass(time.Hour)
	h.sync("weight", at(h.ago(time.Hour), 81))
	// As if there had been all but one of the runs that are kept.
	_, err := h.s.db.ExecContext(context.Background(), `UPDATE sqlite_sequence SET seq = ? WHERE name = 'runs'`, keepRuns)
	h.ok(err)
	h.run("")
	var runs, reads int
	h.ok(h.s.db.QueryRowContext(context.Background(), `SELECT (SELECT count(*) FROM runs), (SELECT count(*) FROM run_kinds)`).Scan(&runs, &reads))
	if runs != 2 || reads != 2 {
		t.Errorf("%d runs and %d reads are kept, want all but the first", runs, reads)
	}
	before := h.values("weight")
	if _, err = h.s.Import(context.Background(), made, feed(sample("weight", start.Add(-30*day), 30)), nil); err == nil || errors.Is(err, ErrOlderExport) {
		t.Errorf("an export from before the oldest run: %v", err)
	}
	h.holds(before)
	h.export(h.now, 30)
	h.holds([]float64{30})
}

// Taken in, it would say that all is known up to that day, and hold off every
// export with a right date until then.
func TestAnExportFromTheFutureIsRefused(t *testing.T) {
	h := newHarness(t)
	h.export(h.ago(day), 30)
	covered := h.coveredTo("weight")
	if _, err := h.s.Import(context.Background(), h.now.Add(2*day), feed(sample("weight", h.ago(20*day), 20)), nil); err == nil {
		t.Error("taken in")
	}
	h.holds([]float64{30})
	if got := h.coveredTo("weight"); !got.Equal(covered) {
		t.Errorf("covered to %v", got)
	}
}

func TestAReadingOverSeveralDaysCountsInEachOfThem(t *testing.T) {
	h := newPhone(t)
	long := model.Sample{Kind: "steps", Start: start.Add(-4 * day), End: start.Add(-day), Value: 72_000}
	_, err := h.s.Import(context.Background(), start, feed(long), totals.Hourly)
	h.ok(err)
	sum := 0.0
	for _, v := range h.values("steps") {
		sum += v
	}
	if math.Abs(sum-long.Value) > 1 {
		t.Errorf("%v steps of %v", sum, long.Value)
	}
}

// It was logged at once, so the export's hour holds it.
func TestAnEntryLoggedJustBeforeAnExportIsNotAddedToItsHourAgain(t *testing.T) {
	for name, c := range map[string]struct {
		before time.Duration
		want   []float64
	}{"a minute before": {time.Minute, []float64{600}}, "a minute after": {-time.Minute, []float64{600, 500}}} {
		t.Run(name, func(t *testing.T) {
			h := newPhone(t)
			when := h.ago(30 * day)
			h.add("steps", 500, when.Add(20*time.Minute))
			r := h.run(proof)
			h.next(r, h.next(r, "").ID)
			_, err := h.s.Import(context.Background(), h.now.Add(c.before), feed(sample("steps", when, 600)), perHour)
			h.ok(err)
			if got := h.values("steps"); !slices.Equal(got, c.want) {
				t.Errorf("steps %v, want %v", got, c.want)
			}
		})
	}
}

// A first export brings years of a Watch, and a later one replaces them: what
// SQLite gathers for such a statement is held in memory that nothing limits.
func TestPuttingAKindsWholeHistoryInPlaceHoldsNoneOfItInMemory(t *testing.T) {
	h := newPhone(t)
	detach, err := h.s.attachWork(context.Background())
	h.ok(err)
	defer func() { h.ok(detach()) }()
	for _, q := range []string{deleteStretch, moveImported("work.samples"), moveImported("work.hours")} {
		rows, err := h.s.db.QueryContext(context.Background(), "EXPLAIN "+q, "heart_rate", 0, 1)
		h.ok(err)
		steps := 0
		for rows.Next() {
			var addr, p1, p2, p3 int
			var op string
			var p4, p5, comment any
			h.ok(rows.Scan(&addr, &op, &p1, &p2, &p3, &p4, &p5, &comment))
			steps++
			switch {
			case op == "SorterOpen", op == "OpenEphemeral", op == "RowSetAdd":
				t.Errorf("%s collects rows first (%s)", q, op)
			// A constraint that only ends the statement (2) has every page it changes
			// kept to undo it by, in memory too.
			case op == "HaltIfNull" && p2 == 2:
				t.Errorf("%s keeps what it changes, to undo it by", q)
			}
		}
		h.ok(errors.Join(rows.Err(), rows.Close()))
		if steps == 0 {
			t.Errorf("%s has no plan", q)
		}
	}
}

func TestAnImportLeavesNoFreeSpaceInTheDatabase(t *testing.T) {
	h := newPhone(t)
	var readings []model.Sample
	for i := range 3000 {
		readings = append(readings, sample("steps", start.Add(-time.Duration(i)*time.Hour), 1))
	}
	_, err := h.s.Import(context.Background(), start, feed(readings...), perHour)
	h.ok(err)
	var free, all int
	h.ok(h.s.db.QueryRowContext(context.Background(), `SELECT freelist_count, page_count FROM pragma_freelist_count, pragma_page_count`).Scan(&free, &all))
	if all < 50 || free > all/20 {
		t.Errorf("%d of the database's %d pages are free", free, all)
	}
	if _, err := os.Stat(h.s.work); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the working tables are still there: %v", err)
	}
}

func TestWhatACrashLeavesOfAnImportGoesAtTheNextStart(t *testing.T) {
	h := newPhone(t)
	_, err := h.s.attachWork(context.Background())
	h.ok(err)
	h.reopen()
	if _, err := os.Stat(h.s.work); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the working tables are still there: %v", err)
	}
	h.export(start, 3)
	h.holds([]float64{3})
}
