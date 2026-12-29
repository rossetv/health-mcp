package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/store"
)

const (
	maxEntries = 100
	maxMeal    = 100
	// clockSlack is how far ahead of this machine's clock a time may be and still be now.
	clockSlack = time.Minute
)

type entryView struct {
	ID     string       `json:"id"`
	Kind   string       `json:"kind"`
	Value  float64      `json:"value,omitempty"`
	Value2 *float64     `json:"value2,omitempty"`
	Unit   string       `json:"unit,omitempty"`
	At     string       `json:"at"`
	End    string       `json:"end,omitempty"`
	Stage  string       `json:"stage,omitempty"`
	Meal   string       `json:"meal,omitempty"`
	Status model.Status `json:"status"`
	Note   string       `json:"note,omitempty"`
}

func (s *service) view(e model.Entry) entryView {
	v := entryView{ID: e.ID, Kind: e.Kind, Value: e.Value, Value2: e.Value2, Unit: e.Unit,
		At: s.local(e.At), Stage: e.Stage, Meal: e.Meal, Status: e.Status(s.now())}
	if !e.End.IsZero() {
		v.End = s.local(e.End)
	}
	return v
}

type entryIn struct {
	Kind   string   `json:"kind" jsonschema:"a kind the tool's description lists"`
	Value  float64  `json:"value"`
	Value2 *float64 `json:"value2,omitempty" jsonschema:"the lower number, for blood_pressure only"`
	Unit   string   `json:"unit" jsonschema:"the unit of value as the person gave it, such as kg, lb, st, mmHg, kcal, g, mg, mL or L"`
	At     string   `json:"at,omitempty" jsonschema:"when it was, such as 2026-01-31T08:15; leave out for now"`
	Meal   string   `json:"meal,omitempty" jsonschema:"a short name for the meal the entry is part of"`
	Old    bool     `json:"long_ago,omitempty" jsonschema:"true only where at is more than a year back and the person means that date"`
}

type addIn struct {
	Entries []entryIn `json:"entries"`
}

func addingOff(name string) refusal {
	return refusal("Adding " + name + " is switched off on the server. Tell the person.")
}

// past reads a time that has been. field is what Claude calls it, and old says
// that the person means one of more than a year back.
func (s *service) past(field, value string, old bool) (time.Time, error) {
	at, dateOnly, err := s.parse(value)
	switch {
	case err != nil:
		return at, err
	case dateOnly:
		return at, refusal(field + " needs a time of day as well, such as 2026-01-31T08:15.")
	case at.After(s.now().Add(clockSlack)):
		return at, refusal(field + " is in the future: Health takes only what has happened. It is " + s.local(s.now()) + " now.")
	case !old && at.Before(s.now().AddDate(-1, 0, 0)):
		return at, refusal(field + " is more than a year back. Check its year; if the person does mean that date, send it again with long_ago true.")
	}
	return at, nil
}

// entry checks what is to be added. Its errors hold the limits and no value.
func (s *service) entry(in entryIn) (model.Entry, error) {
	none := model.Entry{}
	name := in.Kind
	k, ok := kinds.ByName(name)
	switch {
	case name == kinds.BloodPressure:
		k, ok = kinds.ByName("systolic")
	case ok && (k.Name == "systolic" || k.Name == "diastolic"):
		return none, refusal("Add blood pressure as one entry of kind blood_pressure, with value the upper number and value2 the lower.")
	}
	if !ok {
		return none, notCopied("What can be added", s.addable())
	}
	if k.Area == kinds.Sleep {
		return none, refusal("Add sleep with add_sleep.")
	}
	if k.Log == "" {
		return none, refusal("This service cannot add " + name + " to Health. Tell the person. What can be added: " + strings.Join(s.addable(), ", ") + ".")
	}
	if s.Settings.OffLog[name] {
		return none, addingOff(name)
	}

	in.Unit = kinds.Unit(in.Unit)
	values := []float64{in.Value}
	limits := []kinds.Kind{k}
	if name == kinds.BloodPressure {
		if in.Value2 == nil {
			return none, refusal("blood_pressure needs value, the upper number, and value2, the lower.")
		}
		lower, _ := kinds.ByName(k.Pair)
		values, limits = append(values, *in.Value2), append(limits, lower)
	} else if in.Value2 != nil {
		return none, refusal("value2 is for blood_pressure only.")
	}
	for i, value := range values {
		converted, ok := kinds.Convert(value, in.Unit, k.Unit)
		if !ok {
			return none, refusal(fmt.Sprintf("That unit does not fit %s: give it in %s or a unit that converts to it.", name, k.Unit))
		}
		l := limits[i]
		if converted <= 0 || converted < l.Min || converted > l.Max {
			least := fmt.Sprintf("from %g", l.Min)
			if l.Min == 0 {
				least = "above 0"
			}
			return none, refusal(fmt.Sprintf("Not added: %s must be %s to %g %s. Check the number and its unit, and leave out what is zero.", l.Name, least, l.Max, l.Unit))
		}
	}
	if len(values) == 2 && values[1] >= values[0] {
		return none, refusal("value is the upper number of a blood pressure and value2 the lower: value2 must be less than value.")
	}

	meal := strings.TrimSpace(in.Meal)
	if utf8.RuneCountInString(meal) > maxMeal {
		return none, refusal("Give the meal a shorter name.")
	}
	e := model.Entry{Kind: name, Value: in.Value, Value2: in.Value2, Unit: in.Unit, Meal: meal}
	if in.At != "" {
		var err error
		if e.At, err = s.past("at", in.At, in.Old); err != nil {
			return none, err
		}
	}
	return e, nil
}

