package card

import "strings"

// equals names units that measure the same by another name.
var equals = map[string]string{
	"ng/mL": "ug/L", "ug/mL": "mg/L", "pg/mL": "ng/L",
	"U/mL": "kU/L", "mU/mL": "U/L", "uU/mL": "mU/L",
	"10*3/uL": "10*9/L", "10*6/uL": "10*12/L",
}

// SameUnit gives one spelling to units whose numbers can be compared as they are.
func SameUnit(unit string) string {
	// Labs write the international unit and U for one another, with any prefix.
	code := strings.ReplaceAll(spellings.Replace(plain.Replace(unit)), "[iU]", "U")
	if other, ok := equals[code]; ok {
		return other
	}
	return code
}
