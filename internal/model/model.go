// Package model holds the types the other packages share.
package model

import (
	"errors"
	"time"
)

// ErrNotFound is what a lookup answers when there is no such thing.
var ErrNotFound = errors.New("not found")

// Sample is one reading, from a sync or from an export.
type Sample struct {
	Kind       string
	Start, End time.Time
	Value      float64
	// Text is the sleep stage.
	Text, Source string
	// Hardware is the device of a reading that adds up, as "Watch6,2", which only
	// an export tells. The copy does not keep it.
	Hardware string
}

// Entry is one thing Claude was told to add to Health.
type Entry struct {
	ID, Kind string
	Value    float64
	Value2   *float64
	Unit     string
	At       time.Time
	Meal     string
	// Sleep has an end and a stage in place of a value.
	End   time.Time
	Stage string
	// A zero time is a step that has not happened.
	Made, Cancelled, Handed time.Time
	// Run is the sync run the entry was handed to.
	Run string
	// Done is that run's word that the log action was passed.
	Done bool
	// Look is what Health's own data shows.
	Look Look
	// Settled is the person's word: one of the Settled values, or empty.
	Settled string
}

// Look is what a read of Health found of an entry that was handed out.
type Look string

const (
	LookNone       Look = ""
	LookFound      Look = "found"
	LookNotFound   Look = "not_found"
	LookCannotTell Look = "cannot_tell"
)

// What the person can say about an entry that is in question.
const (
	SettledArrived = "it_arrived"
	SettledLeave   = "leave_it"
	SettledAgain   = "add_again"
)

// Status is where an entry stands, in the words Claude says.
type Status string

const (
	StatusWaiting     Status = "waiting for the next sync"
	StatusCancelled   Status = "cancelled"
	StatusAdded       Status = "added"
	StatusInDoubt     Status = "in doubt: look in Health"
	StatusOnItsWay    Status = "on its way to Health now"
	StatusChecking    Status = "being checked, nothing to do yet"
	StatusNotInHealth Status = "not in Health"
	StatusArrived     Status = "the person said it arrived"
	StatusLeft        Status = "left as it is, as the person said"
	StatusAddedAgain  Status = "added again, as the person said"
)

// checkAfter is how long a hand-out may take to reach Health.
const checkAfter = 3 * time.Minute

// giveUpAfter ends the wait for a look, whatever kept it from coming.
const giveUpAfter = 24 * time.Hour

// Status says where the entry stands at now.
func (e Entry) Status(now time.Time) Status {
	switch e.Settled {
	case SettledArrived:
		return StatusArrived
	case SettledLeave:
		return StatusLeft
	case SettledAgain:
		return StatusAddedAgain
	}
	switch {
	case e.Handed.IsZero() && !e.Cancelled.IsZero():
		return StatusCancelled
	case e.Handed.IsZero():
		return StatusWaiting
	case e.Done && e.Look == LookNotFound:
		return StatusInDoubt
	case e.Done || e.Look == LookFound:
		return StatusAdded
	case e.Look == LookNotFound:
		return StatusNotInHealth
	case e.Look == LookCannotTell || e.Look == LookNone && now.Sub(e.Handed) > giveUpAfter:
		return StatusInDoubt
	case now.Sub(e.Handed) < checkAfter:
		return StatusOnItsWay
	}
	return StatusChecking
}

// BloodTest is one saved blood test.
type BloodTest struct {
	ID        string
	Date, Lab string
	Results   []Result
	Revision  int
}

// Result is one line of a blood test.
type Result struct {
	Name, LOINC            string
	Value                  *float64
	Comparator, Text, Unit string
	Low, High              *float64
	Range                  string
}

// Patient is who a blood test file names.
type Patient struct {
	Given, Family, BirthDate string
}

// Freshness is how old the copy is.
type Freshness struct {
	AsOf, RunningSince time.Time
	// Stopped is the last sync that never finished, nil once a later one has.
	Stopped *StoppedSync
	ByKind  map[string]KindState
}

// StoppedSync is a sync that did not finish.
type StoppedSync struct {
	Started time.Time
	// Kind is the one it stopped at, empty where it was not at one.
	Kind string
	// Entry says it stopped while it added entries to Health.
	Entry bool
}

// KindState is how fresh one kind is.
type KindState struct {
	// Known says Health is known to hold the kind, without which no sync reads it.
	Known bool
	// LeftOut says no sync reads the kind any more, as two stopped at it.
	LeftOut   bool
	CoveredTo time.Time
	// KnownFrom is where a copy that only syncs have filled begins; zero after an export.
	KnownFrom  time.Time
	Delivered  bool
	EmptySince time.Time
	Refused    string
	// Skipped is how many readings below zero the last sync or export that met any
	// left out, and SkippedAt the time of the newest.
	Skipped   int
	SkippedAt time.Time
	// MissingHours are left out, as a Watch was worn and no sum of its own came.
	// Where that is so of several days with none since, WatchesAsked holds the names
	// that the last sync asked for.
	MissingHours []time.Time
	WatchesAsked []string
}

// ExportState is how far the upload of a Health export has come.
type ExportState struct {
	State    string
	At, Size int64
	Readings int
	Until    time.Time
	LastSync time.Time
	Problem  string
}

// Part is a part of the service that signs in on its own.
type Part string

const (
	Site Part = "site"
	MCP  Part = "mcp"
	Sync Part = "sync"
)

// Settings is what the service is started with.
type Settings struct {
	Site, Team      string
	Audiences       map[Part]string
	Owners          []string
	Zone            *time.Location
	OffRead, OffLog map[string]bool
}

// ReadFunc hands every reading of a source to add.
type ReadFunc func(add func(Sample) error) error

// HourlyFunc turns the readings that touch the time from from to to into its
// hourly totals. known names the sources whose name need not say what they are.
type HourlyFunc func(readings []Sample, from, to time.Time, known map[string]Device) []Sample
