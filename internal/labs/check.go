package labs

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rossetv/health-mcp/internal/model"
)

// result is one line of a blood test as Claude gives and gets it: model.Result with names in JSON.
type result struct {
	Name       string   `json:"name" jsonschema:"the test, such as Ferritin, named as in earlier blood tests"`
	LOINC      string   `json:"loinc,omitempty" jsonschema:"the LOINC code such as 2276-4; leave out if unsure"`
	Value      *float64 `json:"value,omitempty" jsonschema:"the number; leave out where the result is a word"`
	Comparator string   `json:"comparator,omitempty" jsonschema:"<, <=, > or >= where the lab gives a bound, not an exact number"`
	Text       string   `json:"text,omitempty" jsonschema:"the result where it is a word, such as Negative"`
	Unit       string   `json:"unit,omitempty" jsonschema:"as the lab writes it, such as ng/mL"`
	Low        *float64 `json:"low,omitempty" jsonschema:"the low end of the reference range"`
	High       *float64 `json:"high,omitempty" jsonschema:"the high end of the reference range"`
	Range      string   `json:"range,omitempty" jsonschema:"the reference range in the lab's words, where two numbers cannot say it"`
}

const (
	maxResults = 200
	maxText    = 200
)

var loincForm = regexp.MustCompile(`^[0-9]{1,7}-[0-9]$`)

// takenOn checks the date of a blood test.
func (l *Labs) takenOn(ctx context.Context, date string) (string, error) {
	date = strings.TrimSpace(date)
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return "", refusal("date must be a day as YYYY-MM-DD")
	}
	zone, err := l.p.Store.Zone(ctx, l.p.Settings.Zone)
	if err != nil {
		return "", err
	}
	if date > time.Now().In(zone).Format(time.DateOnly) {
		return "", refusal("date is in the future")
	}
	return date, nil
}

// check refuses the whole test for one bad result, so that none is saved in part.
func check(given []result) ([]model.Result, error) {
	if len(given) == 0 || len(given) > maxResults {
		return nil, refusal(fmt.Sprintf("a blood test has 1 to %d results", maxResults))
	}
	var out []model.Result
	for i, r := range given {
		var problem string
		for _, s := range []*string{&r.Name, &r.LOINC, &r.Comparator, &r.Text, &r.Unit, &r.Range} {
			*s = strings.TrimSpace(*s)
			if utf8.RuneCountInString(*s) > maxText || strings.ContainsFunc(*s, unicode.IsControl) {
				problem = fmt.Sprintf("each text is one line of at most %d characters", maxText)
			}
		}
		switch {
		case problem != "":
		case r.Name == "":
			problem = "it has no name"
		case r.LOINC != "" && !validLOINC(r.LOINC):
			problem = "the LOINC code is wrong, going by its check digit; leave loinc out if unsure"
		case (r.Value == nil) == (r.Text == ""):
			problem = "give either a number as value or a word as text"
		case r.Comparator != "" && !slices.Contains([]string{"<", "<=", ">", ">="}, r.Comparator):
			problem = "comparator is <, <=, > or >="
		case r.Comparator != "" && r.Value == nil:
			problem = "a comparator needs a value"
		case r.Low != nil && r.High != nil && *r.Low >= *r.High:
			problem = "low must be below high"
		}
		if problem != "" {
			return nil, refusal(fmt.Sprintf("result %d: %s. Nothing was saved", i+1, problem))
		}
		out = append(out, model.Result(r))
	}
	return out, nil
}

// validLOINC checks the last digit, which is the Luhn digit of the ones before it.
func validLOINC(code string) bool {
	if !loincForm.MatchString(code) {
		return false
	}
	number, last, _ := strings.Cut(code, "-")
	sum := 0
	for i := range len(number) {
		d := int(number[len(number)-1-i] - '0')
		if i%2 == 0 {
			d *= 2
		}
		sum += d/10 + d%10
	}
	return (10-sum%10)%10 == int(last[0]-'0')
}
