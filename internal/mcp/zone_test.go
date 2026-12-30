package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/model"
)

var (
	// ahead and behind are where the iPhone goes in these tests, nine hours ahead
	// of home and eight behind it.
	ahead  = time.FixedZone("", 10*3600)
	behind = time.FixedZone("", -7*3600)
)

// readAt is a whole sync of an iPhone in zone, which reads Health where rows has
// readings of kind.
func (h *home) readAt(zone *time.Location, kind string, rows ...model.Sample) {
	h.t.Helper()
	stamp := h.now.Add(-time.Hour).In(zone).Format(time.RFC3339)
	r, err := h.store.StartRun(h.t.Context(), stamp)
	h.ok(err)
	if len(rows) > 0 {
		h.apply(r, kind, rows...)
	}
	h.ok(h.store.EndRun(h.t.Context(), r.ID, stamp))
}

// asleep is a stretch of one stage, from a day of March at an hour UTC.
func asleep(stage string, day, hour, minute int, long time.Duration) model.Sample {
	from := time.Date(2026, 3, day, hour, minute, 0, 0, time.UTC)
	return model.Sample{Kind: "sleep", Start: from, End: from.Add(long), Text: stage, Source: "Watch"}
}

type nightRows struct {
	Nights []struct {
		Date, From, To string
		Asleep         int `json:"asleep_min"`
	}
}

func TestYesterdayIsTheIPhonesDayAndItsTimesAreSaidInItsZone(t *testing.T) {
	h := newHome(t)
	// An hour on each side of the two midnights of yesterday, there.
	at := func(day, hour int) time.Time { return time.Date(2026, 3, day, hour, 0, 0, 0, ahead) }
	h.readAt(ahead, "steps", reading("steps", at(8, 23), 1000), reading("steps", at(9, 0), 1),
		reading("steps", at(9, 23), 2), reading("steps", at(10, 0), 200))

	var out struct {
		Series []series `json:"series"`
	}
	header := h.ask("read_health", map[string]any{"kinds": []string{"steps"}, "from": "2026-03-09", "to": "2026-03-09"}, &out)
	rows := out.Series[0].Rows
	if len(rows) != 1 || rows[0].At != "2026-03-09" || *rows[0].Total != 3 {
		t.Errorf("yesterday is %+v, want the 3 steps of the iPhone's day", rows)
	}
	if !strings.Contains(header, "2026-03-10T22:00+10:00") {
		t.Errorf("above the answer: %s", header)
	}

	var added answered
	h.ask("add_to_health", map[string]any{"entries": list{{"kind": "weight", "value": 82, "unit": "kg", "at": "2026-03-10T08:15"}}}, &added)
	if e, want := h.entries()[0], time.Date(2026, 3, 9, 22, 15, 0, 0, time.UTC); !e.At.Equal(want) {
		t.Errorf("a time without an offset is queued at %v, want %v", e.At, want)
	}
	if len(added.Entries) != 1 || added.Entries[0].At != "2026-03-10T08:15+10:00" {
		t.Errorf("the answer says %+v", added.Entries)
	}
}

func TestWhatClaudeIsToldOnConnectingStaysTrueAfterAMove(t *testing.T) {
	h := newHome(t)
	h.readAt(ahead, "steps")
	h.ask("list_entries", map[string]any{}, nil)
	note := h.session.InitializeResult().Instructions
	// Home does not change, so it may be named; where the iPhone is may not.
	if !strings.Contains(note, "("+settings.Zone.String()+")") || strings.Contains(note, "+10:00") {
		t.Errorf("Claude is told: %s", note)
	}
}

