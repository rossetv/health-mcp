package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/totals"
)

func TestDailySumsOrAveragesByTheDayOfTheZone(t *testing.T) {
	h := newHarness(t)
	// Half past eleven at night in UTC is the next day an hour to the east.
	late := time.Date(2026, 3, 8, 23, 30, 0, 0, time.UTC)
	_, err := h.s.Import(context.Background(), start, feed(
		sample("water", late.Add(-time.Hour), 100), sample("water", late, 200), sample("water", late.Add(time.Hour), 300),
		sample("weight", late, 70), sample("weight", late.Add(time.Hour), 72),
	), nil)
	h.ok(err)
	east := time.FixedZone("east", 3600)
	water, err := h.s.Daily(context.Background(), "water", start.Add(-5*day), start, "day", east)
	h.ok(err)
	if len(water) != 2 || water[0].Value != 100 || water[1] != (Bucket{Start: time.Date(2026, 3, 9, 0, 0, 0, 0, east), Value: 500, Min: 200, Max: 300, Count: 2}) {
		t.Errorf("water %+v", water)
	}
	// 9 March 2026 is a Monday.
	weight, err := h.s.Daily(context.Background(), "weight", start.Add(-5*day), start, "week", east)
	h.ok(err)
	if len(weight) != 1 || weight[0].Value != 71 || !weight[0].Start.Equal(time.Date(2026, 3, 9, 0, 0, 0, 0, east)) {
		t.Errorf("weight %+v", weight)
	}
}

func TestOnlyTheOwnerCanReadTheDatabase(t *testing.T) {
	h := newHarness(t)
	info, err := os.Stat(filepath.Join(h.dir, "health.db"))
	h.ok(err)
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
}

func TestABloodTestSavedTwiceIsOne(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	value, low := 88.0, 30.0
	test := model.BloodTest{Date: "2026-03-01", Lab: "Example Lab", Results: []model.Result{
		{Name: "Ferritin", LOINC: "2276-4", Value: &value, Unit: "ng/mL", Low: &low},
		{Name: "Nitrite", Text: "Negative"},
	}}
	saved, existed, err := h.s.SaveBloodTest(ctx, test)
	h.ok(err)
	test.Results[0], test.Results[1] = test.Results[1], test.Results[0]
	again, existedAgain, err := h.s.SaveBloodTest(ctx, test)
	h.ok(err)
	if existed || !existedAgain || again.ID != saved.ID {
		t.Fatalf("saved %v %s, again %v %s", existed, saved.ID, existedAgain, again.ID)
	}
	all, err := h.s.BloodTests(ctx)
	h.ok(err)
	if len(all) != 1 || *all[0].Results[0].Value != 88 || *all[0].Results[0].Low != 30 || all[0].Results[0].High != nil || all[0].Results[1].Text != "Negative" {
		t.Errorf("kept %+v", all)
	}
	higher := 89.0
	test.Results[1].Value = &higher
	other, existed, err := h.s.SaveBloodTest(ctx, test)
	h.ok(err)
	if existed || other.ID == saved.ID {
		t.Error("another test of the same date taken for the first")
	}
}

func TestALinkEndsAfterAnHourAndWithACorrectionOrRemoval(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	saved, _, err := h.s.SaveBloodTest(ctx, model.BloodTest{Date: "2026-03-01", Results: []model.Result{{Name: "Ferritin", Text: "880"}}})
	h.ok(err)
	link := func() string {
		t.Helper()
		token, _, err := h.s.NewLink(ctx, saved.ID)
		h.ok(err)
		if len(token) != 43 {
			t.Fatalf("token of %d characters", len(token))
		}
		return token
	}
	opens := func(token string, want bool) {
		t.Helper()
		got, err := h.s.Link(ctx, token)
		if want && (err != nil || got.ID != saved.ID) || !want && !errors.Is(err, model.ErrNotFound) {
			t.Errorf("opens: want %v, got %v %v", want, got.ID, err)
		}
	}
	token := link()
	h.pass(59 * time.Minute)
	opens(token, true)
	h.pass(2 * time.Minute)
	opens(token, false)
	opens("unknown", false)

	token = link()
	saved.Results[0].Text = "88"
	corrected, err := h.s.ReplaceBloodTest(ctx, saved)
	h.ok(err)
	opens(token, false)
	if got, err := h.s.BloodTest(ctx, saved.ID); err != nil || got.Revision != 2 || corrected.Revision != 2 || got.Results[0].Text != "88" {
		t.Errorf("after the correction %+v %v", got, err)
	}
	token = link()
	h.ok(h.s.RemoveBloodTest(ctx, saved.ID))
	opens(token, false)
	if err := h.s.RemoveBloodTest(ctx, saved.ID); !errors.Is(err, model.ErrNotFound) {
		t.Errorf("removed twice: %v", err)
	}
}

