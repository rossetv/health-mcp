package export

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/health-mcp/internal/model"
)

// The exports are made here: the repository's scan refuses records kept in a file.

const head = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE HealthData [
<!ELEMENT HealthData (ExportDate,Me,(Record|Correlation|Workout)*)>
<!ATTLIST Record type CDATA #REQUIRED>
]>
` + "<HealthData " + "locale=\"en_GB\">" + `
 <ExportDate value="2026-03-01 12:00:00 +0100"/>
 <Me HKCharacteristicTypeIdentifierBiologicalSex="HKBiologicalSexNotSet"/>
`

const tail = "</HealthData>\n"

const times = ` startDate="2026-02-01 08:00:00 +0000" endDate="2026-02-01 08:30:00 +0000"`

var (
	start = time.Date(2026, 2, 1, 8, 0, 0, 0, time.UTC)
	end   = start.Add(30 * time.Minute)
)

func record(kind, unit, value, more string) string {
	return fmt.Sprintf(`<Record type="%s" sourceName="Phone" unit="%s" value="%s"%s%s/>`+"\n", kind, unit, value, times, more)
}

const steps = "HKQuantityTypeIdentifierStepCount"

// zipped writes a zip of names and contents, in that order.
func zipped(t testing.TB, files ...string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "export.zip")
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for i := 0; i < len(files); i += 2 {
		f, err := w.Create(files[i])
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(f, files[i+1])
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func export(t testing.TB, body string) string {
	return zipped(t, "apple_health_export/export.xml", head+body+tail)
}

// read opens and reads, and returns what was handed on.
func read(path string) ([]model.Sample, map[string]int, error) {
	f, err := Open(path)
	if err != nil {
		return nil, nil, err
	}
	var got []model.Sample
	left, err := f.Read(context.Background(), func(s model.Sample) error {
		s.Start, s.End = s.Start.UTC(), s.End.UTC()
		got = append(got, s)
		return nil
	}, nil)
	return got, left, err
}

func mustRead(t *testing.T, body string) ([]model.Sample, map[string]int) {
	t.Helper()
	got, left, err := read(export(t, body))
	if err != nil {
		t.Fatal(err)
	}
	return got, left
}

func sample(kind string, value float64, source string) model.Sample {
	return model.Sample{Kind: kind, Start: start, End: end, Value: value, Source: source}
}

func equal(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestOpenReadsTheDateTheExportWasMade(t *testing.T) {
	t.Parallel()
	f, err := Open(export(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 3, 1, 11, 0, 0, 0, time.UTC); !f.Date().Equal(want) {
		t.Errorf("date %v, want %v", f.Date(), want)
	}
}

func TestExportIsFoundByItsRootWhateverItsName(t *testing.T) {
	t.Parallel()
	path := zipped(t,
		"dossier/export_cda.xml", head+record(steps, "count", "1", "")+tail,
		"dossier/autre.xml", "<ClinicalDocument/>",
		"dossier/exporté.xml", head+record(steps, "count", "2", "")+tail,
		"dossier/workout-routes/route.gpx", "<gpx/>")
	got, _, err := read(path)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, got, []model.Sample{sample("steps", 2, "Phone")})
}

func TestQuantitiesComeInTheUnitTheyAreStoredIn(t *testing.T) {
	t.Parallel()
	got, left := mustRead(t,
		record("HKQuantityTypeIdentifierBodyMass", "lb", "100", "")+
			record("HKQuantityTypeIdentifierOxygenSaturation", "%", "0.97", "")+
			record("HKQuantityTypeIdentifierBodyTemperature", "degF", "98.6", ""))
	want := []model.Sample{sample("weight", 45.359237, "Phone"), sample("blood_oxygen", 97, "Phone"), sample("body_temperature", 37, "Phone")}
	for i := range got {
		got[i].Value = math.Round(got[i].Value*1e6) / 1e6
	}
	equal(t, got, want)
	equal(t, left, map[string]int{})
}

func TestSourceNamesTheDevice(t *testing.T) {
	t.Parallel()
	got, _ := mustRead(t,
		record(steps, "count", "1", ` device="&lt;&lt;HKDevice: 0x1&gt;, name:Apple Watch, model:Watch, hardware:Watch6,2, software:10.0&gt;"`)+
			record(steps, "count", "2", ` device="&lt;&lt;HKDevice: 0x2&gt;, model:iPhone&gt;"`)+
			record(steps, "count", "3", ""))
	watch, phone := sample("steps", 1, "Phone"), sample("steps", 2, "Phone")
	watch.Hardware, phone.Hardware = "Watch6,2", "iPhone"
	equal(t, got, []model.Sample{watch, phone, sample("steps", 3, "Phone")})

	got, _ = mustRead(t, record("HKQuantityTypeIdentifierBodyMass", "kg", "80", ` device="&lt;&lt;HKDevice: 0x1&gt;, model:Scale&gt;"`))
	equal(t, got, []model.Sample{sample("weight", 80, "Phone Scale")})
}

func TestSourcesAreSpelledAsAPhoneSendsThem(t *testing.T) {
	t.Parallel()
	got, _ := mustRead(t, strings.Replace(record(steps, "count", "1", ""), `"Phone"`, "\"Alex’s Apple\u00a0Watch\"", 1))
	equal(t, got, []model.Sample{sample("steps", 1, "Alex’s Apple Watch")})
}

func TestSleepStagesComeInTheWordsASyncSends(t *testing.T) {
	t.Parallel()
	body := ""
	for _, v := range []string{"InBed", "AsleepUnspecified", "Awake", "AsleepCore", "AsleepDeep", "AsleepREM"} {
		body += record("HKCategoryTypeIdentifierSleepAnalysis", "", "HKCategoryValueSleepAnalysis"+v, "")
	}
	got, _ := mustRead(t, body)
	var words []string
	for _, s := range got {
		if s.Kind != "sleep" {
			t.Errorf("kind %q", s.Kind)
		}
		words = append(words, s.Text)
	}
	equal(t, words, []string{"In Bed", "Asleep", "Awake", "Core", "Deep", "REM"})
}

func TestBloodPressureInACorrelationCountsOnce(t *testing.T) {
	t.Parallel()
	both := record("HKQuantityTypeIdentifierBloodPressureSystolic", "mmHg", "120", "") +
		record("HKQuantityTypeIdentifierBloodPressureDiastolic", "mmHg", "80", "")
	got, _ := mustRead(t, `<Correlation type="HKCorrelationTypeIdentifierBloodPressure"`+times+`><MetadataEntry key="a" value="b"/>`+
		both+`</Correlation>`+both+record(steps, "count", "5", ""))
	equal(t, got, []model.Sample{sample("systolic", 120, "Phone"), sample("diastolic", 80, "Phone"), sample("steps", 5, "Phone")})
}

func TestWhatCannotBeHandedOnIsCounted(t *testing.T) {
	t.Parallel()
	body := record("HKQuantityTypeIdentifierNew", "count", "1", "") +
		record("HKQuantityTypeIdentifierNew", "count", "2", "") +
		record(steps, "kg", "1", "") +
		record(steps, "count", "NaN", "") +
		strings.Replace(record(steps, "count", "1", ""), "2026-02-01 08:30", "2026-02-01 07:30", 1) +
		record("HKCategoryTypeIdentifierSleepAnalysis", "", "HKCategoryValueSleepAnalysisNew", "") +
		record("Alex Sample", "count", "1", "")
	for i := range maxLeft {
		body += record(fmt.Sprintf("HKMade%d", i), "count", "1", "")
	}
	got, left := mustRead(t, body)
	equal(t, got, []model.Sample(nil))
	equal(t, left["HKQuantityTypeIdentifierNew"], 2)
	equal(t, left[steps], 3)
	equal(t, left["HKCategoryTypeIdentifierSleepAnalysis"], 1)
	// The name that is no identifier, and the types past the limit of names.
	equal(t, left["other"], 1+4)
	equal(t, left["Alex Sample"], 0)
}

func TestMalformedDTDAndControlCharactersAreRead(t *testing.T) {
	t.Parallel()
	broken := strings.Replace(head, "#REQUIRED>", `#REQUIRED "<<`, 1)
	path := zipped(t, "export.xml", broken+record(steps, "count", "7", ` sourceVersion="a`+"\x0b"+`b"`)+tail)
	got, _, err := read(path)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, got, []model.Sample{sample("steps", 7, "Phone")})
}

