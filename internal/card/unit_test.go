package card

import "testing"

func TestSuperscriptsOfThreeAreAPower(t *testing.T) {
	t.Parallel()
	if got, want := SameUnit("×10³/µL"), SameUnit("10^9/L"); got != want {
		t.Errorf("%q and %q", got, want)
	}
}

func TestMilliUnitsPerLitreAreOneAmountToCompareOnly(t *testing.T) {
	t.Parallel()
	for _, unit := range []string{"mU/L", "µIU/mL", "uU/mL"} {
		if SameUnit(unit) != SameUnit("mIU/L") {
			t.Errorf("%q is taken for another unit", unit)
		}
	}
	if q := quantityOf(2, "mU/L"); q.Unit != "mU/L" || q.Code != "" {
		t.Errorf("the file says %+v", q)
	}
}

func TestAnInternationalUnitIsAUnitToCompare(t *testing.T) {
	t.Parallel()
	for _, pair := range [][2]string{{"U/L", "IU/L"}, {"U/mL", "IU/mL"}, {"kU/L", "kIU/L"}, {"mIU/mL", "U/L"}, {"U/mL", "kU/L"}, {"mU/mL", "U/L"}} {
		if SameUnit(pair[0]) != SameUnit(pair[1]) {
			t.Errorf("%q and %q are taken for two units", pair[0], pair[1])
		}
	}
}
