// Package access checks the proof Cloudflare Access sends with every request.
package access

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/rossetv/health-mcp/internal/model"
)

// Header is where Cloudflare Access puts its proof.
const Header = "Cf-Access-Jwt-Assertion"

// clockSkew is allowed because a proof is sent the moment it is made, when this machine's clock may still be behind.
const clockSkew = 30 * time.Second

// Checker is safe for concurrent use. Its errors are refusals and hold no address, proof, key or id,
// so they may be logged.
type Checker struct {
	issuer    string
	audiences map[model.Part]string
	owners    []string
	phoneID   func() (string, error)
	keys      *keys
	now       func() time.Time
}

// New takes the team's host and the audience tags and owners from s. phoneID gives the id of the
// phone's service token, and is asked at each use.
func New(s model.Settings, phoneID func() (string, error)) *Checker {
	issuer := "https://" + s.Team
	return &Checker{
		issuer:    issuer,
		audiences: s.Audiences,
		owners:    s.Owners,
		phoneID:   phoneID,
		keys:      newKeys(issuer + "/cdn-cgi/access/certs"),
		now:       time.Now,
	}
}

type claims struct {
	jwt.RegisteredClaims
	Email      string `json:"email"`
	CommonName string `json:"common_name"`
}

// Person accepts the proof for this part of an owner who has signed in.
func (c *Checker) Person(h http.Header, part model.Part) error {
	got, err := c.claims(h, part)
	if err != nil {
		return err
	}
	email := normalise(got.Email)
	if email == "" {
		return errors.New("proof refused: it names no email address")
	}
	if !slices.ContainsFunc(c.owners, func(owner string) bool { return normalise(owner) == email }) {
		return errors.New("proof refused: not an owner")
	}
	return nil
}

// Phone accepts the proof made for the phone's own service token, which names no person.
func (c *Checker) Phone(h http.Header) error {
	got, err := c.claims(h, model.Sync)
	if err != nil {
		return err
	}
	if got.Email != "" {
		return errors.New("proof refused: it is a person's")
	}
	id, err := c.phoneID()
	if err != nil {
		return fmt.Errorf("the phone's key cannot be read: %w", err)
	}
	if id == "" || got.CommonName != id {
		return errors.New("proof refused: not the phone's service token")
	}
	return nil
}

func normalise(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

func (c *Checker) claims(h http.Header, part model.Part) (claims, error) {
	var got claims
	audience := c.audiences[part]
	if audience == "" {
		return got, fmt.Errorf("no audience tag for the part %q", part)
	}
	proof := h.Get(Header)
	if proof == "" {
		return got, errors.New("no proof")
	}
	_, err := jwt.ParseWithClaims(proof, &got, c.key,
		jwt.WithValidMethods([]string{jwt.SigningMethodRS256.Alg()}),
		jwt.WithIssuer(c.issuer),
		jwt.WithAudience(audience),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(clockSkew),
		jwt.WithTimeFunc(c.now),
	)
	// The decoder's errors quote what was sent, of any length.
	if errors.Is(err, jwt.ErrTokenMalformed) {
		return claims{}, errors.New("proof refused: it cannot be read")
	}
	if err != nil {
		return claims{}, fmt.Errorf("proof refused: %w", err)
	}
	return got, nil
}

func (c *Checker) key(t *jwt.Token) (any, error) {
	id, _ := t.Header["kid"].(string)
	if id == "" {
		return nil, errors.New("it names no key")
	}
	return c.keys.get(id, c.now())
}
