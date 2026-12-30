package shortcut

import (
	"bytes"
	"reflect"
	"regexp"
	"testing"
)

func TestTheShortcutBringsAnAutomationForEachApp(t *testing.T) {
	t.Parallel()
	claude := map[string]any{"BundleIdentifier": "com.anthropic.claude", "Name": "Claude"}
	duet := map[string]any{"BundleIdentifier": "com.anthropic.aibo", "Name": "Claude Duet"}
	health := map[string]any{"BundleIdentifier": "com.apple.Health", "Name": "Health"}
	var want []any
	for _, selected := range []any{claude, duet, health} {
		want = append(want, []any{"WFAppInFocusTrigger", map[string]any{"WFAppState": "both", "WFSelectedApps": selected}})
	}

	rows, _ := get(open(t).root, "WFWorkflowTriggers").([]any)
	var got []any
	uuids := map[string]bool{}
	form := regexp.MustCompile(`^[0-9A-F]{8}(-[0-9A-F]{4}){3}-[0-9A-F]{12}$`)
	for _, row := range rows {
		got = append(got, []any{get(row, "WFTriggerIdentifier"), get(row, "WFTriggerSerializedParameters")})
		uuid := asString(get(row, "WFTriggerUUID"))
		if !form.MatchString(uuid) || uuids[uuid] {
			t.Errorf("the UUID %q is not a capital one of its own", uuid)
		}
		uuids[uuid] = true
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the rows are\n%v\nwant\n%v", got, want)
	}
}

// An automation hands over the app's name as input, which no action may take.
func TestNoActionTakesTheShortcutsInput(t *testing.T) {
	t.Parallel()
	if bytes.Contains(parsed(), []byte("ExtensionInput")) {
		t.Error("an action uses the Shortcut Input")
	}
}
