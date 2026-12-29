// Package card makes the file with which a blood test is added to Apple Health: a signed SMART Health Card.
package card

import (
	"bytes"
	"compress/flate"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/rossetv/health-mcp/internal/model"
)

// leftOut says which results do not go into the file.
func leftOut(r model.Result) bool {
	return r.Value == nil && r.Text == ""
}

// Make signs the blood test into a card file, and names the results it left out.
func Make(key *ecdsa.PrivateKey, issuer string, p model.Patient, t model.BloodTest, now time.Time) (file []byte, left []string, err error) {
	patient := resource{ResourceType: "Patient", Name: []humanName{{Family: p.Family, Given: []string{p.Given}}}, BirthDate: p.BirthDate}
	entries := []entry{{FullURL: "resource:0", Resource: patient}}
	for _, r := range t.Results {
		if leftOut(r) {
			left = append(left, r.Name)
			continue
		}
		entries = append(entries, entry{FullURL: fmt.Sprintf("resource:%d", len(entries)), Resource: observation(r, t.Date)})
	}
	body, err := json.Marshal(payload{
		Issuer: issuer,
		// A minute back, for a phone whose clock is behind.
		NotBefore: now.Unix() - 60,
		VC: credential{
			Type:    []string{"https://smarthealth.cards#health-card", "https://smarthealth.cards#laboratory"},
			Subject: subject{FHIRVersion: "4.0.1", Bundle: bundle{ResourceType: "Bundle", Type: "collection", Entry: entries}},
		},
	})
	if err != nil {
		return nil, nil, err
	}
	signed, err := sign(key, body)
	if err != nil {
		return nil, nil, err
	}
	file, err = json.Marshal(map[string][]string{"verifiableCredential": {signed}})
	return file, left, err
}

func observation(r model.Result, date string) resource {
	o := resource{
		ResourceType:      "Observation",
		Status:            "final",
		Category:          []concept{{Coding: []coding{{System: "http://terminology.hl7.org/CodeSystem/observation-category", Code: "laboratory"}}}},
		Code:              &concept{Text: r.Name},
		Subject:           &reference{Reference: "resource:0"},
		EffectiveDateTime: date,
	}
	if r.LOINC != "" {
		o.Code.Coding = []coding{{System: "http://loinc.org", Code: r.LOINC, Display: r.Name}}
	}
	if r.Value != nil {
		o.ValueQuantity = quantityOf(*r.Value, r.Unit)
		o.ValueQuantity.Comparator = r.Comparator
	} else {
		o.ValueString = r.Text
	}
	rng := referenceRange{Text: r.Range}
	if r.Low != nil {
		rng.Low = quantityOf(*r.Low, r.Unit)
		rng.Low.System, rng.Low.Code = "", ""
	}
	if r.High != nil {
		rng.High = quantityOf(*r.High, r.Unit)
		rng.High.System, rng.High.Code = "", ""
	}
	if rng != (referenceRange{}) {
		o.ReferenceRange = []referenceRange{rng}
	}
	return o
}

// plain and spellings turn, one after the other, the ways a lab writes a unit towards its UCUM code.
var plain = strings.NewReplacer(" ", "", "µ", "u", "μ", "u", "×", "x", "10³", "10^3", "²", "2", "³", "3", "⁶", "^6", "⁹", "^9", "¹²", "^12")

var spellings = strings.NewReplacer(
	"x10^", "10*", "x10E", "10*", "x10e", "10*", "x10*", "10*", "10^", "10*", "10E", "10*", "10e", "10*",
	"ml", "mL", "dl", "dL", "fl", "fL", "/l", "/L",
	"IU", "[iU]",
	"1.73m^2", "{1.73_m2}", "1.73m2", "{1.73_m2}",
	"mmHg", "mm[Hg]", "mm/hr", "mm/h",
)

// ucumCodes holds the codes a file may claim: a wrong one could be refused or misread.
var ucumCodes = func() map[string]bool {
	codes := map[string]bool{}
	for _, c := range strings.Fields(`%
		g/L g/dL mg/L mg/dL ug/L ug/dL ug/mL ng/L ng/dL ng/mL pg pg/mL mg/g
		mol/L mmol/L umol/L nmol/L pmol/L mmol/mol mg/mmol
		U/L kU/L [iU]/L [iU]/mL m[iU]/L m[iU]/mL u[iU]/mL k[iU]/L
		10*9/L 10*12/L 10*3/uL 10*6/uL
		L/L fL mm/h mm[Hg] mL/min mL/min/{1.73_m2}`) {
		codes[c] = true
	}
	return codes
}()

