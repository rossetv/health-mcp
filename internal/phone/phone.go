// Package phone answers the four requests with which the iPhone Shortcut syncs.
package phone

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/rossetv/health-mcp/internal/access"
	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/store"
	"github.com/rossetv/health-mcp/internal/totals"
)

const (
	// maxBody holds about 40,000 readings, far more than three busy days have.
	maxBody = 4 << 20
	// maxLines is more readings than fit a body: each takes over 80 bytes.
	maxLines = maxBody / 80
	// How long a run's way of writing numbers is kept: no run lasts this long.
	keepRuns = 24 * time.Hour
)

// Parts is what the phone's door is made of.
type Parts struct {
	Store    *store.Store
	Settings model.Settings
	Check    *access.Checker
	Log      *slog.Logger
}

type door struct {
	Parts
	// turn is held by the one request that is taken in at a time, as reading a full
	// body takes several times its size.
	turn sync.Mutex
	mu   sync.Mutex
	// runs holds what the phone of each run said of itself. After a restart it is
	// empty: a number that needs it is refused, and what only a later Shortcut can
	// add is left to the next run.
	runs map[string]phoneRun
}

type phoneRun struct {
	decimal byte
	// first says the Shortcut is of version 1, which cannot add sleep.
	first bool
	at    time.Time
}

// New gives the handler of /sync/.
func New(p Parts) http.Handler {
	p.Store.SetReading(p.Settings.OffRead)
	d := &door{Parts: p, runs: map[string]phoneRun{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sync/start", d.start)
	mux.HandleFunc("POST /sync/next", d.next)
	mux.HandleFunc("POST /sync/samples", d.samples)
	mux.HandleFunc("POST /sync/end", d.end)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if err := d.Check.Phone(r.Header); err != nil {
			d.Log.Warn("sync turned away", "error", err)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		// Read before the turn is taken, so that a slow phone holds up no other.
		var body bytes.Buffer
		body.Grow(int(max(0, min(r.ContentLength, maxBody))) + bytes.MinRead)
		if _, err := body.ReadFrom(http.MaxBytesReader(w, r.Body, maxBody)); err != nil {
			d.unread(w, r, err)
			return
		}
		r.Body = io.NopCloser(&body)
		d.turn.Lock()
		defer d.turn.Unlock()
		mux.ServeHTTP(w, r)
	})
}

// decode reads the body into into, and answers where it cannot.
func (d *door) decode(w http.ResponseWriter, r *http.Request, into any) bool {
	err := json.NewDecoder(r.Body).Decode(into)
	if err != nil {
		d.unread(w, r, err)
	}
	return err == nil
}

// unread answers a request that could not be read. The decoder's error is not
// logged, as it can quote the body.
func (d *door) unread(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusBadRequest
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		status = http.StatusRequestEntityTooLarge
	}
	d.Log.Warn("sync request not read", "path", r.URL.Path, "status", status)
	http.Error(w, http.StatusText(status), status)
}

func (d *door) fail(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusInternalServerError
	if errors.Is(err, model.ErrNotFound) {
		status = http.StatusNotFound
	}
	d.Log.Error("sync request failed", "path", r.URL.Path, "status", status, "error", err)
	http.Error(w, http.StatusText(status), status)
}

func (d *door) answer(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		d.Log.Warn("sync answer not sent", "error", err)
	}
}

// proof keeps only a date, as anything else must not count as a reading seen.
func proof(s string) string {
	if _, err := time.Parse(time.RFC3339, s); err != nil {
		return ""
	}
	return s
}

