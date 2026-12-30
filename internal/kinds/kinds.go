// Package kinds is the one table of the kinds of health data, which the server
// and the Shortcut's writer both read.
package kinds

import (
	"maps"
	"slices"
	"strings"
	"time"
)

// Area groups the kinds.
type Area string

const (
	Activity  Area = "activity"
	Heart     Area = "heart"
	Sleep     Area = "sleep"
	Body      Area = "body"
	Vitals    Area = "vitals"
	Nutrition Area = "nutrition"
)

// BloodPressure is the name an entry has that adds both pressures at once. It is
// no row of All: the systolic row's Log logs it and its Find looks it up.
const BloodPressure = "blood_pressure"

// Kind is one kind of health data.
type Kind struct {
	Name, Title string
	Area        Area
	// HK is the identifier in a Health export.
	HK string
	// Unit is the unit the kind is stored in.
	Unit string
	// Find and Log are Shortcuts' own names, Log empty where it cannot. Sleep is logged
	// with a stage and an end, and so without a LogUnit.
	Find, Log string
	// Also lists other names a reading may come back under.
	Also    []string
	LogUnit string
	// Total says readings add up over a day; otherwise they are averaged.
	Total bool
	// Hourly says the kind is stored as hourly totals.
	Hourly bool
	// Min and Max bound a plausible entry, in Unit.
	Min, Max float64
	// Units holds each unit a reading may arrive in, with the factor to Unit.
	// degF and K are not: they need more than a factor, which Convert knows.
	Units map[string]float64
	// Recent is how far back from what is covered a sync reads again.
	Recent time.Duration
	// Window is the most time one sync reads the kind over.
	Window time.Duration
	// LookBack is how far back from now syncs read again for what reached Health
	// late: three days once a day, and more than that once a week.
	LookBack time.Duration
	// ByHour says the Shortcut reads the kind as hourly sums, one of the Watch and
	// one of all sources: its readings are too many for the iPhone to send.
	ByHour bool
	// Pair is the kind the second value of an entry belongs to.
	Pair string
}

// denseWindow is what the iPhone gets through of a kind that is measured all day: two weeks of heart rate never arrive.
const denseWindow = 3 * 24 * time.Hour

type unit struct {
	of     string
	factor float64
}

// units gives each unit's size in the base unit of what it measures. The odd
// spellings are Apple's. An export writes a fraction and labels it %, which its
// reader converts from "fraction" itself.
var units = map[string]unit{
	"count":                     {"count", 1},
	"count/min":                 {"rate", 1},
	"ms":                        {"time", 1.0 / 60000},
	"s":                         {"time", 1.0 / 60},
	"mL/min·kg":                 {"oxygen uptake", 1},
	"mmHg":                      {"pressure", 1},
	"Pa":                        {"pressure", 1 / 133.322387415},
	"%":                         {"share", 1},
	"fraction":                  {"share", 100},
	"min":                       {"time", 1},
	"hr":                        {"time", 60},
	"m":                         {"length", 1},
	"km":                        {"length", 1000},
	"mi":                        {"length", 1609.344},
	"yd":                        {"length", 0.9144},
	"cm":                        {"length", 0.01},
	"ft":                        {"length", 0.3048},
	"in":                        {"length", 0.0254},
	"kg":                        {"mass", 1},
	"g":                         {"mass", 0.001},
	"mg":                        {"mass", 0.000001},
	"mcg":                       {"mass", 0.000000001},
	"lb":                        {"mass", 0.45359237},
	"st":                        {"mass", 6.35029318},
	"kcal":                      {"energy", 1},
	"Cal":                       {"energy", 1},
	"kJ":                        {"energy", 1 / 4.184},
	"J":                         {"energy", 1.0 / 4184},
	"mL":                        {"volume", 1},
	"L":                         {"volume", 1000},
	"fl_oz_us":                  {"volume", 29.5735295625},
	"fl_oz_imp":                 {"volume", 28.4130625},
	"cup_us":                    {"volume", 236.5882365},
	"cup_imp":                   {"volume", 284.130625},
	"pt_us":                     {"volume", 473.176473},
	"pt_imp":                    {"volume", 568.26125},
	"mmol/L":                    {"glucose", 1},
	"mmol<180.1558800000541>/L": {"glucose", 1},
	"mg/dL":                     {"glucose", 1 / 18.01558800000541},
	"degC":                      {"temperature", 1},
	"degF":                      {"temperature", 5.0 / 9},
	"K":                         {"temperature", 1},
}