// The answers over a span are made of readings that are never held together.
// What follows made them of all of them at once, and must give the same.

func allAtOnce(h *harness, kind string, from, to time.Time, by string, zone *time.Location) []Bucket {
	h.t.Helper()
	all, err := h.s.Samples(context.Background(), kind, from, to, -1)
	h.ok(err)
	k, _ := kinds.ByName(kind)
	startOf := map[string]func(time.Time) time.Time{
		"hour": totals.HourOf,
		"day":  func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, zone) },
		"week": func(t time.Time) time.Time {
			return time.Date(t.Year(), t.Month(), t.Day()-(int(t.Weekday())+6)%7, 0, 0, 0, 0, zone)
		},
		"month": func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, zone) },
	}[by]
	var out []Bucket
	for _, sample := range all {
		start := startOf(sample.Start.In(zone))
		if len(out) == 0 || !out[len(out)-1].Start.Equal(start) {
			out = append(out, Bucket{Start: start, Min: sample.Value, Max: sample.Value})
		}
		b := &out[len(out)-1]
		b.Value += sample.Value
		b.Min, b.Max = min(b.Min, sample.Value), max(b.Max, sample.Value)
		b.Count++
	}
	if !k.Total {
		for i := range out {
			out[i].Value /= float64(out[i].Count)
		}
	}
	return out
}

func sleepAllAtOnce(h *harness, from, to time.Time) (sleep, cut []model.Sample) {
	h.t.Helper()
	rows, err := h.s.Samples(context.Background(), "sleep", from, to, -1)
	h.ok(err)
	var entries []entry
	h.ok(h.s.write(context.Background(), func(tx *sql.Tx) (err error) {
		entries, err = queryEntries(context.Background(), tx, `WHERE kind = 'sleep' AND handed != 0`)
		return err
	}))
	ours := make([]bool, len(rows))
	for _, e := range entries {
		for i, row := range rows {
			if !ours[i] && same(row, e.readings()[0]) {
				ours[i] = true
				break
			}
		}
	}
	for i, row := range rows {
		parts, whole := []model.Sample{row}, true
		for j, other := range rows {
			if !ours[i] || ours[j] || row.Text == inBed || other.Text == inBed || !other.Start.Before(row.End) || !row.Start.Before(other.End) {
				continue
			}
			whole = false
			var rest []model.Sample
			for _, part := range parts {
				before, after := part, part
				before.End, after.Start = earlier(part.End, other.Start), later(part.Start, other.End)
				for _, left := range []model.Sample{before, after} {
					if left.Start.Before(left.End) {
						rest = append(rest, left)
					}
				}
			}
			parts = rest
		}
		sleep = append(sleep, parts...)
		if !whole {
			cut = append(cut, row)
		}
	}
	return sleep, cut
}

