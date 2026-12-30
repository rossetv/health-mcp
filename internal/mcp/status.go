package mcp

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
)

// age says how old the copy of one kind is, and why where that is in question.
// The answer's range is from from to before to.
func (s *service) age(name string, from, to time.Time, f model.Freshness) string {
	state := f.ByKind[name]
	line := name + ": nothing read from Health yet"
	// An export dates every kind, those it holds nothing of too.
	if state.Known && !state.CoveredTo.IsZero() {
		line = name + ": data up to " + s.when(state.CoveredTo)
	}
	switch {
	case s.Settings.OffRead[name]:
		line += "; reading it is switched off"
	case state.LeftOut:
		line += "; " + leftOut
	case state.Refused != "":
		line += "; what the last sync sent was refused (" + state.Refused + ")"
	case !state.Known:
		line += "; " + notRead
	case onlyBelowZero(state):
		line += "; no usable reading after that, only below zero"
	case !state.EmptySince.IsZero():
		line += "; none since " + s.local(state.EmptySince) + ", or access not allowed"
	case !state.Delivered:
		line += "; no sync has brought it yet"
	case f.AsOf.Sub(state.CoveredTo) > time.Hour:
		line += "; what is newer is not all read yet: the next syncs should read on, a stretch at a time"
	}
	missing := slices.DeleteFunc(slices.Clone(state.MissingHours), func(hour time.Time) bool { return hour.Before(from) || !hour.Before(to) })
	if len(missing) > 0 {
		line += "; " + s.leftOutHours(missing)
	}
	if !state.KnownFrom.IsZero() && !from.After(state.KnownFrom) {
		line += "; the copy is complete only from " + s.local(state.KnownFrom)
	}
	return line
}

// leftOutHours names the hours whose energy is not in the copy, by the day where
// they are many.
func (s *service) leftOutHours(hours []time.Time) string {
	var parts []string
	day, count := "", 0
	for _, hour := range hours {
		at := s.local(hour)
		if len(hours) <= 6 {
			parts = append(parts, at)
			continue
		}
		if at[:10] != day {
			day, count, parts = at[:10], 0, append(parts, "")
		}
		count++
		parts[len(parts)-1] = fmt.Sprintf("%s (%d hours)", day, count)
	}
	before := ""
	if older := len(parts) - 14; older > 0 {
		before, parts = fmt.Sprintf("%d earlier days, ", older), parts[older:]
	}
	return "too low, as these hours are left out: " + before + strings.Join(parts, ", ") +
		". A Watch, or an app that may be one, wrote other readings then, and the phone gave no energy of its own for it. Syncs ask again for the last days"
}

const (
	leftOut  = "no longer read, as two syncs stopped at it: Health holds none of it, access to it is off, or it took too long. If the person says it is there, call read_from_now_on"
	notRead  = "not read, as it is not known that Health holds any. If the person says it does, call read_from_now_on"
	nameless = " On several days none of the Watch's own energy came. Most likely its name on the iPhone is not the one asked for (%s). Syncs learn the names by themselves and none can be set here. Tell the person to give the Watch a plain name, such as Apple Watch, in the Watch app under General, About, Name: later syncs then ask for that one. All else is read as before."
	late     = "Steps, energy, heart rate, blood glucose and the other hourly kinds may stay missing where they reached Health more than two to three days late; most other kinds are looked for a month back once a week."
	// Until something else is known, a sync brings steps alone.
	onlySteps = "Syncs read steps only so far. Ask the person which other kinds Health holds, and call read_from_now_on. If no Health export was sent at the set-up, one sent on the set-up page shows them too."
)

type statusIn struct {
	Wait bool `json:"wait_for_sync,omitempty" jsonschema:"first wait for a sync that is running, or about to, to send its data"`
}

type kindTime struct {
	Kind  string `json:"kind"`
	Since string `json:"since,omitempty"`
	Why   string `json:"why,omitempty"`
}

// kindsTo is the kinds whose data ends at the same time.
type kindsTo struct {
	DataTo string   `json:"data_to"`
	Kinds  []string `json:"kinds"`
}

type exportView struct {
	State    string `json:"state"`
	Readings int    `json:"readings,omitempty"`
	Until    string `json:"until,omitempty"`
	Problem  string `json:"problem,omitempty"`
}