func quantityOf(v float64, unit string) *quantity {
	q := &quantity{Value: v, Unit: unit}
	if code := spellings.Replace(plain.Replace(unit)); ucumCodes[code] {
		q.System, q.Code = "http://unitsofmeasure.org", code
	}
	return q
}

// sign makes the compact JWS a health card is: a deflated payload, signed as r||s.
func sign(key *ecdsa.PrivateKey, body []byte) (string, error) {
	kid, err := keyID(&key.PublicKey)
	if err != nil {
		return "", err
	}
	header, err := json.Marshal(struct {
		Zip string `json:"zip"`
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}{"DEF", "ES256", kid})
	if err != nil {
		return "", err
	}
	var packed bytes.Buffer
	w, err := flate.NewWriter(&packed, flate.BestCompression)
	if err != nil {
		return "", err
	}
	if _, err := w.Write(body); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	b64 := base64.RawURLEncoding
	input := b64.EncodeToString(header) + "." + b64.EncodeToString(packed.Bytes())
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + b64.EncodeToString(sig), nil
}

// keyID is the key's thumbprint as RFC 7638 has it.
func keyID(pub *ecdsa.PublicKey) (string, error) {
	// An uncompressed point: one byte of form, then x and y.
	point, err := pub.Bytes()
	if err != nil {
		return "", err
	}
	b64 := base64.RawURLEncoding
	sum := sha256.Sum256(fmt.Appendf(nil, `{"crv":"P-256","kty":"EC","x":"%s","y":"%s"}`, b64.EncodeToString(point[1:33]), b64.EncodeToString(point[33:])))
	return b64.EncodeToString(sum[:]), nil
}

type payload struct {
	Issuer    string     `json:"iss"`
	NotBefore int64      `json:"nbf"`
	VC        credential `json:"vc"`
}

type credential struct {
	Type    []string `json:"type"`
	Subject subject  `json:"credentialSubject"`
}

type subject struct {
	FHIRVersion string `json:"fhirVersion"`
	Bundle      bundle `json:"fhirBundle"`
}

type bundle struct {
	ResourceType string  `json:"resourceType"`
	Type         string  `json:"type"`
	Entry        []entry `json:"entry"`
}

type entry struct {
	FullURL  string   `json:"fullUrl"`
	Resource resource `json:"resource"`
}

// resource is a FHIR Patient or Observation.
type resource struct {
	ResourceType      string           `json:"resourceType"`
	Name              []humanName      `json:"name,omitempty"`
	BirthDate         string           `json:"birthDate,omitempty"`
	Status            string           `json:"status,omitempty"`
	Category          []concept        `json:"category,omitempty"`
	Code              *concept         `json:"code,omitempty"`
	Subject           *reference       `json:"subject,omitempty"`
	EffectiveDateTime string           `json:"effectiveDateTime,omitempty"`
	ValueQuantity     *quantity        `json:"valueQuantity,omitempty"`
	ValueString       string           `json:"valueString,omitempty"`
	ReferenceRange    []referenceRange `json:"referenceRange,omitempty"`
}

type humanName struct {
	Family string   `json:"family"`
	Given  []string `json:"given"`
}

type concept struct {
	Coding []coding `json:"coding,omitempty"`
	Text   string   `json:"text,omitempty"`
}

type coding struct {
	System  string `json:"system"`
	Code    string `json:"code"`
	Display string `json:"display,omitempty"`
}

type reference struct {
	Reference string `json:"reference"`
}

type quantity struct {
	Value      float64 `json:"value"`
	Comparator string  `json:"comparator,omitempty"`
	Unit       string  `json:"unit,omitempty"`
	System     string  `json:"system,omitempty"`
	Code       string  `json:"code,omitempty"`
}

type referenceRange struct {
	Low  *quantity `json:"low,omitempty"`
	High *quantity `json:"high,omitempty"`
	Text string    `json:"text,omitempty"`
}