type ask struct {
	How  string `json:"how"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// The names of the Watches to read on their own.
	Watch  string `json:"watch,omitempty"`
	Watch2 string `json:"watch2,omitempty"`
}

// instant writes a time in a form that Shortcuts reads as a date.
func (d *door) instant(t time.Time) string {
	return t.In(d.Settings.Zone).Format(time.RFC3339)
}

func (d *door) start(w http.ResponseWriter, r *http.Request) {
	var in struct {
		V      json.Number `json:"v"`
		Proof  string      `json:"proof"`
		Number string      `json:"number"`
	}
	if !d.decode(w, r, &in) {
		return
	}
	if in.V != "1" && in.V != "2" {
		d.Log.Warn("sync of an unknown version")
		http.Error(w, "unknown version", http.StatusBadRequest)
		return
	}
	run, err := d.Store.StartRun(r.Context(), proof(in.Proof), d.offLog(in.V == "1")...)
	if err != nil {
		d.fail(w, r, err)
		return
	}
	d.remember(run.ID, phoneRun{decimal: decimalSign(in.Number), first: in.V == "1"})

	asked := map[string]ask{}
	for _, k := range kinds.All {
		window, wanted := run.Ask[k.Name]
		if !wanted {
			asked[k.Name] = ask{How: "no"}
			continue
		}
		one := ask{How: "readings", From: d.instant(window.From), To: d.instant(window.To)}
		if k.ByHour {
			one.How = "hours"
		}
		if len(window.Watches) > 0 {
			one.How, one.Watch = "watch", window.Watches[0]
		}
		if len(window.Watches) > 1 {
			one.How, one.Watch2 = "watches", window.Watches[1]
		}
		asked[k.Name] = one
	}
	d.Log.Info("sync started", "entries", run.Entries, "kinds", len(run.Ask))
	d.answer(w, map[string]any{"run": run.ID, "entries": run.Entries, "ask": asked})
}

func (d *door) remember(run string, said phoneRun) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(d.runs, func(_ string, r phoneRun) bool { return now.Sub(r.at) > keepRuns })
	said.at = now
	d.runs[run] = said
}

func (d *door) said(run string) (said phoneRun, known bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	said, known = d.runs[run]
	return said, known
}

// offLog names the kinds the phone is not to be handed. first says that its
// Shortcut is of version 1, or may be.
func (d *door) offLog(first bool) []string {
	off := slices.Collect(maps.Keys(d.Settings.OffLog))
	if first {
		off = append(off, "sleep")
	}
	return off
}

type none struct {
	ID string `json:"id"`
}

type entry struct {
	ID     string   `json:"id"`
	Kind   string   `json:"kind"`
	Value  float64  `json:"value"`
	Value2 *float64 `json:"value2"`
	Unit   string   `json:"unit"`
	At     string   `json:"at"`
	// Of sleep, in place of a value.
	Stage string `json:"stage,omitempty"`
	End   string `json:"end,omitempty"`
}

func (d *door) next(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Run  string `json:"run"`
		Done string `json:"done"`
	}
	if !d.decode(w, r, &in) {
		return
	}
	said, known := d.said(in.Run)
	e, err := d.Store.Next(r.Context(), in.Run, in.Done, d.offLog(said.first || !known)...)
	if err != nil {
		d.fail(w, r, err)
		return
	}
	if e.ID == "" {
		d.answer(w, none{})
		return
	}
	out, ok := d.forPhone(e)
	if !ok {
		// The Shortcut ignores the unit, so an unconverted value must never go out.
		d.fail(w, r, errors.New("an entry cannot be turned into what the phone logs"))
		return
	}
	d.Log.Info("sync handed out an entry")
	d.answer(w, out)
}

// forPhone gives the entry in the unit the phone logs its kind in.
func (d *door) forPhone(e model.Entry) (entry, bool) {
	name := e.Kind
	if name == kinds.BloodPressure {
		name = "systolic"
	}
	k, _ := kinds.ByName(name)
	out := entry{ID: e.ID, Kind: e.Kind, Unit: k.LogUnit, At: d.instant(e.At)}
	if k.Area == kinds.Sleep {
		out.Stage, out.End = e.Stage, d.instant(e.End)
		return out, slices.Contains(kinds.SleepStages, e.Stage)
	}
	var ok bool
	if out.Value, ok = kinds.Convert(e.Value, e.Unit, k.LogUnit); !ok {
		return entry{}, false
	}
	if e.Value2 != nil {
		second, ok := kinds.Convert(*e.Value2, e.Unit, k.LogUnit)
		if !ok {
			return entry{}, false
		}
		out.Value2 = &second
	}
	return out, true
}

func (d *door) samples(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Run   string             `json:"run"`
		Kinds map[string]columns `json:"kinds"`
	}
	if !d.decode(w, r, &in) {
		return
	}
	said, _ := d.said(in.Run)
	decimal := said.decimal
	refused := map[string]string{}
	notAsked := func(name string) {
		refused[name] = "this kind was not asked for"
		d.Log.Warn("sync sent a kind that was not asked for")
	}
	for _, name := range slices.Sorted(maps.Keys(in.Kinds)) {
		k, known := kinds.ByName(name)
		// The name is the phone's own text until the table has it, so it is not logged.
		if !known {
			notAsked(name)
			continue
		}
		rows, skipped, reason := read(k, in.Kinds[name], decimal)
		count := len(rows)
		var named [][]model.Sample
		var err error
		switch {
		case reason != "" || !k.Hourly:
		case k.ByHour:
			named, reason = watchSums(k, in.Kinds[name], decimal)
		default:
			// The store drops what lies before the run's stretch.
			var known map[string]model.Device
			known, err = d.Store.Sources(r.Context(), rows)
			// The copy's hours are the home zone's wherever the phone is.
			for i := range rows {
				rows[i].Start, rows[i].End = rows[i].Start.In(d.Settings.Zone), rows[i].End.In(d.Settings.Zone)
			}
			rows = totals.Hourly(rows, time.Time{}, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), known)
		}
		switch {
		case err != nil:
		case reason != "":
			err = d.Store.Refuse(r.Context(), in.Run, name, reason)
		case k.ByHour:
			err = d.Store.ApplySums(r.Context(), in.Run, name, rows, named, skipped...)
		default:
			err = d.Store.Apply(r.Context(), in.Run, name, rows, skipped...)
		}
		if errors.Is(err, store.ErrNotAsked) {
			notAsked(name)
			continue
		}
		if err != nil {
			d.fail(w, r, err)
			return
		}
		if reason != "" {
			refused[name] = reason
			d.Log.Warn("sync kind refused", "kind", name, "reason", reason)
			continue
		}
		d.Log.Info("sync kind read", "kind", name, "readings", count, "below_zero", len(skipped))
	}
	d.answer(w, map[string]any{"ok": true, "refused": refused})
}

func (d *door) end(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Run   string `json:"run"`
		Proof string `json:"proof"`
	}
	if !d.decode(w, r, &in) {
		return
	}
	seen := proof(in.Proof)
	if err := d.Store.EndRun(r.Context(), in.Run, seen); err != nil {
		d.fail(w, r, err)
		return
	}
	d.Log.Info("sync ended", "health_readable", seen != "")
	d.answer(w, map[string]any{"ok": true})
}
