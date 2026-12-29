package access

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/rossetv/health-mcp/internal/model"
)

const (
	team    = "example.cloudflareaccess.com"
	phoneID = "phone-id.access"
)

var (
	noon      = time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
	audiences = map[model.Part]string{model.Site: "tag-site", model.MCP: "tag-mcp", model.Sync: "tag-sync"}
	settings  = model.Settings{Team: team, Audiences: audiences, Owners: []string{"sam@example.com", "Person@Example.com "}}
	firstKey  = newKey()
	secondKey = newKey()
)

func newKey() *rsa.PrivateKey {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return key
}

// cloudflare stands in for the team's key server.
type cloudflare struct {
	handler atomic.Pointer[http.HandlerFunc]
	asked   atomic.Int32
}

func (c *cloudflare) answer(h http.HandlerFunc) { c.handler.Store(&h) }

func (c *cloudflare) publish(list map[string]*rsa.PrivateKey) {
	body := keyListJSON(list)
	c.answer(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
}

func keyListJSON(list map[string]*rsa.PrivateKey) []byte {
	entries := []map[string]string{}
	for id, key := range list {
		entries = append(entries, map[string]string{
			"kid": id, "kty": "RSA", "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		})
	}
	body, err := json.Marshal(map[string]any{"keys": entries})
	if err != nil {
		panic(err)
	}
	return body
}

// start gives a checker at noon whose team publishes firstKey as "first", and a way to set its clock.
func start(t *testing.T) (*Checker, *cloudflare, func(time.Time)) {
	t.Helper()
	cf := &cloudflare{}
	cf.publish(map[string]*rsa.PrivateKey{"first": firstKey})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cf.asked.Add(1)
		if r.Host != team || r.URL.Path != "/cdn-cgi/access/certs" {
			http.NotFound(w, r)
			return
		}
		(*cf.handler.Load())(w, r)
	}))
	t.Cleanup(server.Close)

	c := New(settings, func() (string, error) { return phoneID, nil })
	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.ServerName = "example.com" // the name in the test server's certificate
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}
	t.Cleanup(transport.CloseIdleConnections)
	c.keys.client.Transport = transport

	var clock atomic.Pointer[time.Time]
	set := func(now time.Time) { clock.Store(&now) }
	set(noon)
	c.now = func() time.Time { return *clock.Load() }
	return c, cf, set
}

// goodClaims are the owner's for the site, good from noon for a day.
func goodClaims() jwt.MapClaims {
	return jwt.MapClaims{
		"iss": "https://" + team, "aud": []string{"tag-site"}, "email": "person@example.com", "type": "app",
		"iat": noon.Unix(), "nbf": noon.Unix(), "exp": noon.Add(24 * time.Hour).Unix(),
	}
}

// phoneClaims are what Access makes for the phone's service token: a common_name and no email.
func phoneClaims() jwt.MapClaims {
	c := goodClaims()
	delete(c, "email")
	c["aud"] = []string{"tag-sync"}
	c["common_name"] = phoneID
	c["sub"] = ""
	return c
}

func set(c jwt.MapClaims, name string, value any) jwt.MapClaims {
	c[name] = value
	return c
}

func with(name string, value any) jwt.MapClaims { return set(goodClaims(), name, value) }

func without(name string) jwt.MapClaims {
	c := goodClaims()
	delete(c, name)
	return c
}

func sign(method jwt.SigningMethod, keyID any, key any, c jwt.MapClaims) http.Header {
	token := jwt.NewWithClaims(method, c)
	if keyID != nil {
		token.Header["kid"] = keyID
	}
	proof, err := token.SignedString(key)
	if err != nil {
		panic(err)
	}
	return http.Header{Header: {proof}}
}

func signed(c jwt.MapClaims) http.Header {
	return sign(jwt.SigningMethodRS256, "first", firstKey, c)
}

func proofBy(keyID string, key *rsa.PrivateKey) http.Header {
	return sign(jwt.SigningMethodRS256, keyID, key, goodClaims())
}

func mustPass(t *testing.T, c *Checker, h http.Header) {
	t.Helper()
	if err := c.Person(h, model.Site); err != nil {
		t.Errorf("a good proof was refused: %v", err)
	}
}

