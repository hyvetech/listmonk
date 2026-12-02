package reports

import (
	"strings"
	"time"
)

// Dashboard ranges (the range picker): fixed ranges ending now, all time,
// and custom (whole local days).
var DashRanges = []string{"today", "7d", "30d", "90d", "12m", "all", "custom"}

// DefaultDashRange is the range shown when none was picked.
const DefaultDashRange = "30d"

// DashRange is a dashboard range: [From, To) in Loc, the previous range of
// the same length (zero for all time), and the chart's bucket.
type DashRange struct {
	Key      string
	From, To time.Time
	PrevFrom time.Time
	Loc      *time.Location
	// Bucket is the chart's unit: hour, day, week or month (Postgres
	// DATE_TRUNC units).
	Bucket string
	// FromDate and ToDate are the custom range's inputs (inclusive local
	// dates, YYYY-MM-DD).
	FromDate, ToDate string
}

// HasPrev is whether the range has a previous period to compare with.
func (r DashRange) HasPrev() bool { return !r.PrevFrom.IsZero() }

// ParseDashRange returns the range key (DefaultDashRange when unknown) as
// of now in loc. Custom takes from and to (YYYY-MM-DD, inclusive; swapped
// when reversed; DefaultDashRange when either is invalid). For all time,
// first is the earliest data (zero: none).
func ParseDashRange(key, from, to string, loc *time.Location, now, first time.Time) DashRange {
	now = now.In(loc)
	today := midnight(now)
	r := DashRange{Key: key, To: now, Loc: loc}

	switch key {
	case "today":
		r.From = today
	case "7d":
		r.From = today.AddDate(0, 0, -6)
	case "30d":
		r.From = today.AddDate(0, 0, -29)
	case "90d":
		r.From = today.AddDate(0, 0, -89)
	case "12m":
		r.From = today.AddDate(-1, 0, 1)
	case "all":
		r.From = today
		if !first.IsZero() && first.Before(r.From) {
			r.From = midnight(first.In(loc))
		}
	case "custom":
		f, ferr := time.ParseInLocation("2006-01-02", strings.TrimSpace(from), loc)
		t, terr := time.ParseInLocation("2006-01-02", strings.TrimSpace(to), loc)
		if ferr != nil || terr != nil {
			return ParseDashRange(DefaultDashRange, "", "", loc, now, first)
		}
		if t.Before(f) {
			f, t = t, f
		}
		r.From, r.To = f, t.AddDate(0, 0, 1)
	default:
		return ParseDashRange(DefaultDashRange, "", "", loc, now, first)
	}

	if key != "all" {
		r.PrevFrom = r.From.Add(-r.To.Sub(r.From))
	}
	r.FromDate = r.From.Format("2006-01-02")
	r.ToDate = r.To.Add(-time.Nanosecond).Format("2006-01-02")

	switch span := r.To.Sub(r.From); {
	case span <= 24*time.Hour+time.Hour:
		r.Bucket = "hour"
	case span <= 92*24*time.Hour:
		r.Bucket = "day"
	case span <= 400*24*time.Hour:
		r.Bucket = "week"
	default:
		r.Bucket = "month"
	}
	return r
}

// BucketKeys returns every chart bucket in the range as Postgres
// DATE_TRUNC names it in local time ("2006-01-02 15:04"; weeks start on
// Monday). Days, weeks and months step by calendar date, so a midnight
// skipped by a DST change still gets its "00:00" key; hours step by real
// hours, and the repeated hour of a fall-back day is one bucket, as in
// Postgres.
func (r DashRange) BucketKeys() []string {
	var out []string
	if r.Bucket == "hour" {
		seen := map[string]bool{}
		// Local whole hours (in a half-hour zone they're half past UTC hours).
		f := r.From.In(r.Loc)
		start := f.Add(-time.Duration(f.Minute())*time.Minute - time.Duration(f.Second())*time.Second - time.Duration(f.Nanosecond()))
		for t := start; t.Before(r.To); t = t.Add(time.Hour) {
			k := t.In(r.Loc).Format("2006-01-02 15") + ":00"
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
		return out
	}

	// Calendar dates, anchored at noon so DST never moves the date.
	f := r.From.In(r.Loc)
	d := time.Date(f.Year(), f.Month(), f.Day(), 12, 0, 0, 0, r.Loc)
	switch r.Bucket {
	case "week":
		d = d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
	case "month":
		d = time.Date(d.Year(), d.Month(), 1, 12, 0, 0, 0, r.Loc)
	}
	for ; midnight(d).Before(r.To); d = r.next(d) {
		out = append(out, d.Format("2006-01-02")+" 00:00")
	}
	return out
}

func (r DashRange) next(t time.Time) time.Time {
	switch r.Bucket {
	case "week":
		return t.AddDate(0, 0, 7)
	case "month":
		return t.AddDate(0, 1, 0)
	}
	return t.AddDate(0, 0, 1)
}

func midnight(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}
