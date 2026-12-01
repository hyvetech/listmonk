package automation

import (
	"fmt"
	"time"
)

// Window is when a sequence may send: between Start and End ("HH:MM", both
// empty for any time) in Loc, optionally not on Saturdays and Sundays. A
// window with Start after End crosses midnight (22:00–06:00).
type Window struct {
	Start, End   string
	Loc          *time.Location
	SkipWeekends bool
}

// NewWindow returns a window, with an error for an unknown time zone or a
// malformed time.
func NewWindow(start, end, tz string, skipWeekends bool) (Window, error) {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return Window{}, err
	}
	w := Window{Start: start, End: end, Loc: loc, SkipWeekends: skipWeekends}
	if (start == "") != (end == "") {
		return w, fmt.Errorf("give both the window's start and end, or neither")
	}
	if start != "" {
		if _, err := minutes(start); err != nil {
			return w, err
		}
		if _, err := minutes(end); err != nil {
			return w, err
		}
	}
	return w, nil
}

func minutes(hhmm string) (int, error) {
	var h, m int
	if _, err := fmt.Sscanf(hhmm, "%d:%d", &h, &m); err != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, fmt.Errorf("invalid time %q", hhmm)
	}
	return h*60 + m, nil
}

// Next returns the earliest moment at or after t when the window allows
// sending. Times are wall-clock times in the window's zone, so a window
// keeps its local hours across daylight-saving changes; a start time that
// doesn't exist on a day (skipped by a spring-forward) is read with the
// offset before the gap (01:30 in a 01:00–02:00 gap becomes 02:30).
func (w Window) Next(t time.Time) time.Time {
	loc := w.Loc
	if loc == nil {
		loc = time.UTC
	}
	lt := t.In(loc)

	var start, end int
	hasWindow := w.Start != ""
	if hasWindow {
		start, _ = minutes(w.Start)
		end, _ = minutes(w.End)
	}

	// A week and a day always reaches an allowed moment.
	for range 9 {
		y, mo, d := lt.Date()
		if w.SkipWeekends && (lt.Weekday() == time.Saturday || lt.Weekday() == time.Sunday) {
			lt = w.at(y, mo, d+1, startOr0(hasWindow, start), loc)
			continue
		}
		if !hasWindow || start == end {
			return later(lt, t)
		}

		m := lt.Hour()*60 + lt.Minute()
		if start < end {
			switch {
			case m < start:
				return later(w.at(y, mo, d, start, loc), t)
			case m < end:
				return later(lt, t)
			default:
				lt = w.at(y, mo, d+1, start, loc)
				continue
			}
		}

		// Crossing midnight: allowed from start to midnight, and from
		// midnight to end.
		if m >= start || m < end {
			return later(lt, t)
		}
		return later(w.at(y, mo, d, start, loc), t)
	}
	return lt
}

func startOr0(has bool, start int) int {
	if has {
		return start
	}
	return 0
}

// at is the moment of minute-of-day m on a date in loc.
func (w Window) at(y int, mo time.Month, d, m int, loc *time.Location) time.Time {
	return time.Date(y, mo, d, m/60, m%60, 0, 0, loc)
}

// later returns a, or t if a is before it (normalisation across a DST gap
// can land a moment early).
func later(a, t time.Time) time.Time {
	if a.Before(t) {
		return t
	}
	return a
}
