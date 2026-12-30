package phone

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/totals"
)

// columns is one kind as the Shortcut sends it: each field is a list as text,
// with a line for each reading, in the same order.
type columns struct {
	Kind   string `json:"kind"`
	Value  string `json:"value"`
	Unit   string `json:"unit"`
	Start  string `json:"start"`
	End    string `json:"end"`
	Source string `json:"source"`
	// The sums of a source that is a Watch, or may be one, on its own.
	Watch  *columns `json:"watch,omitempty"`
	Watch2 *columns `json:"watch2,omitempty"`
}

// Why a kind is not taken. None may quote what the phone sent.
const (
	wrongKind    = "the phone sent another kind under this name"
	wrongUnit    = "the phone sent a unit this kind does not have"
	wrongColumns = "the lists the phone sent differ in length"
	wrongNumber  = "the phone sent a number that cannot be read for certain"
	wrongDate    = "the phone sent a date that cannot be read"
	wrongStage   = "the phone sent sleep without its stage"
	unknownStage = "the phone sent a sleep stage this server does not know"
)

// read turns the lists into readings, or says why the whole kind is refused.
// skipped dates those left out for a value below zero, which no kind can have but
// Health takes from any app.
func read(k kinds.Kind, c columns, decimal byte) (rows []model.Sample, skipped []time.Time, reason string) {
	names := lines(c.Kind, -1)
	n := len(names)
	value, start, end := lines(c.Value, n), lines(c.Start, n), lines(c.End, n)
	unit, source := lines(c.Unit, n), lines(c.Source, n)
	for _, name := range names {
		if name = strings.TrimSpace(name); name != k.Find && !slices.Contains(k.Also, name) {
			return nil, nil, wrongKind
		}
	}
	// Sleep is the kind without a unit: its value is the stage.
	stages := k.Unit == ""
	if unit == nil && stages {
		unit = make([]string, n)
	}
	if source == nil {
		source = make([]string, n)
	}
	if len(value) != n || len(start) != n || len(end) != n || len(source) != n {
		return nil, nil, wrongColumns
	}
	if unit == nil && n > 0 {
		return nil, nil, wrongUnit
	}
	if len(unit) != n {
		return nil, nil, wrongColumns
	}

	var signs signs
	for i := range n {
		row := model.Sample{Kind: k.Name, Source: model.SourceName(source[i])}
		var errStart, errEnd error
		row.Start, errStart = time.Parse(time.RFC3339, strings.TrimSpace(start[i]))
		row.End, errEnd = time.Parse(time.RFC3339, strings.TrimSpace(end[i]))
		if errStart != nil || errEnd != nil || row.End.Before(row.Start) {
			return nil, nil, wrongDate
		}
		if stages {
			if row.Text = strings.TrimSpace(value[i]); row.Text == "" {
				return nil, nil, wrongStage
			}
			// The whole kind: leaving out the one reading would erase what is stored of its time.
			if !totals.KnownStage(row.Text) {
				return nil, nil, unknownStage
			}
		} else {
			text := strings.TrimSpace(value[i])
			size := strings.TrimLeft(text, "-\u2212")
			number, err := signs.number(size, decimal)
			if err != nil || len([]rune(text)) > len([]rune(size))+1 {
				return nil, nil, wrongNumber
			}
			var ok bool
			if row.Value, ok = kinds.Convert(number, strings.TrimSpace(unit[i]), k.Unit); !ok {
				return nil, nil, wrongUnit
			}
			if size != text {
				skipped = append(skipped, row.Start)
				continue
			}
		}
		rows = append(rows, row)
	}
	if signs.disagree() {
		return nil, nil, wrongNumber
	}
	return rows, skipped, ""
}

// lines splits a list, without the empty line a list may end in. Where the
// number of lines is known to be n, an empty last one that belongs to them stays.
// An empty text is no list. What is past maxLines stays in the last line, which
// then reads as nothing: a line is some 16 bytes however short its text.
func lines(text string, n int) []string {
	if text == "" {
		return nil
	}
	all := strings.SplitN(strings.ReplaceAll(text, "\r\n", "\n"), "\n", maxLines)
	if last := len(all) - 1; all[last] == "" && len(all) != n {
		all = all[:last]
	}
	return all
}

