package card

import (
	"bytes"
	"compress/flate"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/model"
)

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// open checks the card's signature with the public key and returns its header and payload.
func open(t *testing.T, file []byte, pub *ecdsa.PublicKey) (header map[string]string, body map[string]any) {
	t.Helper()
	var outer struct {
		VerifiableCredential []string `json:"verifiableCredential"`
	}
	if err := json.Unmarshal(file, &outer); err != nil || len(outer.VerifiableCredential) != 1 {
		t.Fatalf("not a card file: %v", err)
	}
	parts := strings.Split(outer.VerifiableCredential[0], ".")
	if len(parts) != 3 {
		t.Fatalf("%d parts, want 3", len(parts))
	}
	decode := func(s string) []byte {
		b, err := base64.RawURLEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	sig := decode(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("the signature does not verify")
	}
	if err := json.Unmarshal(decode(parts[0]), &header); err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(flate.NewReader(bytes.NewReader(decode(parts[1]))))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	return header, body
}

func same(t *testing.T, got any, wantJSON string) {
	t.Helper()
	var want any
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		g, _ := json.Marshal(got)
		t.Errorf("got  %s\nwant %s", g, wantJSON)
	}
}

func at(v any, path ...any) any {
	for _, p := range path {
		switch p := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[p]
		case int:
			l, _ := v.([]any)
			if p >= len(l) {
				return nil
			}
			v = l[p]
		}
	}
	return v
}

func num(f float64) *float64 { return &f }

func TestCardCarriesEveryFormOfResultAsSaved(t *testing.T) {
	t.Parallel()
	key := newKey(t)
	test := model.BloodTest{Date: "2026-12-01", Results: []model.Result{
		{Name: "Ferritin", LOINC: "2276-4", Value: num(88), Unit: "ng/mL", Low: num(30), High: num(400)},
		{Name: "No result"},
		{Name: "Local marker", Value: num(0.5), Comparator: "<", Unit: "µmol/L", High: num(5)},
		{Name: "Nitrite", Text: "Negative", Range: "Negative"},
		{Name: "Ratio", Value: num(0)},
		{Name: "White cells", Value: num(6.1), Unit: "x10^9/L", Low: num(0)},
	}}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	file, left, err := Make(key, "https://health.example.com", model.Patient{Given: "Alex", Family: "Sample", BirthDate: "1980-01-01"}, test, now)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(left, []string{"No result"}) {
		t.Errorf("left out %q", left)
	}
	header, body := open(t, file, &key.PublicKey)

	point, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	thumb := sha256.Sum256([]byte(`{"crv":"P-256","kty":"EC","x":"` + b64(point[1:33]) + `","y":"` + b64(point[33:]) + `"}`))
	if want := (map[string]string{"zip": "DEF", "alg": "ES256", "kid": b64(thumb[:])}); !reflect.DeepEqual(header, want) {
		t.Errorf("header %v, want %v", header, want)
	}
	if body["iss"] != "https://health.example.com" || body["nbf"] != float64(now.Unix()-60) {
		t.Errorf("iss %v, nbf %v", body["iss"], body["nbf"])
	}
	same(t, at(body, "vc", "type"), `["https://smarthealth.cards#health-card","https://smarthealth.cards#laboratory"]`)
	same(t, at(body, "vc", "credentialSubject", "fhirVersion"), `"4.0.1"`)

	entries, _ := at(body, "vc", "credentialSubject", "fhirBundle", "entry").([]any)
	if len(entries) != 6 {
		t.Fatalf("%d entries, want the patient and 5 results", len(entries))
	}
	same(t, entries[0], `{"fullUrl":"resource:0","resource":{"resourceType":"Patient","name":[{"family":"Sample","given":["Alex"]}],"birthDate":"1980-01-01"}}`)

	const common = `"resourceType":"Observation","status":"final","category":[{"coding":[{"system":"http://terminology.hl7.org/CodeSystem/observation-category","code":"laboratory"}]}],"subject":{"reference":"resource:0"},"effectiveDateTime":"2026-12-01"`
	for i, want := range []string{
		`"code":{"coding":[{"system":"http://loinc.org","code":"2276-4","display":"Ferritin"}],"text":"Ferritin"},
		 "valueQuantity":{"value":88,"unit":"ng/mL","system":"http://unitsofmeasure.org","code":"ng/mL"},
		 "referenceRange":[{"low":{"value":30,"unit":"ng/mL"},"high":{"value":400,"unit":"ng/mL"}}]`,
		`"code":{"text":"Local marker"},
		 "valueQuantity":{"value":0.5,"comparator":"<","unit":"µmol/L","system":"http://unitsofmeasure.org","code":"umol/L"},
		 "referenceRange":[{"high":{"value":5,"unit":"µmol/L"}}]`,
		`"code":{"text":"Nitrite"},"valueString":"Negative","referenceRange":[{"text":"Negative"}]`,
		`"code":{"text":"Ratio"},"valueQuantity":{"value":0}`,
		`"code":{"text":"White cells"},
		 "valueQuantity":{"value":6.1,"unit":"x10^9/L","system":"http://unitsofmeasure.org","code":"10*9/L"},
		 "referenceRange":[{"low":{"value":0,"unit":"x10^9/L"}}]`,
	} {
		same(t, at(entries, i+1, "resource"), "{"+common+","+want+"}")
		same(t, at(entries, i+1, "fullUrl"), `"resource:`+string(rune('1'+i))+`"`)
	}
}