// forged writes one entry that declares size bytes, whatever it holds.
func forged(t *testing.T, content string, size uint64, crc uint32) string {
	t.Helper()
	var packed bytes.Buffer
	c, _ := flate.NewWriter(&packed, flate.BestSpeed)
	_, _ = io.WriteString(c, content)
	_ = c.Close()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	f, err := w.CreateRaw(&zip.FileHeader{Name: "export.xml", Method: zip.Deflate,
		CRC32: crc, CompressedSize64: uint64(packed.Len()), UncompressedSize64: size})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(packed.Bytes())
	_ = w.Close()
	path := filepath.Join(t.TempDir(), "export.zip")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWrongFilesAreRefusedWithoutSayingWhatTheyHold(t *testing.T) {
	t.Parallel()
	const secret = "Alexsecret"
	sum := func(s string) uint32 { return crc32.ChecksumIEEE([]byte(s)) }
	good := head + strings.Repeat(record(steps, "count", "1", ""), 2000) + tail
	noDate := "<HealthData>" + record(steps, "count", "1", "") + tail
	long := strings.Repeat("x", 2*maxToken)
	padded := good + strings.Repeat(" ", 1<<20)
	notZip := filepath.Join(t.TempDir(), "export.zip")
	if err := os.WriteFile(notZip, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, path string
		want       error
	}{
		{"not a zip", notZip, errNotZip},
		{"no export", zipped(t, secret+".xml", "<"+secret+"/>"), errNoExport},
		{"no date", zipped(t, "export.xml", noDate), errNoDate},
		{"bad date", zipped(t, "export.xml", `<HealthData><ExportDate value="`+secret+`"/></HealthData>`), errNoDate},
		{"cut short", zipped(t, "export.xml", head+record(steps, "count", "1", "")+"<Record "+secret), errDamaged},
		{"bad XML", export(t, "<"+secret+" <"), errDamaged},
		{"a huge element", export(t, `<Record value="`+long+`"/>`), errDamaged},
		{"a huge comment", export(t, "<!--"+long+"-->"), errDamaged},
		{"too deep", export(t, strings.Repeat("<a>", maxDepth)+strings.Repeat("</a>", maxDepth)), errDamaged},
		{"root too far in", zipped(t, "export.xml", strings.Repeat(" ", 2*maxHead)+good), errNoExport},
		{"declares too much", forged(t, good, maxSize+1, sum(good)), errTooLarge},
		{"holds more than it declares", forged(t, good, uint64(len(head)), sum(good)), errDamaged},
		{"holds less than it declares", forged(t, good, uint64(len(good))+1, sum(good)), errDamaged},
		{"a wrong checksum", forged(t, padded, uint64(len(padded)), sum(padded)+1), errDamaged},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := read(c.path)
			if !errors.Is(err, c.want) {
				t.Fatalf("error %v, want %v", err, c.want)
			}
		})
	}
}

