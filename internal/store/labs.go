package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/rossetv/health-mcp/internal/card"
	"github.com/rossetv/health-mcp/internal/model"
)

// linkLife is how long a blood test's link works.
const linkLife = time.Hour

func queryTests(ctx context.Context, tx *sql.Tx, where string, args ...any) ([]model.BloodTest, error) {
	tests, err := list(ctx, tx, func(scan func(...any) error) (t model.BloodTest, err error) {
		return t, scan(&t.ID, &t.Date, &t.Lab, &t.Revision)
	}, `SELECT id, date, lab, revision FROM blood_tests `+where, args...)
	if err != nil {
		return nil, err
	}
	for i := range tests {
		tests[i].Results, err = list(ctx, tx, func(scan func(...any) error) (r model.Result, err error) {
			return r, scan(&r.Name, &r.LOINC, &r.Value, &r.Comparator, &r.Text, &r.Unit, &r.Low, &r.High, &r.Range)
		}, `SELECT name, loinc, value, comparator, text, unit, low, high, range FROM results WHERE test = ? ORDER BY n`, tests[i].ID)
		if err != nil {
			return nil, err
		}
	}
	return tests, nil
}

func oneTest(ctx context.Context, tx *sql.Tx, where string, args ...any) (model.BloodTest, error) {
	tests, err := queryTests(ctx, tx, where, args...)
	if err != nil {
		return model.BloodTest{}, err
	}
	if len(tests) == 0 {
		return model.BloodTest{}, model.ErrNotFound
	}
	return tests[0], nil
}

func insertResults(ctx context.Context, tx *sql.Tx, test string, results []model.Result) error {
	for n, r := range results {
		if err := exec(ctx, tx, `INSERT INTO results VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			test, n, r.Name, r.LOINC, r.Value, r.Comparator, r.Text, r.Unit, r.Low, r.High, r.Range); err != nil {
			return err
		}
	}
	return nil
}

// SameResults compares two sets of results in any order.
func SameResults(a, b []model.Result) bool {
	text := func(results []model.Result) []string {
		var all []string
		for _, r := range results {
			line, _ := json.Marshal(r)
			all = append(all, string(line))
		}
		slices.SortFunc(all, cmp.Compare)
		return all
	}
	return slices.Equal(text(a), text(b))
}

// sameReadings says whether two sets of results, in any order, can be two
// readings of one report. A range and the lab's spelling can each be read one
// time and not the next, and so can a code, but two codes that differ are two tests.
func sameReadings(a, b []model.Result) bool {
	if len(a) != len(b) {
		return false
	}
	alike := func(x, y model.Result) bool {
		return strings.EqualFold(x.Name, y.Name) && x.Comparator == y.Comparator && x.Text == y.Text &&
			card.SameUnit(x.Unit) == card.SameUnit(y.Unit) &&
			(x.Value == nil) == (y.Value == nil) && (x.Value == nil || *x.Value == *y.Value)
	}
	paired, taken := make([]bool, len(a)), make([]bool, len(b))
	left := len(a)
	// Equal codes pair first, so that a left-out code is not spent on a result that has its own match.
	for _, codes := range []func(x, y string) bool{
		func(x, y string) bool { return x != "" && x == y },
		func(x, y string) bool { return (x == "") != (y == "") },
		func(x, y string) bool { return x == "" && y == "" },
	} {
		for i, x := range a {
			for j, y := range b {
				if !paired[i] && !taken[j] && codes(x.LOINC, y.LOINC) && alike(x, y) {
					paired[i], taken[j] = true, true
					left--
				}
			}
		}
	}
	return left == 0
}

// SaveBloodTest saves a new test. Where one of the same date has the same
// names, values and units it saves nothing, and gives that one and true.
func (s *Store) SaveBloodTest(ctx context.Context, t model.BloodTest) (saved model.BloodTest, existed bool, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		sameDay, err := queryTests(ctx, tx, `WHERE date = ?`, t.Date)
		if err != nil {
			return err
		}
		for _, other := range sameDay {
			if sameReadings(other.Results, t.Results) {
				saved, existed = other, true
				return nil
			}
		}
		saved = t
		saved.ID, saved.Revision = newID(), 1
		if err := exec(ctx, tx, `INSERT INTO blood_tests VALUES (?, ?, ?, ?)`, saved.ID, saved.Date, saved.Lab, saved.Revision); err != nil {
			return err
		}
		return insertResults(ctx, tx, saved.ID, saved.Results)
	})
	if err != nil {
		return model.BloodTest{}, false, err
	}
	return saved, existed, nil
}

// ReplaceBloodTest puts t in place of the test with its ID and ends its links.
func (s *Store) ReplaceBloodTest(ctx context.Context, t model.BloodTest) (model.BloodTest, error) {
	err := s.write(ctx, func(tx *sql.Tx) error {
		old, err := oneTest(ctx, tx, `WHERE id = ?`, t.ID)
		if err != nil {
			return err
		}
		t.Revision = old.Revision + 1
		if err := exec(ctx, tx, `UPDATE blood_tests SET date = ?, lab = ?, revision = ? WHERE id = ?`, t.Date, t.Lab, t.Revision, t.ID); err != nil {
			return err
		}
		if err := exec(ctx, tx, `DELETE FROM results WHERE test = ?`, t.ID); err != nil {
			return err
		}
		if err := exec(ctx, tx, `DELETE FROM links WHERE test = ?`, t.ID); err != nil {
			return err
		}
		return insertResults(ctx, tx, t.ID, t.Results)
	})
	if err != nil {
		return model.BloodTest{}, err
	}
	return t, nil
}

// RemoveBloodTest removes a test, its results and its links.
func (s *Store) RemoveBloodTest(ctx context.Context, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := oneTest(ctx, tx, `WHERE id = ?`, id); err != nil {
			return err
		}
		return exec(ctx, tx, `DELETE FROM blood_tests WHERE id = ?`, id)
	})
}

// BloodTest gives one test.
func (s *Store) BloodTest(ctx context.Context, id string) (t model.BloodTest, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		t, err = oneTest(ctx, tx, `WHERE id = ?`, id)
		return err
	})
	return t, err
}

// BloodTests gives every test, the earliest date first.
func (s *Store) BloodTests(ctx context.Context) (tests []model.BloodTest, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		tests, err = queryTests(ctx, tx, `ORDER BY date, rowid`)
		return err
	})
	return tests, err
}

func hashed(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// NewLink makes the token of a link to a test, which only its hash is kept of.
func (s *Store) NewLink(ctx context.Context, test string) (token string, expires time.Time, err error) {
	random := make([]byte, 32)
	// Read never fails.
	_, _ = rand.Read(random)
	token = base64.RawURLEncoding.EncodeToString(random)
	expires = s.now().Add(linkLife)
	err = s.write(ctx, func(tx *sql.Tx) error {
		if _, err := oneTest(ctx, tx, `WHERE id = ?`, test); err != nil {
			return err
		}
		if err := exec(ctx, tx, `DELETE FROM links WHERE expires <= ?`, toMicros(s.now())); err != nil {
			return err
		}
		return exec(ctx, tx, `INSERT INTO links VALUES (?, ?, ?)`, hashed(token), test, toMicros(expires))
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return token, expires, nil
}

// Link gives the test a token opens; model.ErrNotFound for one that is unknown,
// expired or ended.
func (s *Store) Link(ctx context.Context, token string) (t model.BloodTest, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		t, err = oneTest(ctx, tx, `WHERE id = (SELECT test FROM links WHERE token_hash = ? AND expires > ?)`,
			hashed(token), toMicros(s.now()))
		return err
	})
	return t, err
}