type statusOut struct {
	Waited   string `json:"waited,omitempty"`
	LastSync string `json:"last_sync_that_read_health,omitempty"`
	Running  string `json:"sync_began_and_has_not_finished,omitempty"`
	Took     int    `json:"last_sync_took_seconds,omitempty"`
	Latest   string `json:"latest_sync,omitempty"`
	Stopped  string `json:"did_not_finish,omitempty"`

	Data      []kindsTo  `json:"data"`
	NeverSent []string   `json:"never_sent_by_the_phone_or_access_not_allowed,omitempty"`
	Later     []string   `json:"not_read_yet_and_coming_once_syncs_read_health,omitempty"`
	Empty     []kindTime `json:"none_since_then_or_access_not_allowed,omitempty"`
	Unusable  []kindTime `json:"no_usable_reading_since_then,omitempty"`
	Refused   []kindTime `json:"refused,omitempty"`
	BelowZero []string   `json:"left_out_as_below_zero,omitempty"`
	NotRead   []string   `json:"not_read_as_health_is_not_known_to_hold_them,omitempty"`
	LeftOut   []kindTime `json:"no_longer_read,omitempty"`
	OnlySteps string     `json:"only_steps_are_read,omitempty"`
	Late      string     `json:"readings_that_come_late"`
	Hours     []kindTime `json:"hours_left_out,omitempty"`
	Gaps      []kindTime `json:"missing_and_not_come_in_yet,omitempty"`

	CanAdd  []string `json:"can_add"`
	OffRead []string `json:"reading_switched_off,omitempty"`
	OffAdd  []string `json:"adding_switched_off,omitempty"`

	Waiting []entryView `json:"entries_waiting,omitempty"`
	Export  *exportView `json:"health_export,omitempty"`
}

func (s *service) status(ctx context.Context, in statusIn) (any, error) {
	out := statusOut{Data: []kindsTo{}, CanAdd: s.addable(), Late: late}
	if in.Wait {
		waited, err := s.waitForSync(ctx)
		if err != nil {
			return nil, err
		}
		out.Waited = waited
	}
	f, err := s.Store.Freshness(ctx)
	if err != nil {
		return nil, err
	}
	started, ended, err := s.Store.LastRun(ctx)
	if err != nil {
		return nil, err
	}
	if !f.AsOf.IsZero() {
		out.LastSync = s.when(f.AsOf)
	}
	if !f.RunningSince.IsZero() {
		out.Running = s.when(f.RunningSince)
	}
	if !ended.IsZero() {
		out.Took = int(ended.Sub(started).Seconds())
		if started.After(f.AsOf) {
			out.Latest = "at " + s.when(started) + " could not read Health, as when the phone is locked"
		}
	}
	if f.Stopped != nil && f.RunningSince.IsZero() {
		out.Stopped = stoppedSync(f.Stopped, s.when(f.Stopped.Started))
	}

	others := false
	for _, k := range kinds.All {
		state := f.ByKind[k.Name]
		read := !s.Settings.OffRead[k.Name]
		if state.Known && !state.CoveredTo.IsZero() {
			to := s.local(state.CoveredTo)
			i := slices.IndexFunc(out.Data, func(d kindsTo) bool { return d.DataTo == to })
			if i < 0 {
				i, out.Data = len(out.Data), append(out.Data, kindsTo{DataTo: to})
			}
			out.Data[i].Kinds = append(out.Data[i].Kinds, k.Name)
		}
		others = others || read && state.Known && k.Name != "steps"
		if state.Refused != "" {
			out.Refused = append(out.Refused, kindTime{Kind: k.Name, Why: state.Refused})
		}
		if read && state.Skipped > 0 && readsAgain(k, state, f.AsOf) {
			out.BelowZero = append(out.BelowZero, s.belowZero(k.Name, state))
		}
		if len(state.MissingHours) > 0 {
			why := s.leftOutHours(state.MissingHours) + "."
			if state.WatchesAsked != nil {
				why += fmt.Sprintf(nameless, strings.Join(state.WatchesAsked, " and "))
			}
			out.Hours = append(out.Hours, kindTime{Kind: k.Name, Why: why})
		}
		switch {
		case !read:
		case state.LeftOut:
			out.LeftOut = append(out.LeftOut, kindTime{Kind: k.Name, Why: leftOut})
		case !state.Known:
			out.NotRead = append(out.NotRead, k.Name)
		case state.Refused != "":
			// Its reason is told above, and it is neither missing nor out of reach.
		case k.ByHour && !state.Delivered && state.EmptySince.IsZero():
			// It is asked for only once other readings show what is a Watch's.
			out.Later = append(out.Later, k.Name)
		case onlyBelowZero(state):
			out.Unusable = append(out.Unusable, kindTime{Kind: k.Name, Since: s.local(state.CoveredTo)})
		case !state.Delivered:
			out.NeverSent = append(out.NeverSent, k.Name)
		case !state.EmptySince.IsZero():
			out.Empty = append(out.Empty, kindTime{Kind: k.Name, Since: s.local(state.EmptySince)})
		case state.CoveredTo.Before(f.AsOf):
			out.Gaps = append(out.Gaps, kindTime{Kind: k.Name, Since: s.local(state.CoveredTo)})
		}
	}
	if !others {
		out.OnlySteps = onlySteps
	}
	out.OffRead = slices.Sorted(maps.Keys(s.Settings.OffRead))
	// The systolic row is switched off along with blood_pressure, its name here.
	out.OffAdd = slices.DeleteFunc(slices.Sorted(maps.Keys(s.Settings.OffLog)), func(n string) bool { return n == "systolic" })

	entries, err := s.Store.Entries(ctx)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Status(s.now()) == model.StatusWaiting {
			out.Waiting = append(out.Waiting, s.view(e))
		}
	}
	if s.Export != nil {
		if x := s.Export(); x.State != "" && x.State != "none" {
			out.Export = &exportView{State: x.State, Readings: x.Readings, Problem: strings.TrimSpace(x.Problem)}
			if !x.Until.IsZero() {
				out.Export.Until = s.local(x.Until)
			}
		}
	}
	return out, nil
}

