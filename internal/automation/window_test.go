package automation

import (
	"testing"
	"time"
)

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestWindowNext(t *testing.T) {
	ldn := mustLoc(t, "Europe/London")
	ny := mustLoc(t, "America/New_York")
	syd := mustLoc(t, "Australia/Sydney")
	at := func(loc *time.Location, s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	for _, c := range []struct {
		name string
		w    Window
		in   time.Time
		want time.Time
	}{
		{"no window", Window{Loc: ldn}, at(ldn, "2026-03-04 03:10"), at(ldn, "2026-03-04 03:10")},
		{"inside", Window{"09:00", "17:00", ldn, false}, at(ldn, "2026-03-04 10:00"), at(ldn, "2026-03-04 10:00")},
		{"before", Window{"09:00", "17:00", ldn, false}, at(ldn, "2026-03-04 07:00"), at(ldn, "2026-03-04 09:00")},
		{"at end", Window{"09:00", "17:00", ldn, false}, at(ldn, "2026-03-04 17:00"), at(ldn, "2026-03-05 09:00")},
		{"after", Window{"09:00", "17:00", ldn, false}, at(ldn, "2026-03-04 22:00"), at(ldn, "2026-03-05 09:00")},
		{"in another zone", Window{"09:00", "17:00", ny, false}, at(ldn, "2026-03-04 10:00"), at(ny, "2026-03-04 09:00")},

		// 2026-03-06 is a Friday.
		{"friday evening, skip weekends", Window{"09:00", "17:00", ldn, true}, at(ldn, "2026-03-06 18:00"), at(ldn, "2026-03-09 09:00")},
		{"saturday, skip weekends", Window{"09:00", "17:00", ldn, true}, at(ldn, "2026-03-07 10:00"), at(ldn, "2026-03-09 09:00")},
		{"sunday, no window", Window{Loc: ldn, SkipWeekends: true}, at(ldn, "2026-03-08 10:00"), at(ldn, "2026-03-09 00:00")},
		{"saturday allowed", Window{"09:00", "17:00", ldn, false}, at(ldn, "2026-03-07 10:00"), at(ldn, "2026-03-07 10:00")},

		// Crossing midnight.
		{"night, late", Window{"22:00", "06:00", ldn, false}, at(ldn, "2026-03-04 23:30"), at(ldn, "2026-03-04 23:30")},
		{"night, early", Window{"22:00", "06:00", ldn, false}, at(ldn, "2026-03-05 05:00"), at(ldn, "2026-03-05 05:00")},
		{"night, daytime", Window{"22:00", "06:00", ldn, false}, at(ldn, "2026-03-05 12:00"), at(ldn, "2026-03-05 22:00")},

		// DST. London springs forward 2026-03-29 01:00 → 02:00 and falls
		// back 2026-10-25 02:00 → 01:00; New York 2026-03-08 and 2026-11-01;
		// Sydney (southern) falls back 2026-04-05 03:00 → 02:00.
		{"window keeps local hours after spring forward", Window{"09:00", "17:00", ldn, false}, at(ldn, "2026-03-28 18:00"), at(ldn, "2026-03-29 09:00")},
		// 01:30 doesn't exist that day; Go reads it with the offset before
		// the gap, giving 02:30 BST (01:30 UTC), inside the window.
		{"start inside the spring-forward gap", Window{"01:30", "05:00", ldn, false}, at(ldn, "2026-03-29 00:10"), time.Date(2026, 3, 29, 1, 30, 0, 0, time.UTC)},
		{"window keeps local hours after fall back", Window{"09:00", "17:00", ldn, false}, at(ldn, "2026-10-24 18:00"), at(ldn, "2026-10-25 09:00")},
		{"new york spring forward", Window{"09:00", "17:00", ny, false}, at(ny, "2026-03-07 20:00"), at(ny, "2026-03-08 09:00")},
		{"new york fall back", Window{"09:00", "17:00", ny, false}, at(ny, "2026-10-31 20:00"), at(ny, "2026-11-01 09:00")},
		{"sydney fall back", Window{"09:00", "17:00", syd, false}, at(syd, "2026-04-04 20:00"), at(syd, "2026-04-05 09:00")},
	} {
		got := c.w.Next(c.in)
		if !got.Equal(c.want) {
			t.Errorf("%s: Next(%s) = %s, want %s", c.name, c.in, got.In(c.want.Location()), c.want)
		}
		if got.Before(c.in) {
			t.Errorf("%s: Next went back in time", c.name)
		}
	}

	// The wall-clock hour is the same either side of a DST change, while
	// the UTC hour moves.
	w := Window{"09:00", "17:00", ldn, false}
	before, after := w.Next(at(ldn, "2026-03-27 20:00")), w.Next(at(ldn, "2026-03-30 08:00"))
	if before.In(ldn).Hour() != 9 || after.In(ldn).Hour() != 9 || before.UTC().Hour() == after.UTC().Hour() {
		t.Errorf("before %s, after %s", before, after)
	}
}

func TestNewWindow(t *testing.T) {
	for _, c := range []struct {
		start, end, tz string
		ok             bool
	}{
		{"", "", "UTC", true},
		{"09:00", "17:00", "Europe/Berlin", true},
		{"09:00", "", "UTC", false},
		{"25:00", "17:00", "UTC", false},
		{"09:00", "17:00", "Mars/Base", false},
	} {
		if _, err := NewWindow(c.start, c.end, c.tz, false); (err == nil) != c.ok {
			t.Errorf("NewWindow(%q, %q, %q) = %v", c.start, c.end, c.tz, err)
		}
	}
}
