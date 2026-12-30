package kinds

import (
	"math"
	"testing"
	"time"
)

func TestTableIsUnambiguous(t *testing.T) {
	t.Parallel()
	names, finds, hks := map[string]bool{BloodPressure: true}, map[string]string{}, map[string]bool{}
	for _, k := range All {
		if names[k.Name] || hks[k.HK] {
			t.Errorf("%s: name or export identifier used twice", k.Name)
		}
		names[k.Name], hks[k.HK] = true, true
		// A shared name would read one kind's readings as another's.
		for _, find := range append([]string{k.Find}, k.Also...) {
			if find == "" {
				continue
			}
			if other, taken := finds[find]; taken {
				t.Errorf("%s and %s are both found as %q", other, k.Name, find)
			}
			finds[find] = k.Name
		}
		if k.Unit != "" && k.Units[k.Unit] != 1 {
			t.Errorf("%s: its own unit %q is not one it takes", k.Name, k.Unit)
		}
	}
}

func TestEveryLoggedKindHasAUnitAndLimits(t *testing.T) {
	t.Parallel()
	for _, k := range All {
		// Sleep is logged with a stage and an end.
		if k.Log == "" || k.Area == Sleep {
			continue
		}
		if _, ok := k.Units[k.LogUnit]; !ok {
			t.Errorf("%s: logs in %q, which it does not take", k.Name, k.LogUnit)
		}
		if k.Min < 0 || k.Max <= k.Min {
			t.Errorf("%s: limits %v to %v", k.Name, k.Min, k.Max)
		}
		if k.Pair != "" {
			if _, ok := ByName(k.Pair); !ok {
				t.Errorf("%s: pairs with %q, which is no kind", k.Name, k.Pair)
			}
		}
	}
}

func TestConvertGoesBothWays(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		value    float64
		from, to string
		want     float64
	}{
		{1, "lb", "kg", 0.45359237},
		{1, "st", "lb", 14},
		{5, "mi", "km", 8.04672},
		{418.4, "kJ", "kcal", 100},
		{1500, "mg", "g", 1.5},
		{8, "fl_oz_us", "mL", 236.5882365},
		{98.6, "degF", "degC", 37},
		{100, "mg/dL", "mmol/L", 5.5507},
		{0.215, "fraction", "%", 21.5},
		{1, "fl_oz_imp", "mL", 28.4130625},
		{1, "pt_us", "mL", 473.176473},
		{1, "pt_imp", "fl_oz_imp", 20},
		{1, "cup_us", "fl_oz_us", 8},
		{1, "cup_imp", "mL", 284.130625},
		{1000, "yd", "km", 0.9144},
	} {
		got, ok := Convert(c.value, c.from, c.to)
		if !ok || math.Abs(got-c.want) > 1e-4 {
			t.Errorf("%v %s in %s: %v %v, want %v", c.value, c.from, c.to, got, ok, c.want)
		}
		back, ok := Convert(c.want, c.to, c.from)
		if !ok || math.Abs(back-c.value) > 1e-2 {
			t.Errorf("%v %s in %s: %v %v, want %v", c.want, c.to, c.from, back, ok, c.value)
		}
	}
	for _, c := range [][2]string{{"kg", "km"}, {"stone", "kg"}, {"kg", ""}} {
		if _, ok := Convert(1, c[0], c[1]); ok {
			t.Errorf("%q to %q was converted", c[0], c[1])
		}
	}
}

// The factors are applied by multiplying alone, so each must agree with Convert.
func TestUnitsFactorsAgreeWithConvert(t *testing.T) {
	t.Parallel()
	for _, k := range All {
		for unit, factor := range k.Units {
			got, ok := Convert(10, unit, k.Unit)
			if !ok || math.Abs(got-10*factor) > 1e-9*math.Max(1, got) {
				t.Errorf("%s: 10 %s is %v by factor, %v by Convert", k.Name, unit, 10*factor, got)
			}
		}
	}
}

// A scale that syncs late, or lunch logged at night, is dated hours before it
// reaches Health.
func TestKindsDatedBackAreReadAgainFurther(t *testing.T) {
	t.Parallel()
	late := map[string]bool{"resting_heart_rate": true, "systolic": true, "diastolic": true, "blood_glucose": true, "body_temperature": true}
	for _, k := range All {
		if (late[k.Name] || k.Area == Body || k.Area == Nutrition) && k.Recent != 36*time.Hour {
			t.Errorf("%s: read again from %v back", k.Name, k.Recent)
		}
	}
}

