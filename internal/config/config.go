// Package config reads the settings of the service and the files the person puts beside it.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
)

// SecretsDir holds the files PhoneKey and Patient read.
const SecretsDir = "/run/secrets"

var (
	teamForm     = regexp.MustCompile(`^([a-z0-9-]+\.)+cloudflareaccess\.com$`)
	audienceForm = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Load reads the settings from the environment. Its error names everything
// missing or wrong, one to a line, and never a value.
func Load() (model.Settings, error) {
	return load(os.Getenv)
}

func load(getenv func(string) string) (model.Settings, error) {
	var problems []error
	wrong := func(name, state, want string) {
		problems = append(problems, fmt.Errorf("%s is %s: it must be %s", name, state, want))
	}
	read := func(name string, good func(string) bool, want string) string {
		value := getenv(name)
		switch {
		case value == "":
			wrong(name, "missing", want)
		case !good(value):
			wrong(name, "wrong", want)
		default:
			return value
		}
		return ""
	}

	s := model.Settings{
		Site:      read("HEALTH_SITE", isSite, "the site's address in lower case, such as https://health.example.com, with nothing after the host"),
		Team:      read("HEALTH_ACCESS_TEAM", teamForm.MatchString, "the Access team's host, such as example.cloudflareaccess.com"),
		Audiences: map[model.Part]string{},
	}

	settingOf := map[string]string{}
	for _, a := range []struct {
		name string
		part model.Part
	}{
		{"HEALTH_AUDIENCE_SITE", model.Site},
		{"HEALTH_AUDIENCE_MCP", model.MCP},
		{"HEALTH_AUDIENCE_SYNC", model.Sync},
	} {
		tag := read(a.name, audienceForm.MatchString, "the audience tag of its Access application, 64 characters from 0-9 and a-f")
		if tag == "" {
			continue
		}
		if other, taken := settingOf[tag]; taken {
			problems = append(problems, fmt.Errorf("%s is the same as %s: each part needs an Access application of its own, or a proof for one opens the other", a.name, other))
			continue
		}
		settingOf[tag] = a.name
		s.Audiences[a.part] = tag
	}

	owners := read("HEALTH_OWNER", isAddresses, "the owner's e-mail address, or several with commas between them")
	s.Owners = list(owners)

	zone := read("HEALTH_TIME_ZONE", func(v string) bool {
		// "Local" is whatever the machine happens to be set to.
		_, err := time.LoadLocation(v)
		return err == nil && v != "Local"
	}, "the name of a time zone, such as Europe/London")
	if zone != "" {
		s.Zone, _ = time.LoadLocation(zone)
	}

	var ok bool
	if s.OffRead, s.OffLog, ok = off(getenv("HEALTH_OFF")); !ok {
		wrong("HEALTH_OFF", "wrong", offWords())
	}

	if len(problems) > 0 {
		return model.Settings{}, errors.Join(problems...)
	}
	return s, nil
}

func isSite(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Hostname() != "" && value == "https://"+strings.ToLower(u.Host)
}

func list(value string) []string {
	return strings.Fields(strings.ReplaceAll(value, ",", " "))
}

func isAddresses(value string) bool {
	addresses := list(value)
	for _, address := range addresses {
		parsed, err := mail.ParseAddress(address)
		if err != nil || parsed.Address != address {
			return false
		}
	}
	return len(addresses) > 0
}

// offWords says what HEALTH_OFF takes, from the table of kinds.
func offWords() string {
	var names, readOnly []string
	for _, k := range kinds.All {
		names = append(names, k.Name)
		// Diastolic is added as half of blood pressure.
		if k.Log == "" && k.Name != "diastolic" {
			readOnly = append(readOnly, k.Name)
		}
	}
	return fmt.Sprintf("read: or log: and a kind's name for each, with spaces between, such as read:cardio_fitness log:water. The names are %s and %s; log: takes none of %s",
		strings.Join(names, ", "), kinds.BloodPressure, strings.Join(readOnly, ", "))
}

func off(value string) (read, log map[string]bool, ok bool) {
	read, log = map[string]bool{}, map[string]bool{}
	for _, word := range strings.Fields(value) {
		action, name, _ := strings.Cut(word, ":")
		k, found := kinds.ByName(name)
		switch {
		case action == "read" && found:
			read[name] = true
		// Its two values are read one by one.
		case action == "read" && name == kinds.BloodPressure:
			read["systolic"], read["diastolic"] = true, true
		// Blood pressure is logged by the systolic row, so any of its names switches it off.
		case action == "log" && (name == kinds.BloodPressure || name == "systolic" || name == "diastolic"):
			log[kinds.BloodPressure], log["systolic"] = true, true
		case action == "log" && k.Log != "":
			log[name] = true
		default:
			return nil, nil, false
		}
	}
	return read, log, true
}

// PhoneKey reads the phone's key, the id and the secret of its service token,
// from the folder dir. It is read at each use, so that a new one needs no restart.
func PhoneKey(dir string) (id, secret string, err error) {
	content, err := readFile(dir, "phone-key", "the id and the secret of the phone's service token, on one line")
	if err != nil {
		return "", "", err
	}
	line := strings.TrimSpace(string(content))
	fields := strings.Fields(line)
	if len(fields) != 2 || strings.ContainsAny(line, "\r\n") {
		return "", "", errors.New("phone-key is wrong: it must hold the id and the secret of the phone's service token, on one line with a space between")
	}
	return fields[0], fields[1], nil
}

// Patient reads who a blood test file names from the folder dir, at each use.
func Patient(dir string) (model.Patient, error) {
	content, err := readFile(dir, "person.json", "the person's given name, family name and date of birth")
	if err != nil {
		return model.Patient{}, err
	}
	var file struct {
		Given     string `json:"given"`
		Family    string `json:"family"`
		BirthDate string `json:"birth_date"`
	}
	// The decoder's error can quote the file, so it is not passed on.
	if json.Unmarshal(content, &file) != nil {
		return model.Patient{}, errors.New(`person.json is wrong: it must be JSON such as {"given": "Alex", "family": "Sample", "birth_date": "1990-01-31"}`)
	}
	p := model.Patient{
		Given:     strings.TrimSpace(file.Given),
		Family:    strings.TrimSpace(file.Family),
		BirthDate: strings.TrimSpace(file.BirthDate),
	}
	var problems []error
	if p.Given == "" {
		problems = append(problems, errors.New("person.json: given is missing"))
	}
	if p.Family == "" {
		problems = append(problems, errors.New("person.json: family is missing"))
	}
	// Dates in this form sort as text.
	if _, err := time.Parse(time.DateOnly, p.BirthDate); err != nil || p.BirthDate >= time.Now().Format(time.DateOnly) {
		problems = append(problems, errors.New("person.json: birth_date is missing or wrong: it must be a past date such as 1990-01-31"))
	}
	if len(problems) > 0 {
		return model.Patient{}, errors.Join(problems...)
	}
	return p, nil
}

func readFile(dir, name, holds string) ([]byte, error) {
	content, err := os.ReadFile(filepath.Join(dir, name))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("%s is missing: it must hold %s: %w", name, holds, fs.ErrNotExist)
	case err != nil:
		return nil, fmt.Errorf("%s cannot be read: %w", name, err)
	}
	return content, nil
}
