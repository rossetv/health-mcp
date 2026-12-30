package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/totals"
)

// hourSums is what a phone in zone gives for a window where one kilocalorie is
// burned each minute: the sums of the hours of its own clock, over whole days.
func (h *harness) hourSums(w Window, zone *time.Location) (sums []model.Sample) {
	dayOf := func(t time.Time) time.Time {
		t = t.In(zone)
		return totals.DayStart(t.Year(), t.Month(), t.Day(), zone)
	}
	for hour := dayOf(w.From); hour.Before(dayOf(w.To)) && hour.Before(h.now); hour = hour.Add(time.Hour) {
		sum := at(hour, min(h.now.Sub(hour), time.Hour).Minutes())
		sum.End, sum.Source = hour.Add(time.Hour), "Watch"
		sums = append(sums, sum)
	}
	return sums
}

// energySync is a whole run of a phone in zone that wears a Watch.
func (h *harness) energySync(zone *time.Location) {
	h.t.Helper()
	ctx := context.Background()
	stamp := h.ago(time.Minute).In(zone).Format(time.RFC3339)
	r := h.run(stamp)
	worn := model.Sample{Kind: "steps", Source: "Watch", Start: h.ago(time.Hour).In(zone), End: h.ago(time.Hour).In(zone), Value: 100}
	_, err := h.s.Sources(ctx, []model.Sample{worn})
	h.ok(err)
	h.apply(r, "steps", worn)
	if w, asked := r.Ask["active_energy"]; asked {
		sums, both := h.hourSums(w, zone), h.hourSums(w, zone)
		// An iPhone counted the same: in the sum of all sources it is added to the Watch.
		for i := range both {
			both[i].Value *= 2
		}
		h.ok(h.s.ApplySums(ctx, r.ID, "active_energy", both, [][]model.Sample{sums}))
	}
	h.end(r, stamp)
}

// Each minute since the copy began is to be in it once.
func (h *harness) everyMinuteOnce(when string) {
	h.t.Helper()
	rows, err := h.s.Samples(context.Background(), "active_energy", time.Unix(0, 0), h.now.Add(day), -1)
	h.ok(err)
	if len(rows) == 0 {
		h.t.Fatalf("%s: the copy holds no energy", when)
	}
	total := 0.0
	for i, r := range rows {
		total += r.Value
		if i > 0 && !r.Start.Equal(rows[i-1].Start.Add(time.Hour)) {
			h.t.Errorf("%s: the hour at %v follows the one at %v", when, r.Start.UTC(), rows[i-1].Start.UTC())
		}
	}
	if want := h.now.Sub(rows[0].Start).Minutes(); math.Abs(total-want) > 1e-6 {
		h.t.Errorf("%s: %v kcal since %v, want %v", when, total, rows[0].Start.UTC(), want)
	}
}

func TestNoEnergyIsLostOrCountedTwiceWhereThePhoneMovesByPartOfAnHour(t *testing.T) {
	h := newHarness(t)
	h.now = start.Add(40 * time.Minute)
	eucla := time.FixedZone("", 8*3600+45*60)
	for i, zone := range []*time.Location{time.UTC, time.UTC, time.UTC, eucla, eucla, time.UTC, time.FixedZone("", -(3*3600 + 30*60))} {
		h.pass(5 * time.Hour)
		h.energySync(zone)
		// The first syncs are still catching up.
		if i > 1 {
			h.everyMinuteOnce(h.now.In(zone).Format("after the sync at 15:04Z07:00"))
		}
	}
}

func TestTheZoneIsHomeWhileTheIPhoneHasItsOffsetAndElseTheIPhones(t *testing.T) {
	t.Parallel()
	london, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, dir: t.TempDir(), now: time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC)}
	h.open()
	t.Cleanup(func() { h.ok(h.s.Close()) })
	h.s.SetZone(london)
	// zone is the name of the zone and the clock it shows at noon UTC.
	is := func(when, name, clock string) {
		t.Helper()
		zone, err := h.s.Zone(context.Background(), london)
		h.ok(err)
		if got := h.now.In(zone).Format("15:04"); zone.String() != name || got != clock {
			t.Errorf("%s: %s at %s, want %s at %s", when, zone, got, name, clock)
		}
	}
	is("before any sync", "Europe/London", "13:00")
	// Read before the clocks went forward, and asked after.
	h.run("2026-03-28T10:00:00+00:00")
	is("at home across summer time", "Europe/London", "13:00")
	h.run("2026-03-30T10:00:00+01:00")
	is("at home in summer", "Europe/London", "13:00")
	// An old reading that the iPhone writes with the offset it has today.
	h.run("2026-03-28T10:00:00+01:00")
	is("at home with an old reading", "Europe/London", "13:00")
	h.run("2026-03-31T10:00:00+09:00")
	is("away", "UTC+09:00", "21:00")
	h.run("")
	h.reopen()
	h.s.SetZone(london)
	is("after a locked phone and a restart", "UTC+09:00", "21:00")
	h.run("2026-03-31T10:00:00-09:30")
	is("behind", "UTC-09:30", "02:30")
	for _, proof := range []string{"2026-03-31T10:00:00+15:00", "2026-03-31T10:00:00-13:00", "yesterday"} {
		h.run(proof)
		is(proof, "Europe/London", "13:00")
	}
}

