// Package export reads the export.zip of Apple's Health app, a reading at a
// time, so that a file of any size needs about the same memory.
//
// No error holds a value or a name from the file.
package export

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
)

const (
	// maxSize bounds what a zip may unpack to; archive/zip refuses a file that
	// holds more than it declares.
	maxSize = 8 << 30
	// maxToken and maxDepth bound what the XML decoder keeps in memory.
	maxToken = 1 << 20
	maxDepth = 16
	// maxHead is how far in the root element may begin.
	maxHead = 1 << 20
	// maxLeft bounds how many record types are counted by name.
	maxLeft = 200

	progressStep = 1 << 20
	dateLayout   = "2006-01-02 15:04:05 -0700"
	root         = "HealthData"
)

var (
	errNotZip   = errors.New("export: the file is not a readable zip")
	errNoExport = errors.New("export: the zip holds no Health export")
	errTooLarge = errors.New("export: the export is too large")
	errDamaged  = errors.New("export: the export is damaged or not as Health writes it")
	errNoDate   = errors.New("export: the export does not say when it was made")
)

// File is a Health export inside its zip.
type File struct {
	path string
	date time.Time
}

// Open finds the export in the zip and reads the date it was made.
func Open(path string) (*File, error) {
	d, err := open(context.Background(), path)
	if err != nil {
		return nil, err
	}
	defer d.close()
	for {
		t, err := d.token()
		if err != nil {
			return nil, errDamaged
		}
		switch t := t.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "ExportDate":
				date, err := time.Parse(dateLayout, attr(t, "value"))
				if err != nil {
					return nil, errNoDate
				}
				return &File{path: path, date: date}, nil
			// The date stands before these; do not read years of them for it.
			case "Record", "Correlation", "Workout":
				return nil, errNoDate
			}
		case xml.EndElement:
			if d.depth == 0 {
				return nil, errNoDate
			}
		}
	}
}

// Date is when the export was made.
func (f *File) Date() time.Time { return f.date }

// Read hands every reading to add, as it stands in the file, and stops at add's
// first error. left counts by record type what was not handed on: a type that is
// no kind's, or a record of a kind that could not be read. progress, which may
// be nil, is told how many of the unpacked bytes are read.
func (f *File) Read(ctx context.Context, add func(model.Sample) error, progress func(done, all int64)) (left map[string]int, err error) {
	d, err := open(ctx, f.path)
	if err != nil {
		return nil, err
	}
	defer d.close()

	r := &reader{add: add, left: map[string]int{}, byHK: map[string]kinds.Kind{}}
	for _, k := range kinds.All {
		if k.Name != "sleep" {
			r.byHK[k.HK] = k
		}
	}
	var told int64
	// A Correlation's records also stand by themselves, so its own are passed over.
	correlation := 0
	for {
		t, err := d.token()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errDamaged
		}
		if progress != nil && d.in.n-told >= progressStep {
			told = d.in.n
			progress(told, d.size)
		}
		switch t := t.(type) {
		case xml.StartElement:
			switch {
			case correlation > 0:
			case t.Name.Local == "Correlation":
				correlation = d.depth
			case t.Name.Local == "Record":
				err = r.record(t)
			}
		case xml.EndElement:
			if correlation > d.depth {
				correlation = 0
			}
		}
		if err != nil {
			return nil, err
		}
		if d.depth == 0 {
			break
		}
	}
	// The zip's checksum is only compared at the end of the file.
	if _, err := io.Copy(io.Discard, d.in); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errDamaged
	}
	if progress != nil {
		progress(d.size, d.size)
	}
	return r.left, nil
}

// decoder is an open export, at the start of its root element.
type decoder struct {
	zip   *zip.ReadCloser
	entry io.ReadCloser
	in    *input
	xml   *xml.Decoder
	size  int64
	depth int
}

func open(ctx context.Context, name string) (*decoder, error) {
	z, err := zip.OpenReader(name)
	if err != nil {
		return nil, errNotZip
	}
	damaged := false
	// The export's name is translated, so it is known by its root element.
	for _, f := range z.File {
		base := strings.ToLower(path.Base(f.Name))
		if path.Ext(base) != ".xml" || base == "export_cda.xml" {
			continue
		}
		// Told apart from a zip without an export: this file may be it.
		entry, err := f.Open()
		if err != nil {
			continue
		}
		in := &input{ctx: ctx, r: entry}
		buf := bufio.NewReaderSize(in, 64<<10)
		if !seekRoot(buf, in) {
			damaged = damaged || in.failed
			_ = entry.Close()
			continue
		}
		if f.UncompressedSize64 > maxSize {
			_ = entry.Close()
			_ = z.Close()
			return nil, errTooLarge
		}
		x := xml.NewDecoder(io.MultiReader(strings.NewReader("<"), buf))
		x.Strict = false
		in.limit = in.n + maxToken
		return &decoder{zip: z, entry: entry, in: in, xml: x, size: int64(f.UncompressedSize64)}, nil
	}
	_ = z.Close()
	if damaged {
		return nil, errDamaged
	}
	return nil, errNoExport
}