func mustRefuse(t *testing.T, c *Checker, h http.Header) {
	t.Helper()
	if c.Person(h, model.Site) == nil {
		t.Error("the proof was taken for a person's")
	}
}

// doors are the three ways in, each with the proof made for it.
var doors = map[string]struct {
	ask   func(*Checker, http.Header) error
	proof func() jwt.MapClaims
}{
	"site":  {func(c *Checker, h http.Header) error { return c.Person(h, model.Site) }, goodClaims},
	"mcp":   {func(c *Checker, h http.Header) error { return c.Person(h, model.MCP) }, func() jwt.MapClaims { return with("aud", []string{"tag-mcp"}) }},
	"phone": {(*Checker).Phone, phoneClaims},
}

func TestAProofOpensOnlyTheDoorItWasMadeFor(t *testing.T) {
	t.Parallel()
	c, _, _ := start(t)
	for madeFor, made := range doors {
		h := signed(made.proof())
		for at, door := range doors {
			if err := door.ask(c, h); (err == nil) != (at == madeFor) {
				t.Errorf("a proof for %s at %s: error %v", madeFor, at, err)
			}
		}
	}
}

func TestEveryDoorRefusesAnExpiredProofAndAnotherIssuers(t *testing.T) {
	t.Parallel()
	c, _, _ := start(t)
	for name, door := range doors {
		if door.ask(c, signed(set(door.proof(), "exp", noon.Add(-time.Minute).Unix()))) == nil {
			t.Errorf("%s took an expired proof", name)
		}
		if door.ask(c, signed(set(door.proof(), "iss", "https://other.cloudflareaccess.com"))) == nil {
			t.Errorf("%s took another team's proof", name)
		}
	}
}

func TestOnlyAnOwnerGetsInAsAPerson(t *testing.T) {
	t.Parallel()
	c, _, _ := start(t)
	for _, email := range []string{"sam@example.com", " PERSON@example.COM "} {
		mustPass(t, c, signed(with("email", email)))
	}
	for _, email := range []string{"stranger@example.com", "person@example.com.invalid", ""} {
		mustRefuse(t, c, signed(with("email", email)))
	}
}

// A person's proof for the sync audience is what a wrongly set up application would make.
func TestOnlyThePhonesOwnServiceTokenGetsInAsThePhone(t *testing.T) {
	t.Parallel()
	c, _, _ := start(t)
	noName := phoneClaims()
	delete(noName, "common_name")
	for name, claims := range map[string]jwt.MapClaims{
		"another service token":   set(phoneClaims(), "common_name", "other-id.access"),
		"no common_name":          noName,
		"an owner's, no name":     set(with("aud", []string{"tag-sync"}), "common_name", ""),
		"an owner's with the id":  set(set(phoneClaims(), "email", "person@example.com"), "common_name", phoneID),
		"the id as email instead": set(noName, "email", phoneID),
	} {
		if c.Phone(signed(claims)) == nil {
			t.Errorf("%s got in as the phone", name)
		}
	}
}

func TestNothingConfiguredRefusesEverything(t *testing.T) {
	t.Parallel()
	nobody := signed(without("email"))
	blank := signed(phoneClaims())
	noAudience := []http.Header{}
	for _, aud := range []any{nil, "", []string{}, []string{""}, []string{"", "tag-site", "tag-sync"}} {
		for _, claims := range []jwt.MapClaims{goodClaims(), phoneClaims()} {
			noAudience = append(noAudience, signed(set(claims, "aud", aud)))
		}
	}

	t.Run("no audiences", func(t *testing.T) {
		t.Parallel()
		c, _, _ := start(t)
		c.audiences = map[model.Part]string{model.Site: "", model.MCP: "", model.Sync: ""}
		for _, h := range noAudience {
			for name, door := range doors {
				if door.ask(c, h) == nil {
					t.Errorf("%s is open without an audience", name)
				}
			}
		}
	})
	t.Run("no owners", func(t *testing.T) {
		t.Parallel()
		c, _, _ := start(t)
		for _, owners := range [][]string{nil, {""}, {" "}} {
			c.owners = owners
			mustRefuse(t, c, nobody)
			mustRefuse(t, c, signed(goodClaims()))
		}
	})
	t.Run("no phone id", func(t *testing.T) {
		t.Parallel()
		c, _, _ := start(t)
		c.phoneID = func() (string, error) { return "", nil }
		noName := phoneClaims()
		delete(noName, "common_name")
		for _, h := range []http.Header{blank, signed(noName), signed(set(phoneClaims(), "common_name", ""))} {
			if c.Phone(h) == nil {
				t.Error("the phone got in though no id is configured")
			}
		}
	})
}