func TestNightsSleptBeforeAFlightAreSaidWholeFromWhereItLanded(t *testing.T) {
	h := newHome(t)
	// Three nights at home from 23:00 to 07:00, brought by the first sync after the flight.
	var rows []model.Sample
	for day := 7; day <= 9; day++ {
		rows = append(rows, asleep("Core", day, 22, 0, 150*time.Minute), asleep("Deep", day+1, 0, 30, 330*time.Minute))
	}
	h.readAt(behind, "sleep", rows...)

	var out nightRows
	h.ask("read_sleep", map[string]any{"from": "2026-03-08", "to": "2026-03-10"}, &out)
	if len(out.Nights) != 3 {
		t.Fatalf("nights %+v", out.Nights)
	}
	for i, date := range []string{"2026-03-08", "2026-03-09", "2026-03-10"} {
		if n := out.Nights[i]; n.Date != date || n.Asleep != 480 {
			t.Errorf("night %+v, want 480 minutes on %s", n, date)
		}
		// As slept at home, not as it was where the iPhone is now.
		if n := out.Nights[i]; n.From != fmt.Sprintf("2026-03-%02dT23:00+01:00", 7+i) || n.To != date+"T07:00+01:00" {
			t.Errorf("night %+v, want it from 23:00 to 07:00 at home", n)
		}
	}
}

func TestANightSleptAcrossAMoveIsOneNight(t *testing.T) {
	h := newHome(t)
	// A sync in the night says the iPhone moved, where 18:00 is at 01:00 UTC.
	h.now = time.Date(2026, 3, 10, 0, 30, 0, 0, time.UTC)
	h.readAt(behind, "steps")
	h.now = start
	h.readAt(behind, "sleep", asleep("Core", 9, 22, 0, 2*time.Hour), asleep("REM", 10, 0, 0, 45*time.Minute),
		asleep("Deep", 10, 0, 45, 5*time.Hour+15*time.Minute))

	var out nightRows
	h.ask("read_sleep", map[string]any{"from": "2026-03-09", "to": "2026-03-10"}, &out)
	if len(out.Nights) != 1 || out.Nights[0].Date != "2026-03-10" || out.Nights[0].Asleep != 480 {
		t.Errorf("nights %+v", out.Nights)
	}
}

func TestANightBelongsToTheMorningWhereTheIPhoneWas(t *testing.T) {
	h := newHome(t)
	h.now = time.Date(2026, 3, 9, 8, 0, 0, 0, time.UTC)
	h.readAt(ahead, "steps")
	h.now = start
	// After six in the evening there, though not at home.
	from := time.Date(2026, 3, 9, 19, 0, 0, 0, ahead)
	h.readAt(ahead, "sleep", model.Sample{Kind: "sleep", Start: from, End: from.Add(3 * time.Hour), Text: "Core", Source: "Watch"})

	var out nightRows
	h.ask("read_sleep", map[string]any{"from": "2026-03-10", "to": "2026-03-10"}, &out)
	if len(out.Nights) != 1 || out.Nights[0].Date != "2026-03-10" || out.Nights[0].From != "2026-03-09T19:00+10:00" {
		t.Errorf("nights %+v", out.Nights)
	}
}

func TestAnAnswerKeepsOneZoneThoughTheIPhoneMovesWhileItWaits(t *testing.T) {
	h := newHome(t)
	h.readAt(ahead, "steps")
	h.pass(10 * time.Minute)
	h.run()
	running := h.now.In(ahead).Add(-time.Hour).Format(time.RFC3339)
	r, err := h.store.StartRun(h.t.Context(), running)
	h.ok(err)
	h.svc.sleep = func(context.Context, time.Duration) error {
		h.ok(h.store.EndRun(h.t.Context(), r.ID, running))
		h.readAt(behind, "steps")
		return nil
	}

	header, body, failed := h.call("health_status", map[string]any{"wait_for_sync": true})
	if failed || !strings.Contains(header+body, "+10:00") || strings.Contains(header+body, "-07:00") {
		t.Errorf("failed %v:\n%s\n%s", failed, header, body)
	}
	if header := h.ask("list_entries", map[string]any{}, nil); !strings.Contains(header, "-07:00") {
		t.Errorf("the next question is answered with: %s", header)
	}
}

func TestNothingIsQueuedOrCountedInDaysWhereTheZoneCannotBeRead(t *testing.T) {
	h := newHome(t)
	h.svc.zone = func(context.Context, *time.Location) (*time.Location, error) { return nil, errors.New("unreadable") }
	for tool, args := range map[string]map[string]any{
		"add_to_health": weight(82.4),
		"read_health":   {"kinds": []string{"weight"}},
		"read_sleep":    {},
	} {
		if _, body, failed := h.call(tool, args); !failed || !strings.Contains(body, "could not") {
			t.Errorf("%s: failed %v: %s", tool, failed, body)
		}
	}
	if n := len(h.entries()); n != 0 {
		t.Errorf("%d entries queued", n)
	}
}