func (s *service) addEntries(ctx context.Context, in addIn) (any, error) {
	if len(in.Entries) == 0 || len(in.Entries) > maxEntries {
		return nil, refusal(fmt.Sprintf("Give from 1 to %d entries.", maxEntries))
	}
	var add []model.Entry
	for i, one := range in.Entries {
		e, err := s.entry(one)
		if err != nil {
			return nil, refusal(fmt.Sprintf("Nothing was added. Entry %d: %v", i+1, err))
		}
		add = append(add, e)
	}
	out, err := s.queue(ctx, add)
	if err != nil {
		return nil, err
	}
	return out, nil
}

type queued struct {
	Entries []entryView `json:"entries"`
	Say     string      `json:"say"`
	// repeated says of each whether it was queued already.
	repeated []bool
}

func (s *service) queue(ctx context.Context, add []model.Entry) (out queued, err error) {
	made, repeated, err := s.Store.AddEntries(ctx, add)
	out.repeated = repeated
	if err != nil {
		return out, err
	}
	for i, e := range made {
		v := s.view(e)
		if repeated[i] {
			v.Note = "added a moment ago already, so not queued again; if the person means a second one, add it in 2 minutes or with its own time"
		}
		out.Entries = append(out.Entries, v)
	}
	out.Say = "What is waiting goes into Health at the next sync, normally when the person closes or next opens Claude."
	// The entries are queued by now, so an error here must not pass for a failure to add.
	if f, err := s.Store.Freshness(ctx); err != nil || len(s.trouble(ctx, f)) > 0 {
		out.Say = "What is waiting goes into Health with the next sync that works, and none may come by itself: tell the person what stands above about the syncs."
	}
	if slices.ContainsFunc(made, func(e model.Entry) bool { k, _ := kinds.ByName(e.Kind); return k.Hourly }) {
		out.Say += " Health counts one source at a time, so steps, flights, distance or energy burned may not raise the day's total where the Watch or iPhone counted at that time."
	}
	return out, nil
}

type stretchIn struct {
	From  string `json:"from" jsonschema:"when it began, such as 2026-01-30T23:00"`
	To    string `json:"to" jsonschema:"when it ended, such as 2026-01-31T07:00"`
	Stage string `json:"stage,omitempty" jsonschema:"Asleep, Core, Deep, REM, Awake or In Bed; Asleep if left out"`
}

type sleepIn struct {
	Stretches []stretchIn `json:"stretches"`
	Old       bool        `json:"long_ago,omitempty" jsonschema:"true only where the night is more than a year back and the person means that date"`
}

// longestSleep is the most one stretch may last: more is a wrong date.
const longestSleep = 24 * time.Hour