// offsets is what a scale that does not start at zero adds before its factor.
var offsets = map[string]float64{"degF": -32, "K": -273.15}

// spoken holds what people write for a unit, in small letters. What could mean two
// units is left out, such as cal, oz, cup and pint.
var spoken = map[string]string{
	"ml": "mL", "millilitres": "mL", "milliliters": "mL",
	"l": "L", "litre": "L", "litres": "L", "liter": "L", "liters": "L",
	"kgs": "kg", "kilo": "kg", "kilos": "kg", "kilograms": "kg",
	"gram": "g", "grams": "g", "milligrams": "mg", "µg": "mcg", "μg": "mcg", "micrograms": "mcg",
	"lbs": "lb", "pound": "lb", "pounds": "lb", "stone": "st", "stones": "st",
	"calorie": "kcal", "calories": "kcal", "kilocalories": "kcal", "kj": "kJ",
	"bpm": "count/min", "mmhg": "mmHg", "percent": "%",
	"kilometres": "km", "kilometers": "km", "miles": "mi",
	"°c": "degC", "celsius": "degC", "°f": "degF", "fahrenheit": "degF",
	"mmol/l": "mmol/L", "mg/dl": "mg/dL",
}

// Unit gives a unit's own spelling for the way a person wrote it, and what it
// does not know as it is.
func Unit(said string) string {
	if _, ok := units[said]; ok {
		return said
	}
	low := strings.ToLower(strings.TrimSpace(said))
	if unit, ok := spoken[low]; ok {
		return unit
	}
	if _, ok := units[low]; ok {
		return low
	}
	return said
}

// Convert turns value from one unit into another. It reports false for a unit it
// does not know and for two that measure different things.
func Convert(value float64, from, to string) (float64, bool) {
	f, okFrom := units[from]
	t, okTo := units[to]
	if !okFrom || !okTo {
		return 0, false
	}
	if from == to {
		return value, true
	}
	// A % kind also arrives as a fraction of one, labelled count.
	if from == "count" && to == "%" {
		f = units["fraction"]
	} else if f.of != t.of {
		return 0, false
	}
	return (value+offsets[from])*f.factor/t.factor - offsets[to], true
}

