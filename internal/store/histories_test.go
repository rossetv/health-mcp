package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
)

// held is a reading as the iPhone has it, with when it got there.
type held struct {
	model.Sample
	came time.Time
	// late is one that a look back brings, and no usual read.
	late bool
}

// history is one made-up life of an iPhone and its copy, whose every reading has
// a value of its own.
type history struct {
	*harness
	rnd  *rand.Rand
	log  []string
	have map[string][]held
	ever map[float64]bool
	// copied holds what was in the copy once.
	copied map[float64]bool
	// fooled holds the kinds last read as empty by a phone that was locked just then.
	fooled map[string]bool
	// keptBack holds until when the phone kept back the readings of a kind, for as
	// long as the copy does not have them all again.
	keptBack map[string]time.Time
	// limit is the longest time of heart rate the phone gets through, 0 for any.
	limit time.Duration
	// hasty is a time in which most syncs begin just before the phone is put away.
	hasty bool
	// upToNow says that the last sync was asked for every kind up to when it began.
	upToNow bool
	// seen is when the copy last learnt all that Health held of a kind.
	seen    map[string]time.Time
	exports []madeExport
	entries map[string]float64
	value   float64
}

type madeExport struct {
	made time.Time
	all  []model.Sample
}

var livedKinds = []string{"steps", "heart_rate", "sleep", "weight", "water"}

func (y *history) note(format string, args ...any) {
	y.log = append(y.log, y.now.Format("01-02 15:04 ")+fmt.Sprintf(format, args...))
}

func (y *history) fail(format string, args ...any) {
	y.t.Helper()
	y.t.Fatalf("%s\nafter:\n%s", fmt.Sprintf(format, args...), strings.Join(y.log, "\n"))
}

func (y *history) upTo(d time.Duration) time.Duration {
	return time.Duration(y.rnd.Int64N(int64(d/time.Second))) * time.Second
}
func (y *history) one(in int) bool { return y.rnd.IntN(in) == 0 }
func (y *history) kind() string    { return livedKinds[y.rnd.IntN(len(livedKinds))] }

// takes has Health get a reading.
func (y *history) takes(kind string, at time.Time, value float64) {
	y.ever[value] = true
	y.have[kind] = append(y.have[kind], held{sample(kind, at, value), y.now, y.now.Sub(at) > 5*time.Hour})
	y.note("%s %v of %s", kind, value, at.Format("01-02 15:04:05"))
}

func (y *history) unique() float64 {
	y.value += 7
	return y.value
}

func (y *history) step() {
	// No two things happen at the same moment.
	y.pass(time.Minute)
	switch y.rnd.IntN(14) {
	case 0, 1:
		gap := y.upTo(30 * time.Hour)
		if y.one(6) {
			gap = y.upTo(50 * day)
		}
		y.pass(gap)
	case 2, 3, 4:
		// A Watch hands its readings over some hours late, or after a night or two.
		kind, late := y.kind(), 5*time.Hour
		if y.one(4) {
			late = 41 * time.Hour
		}
		if kind != "sleep" || y.one(4) {
			y.takes(kind, y.ago(y.upTo(late)), y.unique())
		}
	case 5:
		kind := y.kind()
		if n := len(y.have[kind]); n > 1 && kind != "steps" {
			last := y.have[kind][n-1]
			if y.entries[fmt.Sprint(last.Value)] == 0 {
				y.have[kind] = y.have[kind][:n-1]
				y.note("%s %v is deleted", kind, last.Value)
			}
		}
	case 6:
		kind, value, when := []string{"weight", "water"}[y.rnd.IntN(2)], y.unique(), y.ago(y.upTo(50*time.Hour))
		y.entries[fmt.Sprint(value)] = value
		y.add(kind, value, when)
		y.note("entry of %s %v at %s", kind, value, when.Format("01-02 15:04:05"))
	case 7:
		y.exportIsMade()
	case 8:
		if len(y.exports) > 0 {
			y.exportIsSent(y.exports[y.rnd.IntN(len(y.exports))])
		}
	case 10:
		// It is sent only after the next sync, to which the Watch brings its own.
		y.pass(y.upTo(3 * day))
		y.exportIsMade()
		y.pass(y.upTo(30 * time.Hour))
		for range 3 {
			y.takes("heart_rate", y.ago(y.upTo(41*time.Hour)), y.unique())
		}
		y.sync(true)
		y.check()
		y.pass(time.Minute)
		y.exportIsSent(y.exports[len(y.exports)-1])
	case 9:
		if y.one(3) {
			kind := y.kind()
			y.says(kind)
			y.note("said to be there: %s", kind)
		}
	case 11:
		y.hasty = !y.hasty
		if y.one(2) {
			y.keepsBack()
		}
	default:
		y.sync(y.one(4) == y.hasty)
	}
}