func TestReadStopsAtAddsErrorAndAtACancel(t *testing.T) {
	t.Parallel()
	// More than one buffer of records, so that a cancel is seen before the end.
	f, err := Open(export(t, strings.Repeat(record(steps, "count", "1", ""), 2000)))
	if err != nil {
		t.Fatal(err)
	}
	full := errors.New("full")
	calls := 0
	_, err = f.Read(context.Background(), func(model.Sample) error { calls++; return full }, nil)
	if !errors.Is(err, full) || calls != 1 {
		t.Errorf("add's error: %v after %d calls", err, calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, err = f.Read(ctx, func(model.Sample) error { cancel(); return nil }, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("after a cancel: %v", err)
	}
}

func TestProgressRisesToTheWholeFile(t *testing.T) {
	t.Parallel()
	body := strings.Repeat(record(steps, "count", "1", ""), 20_000)
	f, err := Open(export(t, body))
	if err != nil {
		t.Fatal(err)
	}
	size := int64(len(head + body + tail))
	var done []int64
	_, err = f.Read(context.Background(), func(model.Sample) error { return nil }, func(d, all int64) {
		if all != size {
			t.Errorf("all %d, want %d", all, size)
		}
		done = append(done, d)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(done) < 3 || done[0] >= done[1] || done[len(done)-1] != size {
		t.Errorf("progress %v of %d", done, size)
	}
}

// BenchmarkRead reads a made export of 200 MB; sys-MB is all the memory the
// process has taken from the system.
func BenchmarkRead(b *testing.B) {
	path := filepath.Join(b.TempDir(), "export.zip")
	out, err := os.Create(path)
	if err != nil {
		b.Fatal(err)
	}
	w := zip.NewWriter(out)
	f, err := w.Create("apple_health_export/export.xml")
	if err != nil {
		b.Fatal(err)
	}
	_, _ = io.WriteString(f, head)
	var size, records int
	for size < 200<<20 {
		n, err := fmt.Fprintf(f, ` <Record type="HKQuantityTypeIdentifierHeartRate" sourceName="Alex Sample's Apple Watch" sourceVersion="10.0" device="&lt;&lt;HKDevice: 0x%x&gt;, name:Apple Watch, manufacturer:Apple Inc., model:Watch, hardware:Watch6,2, software:10.0&gt;" unit="count/min" creationDate="2026-02-01 08:00:00 +0000"%s value="%d">
  <MetadataEntry key="HKMetadataKeyHeartRateMotionContext" value="1"/>
 </Record>
`, records, times, 50+records%80)
		if err != nil {
			b.Fatal(err)
		}
		size += n
		records++
	}
	_, _ = io.WriteString(f, tail)
	if err := w.Close(); err != nil {
		b.Fatal(err)
	}
	if err := out.Close(); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(size))
	for b.Loop() {
		x, err := Open(path)
		if err != nil {
			b.Fatal(err)
		}
		got := 0
		if _, err := x.Read(context.Background(), func(model.Sample) error { got++; return nil }, nil); err != nil {
			b.Fatal(err)
		}
		if got != records {
			b.Fatalf("%d readings of %d", got, records)
		}
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	b.ReportMetric(float64(m.Sys)/(1<<20), "sys-MB")
}

func TestWorkoutsArePassedOver(t *testing.T) {
	t.Parallel()
	got, _ := mustRead(t, `<Workout workoutActivityType="HKWorkoutActivityTypeRunning" duration="30" durationUnit="min" sourceName="Phone"`+times+`>
  <WorkoutStatistics type="HKQuantityTypeIdentifierActiveEnergyBurned" sum="300" unit="kcal"/>
 </Workout>`+record(steps, "count", "5", ""))
	equal(t, got, []model.Sample{sample("steps", 5, "Phone")})
}