func TestAnAnswerMadeAPieceAtATimeIsTheOneMadeOfAllAtOnce(t *testing.T) {
	ctx := context.Background()
	zone, err := time.LoadLocation("Europe/Dublin")
	if err != nil {
		t.Fatal(err)
	}
	stages := []string{"Core", "Deep", "REM", "Awake", "Asleep", inBed}
	for seed := range uint64(12) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			h := newHarness(t)
			random := rand.New(rand.NewPCG(seed, 1))
			h.s.piece = 1 + random.IntN(5)
			// The clocks go forward in these days. Times on a coarse grid often fall together.
			first := time.Date(2026, 3, 26, 0, 0, 0, 0, time.UTC)
			at := func() time.Time {
				return first.Add(time.Duration(random.IntN(6*48)) * 30 * time.Minute)
			}
			h.ok(h.s.write(ctx, func(tx *sql.Tx) error {
				for range 150 {
					for _, kind := range []string{"heart_rate", "water"} {
						when := at()
						if err := insertSample(ctx, tx, model.Sample{Kind: kind, Start: when, End: when, Value: random.Float64() * 100}); err != nil {
							return err
						}
					}
				}
				var nights []model.Sample
				for range 80 {
					from := at()
					night := model.Sample{Kind: "sleep", Start: from, End: from.Add(time.Duration(random.IntN(20)) * time.Hour / 2),
						Text: stages[random.IntN(len(stages))], Source: []string{"Watch", "iPhone", "health-mcp"}[random.IntN(3)]}
					nights = append(nights, night)
					if err := insertSample(ctx, tx, night); err != nil {
						return err
					}
				}
				// Two apps can hold the same stretch, and then two entries claim one each.
				for _, night := range nights[:8] {
					night.Source = "another"
					if err := insertSample(ctx, tx, night); err != nil {
						return err
					}
				}
				for i := range 25 {
					of := nights[random.IntN(16)]
					e := model.Entry{ID: fmt.Sprint(i), Kind: "sleep", At: of.Start.Add(time.Second), End: of.End, Stage: of.Text, Made: first}
					if err := insertEntry(ctx, tx, e, false); err != nil {
						return err
					}
				}
				return exec(ctx, tx, `UPDATE entries SET handed = made`)
			}))

			for range 6 {
				from, to := at(), at()
				if to.Before(from) {
					from, to = to, from
				}
				for _, kind := range []string{"heart_rate", "water"} {
					for _, by := range []string{"hour", "day", "week", "month"} {
						got, err := h.s.Daily(ctx, kind, from, to, by, zone)
						h.ok(err)
						if want := allAtOnce(h, kind, from, to, by, zone); !reflect.DeepEqual(got, want) {
							t.Fatalf("%s by %s from %v to %v: %+v, want %+v", kind, by, from, to, got, want)
						}
					}
					all, err := h.s.Samples(ctx, kind, from, to, -1)
					h.ok(err)
					newest, count, err := h.s.Newest(ctx, kind, from, to, 7)
					h.ok(err)
					if count != len(all) || !slices.Equal(newest, all[max(0, len(all)-7):]) {
						t.Fatalf("the newest of %s from %v to %v: %d %+v", kind, from, to, count, newest)
					}
				}

				wantSleep, wantCut := sleepAllAtOnce(h, from, to)
				var sleep []model.Sample
				nightly := totals.NewNightly(zone)
				cut, err := h.s.Sleep(ctx, from, to, func(began time.Time, parts []model.Sample) {
					nightly.Passed(began)
					for _, part := range parts {
						nightly.Add(part)
					}
					sleep = append(sleep, parts...)
				})
				h.ok(err)
				if !slices.Equal(sleep, wantSleep) || !slices.Equal(cut, wantCut) {
					t.Fatalf("sleep from %v to %v: %v cut %v, want %v cut %v", from, to, sleep, cut, wantSleep, wantCut)
				}
				if got, want := nightly.Nights(), totals.Nights(wantSleep, zone); !reflect.DeepEqual(got, want) {
					t.Fatalf("nights from %v to %v: %+v, want %+v", from, to, got, want)
				}

				during := at()
				since := during.Add(-24 * time.Hour)
				end := during.Add(3 * time.Hour)
				held, err := h.s.Samples(ctx, "sleep", since, end, -1)
				h.ok(err)
				var low, high time.Time
				for _, s := range held {
					if s.Text == inBed || !during.Before(s.End) {
						continue
					}
					if low.IsZero() {
						low = s.Start
					}
					high = later(high, s.End)
				}
				gotLow, gotHigh, err := h.s.Slept(ctx, since, during, end)
				h.ok(err)
				if !gotLow.Equal(low) || !gotHigh.Equal(high) {
					t.Fatalf("slept from %v: %v to %v, want %v to %v", during, gotLow, gotHigh, low, high)
				}
			}
		})
	}
}

// Ten years of a Watch are some hundred thousand stretches of sleep.
func TestSleepIsHandedOnWithoutBeingHeld(t *testing.T) {
	// Not beside another test, which would be measured with it.
	s, err := Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	const stretches = 20_000
	if err := s.write(context.Background(), func(tx *sql.Tx) error {
		for i := range stretches {
			at := start.Add(time.Duration(i) * time.Minute)
			if err := insertSample(context.Background(), tx, model.Sample{Kind: "sleep", Start: at, End: at.Add(time.Minute), Text: "Core", Source: "Watch"}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	live := func() int {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int(m.HeapAlloc)
	}
	before, seen, held := live(), 0, 0
	if _, err := s.Sleep(context.Background(), start, start.Add(stretches*time.Minute), func(time.Time, []model.Sample) {
		if seen++; seen == stretches {
			held = live() - before
		}
	}); err != nil {
		t.Fatal(err)
	}
	if seen != stretches || held > 1<<20 {
		t.Errorf("%d stretches seen, with %d bytes held at the last", seen, held)
	}
}

func TestADayWithNoMidnightIsCalledByItsOwnDate(t *testing.T) {
	zone, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	noon := time.Date(2025, 9, 7, 12, 0, 0, 0, zone) // that day begins at 01:00
	_, err = h.s.Import(context.Background(), start, feed(
		sample("water", noon.AddDate(0, 0, -1), 100), sample("water", noon, 200), sample("water", noon.AddDate(0, 0, 1), 300)), nil)
	h.ok(err)
	water, err := h.s.Daily(context.Background(), "water", noon.AddDate(0, 0, -5), noon.AddDate(0, 0, 5), "day", zone)
	h.ok(err)
	var days []string
	for _, b := range water {
		days = append(days, b.Start.Format(time.DateOnly))
	}
	if want := []string{"2025-09-06", "2025-09-07", "2025-09-08"}; !slices.Equal(days, want) {
		t.Errorf("days %v, want %v", days, want)
	}
}