// seekRoot reads up to just past the "<" of the root element. What stands before
// it is dropped unparsed, as some iOS versions write a malformed DTD there.
func seekRoot(buf *bufio.Reader, in *input) bool {
	in.limit = maxHead
	for {
		_, err := buf.ReadSlice('<')
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return false
		}
		next, err := buf.Peek(len(root) + 1)
		if err == nil && string(next[:len(root)]) == root && strings.IndexByte(" \t\r\n>", next[len(root)]) >= 0 {
			return true
		}
	}
}

func (d *decoder) token() (xml.Token, error) {
	t, err := d.xml.Token()
	if err != nil {
		return nil, err
	}
	d.in.limit = d.in.n + maxToken
	switch t.(type) {
	case xml.StartElement:
		if d.depth++; d.depth > maxDepth {
			return nil, errDamaged
		}
	case xml.EndElement:
		d.depth--
	}
	return t, nil
}

func (d *decoder) close() {
	_ = d.entry.Close()
	_ = d.zip.Close()
}

// input counts what is read, stops past limit (0 is none) and turns the control
// characters that some exports carry, and XML forbids, into spaces.
type input struct {
	ctx      context.Context
	r        io.Reader
	n, limit int64
	failed   bool
}

func (in *input) Read(p []byte) (int, error) {
	if err := in.ctx.Err(); err != nil {
		return 0, err
	}
	if in.limit > 0 && in.n > in.limit {
		return 0, errDamaged
	}
	n, err := in.r.Read(p)
	in.n += int64(n)
	if err != nil && err != io.EOF {
		in.failed = true
	}
	for i, c := range p[:n] {
		if c < ' ' && c != '\t' && c != '\n' && c != '\r' {
			p[i] = ' '
		}
	}
	return n, err
}

type reader struct {
	add  func(model.Sample) error
	byHK map[string]kinds.Kind
	left map[string]int
}

func (r *reader) leave(recordType string) {
	if _, ok := r.left[recordType]; !ok {
		if len(r.left) >= maxLeft || len(recordType) > 100 || !strings.HasPrefix(recordType, "HK") {
			recordType = "other"
		}
	}
	// Cloned, or the key would keep its whole element in memory.
	r.left[strings.Clone(recordType)]++
}

func (r *reader) record(e xml.StartElement) error {
	recordType := attr(e, "type")
	k, isQuantity := r.byHK[recordType]
	sleep, _ := kinds.ByName("sleep")
	s, ok := span(e)
	switch {
	case ok && recordType == sleep.HK:
		s.Kind = sleep.Name
		s.Text, ok = stages[strings.TrimPrefix(attr(e, "value"), "HKCategoryValueSleepAnalysis")]
	case ok && isQuantity:
		s.Kind = k.Name
		if k.Hourly {
			s.Source, s.Hardware = strings.Clone(model.SourceName(attr(e, "sourceName"))), strings.Clone(product(attr(e, "device")))
		}
		s.Value, ok = convert(attr(e, "value"), attr(e, "unit"), k.Unit)
	default:
		ok = false
	}
	if !ok {
		r.leave(recordType)
		return nil
	}
	return r.add(s)
}

// stages gives the words a sync sends for the export's category values.
var stages = map[string]string{
	"InBed":             "In Bed",
	"Asleep":            "Asleep",
	"AsleepUnspecified": "Asleep",
	"Awake":             "Awake",
	"AsleepCore":        "Core",
	"AsleepDeep":        "Deep",
	"AsleepREM":         "REM",
}

// span reads what every reading has: its time and its source.
func span(e xml.StartElement) (model.Sample, bool) {
	start, err1 := time.Parse(dateLayout, attr(e, "startDate"))
	end, err2 := time.Parse(dateLayout, attr(e, "endDate"))
	if err1 != nil || err2 != nil || end.Before(start) {
		return model.Sample{}, false
	}
	source := model.SourceName(attr(e, "sourceName") + " " + product(attr(e, "device")))
	// Cloned, or the source would keep its whole element in memory.
	return model.Sample{Start: start, End: end, Source: strings.Clone(source)}, true
}

// product picks the hardware ("Watch6,2") or else the model out of a device
// description such as "<<HKDevice: 0x1>, name:Apple Watch, hardware:Watch6,2, ...>".
func product(device string) string {
	for _, key := range []string{"hardware:", "model:"} {
		if _, rest, ok := strings.Cut(device, key); ok {
			value, _, _ := strings.Cut(rest, ", ")
			return strings.TrimRight(value, ">")
		}
	}
	return ""
}

func convert(value, from, to string) (float64, bool) {
	v, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	// An export writes a share as a fraction and labels it %.
	if from == "%" && to == "%" {
		from = "fraction"
	}
	return kinds.Convert(v, from, to)
}

func attr(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}
