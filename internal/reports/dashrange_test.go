package reports_test

import (
	"testing"
	"time"

	"github.com/knadh/listmonk/internal/reports"
)

func TestParseDashRange(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no tzdata")
	}
	// 2026-03-10 15:30 in New York (DST began on 2026-03-08).
	now := time.Date(2026, 3, 10, 15, 30, 0, 0, ny)
	first := time.Date(2025, 6, 2, 9, 0, 0, 0, time.UTC)
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, ny) }

	for _, c := range []struct {
		key, from, to string
		wantKey       string
		wantFrom      time.Time
		wantTo        time.Time
		wantBucket    string
		prev          bool
	}{
		{key: "today", wantKey: "today", wantFrom: day(2026, 3, 10), wantTo: now, wantBucket: "hour", prev: true},
		{key: "7d", wantKey: "7d", wantFrom: day(2026, 3, 4), wantTo: now, wantBucket: "day", prev: true},
		{key: "30d", wantKey: "30d", wantFrom: day(2026, 2, 9), wantTo: now, wantBucket: "day", prev: true},
		{key: "90d", wantKey: "90d", wantFrom: day(2025, 12, 11), wantTo: now, wantBucket: "day", prev: true},
		{key: "12m", wantKey: "12m", wantFrom: day(2025, 3, 11), wantTo: now, wantBucket: "week", prev: true},
		{key: "all", wantKey: "all", wantFrom: day(2025, 6, 2), wantTo: now, wantBucket: "week"},
		{key: "custom", from: "2026-03-05", to: "2026-03-01", wantKey: "custom", wantFrom: day(2026, 3, 1), wantTo: day(2026, 3, 6), wantBucket: "day", prev: true},
		{key: "custom", from: "2026-03-01", to: "2026-03-01", wantKey: "custom", wantFrom: day(2026, 3, 1), wantTo: day(2026, 3, 2), wantBucket: "hour", prev: true},
		{key: "custom", from: "bad", to: "2026-03-01", wantKey: "30d", wantFrom: day(2026, 2, 9), wantTo: now, wantBucket: "day", prev: true},
		{key: "nope", wantKey: "30d", wantFrom: day(2026, 2, 9), wantTo: now, wantBucket: "day", prev: true},
	} {
		r := reports.ParseDashRange(c.key, c.from, c.to, ny, now, first)
		if r.Key != c.wantKey || !r.From.Equal(c.wantFrom) || !r.To.Equal(c.wantTo) || r.Bucket != c.wantBucket || r.HasPrev() != c.prev {
			t.Errorf("%s %s..%s = %s %v..%v %s prev %v", c.key, c.from, c.to, r.Key, r.From, r.To, r.Bucket, r.HasPrev())
		}
		if c.prev && !r.PrevFrom.Equal(r.From.Add(-r.To.Sub(r.From))) {
			t.Errorf("%s: previous from %v", c.key, r.PrevFrom)
		}
	}

	// Day buckets are local dates, across the DST change.
	r := reports.ParseDashRange("7d", "", "", ny, now, first)
	if k := r.BucketKeys(); len(k) != 7 || k[0] != "2026-03-04 00:00" || k[5] != "2026-03-09 00:00" || k[6] != "2026-03-10 00:00" {
		t.Errorf("7d buckets = %v", k)
	}
	// Today: an hour bucket per hour so far (16, 00:00 to 15:00).
	if k := reports.ParseDashRange("today", "", "", ny, now, first).BucketKeys(); len(k) != 16 || k[15] != "2026-03-10 15:00" {
		t.Errorf("today buckets = %v", k)
	}
	// Week buckets start on Monday (2025-03-10 was a Monday).
	if k := reports.ParseDashRange("12m", "", "", ny, now, first).BucketKeys(); k[0] != "2025-03-10 00:00" || k[1] != "2025-03-17 00:00" {
		t.Errorf("12m buckets start %v", k[:2])
	}
}

func TestBucketKeysOddZones(t *testing.T) {
	load := func(name string) *time.Location {
		l, err := time.LoadLocation(name)
		if err != nil {
			t.Skip("no tzdata")
		}
		return l
	}

	// A fall-back day has 25 hours but 24 local hour names; 01:00 is one
	// bucket, as Postgres names it.
	ny := load("America/New_York")
	day := reports.ParseDashRange("custom", "2026-11-01", "2026-11-01", ny, time.Date(2026, 11, 5, 0, 0, 0, 0, ny), time.Time{})
	if k := day.BucketKeys(); len(k) != 24 || k[1] != "2026-11-01 01:00" || k[2] != "2026-11-01 02:00" {
		t.Errorf("fall-back day = %d %v", len(k), k)
	}

	// Santiago skips midnight when DST starts (2026-09-06): the day is
	// still named "00:00".
	scl := load("America/Santiago")
	week := reports.ParseDashRange("custom", "2026-09-04", "2026-09-08", scl, time.Date(2026, 9, 20, 0, 0, 0, 0, scl), time.Time{})
	if k := week.BucketKeys(); len(k) != 5 || k[2] != "2026-09-06 00:00" || k[4] != "2026-09-08 00:00" {
		t.Errorf("Santiago days = %v", k)
	}

	// India: hour buckets are local whole hours from midnight.
	ist := load("Asia/Kolkata")
	today := reports.ParseDashRange("today", "", "", ist, time.Date(2026, 3, 10, 2, 10, 0, 0, ist), time.Time{})
	if k := today.BucketKeys(); len(k) != 3 || k[0] != "2026-03-10 00:00" || k[2] != "2026-03-10 02:00" {
		t.Errorf("Kolkata today = %v", k)
	}
}

func TestTotalsRates(t *testing.T) {
	tt := reports.Totals{Broadcast: 150, Sequence: 50, Bounces: 4, Complaints: 1, Opens: 300, UniqueOpens: 80, Subscribed: 10, Unsubscribed: 3}
	if tt.Sent() != 200 || tt.Delivered() != 196 || tt.BounceRate() != 2 || tt.ComplaintRate() != 0.5 ||
		tt.OpenRate() != 40 || tt.NetGrowth() != 7 {
		t.Errorf("totals = %+v", tt)
	}
	if (reports.Totals{}).BounceRate() != 0 {
		t.Error("rate of nothing sent")
	}
}
