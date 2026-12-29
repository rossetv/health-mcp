// Package devaccess plays Cloudflare Access. It signs in with proofs of its own, which
// internal/access checks as it checks the real ones. Only the development program and tests use it.
package devaccess

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/rossetv/health-mcp/internal/access"
	"github.com/rossetv/health-mcp/internal/model"
)

const (
	keyID    = "pretend-key"
	keysPath = "/cdn-cgi/access/certs"
	lasts    = 24 * time.Hour

	idHeader     = "Cf-Access-Client-Id"
	secretHeader = "Cf-Access-Client-Secret"
)

// Access is one team with a signing key and one service token. It is a transport as well: put in the
// place of http.DefaultTransport, it answers for the team's host, and nothing reaches any other.
type Access struct {
	team       string
	audiences  map[model.Part]string
	id, secret string
	key        *rsa.PrivateKey
	keys       []byte // the public half, in Cloudflare's form
}

// New takes the team and audiences from s, and the pair of the phone's service token.
func New(s model.Settings, id, secret string) (*Access, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	keys, err := json.Marshal(map[string]any{"keys": []any{map[string]any{
		"kid": keyID, "kty": "RSA", "alg": "RS256", "use": "sig",
		"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
	}}})
	if err != nil {
		return nil, err
	}
	return &Access{team: s.Team, audiences: s.Audiences, id: id, secret: secret, key: key, keys: keys}, nil
}

// RoundTrip gives the team's public keys.
func (a *Access) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_ = r.Body.Close()
	}
	if r.URL.Scheme != "https" || r.URL.Host != a.team {
		return nil, fmt.Errorf("the development program calls nobody outside, and this was for %s", r.URL.Host)
	}
	status, body := http.StatusOK, a.keys
	if r.URL.Path != keysPath {
		status, body = http.StatusNotFound, nil
	}
	return &http.Response{
		StatusCode: status, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)), Request: r,
	}, nil
}

// Front stands before the app as Access does. Under /sync it lets through only the service token's
// pair. Everywhere else it signs in the person with this email.
func (a *Access) Front(app http.Handler, email string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.Clone(r.Context())
		id, secret := r.Header.Get(idHeader), r.Header.Get(secretHeader)
		r.Header.Del(idHeader)
		r.Header.Del(secretHeader)

		part, claims := model.Site, jwt.MapClaims{"email": email}
		switch {
		case under(r.URL.Path, "/mcp"):
			part = model.MCP
		case under(r.URL.Path, "/sync"):
			if a.id == "" || a.secret == "" || id != a.id || secret != a.secret {
				w.Header().Set("Content-Type", "text/html; charset=UTF-8")
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, "<!DOCTYPE html><title>Forbidden</title><h1>Forbidden</h1>")
				return
			}
			part, claims = model.Sync, jwt.MapClaims{"common_name": a.id, "sub": ""}
		}

		proof, err := a.proof(part, claims)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		r.Header.Set(access.Header, proof)
		app.ServeHTTP(w, r)
	})
}

func (a *Access) proof(part model.Part, claims jwt.MapClaims) (string, error) {
	now := time.Now()
	claims["iss"] = "https://" + a.team
	claims["aud"] = []string{a.audiences[part]}
	claims["type"] = "app"
	claims["iat"], claims["nbf"], claims["exp"] = now.Unix(), now.Unix(), now.Add(lasts).Unix()
	t := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	t.Header["kid"] = keyID
	return t.SignedString(a.key)
}

func under(path, root string) bool { return path == root || strings.HasPrefix(path, root+"/") }
