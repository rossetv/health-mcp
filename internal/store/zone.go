package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

// notePlace keeps where the iPhone was, when a sync that could read Health shows
// another offset than the last kept one, or the same one no longer or newly being
// home's. The runs are pruned; what a few rows a trip say stays.
func (s *Store) notePlace(ctx context.Context, tx *sql.Tx, started time.Time, proof string) error {
	last, since, err := newestPlace(ctx, tx)
	if err != nil {
		return err
	}
	if last != "" {
		before, was := time.Parse(time.RFC3339, last)
		at, is := time.Parse(time.RFC3339, proof)
		_, offsetBefore := before.Zone()
		_, offset := at.Zone()
		atHome := zoneOf(proof, started, s.zone) == s.zone
		if was == nil && is == nil && offset == offsetBefore && atHome == (zoneOf(last, since, s.zone) == s.zone) {
			return nil
		}
	}
	return exec(ctx, tx, `INSERT INTO places (started, proof) VALUES (?, ?)`, toMicros(started), proof)
}

// newestPlace gives the last kept row of where the iPhone was, an empty proof
// where there is none.
func newestPlace(ctx context.Context, tx *sql.Tx) (proof string, started time.Time, err error) {
	var micros int64
	err = tx.QueryRowContext(ctx, `SELECT proof, started FROM places ORDER BY seq DESC LIMIT 1`).Scan(&proof, &micros)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, nil
	}
	return proof, fromMicros(micros), err
}

// Zone gives the zone the person's days are counted in: home, unless the iPhone
// was at another offset than home's at its last sync that could read Health. Then
// it is a fixed zone of that offset.
func (s *Store) Zone(ctx context.Context, home *time.Location) (*time.Location, error) {
	var zone *time.Location
	err := s.write(ctx, func(tx *sql.Tx) error {
		proof, started, err := newestPlace(ctx, tx)
		zone = zoneOf(proof, started, home)
		return err
	})
	if err != nil {
		return nil, err
	}
	return zone, nil
}

// Zones gives, for any time, the zone Zone would have given then: that of the
// last sync that had started by it, and home before the first.
func (s *Store) Zones(ctx context.Context, home *time.Location) (func(time.Time) *time.Location, error) {
	type since struct {
		started time.Time
		zone    *time.Location
	}
	var all []since
	err := s.write(ctx, func(tx *sql.Tx) (err error) {
		all, err = list(ctx, tx, func(scan func(...any) error) (since, error) {
			var proof string
			var started int64
			err := scan(&proof, &started)
			return since{fromMicros(started), zoneOf(proof, fromMicros(started), home)}, err
		}, `SELECT proof, started FROM places ORDER BY started, seq`)
		return err
	})
	if err != nil {
		return nil, err
	}
	return func(t time.Time) *time.Location {
		before, _ := slices.BinarySearchFunc(all, t, func(one since, t time.Time) int {
			if one.started.Before(t) {
				return -1
			}
			return 1
		})
		if before == 0 {
			return home
		}
		return all[before-1].zone
	}, nil
}

// zoneOf reads where the iPhone was from the newest steps reading a sync saw,
// which it writes with the offset it has at the time.
func zoneOf(proof string, started time.Time, home *time.Location) *time.Location {
	at, err := time.Parse(time.RFC3339, proof)
	if err != nil {
		return home
	}
	_, offset := at.Zone()
	// An old reading written across a clock change has the offset of the sync.
	for _, when := range []time.Time{at, started} {
		if _, atHome := when.In(home).Zone(); offset == atHome {
			return home
		}
	}
	// No place is further from UTC than these.
	if offset < -12*3600 || offset > 14*3600 {
		return home
	}
	return time.FixedZone("UTC"+at.Format("-07:00"), offset)
}