// onlyBelowZero says that the phone did send something from where the kind's data
// ends on, none of it usable. An older reading left out says nothing of that time.
func onlyBelowZero(state model.KindState) bool {
	return !state.EmptySince.IsZero() && state.Skipped > 0 && !state.SkippedAt.Before(state.CoveredTo)
}

// readsAgain says whether syncs still read the time of the newest reading below
// zero. Of an older one, deleted or not, they would never learn.
func readsAgain(k kinds.Kind, state model.KindState, asOf time.Time) bool {
	if asOf.IsZero() {
		asOf = state.CoveredTo
	}
	from := asOf.Add(-k.LookBack)
	if again := state.CoveredTo.Add(-k.Recent); !state.CoveredTo.IsZero() && again.Before(from) {
		from = again
	}
	return !state.SkippedAt.Before(from)
}

func (s *service) belowZero(name string, state model.KindState) string {
	left := fmt.Sprintf("1 %s reading below zero, dated %s, is", name, s.local(state.SkippedAt))
	if state.Skipped > 1 {
		left = fmt.Sprintf("%d %s readings below zero, the newest dated %s, are", state.Skipped, name, s.local(state.SkippedAt))
	}
	return left + " left out of the copy. Tell the person to delete what is below zero in Health. Once they have, there is nothing more to do: this note stays until later syncs read that day again."
}

func stoppedSync(at *model.StoppedSync, began string) string {
	where := ""
	switch {
	case at.Kind != "":
		where = " It stopped at " + at.Kind + "."
	case at.Entry:
		where = " It stopped while it added entries to Health."
	}
	return "The last sync began " + began + " and did not finish." + where +
		" Tell the person that an alert may be waiting on the iPhone: until they tap OK, no other sync runs."
}

// waitForSync returns once no sync is running. Where the last one is not recent
// and none runs yet, the app may only just have been opened, so one is given a
// moment to begin.
func (s *service) waitForSync(ctx context.Context) (string, error) {
	first, err := s.Store.Freshness(ctx)
	if err != nil {
		return "", err
	}
	f, begun := first, !first.RunningSince.IsZero()
	for waited := time.Duration(0); ; waited += poll {
		switch {
		case !f.RunningSince.IsZero():
			begun = true
			if waited >= waitLimit {
				return "the sync had not finished after 25 seconds: ask again shortly, and if it goes on, an alert may be waiting on the iPhone", nil
			}
		case begun || !f.AsOf.Equal(first.AsOf):
			return "the sync has finished", nil
		case !first.AsOf.IsZero() && s.now().Sub(first.AsOf) < justSynced || waited >= startLimit:
			return "no sync is running", nil
		}
		if err := s.sleep(ctx, poll); err != nil {
			return "", err
		}
		if f, err = s.Store.Freshness(ctx); err != nil {
			return "", err
		}
	}
}

type fromNowOnIn struct {
	Kinds []string `json:"kinds" jsonschema:"the kinds the person says Health holds, as the tool's description lists them"`
}

func (s *service) readFromNowOn(ctx context.Context, in fromNowOnIn) (any, error) {
	var want []string
	for _, name := range in.Kinds {
		names := []string{name}
		if name == kinds.BloodPressure {
			names = []string{"systolic", "diastolic"}
		}
		for _, name := range names {
			_, ok := kinds.ByName(name)
			switch {
			case !ok:
				return nil, notCopied("The kinds a sync can read are", findable())
			case s.Settings.OffRead[name]:
				return nil, refusal("Reading " + name + " is switched off on the server. Tell the person.")
			}
			want = append(want, name)
		}
	}
	if len(want) == 0 {
		return nil, refusal("Name at least one kind in kinds.")
	}
	f, err := s.Store.Freshness(ctx)
	if err != nil {
		return nil, err
	}
	say := "Tell the person: at the next sync the iPhone may ask once whether this can be read, and they must tap Allow."
	for _, name := range want {
		state := f.ByKind[name]
		switch to := state.CoveredTo; {
		case to.IsZero() && state.Refused != "":
			// It is caught up from its first sync, however long ago that was.
		case to.IsZero():
			say += " " + name + ": the first read goes about three days back"
			if k, _ := kinds.ByName(name); k.LookBack > 3*24*time.Hour {
				say += fmt.Sprintf(", and within a week or so one goes about %d days back", k.LookBack/(24*time.Hour))
			}
			say += "; syncs bring nothing older."
		default:
			say += " " + name + ": the read goes on from " + s.local(to) + ", where it had got to, over several syncs if that was long ago."
		}
	}
	for _, name := range want {
		if err := s.Store.InHealth(ctx, name); err != nil {
			return nil, err
		}
	}
	return map[string]any{"read_from_the_next_sync_on": want,
		"say": say}, nil
}
