// Package automation defines Rex TG's durable trigger and run contracts.
package automation

import (
	"errors"
	"fmt"
	"time"

	_ "time/tzdata" // keep schedules portable across hosts without system zone data
)

const (
	Once     = "once"
	Interval = "interval"
	Weekdays = "weekdays"
	Event    = "event"

	Reminder     = "reminder"
	Pi           = "pi"
	PiTextPreset = "pi-text-v1"

	Draft    = "draft"
	Active   = "active"
	Paused   = "paused"
	Finished = "finished"
	Deleted  = "deleted"

	Running   = "running"
	Succeeded = "succeeded"
	Failed    = "failed"
	Unknown   = "unknown"
	Skipped   = "skipped"
	Resolved  = "resolved"

	Grace = time.Hour
)

// Trigger contains an absolute anchor for once and interval schedules, a
// local clock time for weekdays, or a configured event-source name.
type Trigger struct {
	Kind    string    `json:"kind"`
	At      time.Time `json:"at,omitzero"`
	Minutes int       `json:"minutes,omitempty"`
	Zone    string    `json:"zone,omitempty"`
	Hour    int       `json:"hour,omitempty"`
	Minute  int       `json:"minute,omitempty"`
	Source  string    `json:"source,omitempty"`
}

func (t Trigger) Validate() error {
	switch t.Kind {
	case Once:
		if t.At.IsZero() {
			return errors.New("choose a time for the reminder")
		}
	case Interval:
		if t.At.IsZero() || t.Minutes < 1 || t.Minutes > 7*24*60 {
			return errors.New("choose a start time and an interval of 1 to 10080 minutes")
		}
	case Weekdays:
		if t.Zone == "" || t.Zone == "Local" || t.Hour < 0 || t.Hour > 23 || t.Minute < 0 || t.Minute > 59 {
			return errors.New("choose a clock time and an IANA time zone")
		}
		if _, err := time.LoadLocation(t.Zone); err != nil {
			return errors.New("unknown time zone")
		}
	case Event:
		if t.Source != "file-ready" || t.Minutes < 5 || t.Minutes > 24*60 {
			return errors.New("choose the file-ready source and a polling interval of 5 to 1440 minutes")
		}
	default:
		return errors.New("choose a supported trigger")
	}
	return nil
}

// Next returns the first occurrence strictly after after. Missed wall times
// are skipped; if a wall time repeats, only its earlier occurrence is used.
func (t Trigger) Next(after time.Time) time.Time {
	switch t.Kind {
	case Once, Interval:
		if t.At.After(after) {
			return t.At.UTC()
		}
		if t.Kind == Interval && t.Minutes > 0 {
			step := time.Duration(t.Minutes) * time.Minute
			return after.Add(step - after.Sub(t.At)%step).UTC()
		}
	case Weekdays:
		loc, err := time.LoadLocation(t.Zone)
		if err != nil {
			return time.Time{}
		}
		y, m, d := after.In(loc).Date()
		for offset := 0; offset < 8; offset++ {
			// Treat the date as a calendar value, not an instant in loc.
			wall := time.Date(y, m, d+offset, t.Hour, t.Minute, 0, 0, time.UTC)
			if wall.Weekday() == time.Saturday || wall.Weekday() == time.Sunday {
				continue
			}
			first := firstWallTime(wall, loc)
			if first.After(after) {
				return first
			}
		}
	}
	return time.Time{}
}

// Try each distinct offset in the zone around this date, including offsets
// on both sides of a time-zone transition. Reject normalized wall times.
func firstWallTime(wall time.Time, loc *time.Location) time.Time {
	var first time.Time
	end := wall.Add(48 * time.Hour)
	for sample := wall.Add(-48 * time.Hour); !sample.After(end); {
		local := sample.In(loc)
		_, seconds := local.Zone()
		candidate := wall.Add(-time.Duration(seconds) * time.Second)
		at := candidate.In(loc)
		if at.Year() == wall.Year() && at.YearDay() == wall.YearDay() &&
			at.Hour() == wall.Hour() && at.Minute() == wall.Minute() && at.Second() == 0 &&
			(first.IsZero() || candidate.Before(first)) {
			first = candidate
		}
		_, next := local.ZoneBounds()
		if next.IsZero() || !next.After(sample) {
			break
		}
		sample = next
	}
	return first
}

// Due describes a single scheduler decision, never a catch-up burst.
type Due struct {
	Key   string
	Next  time.Time
	State string
}

// Advance admits one on-time occurrence or skips a missed occurrence. Only
// one-time reminders can use the grace window; callers persist the resulting
// next time and occurrence together.
func (t Trigger) Advance(due, now time.Time, isReminder bool) (Due, bool) {
	if due.IsZero() || now.Before(due) || t.Kind == Event {
		return Due{}, false
	}
	late := now.Sub(due)
	state := Running
	if late >= Grace || late >= time.Minute && !(t.Kind == Once && isReminder) {
		state = Skipped
	}
	return Due{Key: fmt.Sprintf("clock:%d", due.UnixMilli()), Next: t.Next(now), State: state}, true
}