func TestThePhonesKeyIsReadAtEachUse(t *testing.T) {
	t.Parallel()
	c, _, _ := start(t)
	id, unreadable := phoneID, error(nil)
	c.phoneID = func() (string, error) { return id, unreadable }
	h := signed(phoneClaims())
	if err := c.Phone(h); err != nil {
		t.Fatalf("the phone was refused: %v", err)
	}
	id = "new-id.access"
	if c.Phone(h) == nil {
		t.Error("a replaced key still got in")
	}
	id, unreadable = phoneID, errors.New("no key file")
	if c.Phone(h) == nil {
		t.Error("the phone got in though its key could not be read")
	}
}

func TestAProofThatIsNotRightIsRefused(t *testing.T) {
	t.Parallel()
	good := signed(goodClaims()).Get(Header)
	parts := strings.Split(good, ".")
	sams := strings.Split(signed(with("email", "sam@example.com")).Get(Header), ".")

	for name, h := range map[string]http.Header{
		"no header":          {},
		"empty header":       {Header: {""}},
		"not a token":        {Header: {"person@example.com"}},
		"signature cut off":  {Header: {parts[0] + "." + parts[1] + "."}},
		"another's address":  {Header: {parts[0] + "." + sams[1] + "." + parts[2]}},
		"no expiry":          signed(without("exp")),
		"not yet valid":      signed(with("nbf", noon.Add(time.Minute).Unix())),
		"no issuer":          signed(without("iss")),
		"unknown audience":   signed(with("aud", []string{"tag-other"})),
		"no audience":        signed(without("aud")),
		"wrong key":          sign(jwt.SigningMethodRS256, "first", secondKey, goodClaims()),
		"key id not listed":  sign(jwt.SigningMethodRS256, "second", firstKey, goodClaims()),
		"no key id":          sign(jwt.SigningMethodRS256, nil, firstKey, goodClaims()),
		"key id not a text":  sign(jwt.SigningMethodRS256, 1, firstKey, goodClaims()),
		"no signature":       sign(jwt.SigningMethodNone, "first", jwt.UnsafeAllowNoneSignatureType, goodClaims()),
		"HMAC of public key": sign(jwt.SigningMethodHS256, "first", firstKey.N.Bytes(), goodClaims()),
		"RS512":              sign(jwt.SigningMethodRS512, "first", firstKey, goodClaims()),
		"PS256":              sign(jwt.SigningMethodPS256, "first", firstKey, goodClaims()),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, _, _ := start(t)
			mustRefuse(t, c, h)
		})
	}
}

func TestAProofMadeThisMomentPassesWhenTheClockIsBehind(t *testing.T) {
	t.Parallel()
	c, _, setClock := start(t)
	setClock(noon.Add(-5 * time.Second))
	mustPass(t, c, proofBy("first", firstKey))
}

func TestARefusalNeverRepeatsTheProofTheAddressOrAnID(t *testing.T) {
	t.Parallel()
	c, _, _ := start(t)
	for _, h := range []http.Header{
		signed(with("exp", noon.Add(-time.Hour).Unix())),
		signed(with("email", "stranger@example.com")),
		signed(set(phoneClaims(), "common_name", "other-id.access")),
		sign(jwt.SigningMethodRS256, "made-up-key", firstKey, goodClaims()),
		{Header: {"person@example.com"}},
	} {
		for _, door := range doors {
			err := door.ask(c, h)
			if err == nil {
				continue
			}
			for _, secret := range append(strings.Split(h.Get(Header), "."), "stranger@", "person@", "-id.access", "made-up-key") {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("the refusal holds %q: %v", secret, err)
				}
			}
		}
	}
}

