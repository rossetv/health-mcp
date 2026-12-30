package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/totals"
)

// add registers a tool that answers with what do gives, as JSON text.
func add[In any](server *sdk.Server, s *service, t *sdk.Tool, do func(*service, context.Context, In) (any, error)) {
	sdk.AddTool(server, t, func(ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, any, error) {
		a := ctx.Value(askedKey{}).(*asked)
		var out any
		// In another zone than the person's, days would be cut and entries queued hours off.
		err := a.err
		if err == nil {
			out, err = do(a.at, ctx, in)
		}
		if err != nil {
			var said refusal
			if errors.As(err, &said) {
				return nil, nil, said
			}
			// The store's errors hold no value of the person's.
			s.Log.Error("mcp tool failed", "tool", t.Name, "error", err)
			return nil, nil, refusal("The service could not read or save its data. Try again, and if it keeps failing tell the person.")
		}
		text, err := json.Marshal(out)
		if err != nil {
			return nil, nil, err
		}
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: string(text)}}}, nil, nil
	})
}

// refusal is a sentence for Claude that says what to do. It holds no value.
type refusal string

func (r refusal) Error() string { return string(r) }

// notCopied refuses a kind that is none of the table's.
func notCopied(listed string, names []string) refusal {
	return refusal("That is none of the kinds this service copies. Health may hold it all the same: tell the person. " + listed + ": " + strings.Join(names, ", ") + ".")
}

func (s *service) register(server *sdk.Server) {
	readOnly := &sdk.ToolAnnotations{ReadOnlyHint: true}
	no := false
	writes := &sdk.ToolAnnotations{DestructiveHint: &no}

	add(server, s, &sdk.Tool{Name: "health_status", Annotations: readOnly,
		Description: "How fresh the data is, kind by kind; what is missing, not read, refused or switched off and why; a sync that did not finish; what can be added; entries waiting; a Health export being read. With wait_for_sync it answers once a running sync has sent its data, after 25 seconds at most."},
		(*service).status)
	add(server, s, &sdk.Tool{Name: "read_health", Annotations: readOnly,
		Description: "Readings of one or more kinds, taken together by hour, day (the default), week or month, or one by one with by reading; some kinds are kept as hourly totals. Kinds that add up give a total, and by week or month the days with data and the average of those before the day the data ends in, which may be partly there: compare the averages where the days differ. Others give an average, lowest and highest. At most 1000 rows, shared between the kinds: where a kind has more, the newest are given and cut says from when. Without dates, the last 7 days. For sleep use read_sleep. Kinds: " +
			strings.Join(readable(), ", ") + "."},
		(*service).read)
	add(server, s, &sdk.Tool{Name: "read_from_now_on", Annotations: writes,
		Description: "Have syncs read kinds that health_status names as not read or no longer read, once the person says that Health holds them, as after a new scale or app. Use it only on their word and never on a guess: if Health does not hold the kind, two syncs stop with an alert on the iPhone. Kinds: " +
			strings.Join(findable(), ", ") + "."},
		(*service).readFromNowOn)
	add(server, s, &sdk.Tool{Name: "read_sleep", Annotations: readOnly,
		Description: "Sleep night by night, in minutes: asleep, awake, in bed and each stage. A night is dated by the day it ends on, where it was slept, and its times are those of the clock there, with the offset: say them as given. Without dates, the last 7 nights."},
		(*service).sleepNights)
	add(server, s, &sdk.Tool{Name: "add_to_health", Annotations: writes,
		Description: "Queue entries for Apple Health; the next sync adds them. Add what the person says at once, without asking. A meal is one entry for each nutrient, all with the same meal. Leave at out unless the person gave a time. An entry repeated within 2 minutes is not queued twice. Kinds and their usual unit: " +
			strings.Join(s.addable(), ", ") + ". For blood_pressure value is the upper number and value2 the lower. Workouts can be neither added nor read here: tell the person."},
		(*service).addEntries)
	add(server, s, &sdk.Tool{Name: "add_sleep", Annotations: writes,
		Description: "Queue sleep for Apple Health; the next sync adds it. Add what the person says at once, without asking. A night is one stretch without a stage, unless the person told of time awake, of stages or of time in bed: then it is one stretch for each, and sleep is split around the time awake. A stretch repeated within 2 minutes is not queued twice. One added again to put an earlier one right, time in bed too, does not replace it: Health keeps both, unless the earlier one is cancelled while it waits."},
		(*service).addSleep)
	add(server, s, &sdk.Tool{Name: "list_entries", Annotations: readOnly,
		Description: "Entries that were added, the newest first, each with its status."},
		(*service).list)
	add(server, s, &sdk.Tool{Name: "cancel_entry", Annotations: writes,
		Description: "Cancel an entry, or a whole meal, that the phone has not collected yet; it then does not go into Health. Give id or meal."},
		(*service).cancel)
	add(server, s, &sdk.Tool{Name: "settle_entry", Annotations: writes,
		Description: "Record what the person says about an entry the phone has collected: it_arrived (it is in Health), leave_it (do nothing more) or add_again (it is not in Health, queue it once more). Use it only on their word."},
		(*service).settle)
}

func readable() []string {
	var out []string
	for _, k := range kinds.All {
		if k.Name != "sleep" {
			out = append(out, k.Name)
		}
	}
	return append(out, kinds.BloodPressure)
}

// findable lists what a sync can read.
func findable() []string {
	var out []string
	for _, k := range kinds.All {
		out = append(out, k.Name)
	}
	return append(out, kinds.BloodPressure)
}

// addable lists what can be added and is not switched off, each with its unit, and sleep with its own tool.
func (s *service) addable() []string {
	var out []string
	for _, k := range kinds.All {
		if k.Log == "" {
			continue
		}
		name := k.Name
		if k.Pair != "" {
			name = kinds.BloodPressure
		}
		if s.Settings.OffLog[name] {
			continue
		}
		how := k.Unit
		if k.Area == kinds.Sleep {
			how = "with add_sleep"
		}
		out = append(out, name+" ("+how+")")
	}
	return out
}

// span reads the dates of a question: from days before to where from is left
// out, and up to now where to is. A date as to includes that day.
func (s *service) span(from, to string, days int) (start, end time.Time, err error) {
	end = s.now()
	if to != "" {
		var dateOnly bool
		if end, dateOnly, err = s.parse(to); err != nil {
			return start, end, err
		}
		if dateOnly {
			end = totals.DayStart(end.Year(), end.Month(), end.Day()+1, s.Settings.Zone)
		}
	}
	if from != "" {
		if start, _, err = s.parse(from); err != nil {
			return start, end, err
		}
	} else {
		last := end.Add(-time.Nanosecond).In(s.Settings.Zone)
		start = totals.DayStart(last.Year(), last.Month(), last.Day()-days+1, s.Settings.Zone)
	}
	if !start.Before(end) {
		return start, end, refusal("from must be before to.")
	}
	return start, end, nil
}

// parse reads a date or a time, in the person's zone where it names none. Its
// error does not repeat what it was given.
func (s *service) parse(value string) (t time.Time, dateOnly bool, err error) {
	if t, err = time.Parse(time.DateOnly, value); err == nil {
		return totals.DayStart(t.Year(), t.Month(), t.Day(), s.Settings.Zone), true, nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04Z07:00", "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04"} {
		if t, err = time.ParseInLocation(layout, value, s.Settings.Zone); err == nil {
			return t, false, nil
		}
	}
	return time.Time{}, false, refusal("Write dates as 2026-01-31 and times as 2026-01-31T08:15.")
}