func TestAnHourAskedForInAHalfHourZoneIsTheHourThatIsKept(t *testing.T) {
	h := newHarness(t)
	kept := start.Add(-2 * time.Hour)
	r := h.run(proof)
	h.apply(r, "steps", at(kept, 100))
	buckets, err := h.s.Daily(context.Background(), "steps", start.Add(-day), start, "hour", time.FixedZone("", 9*3600+30*60))
	h.ok(err)
	if len(buckets) != 1 || !buckets[0].Start.Equal(kept) || buckets[0].Value != 100 {
		t.Errorf("%+v, want 100 steps from %v", buckets, kept)
	}
}

// isAt checks which zone, by name, the time t is dated in.
func (h *harness) isAt(home *time.Location, when string, t time.Time, name string) {
	h.t.Helper()
	zones, err := h.s.Zones(context.Background(), home)
	h.ok(err)
	if got := zones(t).String(); got != name {
		h.t.Errorf("%s: dated in %s, want %s", when, got, name)
	}
}

// prune has the runs so far go, as after more than are kept.
func (h *harness) prune(proof string) {
	h.t.Helper()
	_, err := h.s.db.ExecContext(context.Background(), `UPDATE sqlite_sequence SET seq = seq + ? WHERE name = 'runs'`, keepRuns)
	h.ok(err)
	h.run(proof)
}

func TestNightsAbroadStayDatedThereWhenTheirRunsAreGone(t *testing.T) {
	h := newHarness(t)
	made := h.ago(time.Hour)
	h.sync("weight", at(h.ago(2*time.Hour), 80))
	h.pass(day)
	h.run("2026-03-11T11:00:00+09:00")
	abroad := h.now.Add(time.Hour)
	h.pass(day)
	h.run(proof)
	h.pass(day)
	h.prune(proof)

	h.isAt(time.UTC, "abroad", abroad, "UTC+09:00")
	h.isAt(time.UTC, "home again", h.now.Add(time.Hour), "UTC")
	// What is kept of the places leaves the guard of the runs as it was.
	if _, err := h.s.Import(context.Background(), made, feed(sample("weight", start.Add(-30*day), 30)), nil); err == nil || errors.Is(err, ErrOlderExport) {
		t.Errorf("an export from before the oldest run: %v", err)
	}
}

func TestWhereTheIPhoneWasIsFoundInADatabaseFromBeforeItWasKept(t *testing.T) {
	h := newPhone(t)
	h.ok(h.s.Close())
	h.dir = t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(h.dir, databaseFile))
	h.ok(err)
	// The schema as first released has ten steps.
	_, err = db.ExecContext(context.Background(), strings.Join(schema[:10], "")+`PRAGMA user_version = 10;`)
	h.ok(err)
	abroad := start.Add(-5 * day)
	for i, run := range []struct {
		ago   time.Duration
		proof string
	}{
		{7 * day, "2026-03-03T11:00:00Z"},
		{5 * day, "2026-03-05T11:00:00+09:00"},
		{4 * day, ""},
		{3 * day, "2026-03-07T11:00:00+09:00"},
		{day, "2026-03-09T11:00:00+00:00"},
	} {
		_, err = db.ExecContext(context.Background(), `INSERT INTO runs (id, started, first_proof, promised) VALUES (?, ?, ?, 0)`,
			i, toMicros(start.Add(-run.ago)), run.proof)
		h.ok(err)
	}
	h.ok(db.Close())
	h.open()
	h.prune(proof)

	h.isAt(time.UTC, "before the first run", start.Add(-8*day), "UTC")
	h.isAt(time.UTC, "abroad", abroad.Add(time.Hour), "UTC+09:00")
	h.isAt(time.UTC, "abroad after a locked phone", abroad.Add(2*day), "UTC+09:00")
	h.isAt(time.UTC, "home again", start.Add(-time.Hour), "UTC")
}

func TestOnlyAMoveOrAClockChangeAwayFromHomeChangesWhereADayIsCounted(t *testing.T) {
	london, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	h.s.SetZone(london)
	places := func() (n int) {
		t.Helper()
		h.ok(h.s.db.QueryRowContext(context.Background(), `SELECT count(*) FROM places`).Scan(&n))
		return n
	}
	sync := func(month time.Month, monthDay int, proof string) time.Time {
		h.now = time.Date(2026, month, monthDay, 12, 0, 0, 0, time.UTC)
		h.run(proof)
		return h.now.Add(time.Hour)
	}
	// At home before and after London's clocks go forward.
	winter := sync(3, 20, "2026-03-20T10:00:00+00:00")
	sync(3, 21, "2026-03-21T10:00:00+00:00")
	if n := places(); n != 1 {
		t.Errorf("%d places after two syncs at home", n)
	}
	summer := sync(3, 30, "2026-03-30T10:00:00+01:00")
	h.isAt(london, "home in winter", winter, "Europe/London")
	h.isAt(london, "home in summer", summer, "Europe/London")

	// Abroad through the clock change there.
	before := sync(4, 1, "2026-04-01T10:00:00-05:00")
	after := sync(4, 5, "2026-04-05T10:00:00-04:00")
	h.isAt(london, "abroad before", before, "UTC-05:00")
	h.isAt(london, "abroad after", after, "UTC-04:00")

	// Somewhere that keeps UTC, seen first in London's summer after a winter at home.
	sync(11, 1, "2026-11-01T10:00:00+00:00")
	sync(12, 1, "2026-12-01T10:00:00+00:00")
	h.now = time.Date(2027, 6, 1, 12, 0, 0, 0, time.UTC)
	h.run("2027-06-01T10:00:00+00:00")
	h.isAt(london, "away with the offset of home's winter", h.now.Add(time.Hour), "UTC+00:00")
}
