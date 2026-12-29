package model

import (
	"testing"
	"time"
)

func TestEntryStatus(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	recent, old := now.Add(-3*time.Minute+time.Second), now.Add(-3*time.Minute)

	for _, c := range []struct {
		name  string
		entry Entry
		want  Status
	}{
		{"not collected yet", Entry{}, StatusWaiting},
		{"cancelled before collection", Entry{Cancelled: old}, StatusCancelled},
		{"handed out, then marked cancelled", Entry{Handed: old, Cancelled: old}, StatusChecking},
		{"done, not looked for", Entry{Handed: old, Done: true}, StatusAdded},
		{"done and found", Entry{Handed: old, Done: true, Look: LookFound}, StatusAdded},
		{"done, cannot tell", Entry{Handed: old, Done: true, Look: LookCannotTell}, StatusAdded},
		{"done but not found", Entry{Handed: old, Done: true, Look: LookNotFound}, StatusInDoubt},
		{"not done but found", Entry{Handed: old, Look: LookFound}, StatusAdded},
		{"just handed out", Entry{Handed: recent}, StatusOnItsWay},
		{"no word after three minutes", Entry{Handed: old}, StatusChecking},
		{"no word after a day", Entry{Handed: now.Add(-24 * time.Hour)}, StatusChecking},
		{"no word after more than a day", Entry{Handed: now.Add(-24*time.Hour - time.Second)}, StatusInDoubt},
		{"done, no look after more than a day", Entry{Handed: now.Add(-48 * time.Hour), Done: true}, StatusAdded},
		{"not done and not found", Entry{Handed: recent, Look: LookNotFound}, StatusNotInHealth},
		{"not done, cannot tell", Entry{Handed: recent, Look: LookCannotTell}, StatusInDoubt},
		{"the person says it arrived", Entry{Handed: old, Look: LookNotFound, Settled: SettledArrived}, StatusArrived},
		{"the person leaves it", Entry{Handed: old, Settled: SettledLeave}, StatusLeft},
		{"the person has it added again", Entry{Handed: old, Settled: SettledAgain}, StatusAddedAgain},
	} {
		if got := c.entry.Status(now); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
