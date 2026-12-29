package labs

import (
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/rossetv/health-mcp/internal/card"
	"github.com/rossetv/health-mcp/internal/model"
)

// Handler serves GET /labs/{token}: the file that adds a blood test to Health,
// for the signed-in owner. Its log never holds the path, which is the token.
func (l *Labs) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /labs/{token}", l.file)
	return mux
}

func (l *Labs) file(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := l.p.Check.Person(r.Header, model.Site); err != nil {
		l.p.Log.Info("blood test link", "outcome", "refused", "reason", err)
		w.WriteHeader(http.StatusForbidden)
		return
	}
	t, err := l.p.Store.Link(r.Context(), r.PathValue("token"))
	if errors.Is(err, model.ErrNotFound) {
		l.p.Log.Info("blood test link", "outcome", "gone")
		page(w, http.StatusNotFound, "This link does not work. Ask Claude for a new link.")
		return
	}
	var patient model.Patient
	if err == nil {
		patient, err = l.p.Patient()
	}
	var file []byte
	if err == nil {
		file, _, err = card.Make(l.p.Key, l.p.Settings.Site, patient, t, time.Now())
	}
	if err != nil {
		l.p.Log.Error("blood test link", "outcome", "failed", "error", err)
		page(w, http.StatusInternalServerError, "The file cannot be made now. Ask Claude for a new link.")
		return
	}
	l.p.Log.Info("blood test link", "outcome", "served")
	w.Header().Set("Content-Type", "application/smart-health-card")
	// The date was checked before it was saved, so it is safe in a header.
	w.Header().Set("Content-Disposition", `attachment; filename="blood-test-`+t.Date+`.smart-health-card"`)
	_, _ = w.Write(file)
}

func page(w http.ResponseWriter, status int, words string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `<!doctype html><meta name="viewport" content="width=device-width"><title>Blood test</title><p>`+words+`</p>`)
}
