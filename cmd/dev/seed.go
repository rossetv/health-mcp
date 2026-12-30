package main

import (
	"context"
	"math"
	"time"

	"github.com/rossetv/health-mcp/internal/kinds"
	"github.com/rossetv/health-mcp/internal/model"
	"github.com/rossetv/health-mcp/internal/store"
	"github.com/rossetv/health-mcp/internal/totals"
)

const (
	watch   = "Alex Sample's Watch"
	iPhone  = "Alex Sample's iPhone"
	seedAge = 2 * time.Hour
)

// seed fills the store as an export and one sync two hours ago would have, with
// three blood tests and one entry that the phone took and never reported. It
// gives the newest blood test.
func seed(ctx context.Context, s *store.Store, zone *time.Location, now time.Time) (model.BloodTest, error) {
	then := now.Add(-seedAge)
	s.SetClock(func() time.Time { return then })
	defer s.SetClock(time.Now)
	s.SetZone(zone)

	readings := year(then.In(zone))
	_, err := s.Import(ctx, then, func(add func(model.Sample) error) error {
		for _, r := range readings {
			if err := add(r); err != nil {
				return err
			}
		}
		return nil
	}, totals.Hourly)
	if err != nil {
		return model.BloodTest{}, err
	}

	// An entry is never queued to wait: the next real phone would put it into Health.
	if _, _, err := s.AddEntries(ctx, []model.Entry{{Kind: "weight", Value: 82.4, Unit: "kg"}}); err != nil {
		return model.BloodTest{}, err
	}
	if err := sync(ctx, s, readings, then.In(zone)); err != nil {
		return model.BloodTest{}, err
	}

	var newest model.BloodTest
	for _, t := range []struct {
		daysAgo                       int
		ferritin, cholesterol, vitamn float64
	}{{320, 38, 5.3, 41}, {170, 56, 4.9, 58}, {20, 88, 4.6, 72}} {
		newest, _, err = s.SaveBloodTest(ctx, model.BloodTest{
			Date: then.AddDate(0, 0, -t.daysAgo).In(zone).Format(time.DateOnly), Lab: "Example Lab",
			Results: []model.Result{
				{Name: "Ferritin", LOINC: "2276-4", Value: &t.ferritin, Unit: "ng/mL", Low: ptr(30), High: ptr(400)},
				{Name: "Total cholesterol", LOINC: "2093-3", Value: &t.cholesterol, Unit: "mmol/L", High: ptr(5)},
				{Name: "Vitamin D", Value: &t.vitamn, Unit: "nmol/L", Low: ptr(50)},
			},
		})
		if err != nil {
			return model.BloodTest{}, err
		}
	}
	return newest, nil
}

func ptr(v float64) *float64 { return &v }

// sync is a run that takes the waiting entry, breaks off before it says so, and
// still brings what it read.
func sync(ctx context.Context, s *store.Store, readings []model.Sample, then time.Time) error {
	proof := then.Format(time.RFC3339)
	run, err := s.StartRun(ctx, proof)
	if err != nil {
		return err
	}
	if _, err := s.Next(ctx, run.ID, ""); err != nil {
		return err
	}
	byKind := map[string][]model.Sample{}
	for _, r := range readings {
		byKind[r.Kind] = append(byKind[r.Kind], r)
	}
	for _, k := range kinds.All {
		rows := byKind[k.Name]
		if rows == nil {
			continue
		}
		if k.Hourly {
			rows = totals.Hourly(rows, then.AddDate(0, 0, -7), then, nil)
		}
		if err := s.Apply(ctx, run.ID, k.Name, rows); err != nil {
			return err
		}
	}
	return s.EndRun(ctx, run.ID, proof)
}

// year makes up a year of readings up to now, the same way at every start.
func year(now time.Time) []model.Sample {
	var out []model.Sample
	for ago := 365; ago >= 0; ago-- {
		day := time.Date(now.Year(), now.Month(), now.Day()-ago, 0, 0, 0, 0, now.Location())
		// wave is a number from -1 to 1 that differs from day to day.
		wave := math.Sin(float64(day.YearDay()) * 1.7)
		add := func(kind string, at time.Duration, last time.Duration, value float64, source string) *model.Sample {
			start := day.Add(at)
			if start.Add(last).After(now) {
				return &model.Sample{}
			}
			out = append(out, model.Sample{Kind: kind, Start: start, End: start.Add(last), Value: math.Round(value*100) / 100, Source: source})
			return &out[len(out)-1]
		}

		for hour := 8; hour <= 20; hour++ {
			at := time.Duration(hour) * time.Hour
			steps := 550 + 250*wave + 200*math.Sin(float64(hour))
			add("steps", at, time.Hour, math.Round(steps), watch)
			add("walking_running_distance", at, time.Hour, steps*0.00072, watch)
			add("active_energy", at, time.Hour, steps*0.045, watch)
			add("resting_energy", at, time.Hour, 72, watch)
			add("heart_rate", at, 0, 72+9*wave+6*math.Sin(float64(hour)*2), watch)
		}
		add("exercise_minutes", 18*time.Hour, time.Hour, 30+15*wave, watch)
		add("resting_heart_rate", 7*time.Hour, 0, 58+3*wave, watch)
		add("heart_rate_variability", 7*time.Hour, 0, 45+10*wave, watch)

		// The night that ends on this day.
		at := -time.Hour + time.Duration(20*wave)*time.Minute
		for _, part := range []struct {
			stage   string
			minutes int
		}{{"Core", 100}, {"Deep", 60}, {"Core", 110}, {"REM", 70}, {"Awake", 10}, {"Core", 60}, {"REM", 40}} {
			last := time.Duration(part.minutes) * time.Minute
			add("sleep", at, last, 0, watch).Text = part.stage
			at += last
		}

		add("weight", 7*time.Hour+30*time.Minute, 0, 82+float64(ago)/120+0.3*wave, iPhone)
		if day.Weekday() == time.Sunday {
			add("systolic", 9*time.Hour, 0, math.Round(121+4*wave), iPhone)
			add("diastolic", 9*time.Hour, 0, math.Round(79+3*wave), iPhone)
		}
		for i, hour := range []int{8, 13, 19} {
			at := time.Duration(hour) * time.Hour
			share := 0.8 + 0.2*float64(i)
			add("food_energy", at, 0, 650*share+80*wave, iPhone)
			add("protein", at, 0, 28*share, iPhone)
			add("carbohydrates", at, 0, 75*share+10*wave, iPhone)
			add("fat", at, 0, 22*share, iPhone)
			add("water", at, 0, 500, iPhone)
		}
	}
	return out
}
