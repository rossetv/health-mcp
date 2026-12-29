package config

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
)

var good = map[string]string{
	"HEALTH_SITE":          "https://health.example.com",
	"HEALTH_ACCESS_TEAM":   "example.cloudflareaccess.com",
	"HEALTH_AUDIENCE_SITE": strings.Repeat("a", 64),
	"HEALTH_AUDIENCE_MCP":  strings.Repeat("b", 64),
	"HEALTH_AUDIENCE_SYNC": strings.Repeat("c", 64),
	"HEALTH_OWNER":         "person@example.com",
	"HEALTH_TIME_ZONE":     "Europe/London",
}

func env(changes map[string]string) func(string) string {
	settings := maps.Clone(good)
	maps.Copy(settings, changes)
	return func(name string) string { return settings[name] }
}

func TestEachSettingIsReadIntoItsOwnPlace(t *testing.T) {
	t.Parallel()
	s, err := load(env(map[string]string{"HEALTH_OWNER": "person@example.com, other@example.com"}))
	if err != nil {
		t.Fatal(err)
	}
	if s.Site != good["HEALTH_SITE"] || s.Team != good["HEALTH_ACCESS_TEAM"] || s.Zone.String() != "Europe/London" {
		t.Errorf("got %q, %q and %v", s.Site, s.Team, s.Zone)
	}
	want := map[model.Part]string{
		model.Site: good["HEALTH_AUDIENCE_SITE"],
		model.MCP:  good["HEALTH_AUDIENCE_MCP"],
		model.Sync: good["HEALTH_AUDIENCE_SYNC"],
	}
	if !maps.Equal(s.Audiences, want) {
		t.Errorf("the audience tags are %v", s.Audiences)
	}
	if !slices.Equal(s.Owners, []string{"person@example.com", "other@example.com"}) {
		t.Errorf("the owners are %v", s.Owners)
	}
}

func TestAWrongSettingIsNamedAndItsValueIsNot(t *testing.T) {
	t.Parallel()
	for name, values := range map[string][]string{
		"HEALTH_SITE":          {"", "health.example.com", "http://health.example.com", "https://health.example.com/", "https://Health.example.com"},
		"HEALTH_ACCESS_TEAM":   {"", "https://example.cloudflareaccess.com", "cloudflareaccess.com", "example.cloudflareaccess.com.example.test"},
		"HEALTH_AUDIENCE_SITE": {"", "replace-with-the-site-audience", strings.Repeat("a", 65)},
		"HEALTH_AUDIENCE_MCP":  {""},
		"HEALTH_AUDIENCE_SYNC": {""},
		"HEALTH_OWNER":         {"", " , ", "person", "person@example.com nobody", "Alex Sample <person@example.com>"},
		"HEALTH_TIME_ZONE":     {"", "Local", "Europe/Nowhere"},
		"HEALTH_OFF":           {"water", "log:nothing", "write:water", "read:nothing", "log:water,read:steps"},
	} {
		// The same words for every wrong value: none of it is repeated.
		said := map[string]bool{}
		for _, value := range values {
			_, err := load(env(map[string]string{name: value}))
			switch {
			case err == nil:
				t.Errorf("%s=%q is taken", name, value)
			case !strings.HasPrefix(err.Error(), name+" "):
				t.Errorf("%s=%q: the error is %q", name, value, err)
			case value != "":
				said[err.Error()] = true
			}
		}
		if len(said) > 1 {
			t.Errorf("%s: the error changes with the value: %v", name, said)
		}
	}
}

func TestEveryProblemIsNamedAtOnce(t *testing.T) {
	t.Parallel()
	_, err := load(func(string) string { return "" })
	if err == nil {
		t.Fatal("no error")
	}
	for name := range good {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("%s is not named in %q", name, err)
		}
	}
}

func TestTheThreeAudiencesMustDiffer(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{
		{"HEALTH_AUDIENCE_SITE", "HEALTH_AUDIENCE_MCP"},
		{"HEALTH_AUDIENCE_SITE", "HEALTH_AUDIENCE_SYNC"},
		{"HEALTH_AUDIENCE_MCP", "HEALTH_AUDIENCE_SYNC"},
	} {
		_, err := load(env(map[string]string{pair[1]: good[pair[0]]}))
		if err == nil || !strings.Contains(err.Error(), pair[0]) || !strings.Contains(err.Error(), pair[1]) {
			t.Errorf("%v with one tag: %v", pair, err)
		} else if strings.Contains(err.Error(), good[pair[0]]) {
			t.Errorf("the error holds the tag: %v", err)
		}
	}
}

func TestOffSwitchesReadingAndLoggingApart(t *testing.T) {
	t.Parallel()
	s, err := load(env(map[string]string{"HEALTH_OFF": "read:cardio_fitness log:water"}))
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(s.OffRead, map[string]bool{"cardio_fitness": true}) || !maps.Equal(s.OffLog, map[string]bool{"water": true}) {
		t.Errorf("off to read %v, off to log %v", s.OffRead, s.OffLog)
	}
}