// Logging one of these stops the Shortcut, or has no action to do it with.
func TestOnlyWhatShortcutsCanDoHasAName(t *testing.T) {
	t.Parallel()
	cannotLog := map[string]bool{"exercise_minutes": true, "stand_minutes": true, "walking_heart_rate": true,
		"diastolic": true}
	for _, k := range All {
		if k.Find == "" {
			t.Errorf("%s has no name to find it by", k.Name)
		}
		if (k.Log != "") == cannotLog[k.Name] {
			t.Errorf("%s: logged as %q", k.Name, k.Log)
		}
		// Shortcuts adds the readings of an hour up, whatever the kind.
		if k.ByHour && !k.Total {
			t.Errorf("%s: read by the hour, and it does not add up", k.Name)
		}
	}
}

func TestUnitsThePhoneSendsAreRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind  string
		value float64
		unit  string
		want  float64
	}{
		{"body_temperature", 310.15, "K", 37},
		{"body_fat", 0.183, "count", 18.3},
		{"blood_oxygen", 0.97, "count", 97},
		{"body_fat", 18.3, "%", 18.3},
		{"steps", 812, "count", 812},
		{"body_mass_index", 24.5, "count", 24.5},
		{"heart_rate_variability", 0.045, "s", 45},
		{"exercise_minutes", 90, "s", 1.5},
		{"stand_minutes", 2, "hr", 120},
		{"weight", 82400, "g", 82.4},
		{"height", 1.82, "m", 182},
		{"sodium", 2.3, "g", 2300},
		{"blood_glucose", 5.5, "mmol<180.1558800000541>/L", 5.5},
		{"blood_glucose", 99.0857, "mg/dL", 5.5},
		{"active_energy", 2092, "J", 0.5},
		{"systolic", 15998.6864898, "Pa", 120},
	} {
		k, _ := ByName(c.kind)
		got, ok := Convert(c.value, c.unit, k.Unit)
		if !ok || math.Abs(got-c.want) > 1e-4 {
			t.Errorf("%s: %v %s is %v %v, want %v", c.kind, c.value, c.unit, got, ok, c.want)
		}
	}
	for _, name := range []string{"steps", "flights_climbed", "body_mass_index"} {
		k, _ := ByName(name)
		if got, ok := Convert(0.5, "%", k.Unit); ok {
			t.Errorf("%s: a share is read as a count, %v", name, got)
		}
	}
}

func TestLimitsStopSlipsAndTakeWhatPeopleHave(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ slips, real []float64 }{
		"walking_running_distance": {slips: []float64{0.005, 5000}, real: []float64{0.4, 100}},
		"active_energy":            {slips: []float64{0.5, 15000}, real: []float64{20, 8000}},
		"resting_energy":           {slips: []float64{0.5, 17000}, real: []float64{70, 3500}},
		"height":                   {slips: []float64{1.8, 70, 1800}, real: []float64{120, 215}},
		"weight":                   {slips: []float64{8.2, 824}, real: []float64{45, 250}},
		"waist":                    {slips: []float64{0.9, 34, 900}, real: []float64{55, 160}},
		"lean_mass":                {slips: []float64{6, 600}, real: []float64{30, 110}},
		"body_fat":                 {slips: []float64{0.18, 180}, real: []float64{4, 60}},
		"blood_oxygen":             {slips: []float64{0.97, 970}, real: []float64{75, 100}},
		"body_temperature":         {slips: []float64{3.7, 98.6, 310}, real: []float64{34, 41}},
		"blood_glucose":            {slips: []float64{0.3, 100}, real: []float64{2.5, 30}},
		"food_energy":              {slips: []float64{0.5, 25000}, real: []float64{2, 5000}},
		"protein":                  {slips: []float64{30000}, real: []float64{0.5, 250}},
		"fat":                      {slips: []float64{700}, real: []float64{0.5, 300}},
		"fibre":                    {slips: []float64{300}, real: []float64{0.5, 90}},
		"sodium":                   {slips: []float64{0.4, 25000}, real: []float64{5, 8000}},
		"caffeine":                 {slips: []float64{0.095, 5000}, real: []float64{2, 600}},
		"cholesterol_eaten":        {slips: []float64{0.2, 20000}, real: []float64{5, 1500}},
		"water":                    {slips: []float64{0.5, 25000}, real: []float64{30, 2000}},
	} {
		k, _ := ByName(name)
		fits := func(v float64) bool { return v >= k.Min && v <= k.Max }
		for _, v := range c.slips {
			if fits(v) {
				t.Errorf("%s: %v %s is taken", name, v, k.Unit)
			}
		}
		for _, v := range c.real {
			if !fits(v) {
				t.Errorf("%s: %v %s is refused", name, v, k.Unit)
			}
		}
	}
}