// keepsBack has the phone give nothing of a kind for a time, though Health goes on
// getting readings of it. A catch-up that this meets can take the past for empty.
func (y *history) keepsBack() {
	kind := y.kind()
	y.sync(true)
	if kind == "steps" || len(y.have[kind]) == 0 || !y.upToNow {
		return
	}
	y.note("%s is kept back", kind)
	all := y.have[kind]
	for range 2 + y.rnd.IntN(8) {
		y.pass(6 * time.Hour)
		all = append(all, held{sample(kind, y.ago(time.Hour), y.unique()), y.now, false})
		y.ever[y.value] = true
		r := y.run(proof)
		for n, done := 0, ""; n <= r.Entries; n++ {
			e := y.next(r, done)
			if done = e.ID; done != "" {
				y.takes(e.Kind, e.At, e.Value)
				if e.Kind == kind {
					all = append(all, y.have[kind][len(y.have[kind])-1])
				}
			}
		}
		for _, k := range kinds.All {
			if w, asked := r.Ask[k.Name]; asked && k.Name != kind {
				from, to := readBy(w, time.UTC)
				var rows []model.Sample
				for _, h := range y.have[k.Name] {
					if !h.Start.Before(from) && h.Start.Before(to) {
						rows = append(rows, h.Sample)
					}
				}
				y.apply(r, k.Name, rows...)
			} else if asked {
				y.empty(r, kind)
			}
		}
		y.end(r, proof)
	}
	y.have[kind], y.keptBack[kind] = all, y.now
	y.note("%s is given again", kind)
}

func (y *history) exportIsMade() {
	x := madeExport{made: y.now}
	for _, kind := range livedKinds {
		for _, r := range y.have[kind] {
			x.all = append(x.all, r.Sample)
		}
	}
	y.exports = append(y.exports, x)
	y.note("export made")
}

func (y *history) exportIsSent(x madeExport) {
	_, err := y.s.Import(context.Background(), x.made, feed(x.all...), func(rs []model.Sample, from, to time.Time, _ map[string]model.Device) (in []model.Sample) {
		for _, r := range rs {
			if !r.Start.Before(from) && r.Start.Before(to) {
				in = append(in, r)
			}
		}
		return in
	})
	y.note("export of %s taken in: %v", x.made.Format("01-02 15:04"), err)
	if err != nil {
		if !errors.Is(err, ErrOlderExport) && len(x.all) > 0 {
			y.fail("%v", err)
		}
		return
	}
	for _, kind := range livedKinds {
		// Where syncs left a hole after it, they read on from the export.
		if y.coveredTo(kind).Equal(x.made) || x.made.After(y.seen[kind]) {
			y.seen[kind] = x.made
		}
	}
}

// sync is one run, which a whole one ends unless Health holds nothing of a kind.
func (y *history) sync(whole bool) {
	seen := proof
	if !whole && y.one(4) {
		seen = ""
	}
	r := y.run(seen)
	began := y.now
	y.upToNow = true
	for _, w := range r.Ask {
		y.upToNow = y.upToNow && !w.To.Add(-longestDay).Before(began)
	}
	y.pass(time.Second)
	done := ""
	for range r.Entries + 1 {
		e := y.next(r, done)
		if done = e.ID; done == "" {
			continue
		}
		if !whole && y.one(3) {
			y.note("sync stops before it logs %v", e.Value)
			return
		}
		y.takes(e.Kind, e.At, e.Value)
		if !whole && y.one(3) {
			y.note("sync stops once it logged %v", e.Value)
			return
		}
	}
	locked, twice := false, false
	var fooled []string
	for _, k := range kinds.All {
		w, asked := r.Ask[k.Name]
		if !asked {
			continue
		}
		tooLong := k.Name == "heart_rate" && y.limit != 0 && w.To.Sub(w.From)-longestDay > y.limit
		// The longer a read takes, the likelier it is cut off.
		often := 6
		if w.To.Sub(w.From) > 2*day+longestDay {
			often = 2
		}
		if len(y.have[k.Name]) == 0 || tooLong || !whole && !locked && y.one(often) {
			y.note("sync stops at %s", k.Name)
			return
		}
		if locked = locked || !whole && y.one(4); locked {
			y.empty(r, k.Name)
			fooled, twice = append(fooled, k.Name), twice || y.fooled[k.Name]
			continue
		}
		from, to := readBy(w, time.FixedZone("", y.rnd.IntN(20)*3600-9*3600))
		var rows []model.Sample
		for _, h := range y.have[k.Name] {
			if !h.Start.Before(from) && h.Start.Before(to) {
				rows = append(rows, h.Sample)
			}
		}
		y.apply(r, k.Name, rows...)
		y.fooled[k.Name] = false
		if len(rows) > 0 && !w.To.Add(-longestDay).Before(began) {
			y.seen[k.Name] = began
		}
	}
	// Nobody can tell a phone that is locked at one kind in two syncs from one that
	// holds nothing.
	if locked && (twice || y.one(2)) {
		seen = ""
	}
	if seen != "" {
		for _, kind := range fooled {
			y.fooled[kind] = true
		}
	}
	y.end(r, seen)
	y.note("sync ends, locked %v, proof %q, asked for %d kinds", locked, seen, len(r.Ask))
}