func (s *service) addSleep(ctx context.Context, in sleepIn) (any, error) {
	if s.Settings.OffLog["sleep"] {
		return nil, addingOff("sleep")
	}
	if len(in.Stretches) == 0 || len(in.Stretches) > maxEntries {
		return nil, refusal(fmt.Sprintf("Give from 1 to %d stretches.", maxEntries))
	}
	var add []model.Entry
	var from, to time.Time
	for i, one := range in.Stretches {
		e, err := s.stretch(one, in.Old)
		if err != nil {
			return nil, refusal(fmt.Sprintf("Nothing was added. Stretch %d: %v", i+1, err))
		}
		for j, other := range add {
			if (e.Stage == "In Bed") == (other.Stage == "In Bed") && e.At.Before(other.End) && other.At.Before(e.End) {
				return nil, refusal(fmt.Sprintf("Nothing was added. Stretches %d and %d overlap: only In Bed may lie over the others. Split the sleep around the time awake.", j+1, i+1))
			}
		}
		if i == 0 || e.At.Before(from) {
			from = e.At
		}
		if e.End.After(to) {
			to = e.End
		}
		add = append(add, e)
	}
	ask(ctx, from, to, "sleep")
	// What the copy holds is asked before these are queued, stretch by stretch:
	// the stretches may lie years apart.
	recorded := make([]model.Sample, len(add))
	for i, e := range add {
		if e.Stage == "In Bed" {
			continue
		}
		var err error
		if recorded[i].Start, recorded[i].End, err = s.Store.Slept(ctx, from.Add(-longestSleep), e.At, e.End); err != nil {
			return nil, err
		}
	}
	waiting, err := s.sleepWaiting(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.queue(ctx, add)
	if err != nil {
		return nil, err
	}
	var first, last time.Time
	there := func(h model.Sample) {
		if first.IsZero() || h.Start.Before(first) {
			first = h.Start
		}
		if h.End.After(last) {
			last = h.End
		}
	}
	for i, e := range add {
		// Time in bed says nothing of sleep, whichever of the two it is.
		if out.repeated[i] || e.Stage == "In Bed" {
			continue
		}
		if !recorded[i].End.IsZero() {
			there(recorded[i])
		}
		for _, h := range waiting {
			if h.Text != "In Bed" && h.Start.Before(e.End) && e.At.Before(h.End) {
				there(h)
			}
		}
	}
	if !first.IsZero() {
		out.Say += " There is already sleep at that time, from " + s.local(first) + " to " + s.local(last) + ": tell the person. " +
			"In read_sleep, what is added counts only where the Watch or another app recorded no sleep; what was added through Claude before does not cut it. " +
			"Cancel what is not wanted while it waits. " +
			"What the phone already has can only be deleted in Health by hand."
	}
	return out, nil
}

func (s *service) stretch(in stretchIn, old bool) (e model.Entry, err error) {
	e.Kind, e.Stage = "sleep", kinds.SleepStages[0]
	if in.Stage != "" {
		i := slices.IndexFunc(kinds.SleepStages, func(stage string) bool { return strings.EqualFold(stage, strings.TrimSpace(in.Stage)) })
		if i < 0 {
			return e, refusal("stage is " + strings.Join(kinds.SleepStages, ", ") + ", or left out.")
		}
		e.Stage = kinds.SleepStages[i]
	}
	if e.At, err = s.past("from", in.From, old); err != nil {
		return e, err
	}
	if e.End, err = s.past("to", in.To, old); err != nil {
		return e, err
	}
	if length := e.End.Sub(e.At); length <= 0 || length > longestSleep {
		return e, refusal("to must be after from, by 24 hours at most. Check both dates: a night begins on the day before it ends.")
	}
	return e, nil
}

// sleepWaiting gives the added stretches that may still come to be in the copy.
func (s *service) sleepWaiting(ctx context.Context) (held []model.Sample, err error) {
	entries, err := s.Store.Entries(ctx)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		switch status := e.Status(s.now()); {
		case e.Kind != "sleep", status == model.StatusCancelled, status == model.StatusNotInHealth, status == model.StatusAddedAgain:
		case e.Done, status == model.StatusAdded, status == model.StatusArrived:
			// The copy holds it, unless it has been deleted in Health since.
		default:
			held = append(held, model.Sample{Start: e.At, End: e.End, Text: e.Stage})
		}
	}
	return held, nil
}

type listIn struct {
	State string `json:"state,omitempty" jsonschema:"waiting, added, cancelled or unsettled (in question); all if left out"`
}

func (s *service) list(ctx context.Context, in listIn) (any, error) {
	var entries []model.Entry
	var err error
	want := map[string]model.Status{"waiting": model.StatusWaiting, "added": model.StatusAdded, "cancelled": model.StatusCancelled}
	switch _, known := want[in.State]; {
	case in.State == "unsettled":
		entries, err = s.Store.Unsettled(ctx)
	case in.State == "" || known:
		entries, err = s.Store.Entries(ctx)
	default:
		return nil, refusal("state is waiting, added, cancelled or unsettled, or left out.")
	}
	if err != nil {
		return nil, err
	}
	var out struct {
		Entries []entryView `json:"entries"`
		More    string      `json:"more,omitempty"`
	}
	out.Entries = []entryView{}
	for _, e := range entries {
		if status, only := want[in.State]; only && e.Status(s.now()) != status {
			continue
		}
		if len(out.Entries) == maxRows {
			out.More = "Only the first 1000 are given."
			break
		}
		out.Entries = append(out.Entries, s.view(e))
	}
	return out, nil
}