// Anybody can send a proof, so none of one that cannot be read goes into the log.
func TestAProofThatCannotBeReadIsNotQuoted(t *testing.T) {
	t.Parallel()
	c, _, _ := start(t)
	part := base64.RawURLEncoding.EncodeToString
	digits := strings.Repeat("7", 5000)
	header := part([]byte(`{"alg":"RS256","kid":"first"}`))
	for name, proof := range map[string]string{
		"a date too large to be one":       header + "." + part([]byte(`{"exp":`+digits+`e999}`)) + ".c2ln",
		"a number where a text goes":       header + "." + part([]byte(`{"email":`+digits+`e999}`)) + ".c2ln",
		"a number too large in the header": part([]byte(`{"alg":`+digits+`}`)) + ".e30.c2ln",
		"claims that are not JSON":         header + "." + part([]byte(`7`+digits)) + ".c2ln",
		"not a token":                      digits,
	} {
		err := c.Person(http.Header{Header: {proof}}, model.Site)
		if err == nil || !strings.HasSuffix(err.Error(), "it cannot be read") {
			t.Errorf("%s: %.200v", name, err)
		}
	}
}

func TestAnUnusableAnswerFromTheKeyServerIsARefusal(t *testing.T) {
	t.Parallel()
	good := keyListJSON(map[string]*rsa.PrivateKey{"first": firstKey})
	for name, answer := range map[string]http.HandlerFunc{
		"error status": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write(good)
		},
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery != "" {
				_, _ = w.Write(good)
				return
			}
			http.Redirect(w, r, r.URL.Path+"?again", http.StatusFound)
		},
		"too large": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(good)
			_, _ = w.Write([]byte(strings.Repeat(" ", maxListBytes)))
		},
		"not a list": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) },
		"broken key": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"keys":[{"kid":"first","kty":"RSA"},{"kid":"first","kty":"RSA","n":"!","e":"AQAB"}]}`))
		},
		"line cut": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, cf, _ := start(t)
			cf.answer(answer)
			mustRefuse(t, c, proofBy("first", firstKey))
		})
	}
}

func TestWithoutFreshKeysNobodyGetsInUntilTheyCanBeFetchedAgain(t *testing.T) {
	t.Parallel()
	c, cf, setClock := start(t)
	mustPass(t, c, proofBy("first", firstKey))

	cf.answer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	setClock(noon.Add(keysLast))
	mustRefuse(t, c, proofBy("first", firstKey))

	cf.publish(map[string]*rsa.PrivateKey{"first": firstKey})
	setClock(noon.Add(keysLast + fetchEvery))
	mustPass(t, c, proofBy("first", firstKey))
}

func TestAnAnswerWithNoKeyLeavesTheGoodListInPlace(t *testing.T) {
	t.Parallel()
	c, cf, setClock := start(t)
	mustPass(t, c, proofBy("first", firstKey))

	cf.publish(nil)
	setClock(noon.Add(fetchEvery))
	mustRefuse(t, c, proofBy("made-up", secondKey))
	mustPass(t, c, proofBy("first", firstKey))
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The HTTP client's own errors quote the address they asked, so the log gets the kind of failure instead.
func TestKeysThatCannotBeReachedAreRefusedSayingWhyAndNotWhere(t *testing.T) {
	t.Parallel()
	address := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 443}
	fails := func(err error) func(*Checker, *cloudflare) {
		return func(c *Checker, _ *cloudflare) {
			c.keys.client.Transport = roundTrip(func(*http.Request) (*http.Response, error) { return nil, err })
		}
	}
	breaksOff := func(err error) func(*Checker, *cloudflare) {
		return func(c *Checker, _ *cloudflare) {
			c.keys.client.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(iotest.ErrReader(err))}, nil
			})
		}
	}
	noHost := &net.DNSError{Err: "no such host", Name: team, IsNotFound: true}
	for name, is := range map[string]struct {
		breaks func(*Checker, *cloudflare)
		says   string
	}{
		"no such host":        {fails(&net.OpError{Op: "dial", Err: noHost}), "the name was not found"},
		"no connection":       {fails(&net.OpError{Op: "dial", Addr: address, Err: errors.New("refused")}), "no connection could be made"},
		"no proxy":            {fails(&net.OpError{Op: "proxyconnect", Err: &net.OpError{Op: "dial", Addr: address, Err: errors.New("refused")}}), "the proxy could not be reached"},
		"wrong certificate":   {fails(&tls.CertificateVerificationError{Err: errors.New("not valid for " + team)}), "the certificate was refused"},
		"too slow":            {fails(context.DeadlineExceeded), "timed out"},
		"too slow to answer":  {breaksOff(context.DeadlineExceeded), "timed out"},
		"reset in the answer": {breaksOff(&net.OpError{Op: "read", Addr: address, Err: errors.New("reset")}), "the answer cannot be read"},
		"line cut": {func(_ *Checker, cf *cloudflare) {
			cf.answer(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
		}, "the keys cannot be reached"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, cf, _ := start(t)
			is.breaks(c, cf)
			err := c.Person(proofBy("first", firstKey), model.Site)
			if err == nil {
				t.Fatal("the proof was taken without any key")
			}
			if !strings.Contains(err.Error(), is.says) {
				t.Errorf("the error does not say %q: %v", is.says, err)
			}
			for _, address := range []string{team, "/cdn-cgi/", "192.0.2."} {
				if strings.Contains(err.Error(), address) {
					t.Errorf("the error holds %q: %v", address, err)
				}
			}
		})
	}
}

func TestAKeyThatLeftTheListStopsWorking(t *testing.T) {
	t.Parallel()
	c, cf, setClock := start(t)
	mustPass(t, c, proofBy("first", firstKey))

	cf.publish(map[string]*rsa.PrivateKey{"second": secondKey})
	setClock(noon.Add(keysLast))
	mustRefuse(t, c, proofBy("first", firstKey))
	mustPass(t, c, proofBy("second", secondKey))
}

func TestANewKeyWorksAsSoonAsItIsUsed(t *testing.T) {
	t.Parallel()
	c, cf, setClock := start(t)
	mustPass(t, c, proofBy("first", firstKey))

	cf.publish(map[string]*rsa.PrivateKey{"first": firstKey, "second": secondKey})
	setClock(noon.Add(fetchEvery))
	mustPass(t, c, proofBy("second", secondKey))
	mustPass(t, c, proofBy("first", firstKey))
}

func TestMadeUpKeyIDsDoNotHammerCloudflare(t *testing.T) {
	t.Parallel()
	c, cf, setClock := start(t)
	for i := range 20 {
		mustRefuse(t, c, proofBy(fmt.Sprint("made-up-", i), secondKey))
	}
	if n := cf.asked.Load(); n != 1 {
		t.Errorf("20 made-up key ids at once made %d requests, want 1", n)
	}
	mustPass(t, c, proofBy("first", firstKey))

	setClock(noon.Add(fetchEvery))
	mustRefuse(t, c, proofBy("made-up", secondKey))
	if n := cf.asked.Load(); n != 2 {
		t.Errorf("%d requests after the wait, want 2", n)
	}
}

func TestRequestsAtTheSameTimeShareOneFetch(t *testing.T) {
	t.Parallel()
	c, cf, _ := start(t)
	h := proofBy("first", firstKey)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { mustPass(t, c, h) })
	}
	wg.Wait()
	if n := cf.asked.Load(); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

func TestASlowKeyServerDoesNotHoldUpAKeyAlreadyKnown(t *testing.T) {
	t.Parallel()
	c, cf, setClock := start(t)
	mustPass(t, c, proofBy("first", firstKey))

	asked, release := make(chan struct{}), make(chan struct{})
	cf.answer(func(http.ResponseWriter, *http.Request) {
		close(asked)
		<-release
	})
	setClock(noon.Add(fetchEvery))
	unknown := make(chan struct{})
	go func() {
		defer close(unknown)
		mustRefuse(t, c, proofBy("made-up", secondKey))
	}()
	<-asked

	known := make(chan struct{})
	go func() {
		defer close(known)
		mustPass(t, c, proofBy("first", firstKey))
	}()
	select {
	case <-known:
	case <-unknown:
		t.Error("the known key waited for the fetch")
	}
	close(release)
	<-unknown
	<-known
}