// check holds the copy against Health: nothing twice or made up, nothing gone that
// was there, and nothing missing from the time that the copy is said to know.
func (y *history) check() {
	ctx := context.Background()
	f, err := y.s.Freshness(ctx)
	y.ok(err)
	copied := map[float64]bool{}
	for _, kind := range livedKinds {
		for _, v := range y.values(kind) {
			if copied[v] || !y.ever[v] {
				y.fail("%s: %v is there twice, or never was in Health", kind, v)
			}
			copied[v], y.copied[v] = true, true
		}
		if slices.ContainsFunc(y.have[kind], func(h held) bool {
			return !copied[h.Value] && !h.came.After(y.keptBack[kind]) && !h.Start.Before(f.ByKind[kind].KnownFrom)
		}) {
			continue
		}
		delete(y.keptBack, kind)
		for _, h := range y.have[kind] {
			if y.copied[h.Value] && !copied[h.Value] {
				y.fail("%s: %v was in the copy, is still in Health and is gone", kind, h.Value)
			}
		}
	}
	for _, kind := range livedKinds {
		state := f.ByKind[kind]
		for _, h := range y.have[kind] {
			known := y.keptBack[kind].IsZero() && h.Start.Before(state.CoveredTo) && !h.Start.Before(state.KnownFrom) && !h.came.After(y.seen[kind]) && !h.late
			if known && y.entries[fmt.Sprint(h.Value)] == 0 && !copied[h.Value] {
				y.fail("%s: %v is missing, and the copy says it knows from %v to %v", kind, h.Value, state.KnownFrom, state.CoveredTo)
			}
		}
	}
	entries, err := y.s.Entries(ctx)
	y.ok(err)
	for _, e := range entries {
		there := 0
		for _, h := range y.have[e.Kind] {
			if h.Value == e.Value {
				there++
			}
		}
		status := e.Status(y.now)
		switch {
		case there > 1:
			y.fail("%v went into Health %d times", e.Value, there)
		case there == 1 && (status == model.StatusNotInHealth || status == model.StatusWaiting), there == 0 && status == model.StatusAdded:
			y.fail("%v is in Health %d times and said to be %q", e.Value, there, status)
		case y.keptBack[e.Kind].IsZero() && status == model.StatusAdded && e.At.Before(f.ByKind[e.Kind].CoveredTo) && !copied[e.Value]:
			y.fail("the entry %v is said to be added and missing from the copy", e.Value)
		}
	}
}

// behind says what keeps the copy from being all that it can, empty for nothing.
func (y *history) behind() string {
	f, err := y.s.Freshness(context.Background())
	y.ok(err)
	if f.Stopped != nil {
		return "they still stop at " + f.Stopped.Kind
	}
	for _, kind := range livedKinds {
		state, copied := f.ByKind[kind], y.values(kind)
		for _, h := range y.have[kind] {
			// The person is told of an entry that may have got there.
			if state.Known && !state.LeftOut && y.entries[fmt.Sprint(h.Value)] == 0 &&
				!h.Start.Before(state.KnownFrom) && !slices.Contains(copied, h.Value) {
				return fmt.Sprintf("%s %v is not in the copy, known from %v to %v", kind, h.Value, state.KnownFrom, state.CoveredTo)
			}
		}
	}
	return ""
}

func (y *history) live() {
	y.takes("steps", y.ago(time.Hour), y.unique())
	for range 60 {
		y.step()
		y.check()
	}
	for _, kind := range []string{"sleep", "weight", "water"} {
		if len(y.have[kind]) > 0 {
			y.takes(kind, y.ago(20*day), y.unique())
		}
	}
	// A long time behind takes many syncs, each of which reads three days at most,
	// and two of them where there is nothing.
	for n := 0; n < 5 || n < 300 && (!y.upToNow || y.behind() != ""); n++ {
		y.sync(true)
		y.check()
		y.pass(6 * time.Hour)
	}
	if what := y.behind(); what != "" || !y.upToNow {
		y.fail("many whole syncs leave the copy behind: %s", what)
	}
	if y.limit != 0 {
		return
	}
	// One sync a day is enough to stay up to date, whatever stopped before.
	for n := range 35 {
		y.pass(day - time.Minute)
		for _, kind := range livedKinds {
			if len(y.have[kind]) > 0 {
				y.takes(kind, y.ago(time.Hour), y.unique())
			}
		}
		y.sync(true)
		y.check()
		if n >= 3 && y.upToNow {
			return
		}
	}
	y.fail("35 days of a sync a day leave the copy behind")
}

// Whatever happens, the copy tells no untruth and loses nothing, and whole syncs
// catch up in the end.
func TestTheCopyKeepsUpWithHealthThroughAnyHistory(t *testing.T) {
	for seed := range uint64(histories) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			y := &history{harness: newPhone(t), rnd: rand.New(rand.NewPCG(seed, 4)), value: 1000,
				have: map[string][]held{}, ever: map[float64]bool{}, copied: map[float64]bool{}, fooled: map[string]bool{}, keptBack: map[string]time.Time{},
				seen: map[string]time.Time{}, entries: map[string]float64{}}
			if seed%4 == 3 {
				y.limit = 2 * day
			}
			y.live()
		})
	}
}

const histories = 16