type cancelIn struct {
	ID   string `json:"id,omitempty"`
	Meal string `json:"meal,omitempty" jsonschema:"cancels every waiting entry of this meal"`
}

const handedOut = "What the phone already has can no longer be cancelled, only deleted in Health by hand. " +
	"If its value was wrong, the person deletes it there and you add the right value as a new entry. settle_entry records what the person says about it."

func (s *service) cancel(ctx context.Context, in cancelIn) (any, error) {
	if (in.ID == "") == (in.Meal == "") {
		return nil, refusal("Give id or meal, one of the two.")
	}
	entries, err := s.Store.Entries(ctx)
	if err != nil {
		return nil, err
	}
	var chosen, meal []model.Entry
	day := func(e model.Entry) string { return e.At.In(s.Settings.Zone).Format(time.DateOnly) }
	// The day meant is that of what waits, and with nothing waiting the last one of the name.
	waiting, last := map[int64]string{}, ""
	for _, e := range entries {
		switch {
		case in.ID != "" && e.ID == in.ID:
			chosen = append(chosen, e)
		case in.Meal != "" && strings.EqualFold(e.Meal, strings.TrimSpace(in.Meal)):
			meal = append(meal, e)
			last = max(last, day(e))
			if e.Status(s.now()) == model.StatusWaiting {
				waiting[e.At.UnixMicro()] = day(e)
			}
		}
	}
	if len(waiting) > 1 {
		return nil, refusal("Entries of that name are waiting with different times, so they may be more than one meal. Nothing was cancelled: cancel those the person means by id, see list_entries.")
	}
	for _, d := range waiting {
		last = d
	}
	// What the phone has of the meal is named too, or it would pass for cancelled.
	for _, e := range meal {
		if day(e) == last && (!e.Handed.IsZero() || e.Status(s.now()) == model.StatusWaiting) {
			chosen = append(chosen, e)
		}
	}
	if len(chosen) == 0 {
		return nil, refusal("No entry to cancel has that id or meal. See list_entries.")
	}

	var out struct {
		Cancelled []entryView `json:"cancelled"`
		TooLate   []entryView `json:"not_cancelled_as_the_phone_has_taken_them,omitempty"`
	}
	out.Cancelled = []entryView{}
	for _, e := range chosen {
		err := s.Store.Cancel(ctx, e.ID)
		switch {
		case errors.Is(err, store.ErrHandedOut) && in.ID != "":
			return nil, refusal(handedOut)
		case errors.Is(err, store.ErrHandedOut):
			out.TooLate = append(out.TooLate, s.view(e))
		case err != nil:
			return nil, err
		default:
			v := s.view(e)
			v.Status = model.StatusCancelled
			out.Cancelled = append(out.Cancelled, v)
		}
	}
	return out, nil
}

type settleIn struct {
	ID  string `json:"id"`
	How string `json:"how" jsonschema:"it_arrived, leave_it or add_again"`
}

func (s *service) settle(ctx context.Context, in settleIn) (any, error) {
	switch in.How {
	case model.SettledArrived, model.SettledLeave, model.SettledAgain:
	default:
		return nil, refusal("how is it_arrived, leave_it or add_again.")
	}
	if in.How == model.SettledAgain {
		entries, err := s.Store.Entries(ctx)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.ID == in.ID && s.Settings.OffLog[e.Kind] {
				return nil, addingOff(e.Kind)
			}
		}
	}
	e, err := s.Store.Settle(ctx, in.ID, in.How)
	switch {
	case errors.Is(err, model.ErrNotFound):
		return nil, refusal("No entry has that id. See list_entries.")
	case errors.Is(err, store.ErrNotHandedOut):
		return nil, refusal("The phone has not collected this entry, so there is nothing to settle. To stop it, use cancel_entry.")
	case errors.Is(err, store.ErrStillChecking):
		return nil, refusal("Not yet: the entry is still on its way or being checked, and adding it again could put it into Health twice. Try again after the next sync.")
	case errors.Is(err, store.ErrAlreadyAgain):
		return nil, refusal("This entry has been added again once already. See list_entries for the new one.")
	case err != nil:
		return nil, err
	}
	// For add_again the store gives the new entry.
	return map[string]entryView{"entry": s.view(e)}, nil
}
