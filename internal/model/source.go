package model

import "strings"

// SourceName spells a source as Shortcuts sends it and compares it. Apple's own
// "Apple Watch" has a no-break space in it, which an export keeps.
func SourceName(name string) string {
	return strings.TrimSpace(strings.ReplaceAll(name, "\u00a0", " "))
}

// Device is what a source is known to be, whatever it is called.
type Device int

const (
	Watch Device = iota + 1
	// Phone is an iPhone or an iPad.
	Phone
)