func TestKeyIsMadeOnceAndReadableByItsOwnerAlone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	first, err := LoadOrCreateKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadOrCreateKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Equal(second) {
		t.Error("the second start made another key")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("%d files in the folder, want the key alone (%v)", len(files), err)
	}
	info, err := files[0].Info()
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("mode %o, want 600", mode)
	}
}

func TestDamagedKeyIsReportedAndKept(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, keyFile)
	if err := os.WriteFile(path, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(dir); err == nil {
		t.Error("a damaged key was accepted")
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "damaged" {
		t.Errorf("the file was replaced (%v)", err)
	}
}

func TestOnlyAUnitKnownToBeUCUMIsGivenAsACode(t *testing.T) {
	t.Parallel()
	key := newKey(t)
	for unit, code := range map[string]string{
		"mmol/L":            "mmol/L",
		"mL/min/1.73 m²":    "mL/min/{1.73_m2}",
		"x10E9/L":           "10*9/L",
		"cells per thingum": "",
	} {
		test := model.BloodTest{Date: "2026-12-01", Results: []model.Result{{Name: "Marker", Value: num(7), Unit: unit, Low: num(1)}}}
		file, _, err := Make(key, "https://health.example.com", model.Patient{}, test, time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		_, body := open(t, file, &key.PublicKey)
		o := at(body, "vc", "credentialSubject", "fhirBundle", "entry", 1, "resource")
		want := map[string]any{"value": float64(7), "unit": unit}
		if code != "" {
			want["system"], want["code"] = "http://unitsofmeasure.org", code
		}
		if got := at(o, "valueQuantity"); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: value %v, want %v", unit, got, want)
		}
		if got := at(o, "referenceRange", 0, "low", "unit"); got != unit {
			t.Errorf("%q: range unit %v", unit, got)
		}
	}
}

func TestTwoFirstStartsAtOnceEndUpWithOneKey(t *testing.T) {
	t.Parallel()
	for range 20 {
		dir := t.TempDir()
		var keys [8]*ecdsa.PrivateKey
		var group sync.WaitGroup
		start := make(chan struct{})
		for i := range keys {
			group.Go(func() {
				<-start
				var err error
				if keys[i], err = LoadOrCreateKey(dir); err != nil {
					t.Error(err)
				}
			})
		}
		close(start)
		group.Wait()
		kept, err := LoadOrCreateKey(dir)
		if err != nil || t.Failed() {
			t.Fatal(err)
		}
		for _, key := range keys {
			if !key.Equal(kept) {
				t.Fatal("a caller has a key that is not the one kept")
			}
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
			t.Fatalf("%d files in the folder, want the key alone (%v)", len(files), err)
		}
	}
}
