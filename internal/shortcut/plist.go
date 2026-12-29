package shortcut

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"maps"
	"slices"
	"strconv"
)

type dict = map[string]any

// plist writes v as an XML property list.
func plist(v any) []byte {
	b := bytes.NewBufferString(xml.Header +
		`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` +
		"\n<plist version=\"1.0\">")
	value(b, v)
	b.WriteString("</plist>\n")
	return b.Bytes()
}

func value(b *bytes.Buffer, v any) {
	switch v := v.(type) {
	case dict:
		b.WriteString("<dict>")
		for _, k := range slices.Sorted(maps.Keys(v)) {
			element(b, "key", k)
			value(b, v[k])
		}
		b.WriteString("</dict>\n")
	case []any:
		b.WriteString("<array>")
		for _, item := range v {
			value(b, item)
		}
		b.WriteString("</array>\n")
	case string:
		element(b, "string", v)
	case int:
		element(b, "integer", strconv.Itoa(v))
	case float64:
		element(b, "real", strconv.FormatFloat(v, 'f', -1, 64))
	case bool:
		fmt.Fprintf(b, "<%t/>", v)
	default:
		panic(fmt.Sprintf("no property list form for %T", v))
	}
}

func element(b *bytes.Buffer, name, text string) {
	b.WriteString("<" + name + ">")
	_ = xml.EscapeText(b, []byte(text)) // a Buffer does not fail
	b.WriteString("</" + name + ">")
}