// All is every kind, in the order they are listed to the person. The Shortcut
// reads them in this order, and the store takes it to tell at which kind a sync
// stopped: after a change of the order, a Shortcut installed before it reads in
// another one until it is installed again, and the wrong kind is blamed.
var All = build([]Kind{
	// First, as it shows which source is a Watch, by which the next ones are added up.
	{Name: "stand_minutes", Title: "Stand minutes", Area: Activity, HK: "HKQuantityTypeIdentifierAppleStandTime", Unit: "min", Find: "Stand Time", Max: 1440, Total: true, Hourly: true},
	{Name: "steps", Title: "Steps", Area: Activity, HK: "HKQuantityTypeIdentifierStepCount", Unit: "count", Find: "Steps", Log: "Steps", LogUnit: "count", Min: 1, Max: 100_000, Total: true, Hourly: true},
	{Name: "walking_running_distance", Title: "Walking and running distance", Area: Activity, HK: "HKQuantityTypeIdentifierDistanceWalkingRunning", Unit: "km", Find: "Walking + Running Distance", Log: "Walking + Running Distance", LogUnit: "km", Min: 0.01, Max: 300, Total: true, Hourly: true},
	{Name: "cycling_distance", Title: "Cycling distance", Area: Activity, HK: "HKQuantityTypeIdentifierDistanceCycling", Unit: "km", Find: "Cycling Distance", Log: "Cycling Distance", LogUnit: "km", Min: 0.01, Max: 1000, Total: true, Hourly: true},
	{Name: "flights_climbed", Title: "Flights climbed", Area: Activity, HK: "HKQuantityTypeIdentifierFlightsClimbed", Unit: "count", Find: "Flights Climbed", Log: "Flights Climbed", LogUnit: "count", Min: 1, Max: 1000, Total: true, Hourly: true},
	{Name: "active_energy", Title: "Active energy", Area: Activity, HK: "HKQuantityTypeIdentifierActiveEnergyBurned", Unit: "kcal", Find: "Active Calories", Log: "Active Calories", LogUnit: "kcal", Min: 1, Max: 10_000, Total: true, Hourly: true, ByHour: true},
	{Name: "resting_energy", Title: "Resting energy", Area: Activity, HK: "HKQuantityTypeIdentifierBasalEnergyBurned", Unit: "kcal", Find: "Resting Calories", Log: "Resting Calories", LogUnit: "kcal", Min: 1, Max: 6000, Total: true, Hourly: true, ByHour: true},
	{Name: "exercise_minutes", Title: "Exercise minutes", Area: Activity, HK: "HKQuantityTypeIdentifierAppleExerciseTime", Unit: "min", Find: "Exercise Time", Max: 1440, Total: true, Hourly: true},

	{Name: "heart_rate", Title: "Heart rate", Area: Heart, HK: "HKQuantityTypeIdentifierHeartRate", Unit: "count/min", Find: "Heart Rate", Log: "Heart Rate", LogUnit: "count/min", Min: 20, Max: 300},
	{Name: "resting_heart_rate", Title: "Resting heart rate", Area: Heart, HK: "HKQuantityTypeIdentifierRestingHeartRate", Unit: "count/min", Find: "Resting Heart Rate", Log: "Resting Heart Rate", LogUnit: "count/min", Min: 20, Max: 200},
	{Name: "walking_heart_rate", Title: "Walking heart rate", Area: Heart, HK: "HKQuantityTypeIdentifierWalkingHeartRateAverage", Unit: "count/min", Find: "Walking Heart Rate Average", Min: 30, Max: 250},
	{Name: "heart_rate_variability", Title: "Heart rate variability", Area: Heart, HK: "HKQuantityTypeIdentifierHeartRateVariabilitySDNN", Unit: "ms", Find: "Heart Rate Variability", Log: "Heart Rate Variability", LogUnit: "ms", Min: 1, Max: 500},
	{Name: "cardio_fitness", Title: "Cardio fitness", Area: Heart, HK: "HKQuantityTypeIdentifierVO2Max", Unit: "mL/min·kg", Find: "VO2 Max", Log: "VO2 Max", LogUnit: "mL/min·kg", Min: 10, Max: 100},

	{Name: "sleep", Title: "Sleep", Area: Sleep, HK: "HKCategoryTypeIdentifierSleepAnalysis", Find: "Sleep", Log: "Sleep", Recent: 36 * time.Hour},

	{Name: "weight", Title: "Weight", Area: Body, HK: "HKQuantityTypeIdentifierBodyMass", Unit: "kg", Find: "Weight", Log: "Weight", LogUnit: "kg", Min: 20, Max: 400},
	{Name: "height", Title: "Height", Area: Body, HK: "HKQuantityTypeIdentifierHeight", Unit: "cm", Find: "Height", Log: "Height", LogUnit: "cm", Min: 90, Max: 260},
	{Name: "body_mass_index", Title: "Body mass index", Area: Body, HK: "HKQuantityTypeIdentifierBodyMassIndex", Unit: "count", Find: "Body Mass Index", Log: "Body Mass Index", LogUnit: "count", Min: 8, Max: 100},
	{Name: "body_fat", Title: "Body fat", Area: Body, HK: "HKQuantityTypeIdentifierBodyFatPercentage", Unit: "%", Find: "Body Fat Percentage", Log: "Body Fat Percentage", LogUnit: "%", Min: 2, Max: 75},
	{Name: "lean_mass", Title: "Lean body mass", Area: Body, HK: "HKQuantityTypeIdentifierLeanBodyMass", Unit: "kg", Find: "Lean Body Mass", Log: "Lean Body Mass", LogUnit: "kg", Min: 10, Max: 150},
	{Name: "waist", Title: "Waist", Area: Body, HK: "HKQuantityTypeIdentifierWaistCircumference", Unit: "cm", Find: "Waist Circumference", Log: "Waist Circumference", LogUnit: "cm", Min: 45, Max: 250},

	{Name: "respiratory_rate", Title: "Respiratory rate", Area: Vitals, HK: "HKQuantityTypeIdentifierRespiratoryRate", Unit: "count/min", Find: "Respiratory Rate", Log: "Respiratory Rate", LogUnit: "count/min", Min: 3, Max: 80},
	{Name: "blood_oxygen", Title: "Blood oxygen", Area: Vitals, HK: "HKQuantityTypeIdentifierOxygenSaturation", Unit: "%", Find: "Oxygen Saturation", Log: "Oxygen Saturation", LogUnit: "%", Min: 50, Max: 100},
	{Name: "body_temperature", Title: "Body temperature", Area: Vitals, HK: "HKQuantityTypeIdentifierBodyTemperature", Unit: "degC", Find: "Body Temperature", Log: "Body Temperature", LogUnit: "degC", Min: 30, Max: 45},
	{Name: "systolic", Title: "Systolic blood pressure", Area: Vitals, HK: "HKQuantityTypeIdentifierBloodPressureSystolic", Unit: "mmHg", Find: "Systolic Blood Pressure", Log: "Systolic Blood Pressure", LogUnit: "mmHg", Min: 50, Max: 300, Pair: "diastolic"},
	{Name: "diastolic", Title: "Diastolic blood pressure", Area: Vitals, HK: "HKQuantityTypeIdentifierBloodPressureDiastolic", Unit: "mmHg", Find: "Diastolic Blood Pressure", Min: 25, Max: 200},
	{Name: "blood_glucose", Title: "Blood glucose", Area: Vitals, HK: "HKQuantityTypeIdentifierBloodGlucose", Unit: "mmol/L", Find: "Blood Glucose", Log: "Blood Glucose", LogUnit: "mmol<180.1558800000541>/L", Min: 1, Max: 50},

	{Name: "food_energy", Title: "Food energy", Area: Nutrition, HK: "HKQuantityTypeIdentifierDietaryEnergyConsumed", Unit: "kcal", Find: "Dietary Calories", Log: "Dietary Calories", LogUnit: "kcal", Min: 1, Max: 10_000, Total: true},
	{Name: "protein", Title: "Protein", Area: Nutrition, HK: "HKQuantityTypeIdentifierDietaryProtein", Unit: "g", Find: "Protein", Log: "Protein", LogUnit: "g", Max: 500, Total: true},
	{Name: "carbohydrates", Title: "Carbohydrates", Area: Nutrition, HK: "HKQuantityTypeIdentifierDietaryCarbohydrates", Unit: "g", Find: "Carbohydrates", Log: "Carbohydrates", LogUnit: "g", Max: 1500, Total: true},
	{Name: "fat", Title: "Fat", Area: Nutrition, HK: "HKQuantityTypeIdentifierDietaryFatTotal", Unit: "g", Find: "Total Fat", Log: "Total Fat", LogUnit: "g", Max: 500, Total: true},
	{Name: "saturated_fat", Title: "Saturated fat", Area: Nutrition, HK: "HKQuantityTypeIdentifierDietaryFatSaturated", Unit: "g", Find: "Saturated Fat", Log: "Saturated Fat", LogUnit: "g", Max: 300, Total: true},
	{Name: "sugar", Title: "Sugar", Area: Nutrition, HK: "HKQuantityTypeIdentifierDietarySugar", Unit: "g", Find: "Sugar", Log: "Sugar", LogUnit: "g", Max: 1000, Total: true},
	{Name: "fibre", Title: "Fibre", Area: Nutrition, HK: "HKQuantityTypeIdentifierDietaryFiber", Unit: "g", Find: "Fiber", Log: "Fiber", LogUnit: "g", Max: 200, Total: true},
	{Name: "sodium", Title: "Sodium", Area: Nutrition, HK: "HKQuantityTypeIdentifierDietarySodium", Unit: "mg", Find: "Sodium", Log: "Sodium", LogUnit: "mg", Min: 1, Max: 20_000, Total: true},
	{Name: "cholesterol_eaten", Title: "Cholesterol eaten", Area: Nutrition, HK: "HKQuantityTypeIdentifierDietaryCholesterol", Unit: "mg", Find: "Dietary Cholesterol", Log: "Dietary Cholesterol", LogUnit: "mg", Min: 1, Max: 5000, Total: true},
	{Name: "caffeine", Title: "Caffeine", Area: Nutrition, HK: "HKQuantityTypeIdentifierDietaryCaffeine", Unit: "mg", Find: "Caffeine", Log: "Caffeine", LogUnit: "mg", Min: 1, Max: 2000, Total: true},
	{Name: "water", Title: "Water", Area: Nutrition, HK: "HKQuantityTypeIdentifierDietaryWater", Unit: "mL", Find: "Water", Log: "Water", LogUnit: "mL", Min: 10, Max: 10_000, Total: true},
})