func TestSleepThatWasAddedAndIsCutIsSaidAsItWasSleptToo(t *testing.T) {
	h := newHome(t)
	h.ask("add_sleep", map[string]any{"stretches": list{{"from": "2026-03-09T22:00Z", "to": "2026-03-10T06:00Z"}}}, nil)
	e := h.collect()
	h.readAt(behind, "sleep", model.Sample{Kind: "sleep", Start: e.At, End: e.End, Text: e.Stage, Source: "Shortcuts"},
		asleep("Core", 9, 23, 0, 6*time.Hour))

	var out struct {
		Cut []string `json:"added_through_claude_and_counted_only_where_no_other_sleep_was_recorded"`
	}
	h.ask("read_sleep", map[string]any{"from": "2026-03-10", "to": "2026-03-10"}, &out)
	if len(out.Cut) != 1 || !strings.Contains(out.Cut[0], "from 2026-03-09T23:00+01:00 to 2026-03-10T07:00+01:00") {
		t.Errorf("cut %q", out.Cut)
	}
}

// landed is a home whose iPhone synced at home and then not until after the
// first night twelve hours west, which ends at 18:00 UTC: past 18:00 at home.
func landed(t *testing.T) (*home, *time.Location) {
	h := newHome(t)
	west := time.FixedZone("", -11*3600)
	h.now = time.Date(2026, 3, 9, 12, 0, 0, 0, time.UTC)
	h.readAt(settings.Zone, "steps")
	h.now = time.Date(2026, 3, 10, 19, 0, 0, 0, time.UTC)
	return h, west
}

func TestTheFirstNightAfterAFlightIsDatedWhereTheNextSyncSaysItWasSlept(t *testing.T) {
	h, west := landed(t)
	first, second := asleep("Core", 10, 10, 0, 8*time.Hour), asleep("Core", 11, 10, 0, 8*time.Hour)
	is := func(dates ...string) {
		t.Helper()
		var out nightRows
		h.ask("read_sleep", map[string]any{}, &out)
		var got []string
		for _, n := range out.Nights {
			got = append(got, fmt.Sprintf("%s %d from %s", n.Date, n.Asleep, n.From))
		}
		var want []string
		for _, date := range dates {
			day, err := time.Parse(time.DateOnly, date)
			h.ok(err)
			want = append(want, fmt.Sprintf("%s 480 from %sT23:00-11:00", date, day.AddDate(0, 0, -1).Format(time.DateOnly)))
		}
		if strings.Join(got, "; ") != strings.Join(want, "; ") {
			t.Errorf("nights %q, want %q", got, want)
		}
	}
	h.readAt(west, "sleep", first)
	is("2026-03-10")
	h.pass(24 * time.Hour)
	h.readAt(west, "sleep", first, second)
	is("2026-03-10", "2026-03-11")
}

func TestSleepThatIsCutOnTheFirstNightAfterAFlightIsSaidAsItWasSlept(t *testing.T) {
	h, west := landed(t)
	h.ask("add_sleep", map[string]any{"stretches": list{{"from": "2026-03-10T10:00Z", "to": "2026-03-10T18:00Z"}}}, nil)
	e := h.collect()
	h.readAt(west, "sleep", model.Sample{Kind: "sleep", Start: e.At, End: e.End, Text: e.Stage, Source: "Shortcuts"},
		asleep("Core", 10, 11, 0, 6*time.Hour))

	var out struct {
		Cut []string `json:"added_through_claude_and_counted_only_where_no_other_sleep_was_recorded"`
	}
	h.ask("read_sleep", map[string]any{}, &out)
	if len(out.Cut) != 1 || !strings.Contains(out.Cut[0], "from 2026-03-09T23:00-11:00 to 2026-03-10T07:00-11:00") {
		t.Errorf("cut %q", out.Cut)
	}
}