// watchSums reads the hourly sums of each source that the server named, or says why
// the kind is refused.
func watchSums(k kinds.Kind, sent columns, decimal byte) (named [][]model.Sample, reason string) {
	for _, part := range []*columns{sent.Watch, sent.Watch2} {
		if part == nil {
			part = &columns{}
		}
		sums, _, reason := read(k, *part, decimal)
		if reason != "" {
			return nil, reason
		}
		named = append(named, sums)
	}
	return named, ""
}

// signs is what the numbers of one list show of the two signs, . and ,
type signs struct{ decimal, group [2]bool }

func (s *signs) disagree() bool {
	return s.decimal[0] && s.decimal[1] || s.group[0] && s.group[1] ||
		s.decimal[0] && s.group[0] || s.decimal[1] && s.group[1]
}

func which(sign byte) int {
	if sign == '.' {
		return 0
	}
	return 1
}

// decimalSign reads from 1234.5 as the phone writes it what it puts before the
// decimals, 0 where that cannot be told.
func decimalSign(written string) byte {
	i := strings.LastIndexAny(written, ".,")
	if i < 0 || i != len(written)-2 {
		return 0
	}
	return written[i]
}

var errNumber = errors.New("not a number that can be read")

// Shortcuts writes a value under 0.0001 with an exponent, as in 5e-05.
var exponent = regexp.MustCompile(`^[0-9]([.,][0-9]+)?[eE]-[0-9]{1,3}$`)

// number reads one value. phone is the phone's decimal sign, which settles only
// what the text itself leaves open, as in 1,234.
func (s *signs) number(text string, phone byte) (float64, error) {
	text = strings.TrimSpace(text)
	if m := exponent.FindStringSubmatch(text); m != nil {
		if m[1] != "" {
			s.decimal[which(m[1][0])] = true
		}
		return strconv.ParseFloat(strings.Replace(text, ",", ".", 1), 64)
	}
	runes := []rune(text)
	var plain []byte
	for i, r := range runes {
		switch {
		case r >= '0' && r <= '9' || r == '.' || r == ',':
			plain = append(plain, byte(r))
		// Spaces and apostrophes group, between digits only.
		case (unicode.IsSpace(r) || r == '\'' || r == '’') && i > 0 && i < len(runes)-1 &&
			unicode.IsDigit(runes[i-1]) && unicode.IsDigit(runes[i+1]):
		default:
			return 0, errNumber
		}
	}
	n := string(plain)
	first, last := strings.IndexAny(n, ".,"), strings.LastIndexAny(n, ".,")
	if n == "" || first == 0 || last == len(n)-1 {
		return 0, errNumber
	}
	if first < 0 {
		return strconv.ParseFloat(n, 64)
	}

	sign := n[last]
	var decimal bool
	switch {
	case strings.ContainsRune(n, '.') && strings.ContainsRune(n, ','):
		decimal = true
	case first != last:
		decimal = false
	// Not three digits after it, or no group of one to three before it.
	case len(n)-last-1 != 3 || last > 3 || n[0] == '0':
		decimal = true
	case phone == 0:
		return 0, errNumber
	default:
		decimal = phone == sign
	}

	whole, fraction := n, ""
	if decimal {
		whole, fraction = n[:last], n[last+1:]
		s.decimal[which(sign)] = true
	}
	if i := strings.IndexAny(whole, ".,"); i >= 0 {
		group := whole[i : i+1]
		if decimal && group[0] == sign {
			return 0, errNumber
		}
		parts := strings.Split(whole, group)
		for j, part := range parts {
			if j == 0 && (part == "" || len(part) > 3) || j > 0 && len(part) != 3 {
				return 0, errNumber
			}
		}
		s.group[which(group[0])] = true
		whole = strings.Join(parts, "")
	}
	return strconv.ParseFloat(whole+"."+fraction, 64)
}
