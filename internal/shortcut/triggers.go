package shortcut

import "fmt"

// The states of an app that each make a row of their own. "opened" and
// "closed" in two entries give the two rows the single "both" stands for.
var appStates = []string{"both"}

// triggers gives the automations the Shortcut arrives with: the apps', then one
// for each time of day. All arrive switched off. The UUIDs are made up and
// fixed, so that the file comes out the same each time.
func triggers() []any {
	var rows []any
	add := func(kind string, params dict) {
		rows = append(rows, dict{
			"WFTriggerIdentifier":           kind,
			"WFTriggerUUID":                 fmt.Sprintf("5EA1D000-0000-4000-8000-%012d", len(rows)+1),
			"WFTriggerSerializedParameters": params,
		})
	}
	for _, app := range []dict{
		{"BundleIdentifier": "com.anthropic.aibo", "Name": "Claude Duet"},
		{"BundleIdentifier": "com.apple.Health", "Name": "Health"},
	} {
		for _, state := range appStates {
			add("WFAppInFocusTrigger", dict{"WFAppState": state, "WFSelectedApps": app})
		}
	}
	for hour := 8; hour <= 22; hour += 2 {
		add("WFTimeOfDayTrigger", dict{"WFTimeComponents": dict{"hour": hour, "minute": 0}})
	}
	return rows
}