// SleepStages are the words for sleep that Shortcuts knows. It files any other
// as In Bed, with no error.
var SleepStages = []string{"Asleep", "Core", "Deep", "REM", "Awake", "In Bed"}

// datedBack names the kinds outside body and nutrition that are read again further.
var datedBack = []string{"resting_heart_rate", "systolic", "diastolic", "blood_glucose", "body_temperature"}

// build fills in what follows from the rest of a row.
func build(rows []Kind) []Kind {
	byUnit := map[string]map[string]float64{}
	for name, u := range units {
		if offsets[name] != 0 {
			continue
		}
		for _, row := range rows {
			to, ok := units[row.Unit]
			if !ok || to.of != u.of {
				continue
			}
			if byUnit[row.Unit] == nil {
				byUnit[row.Unit] = map[string]float64{}
			}
			byUnit[row.Unit][name] = u.factor / to.factor
		}
	}
	for i := range rows {
		k := &rows[i]
		k.Units = maps.Clone(byUnit[k.Unit])
		// Few, and often dated hours before they reach Health.
		if k.Area == Body || k.Area == Nutrition || slices.Contains(datedBack, k.Name) {
			k.Recent = 36 * time.Hour
		}
		if k.Recent == 0 {
			k.Recent = 6 * time.Hour
		}
		if k.Unit == "%" {
			k.Units["count"] = units["fraction"].factor
		}
		k.Window, k.LookBack = 31*24*time.Hour, 30*24*time.Hour
		// A sensor worn all day measures glucose every five minutes. What is read as
		// sums must not run ahead of the kinds that show which Watch was worn.
		if k.Hourly || k.Name == "heart_rate" || k.Name == "blood_glucose" {
			k.Window, k.LookBack = denseWindow, denseWindow
		}
	}
	return rows
}

// ByName gives the row of All with that name.
func ByName(name string) (Kind, bool) {
	for _, k := range All {
		if k.Name == name {
			return k, true
		}
	}
	return Kind{}, false
}