// Switching off what is never added would only look as if it had done something.
func TestAKindThatCannotBeAddedIsNotTakenToBeSwitchedOffForAdding(t *testing.T) {
	t.Parallel()
	for _, k := range kinds.All {
		// Diastolic is added as half of blood pressure.
		if k.Log != "" || k.Name == "diastolic" {
			continue
		}
		if _, err := load(env(map[string]string{"HEALTH_OFF": "log:" + k.Name})); err == nil {
			t.Errorf("log:%s is taken", k.Name)
		}
	}
}

func TestBloodPressureIsSwitchedOffUnderAnyOfItsNames(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"log:blood_pressure", "log:systolic", "log:diastolic"} {
		s, err := load(env(map[string]string{"HEALTH_OFF": value}))
		if err != nil {
			t.Fatal(err)
		}
		if !s.OffLog["systolic"] || !s.OffLog[kinds.BloodPressure] {
			t.Errorf("%s: off to log %v", value, s.OffLog)
		}
	}
}

func TestReadingBloodPressureIsSwitchedOffForBothItsValues(t *testing.T) {
	t.Parallel()
	s, err := load(env(map[string]string{"HEALTH_OFF": "read:blood_pressure"}))
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(s.OffRead, map[string]bool{"systolic": true, "diastolic": true}) || len(s.OffLog) != 0 {
		t.Errorf("off to read %v, off to log %v", s.OffRead, s.OffLog)
	}
}

func TestAnUnknownWordToSwitchOffIsAnsweredWithTheNamesThereAre(t *testing.T) {
	t.Parallel()
	_, err := load(env(map[string]string{"HEALTH_OFF": "read:nothing"}))
	if err == nil {
		t.Fatal("taken")
	}
	names := []string{"read:", "log:", kinds.BloodPressure}
	for _, k := range kinds.All {
		names = append(names, k.Name)
	}
	for _, name := range names {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("%s is not named in %q", name, err)
		}
	}
}

func put(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestThePhoneKeyIsReadAtEachUse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, _, err := PhoneKey(dir); !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "phone-key") {
		t.Fatalf("with no file: %v", err)
	}
	for _, key := range [][2]string{{"first.access", "one"}, {"second.access", "two"}} {
		put(t, dir, "phone-key", key[0]+" "+key[1]+"\n")
		id, secret, err := PhoneKey(dir)
		if err != nil || id != key[0] || secret != key[1] {
			t.Errorf("got %q, %q, %v", id, secret, err)
		}
	}
}

func TestAPhoneKeyOfTheWrongShapeOpensNothingAndIsNotRepeated(t *testing.T) {
	t.Parallel()
	for _, content := range []string{"", "   \n", "lonely", "made-up-id\nmade-up-secret", "made-up-id made-up-secret more"} {
		dir := t.TempDir()
		put(t, dir, "phone-key", content)
		id, secret, err := PhoneKey(dir)
		if err == nil || id != "" || secret != "" {
			t.Errorf("%q: got %q, %q, %v", content, id, secret, err)
		} else if strings.Contains(err.Error(), "made-up") || strings.Contains(err.Error(), "lonely") {
			t.Errorf("the error holds the key: %v", err)
		}
	}
}

func TestThePersonIsReadAtEachUse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := Patient(dir); !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "person.json") {
		t.Fatalf("with no file: %v", err)
	}
	for _, given := range []string{"Alex", "Sam"} {
		put(t, dir, "person.json", `{"given":"`+given+`","family":"Sample","birth_date":"1990-01-31"}`)
		p, err := Patient(dir)
		if want := (model.Patient{Given: given, Family: "Sample", BirthDate: "1990-01-31"}); err != nil || p != want {
			t.Errorf("got %+v, %v", p, err)
		}
	}
}

func TestAWrongPersonFileSaysWhatIsMissingAndNoValue(t *testing.T) {
	t.Parallel()
	for content, named := range map[string][]string{
		`{}`: {"given", "family", "birth_date"},
		`{"given":"Robin","family":" ","birth_date":"28/02/1985"}`:     {"family", "birth_date"},
		`{"given":"Robin","family":"Other","birth_date":"1985-02-30"}`: {"birth_date"},
		`{"given":"Robin","family":"Other","birth_date":"2985-02-28"}`: {"birth_date"},
		`Robin Other`: {"JSON"},
	} {
		dir := t.TempDir()
		put(t, dir, "person.json", content)
		p, err := Patient(dir)
		if err == nil || p != (model.Patient{}) {
			t.Errorf("%s: got %+v, %v", content, p, err)
			continue
		}
		for _, word := range named {
			if !strings.Contains(err.Error(), word) {
				t.Errorf("%s: %q does not name %s", content, err, word)
			}
		}
		for _, value := range []string{"Robin", "Other", "28/02", "1985"} {
			if strings.Contains(err.Error(), value) {
				t.Errorf("the error holds a value: %v", err)
			}
		}
	}
}
