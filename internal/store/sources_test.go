package store

import (
	"context"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/model"
)

func TestWhoWoreWhatIsKeptForAsLongAsEnergyIsReadByIt(t *testing.T) {
	h := newPhone(t)
	h.says("active_energy")
	// It holds no resting energy, which is dated by it all the same and never asked for.
	_, err := h.s.Import(context.Background(), h.now, feed(sample("steps", h.ago(time.Hour), 100)), func(rs []model.Sample, _, _ time.Time, _ map[string]model.Device) []model.Sample { return rs })
	h.ok(err)
	oldest := func() time.Time {
		t.Helper()
		var hour int64
		h.ok(h.s.db.QueryRowContext(context.Background(), `SELECT min(hour) FROM source_hours`).Scan(&hour))
		return fromMicros(hour)
	}
	sync := func() Run {
		t.Helper()
		reading := model.Sample{Kind: "steps", Source: "Alex’s Watch", Start: h.ago(time.Hour), End: h.ago(time.Hour), Value: 100}
		r := h.run(proof)
		_, err := h.s.Sources(context.Background(), []model.Sample{reading})
		h.ok(err)
		h.apply(r, "steps", reading)
		if _, asked := r.Ask["active_energy"]; asked {
			sum := []model.Sample{at(h.ago(time.Hour), 50)}
			h.ok(h.s.ApplySums(context.Background(), r.ID, "active_energy", sum, [][]model.Sample{sum}))
		}
		h.end(r, proof)
		return r
	}
	first := h.ago(2 * time.Hour).Truncate(time.Hour)
	sync()
	h.pass(2 * time.Hour)
	sync()
	// Steps and energy go on from where they were, and have to tell who was worn then.
	h.pass(200 * day)
	h.run(proof)
	if got := oldest(); got.After(first.Add(time.Hour)) {
		t.Errorf("keeps only from %v on", got)
	}
	for range 100 {
		sync()
	}
	h.s.SetReading(map[string]bool{"active_energy": true})
	for range 80 {
		h.pass(2 * day)
		sync()
	}
	if got := oldest(); got.Before(h.ago(100 * day)) {
		t.Errorf("with energy switched off, still keeps %v", got)
	}

	// What nothing tells of any more is not read, and that is said.
	h.s.SetReading(nil)
	from := sync().Ask["active_energy"].From
	if from.Before(oldest().Add(askedAfter)) {
		t.Errorf("reads energy from %v, with no knowledge from before %v", from, oldest())
	}
	f, err := h.s.Freshness(context.Background())
	h.ok(err)
	if known := f.ByKind["active_energy"].KnownFrom; known.Before(from) {
		t.Errorf("said to be known from %v, read from %v", known, from)
	}
}

// The first sync reads no energy, as nothing shows yet who wore a Watch.
func TestWhereEnergyBeginsIsNotedBeforeAnyIsRead(t *testing.T) {
	h := newHarness(t)
	reading := model.Sample{Kind: "steps", Source: "Alex’s iPhone", Start: h.ago(6 * day), End: h.ago(6 * day), Value: 100}
	h.end(h.run(proof), proof)
	f, err := h.s.Freshness(context.Background())
	h.ok(err)
	if from := f.ByKind["active_energy"].KnownFrom; !from.Equal(h.ago(3 * day)) {
		t.Errorf("said to be known from %v", from)
	}
	// Of what reached Health after an export was made, none has been read yet.
	made := h.ago(40 * time.Hour)
	_, err = h.s.Import(context.Background(), made, feed(reading), func(rs []model.Sample, _, _ time.Time, _ map[string]model.Device) []model.Sample { return rs })
	h.ok(err)
	if w, asked := h.run(proof).Ask["active_energy"]; !asked || w.From.After(made.Add(-lateBy)) {
		t.Errorf("asked %v and from %v, though the export was made at %v", asked, w.From, made)
	}
}
