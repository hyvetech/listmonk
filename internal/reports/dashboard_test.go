package reports_test

import (
	"context"
	"testing"
	"time"

	"github.com/knadh/listmonk/internal/forktest"
	"github.com/knadh/listmonk/internal/reports"
)

func TestDashboardData(t *testing.T) {
	db, a, b := fixture(t)
	ctx := context.Background()

	// Broadcasts: 901 on A (running), 902 on B (paused), 903 on A but
	// hidden. The fixture's subscriptions wrote subscribed events (1-4 on
	// A, 4 on B).
	forktest.MustExec(t, db, `INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger, type, status, started_at, tags) VALUES
		(901, GEN_RANDOM_UUID(), 'A news', 's', 'a@a.test', 'x', 'email', 'regular', 'running', NOW() - INTERVAL '1 minute', '{}'),
		(902, GEN_RANDOM_UUID(), 'B news', 's', 'b@b.test', 'x', 'email', 'regular', 'paused', NOW() - INTERVAL '2 minutes', '{}'),
		(903, GEN_RANDOM_UUID(), 'A old', 's', 'a@a.test', 'x', 'email', 'regular', 'finished', NOW() - INTERVAL '3 minutes', '{hidden}')`)
	forktest.MustExec(t, db, `INSERT INTO campaign_brands (campaign_id, brand_id) VALUES (801, $1), (802, $1), (901, $1), (902, $2), (903, $1)
		ON CONFLICT (campaign_id) DO UPDATE SET brand_id = EXCLUDED.brand_id`, a, b)

	// Sends (counted by the f0015 trigger): 3 broadcasts and 1 sequence
	// e-mail on A, 2 broadcasts on B.
	forktest.MustExec(t, db, `UPDATE campaigns SET sent = sent + 3 WHERE id = 901;
		UPDATE campaigns SET sent = sent + 2 WHERE id = 902;
		UPDATE campaigns SET sent = sent + 1 WHERE id = 801;
		INSERT INTO sequence_enrollments (id, sequence_id, subscriber_id, status) VALUES (1, 7, 1, 'active');
		INSERT INTO sequence_sends (enrollment_id, step_id, subscriber_id, campaign_id, status, sent_at) VALUES (1, 71, 1, 801, 'sent', NOW());`)
	forktest.MustExec(t, db, `INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref) VALUES ($1, 1, 'sequence_entered', '{"sequence_id": 7}')`, a)

	// Opens: 901 by 1 (twice), 2 and someone untracked, 801 by 1, 902 by 4;
	// a click on 901.
	// Bounces on 901: a hard bounce and a complaint. 3 unsubscribes from A.
	forktest.MustExec(t, db, `INSERT INTO links (id, uuid, url) VALUES (1, GEN_RANDOM_UUID(), 'https://a.test/1');
		INSERT INTO campaign_views (campaign_id, subscriber_id) VALUES (901, 1), (901, 1), (901, 2), (901, NULL), (801, 1), (902, 4);
		INSERT INTO link_clicks (campaign_id, link_id, subscriber_id) VALUES (901, 1, 1);
		INSERT INTO bounces (subscriber_id, campaign_id, type) VALUES (1, 901, 'hard'), (2, 901, 'complaint');
		UPDATE subscriber_lists SET status = 'unsubscribed' WHERE subscriber_id = 3 AND list_id = 101;`)

	// The roll-up counts opens and clicks once, however often it runs.
	for range 2 {
		if err := reports.RollUp(ctx, db, 0); err != nil {
			t.Fatal(err)
		}
	}

	all := reports.DashScope{AllLists: true, AllCampaigns: true}
	r := reports.ParseDashRange("7d", "", "", time.UTC, time.Now().Add(time.Minute), time.Time{})
	d, err := reports.DashboardData(ctx, db, a, r, all)
	if err != nil {
		t.Fatal(err)
	}
	want := reports.Totals{Broadcast: 3, Sequence: 1, Opens: 5, UniqueOpens: 4, Clicks: 1, Bounces: 1, Complaints: 1, Subscribed: 4, Unsubscribed: 1}
	if d.Totals != want {
		t.Errorf("brand A totals = %+v, want %+v", d.Totals, want)
	}
	if d.Prev != (reports.Totals{}) {
		t.Errorf("brand A previous = %+v", d.Prev)
	}
	last := len(d.Chart.Buckets) - 1
	if len(d.Chart.Buckets) != 7 || d.Chart.Values["broadcast"][last] != 3 || d.Chart.Values["unique_opens"][last] != 4 {
		t.Errorf("brand A chart = %+v", d.Chart)
	}
	if d.Health.Running != 1 || d.Health.Paused != 0 || !d.Health.LastSentAt.Valid {
		t.Errorf("brand A health = %+v", d.Health)
	}
	if len(d.Sequences) != 1 || d.Sequences[0].Sent != 1 || d.Sequences[0].Opens != 1 || d.Sequences[0].Entered != 1 || d.Sequences[0].Active != 1 {
		t.Errorf("brand A sequences = %+v", d.Sequences)
	}
	if len(d.Broadcasts) != 1 || d.Broadcasts[0].ID != 901 || d.Broadcasts[0].Sent != 3 || d.Broadcasts[0].Opens != 3 || d.Broadcasts[0].Bounces != 1 {
		t.Errorf("brand A broadcasts = %+v", d.Broadcasts)
	}

	// A user limited to other lists sees the numbers but not the rows.
	d, err = reports.DashboardData(ctx, db, a, r, reports.DashScope{ListIDs: []int{201}, CampaignListIDs: []int{201}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Totals.Broadcast != 3 || len(d.Sequences) != 0 || len(d.Broadcasts) != 0 {
		t.Errorf("list-limited: %+v, %d sequences, %d broadcasts", d.Totals, len(d.Sequences), len(d.Broadcasts))
	}

	// Brand B sees only its own.
	d, err = reports.DashboardData(ctx, db, b, r, all)
	if err != nil {
		t.Fatal(err)
	}
	want = reports.Totals{Broadcast: 2, Opens: 1, UniqueOpens: 1, Subscribed: 1}
	if d.Totals != want || d.Health.Paused != 1 || len(d.Sequences) != 0 || len(d.Broadcasts) != 1 || d.Broadcasts[0].ID != 902 {
		t.Errorf("brand B = %+v %+v %+v", d.Totals, d.Health, d.Broadcasts)
	}

	// All brands: a subscriber of both brands counts once.
	d, err = reports.DashboardData(ctx, db, 0, r, all)
	if err != nil {
		t.Fatal(err)
	}
	if d.Totals.Broadcast != 5 || d.Totals.Subscribed != 4 || d.Totals.Opens != 6 || len(d.Broadcasts) != 2 {
		t.Errorf("all brands = %+v, %d broadcasts", d.Totals, len(d.Broadcasts))
	}

	// The previous period: last week's sends count there, not here.
	forktest.MustExec(t, db, `INSERT INTO fork_send_counts (hour, brand_id, kind, sent, last_sent_at)
		VALUES (DATE_TRUNC('hour', NOW() - INTERVAL '9 days'), $1, 'broadcast', 7, NOW() - INTERVAL '9 days')`, a)
	d, err = reports.DashboardData(ctx, db, a, r, all)
	if err != nil {
		t.Fatal(err)
	}
	if d.Totals.Broadcast != 3 || d.Prev.Broadcast != 7 {
		t.Errorf("with last week: current %d, previous %d", d.Totals.Broadcast, d.Prev.Broadcast)
	}
}

// Rows younger than the lag wait, and stop the batch, so none is skipped.
func TestRollUpLag(t *testing.T) {
	db, a, _ := fixture(t)
	ctx := context.Background()
	forktest.MustExec(t, db, `INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger) VALUES (901, GEN_RANDOM_UUID(), 'A', 's', 'a@a.test', 'x', 'email')`)
	forktest.MustExec(t, db, `INSERT INTO campaign_brands (campaign_id, brand_id) VALUES (901, $1) ON CONFLICT (campaign_id) DO NOTHING`, a)
	forktest.MustExec(t, db, `INSERT INTO campaign_views (id, campaign_id, subscriber_id, created_at) VALUES
		(1001, 901, 1, NOW() - INTERVAL '2 hours'), (1002, 901, 2, NOW()), (1003, 901, 3, NOW() - INTERVAL '2 hours')`)

	opens := func() int {
		var n int
		if err := db.Get(&n, `SELECT COALESCE(SUM(n), 0) FROM fork_event_counts WHERE kind = 'opens'`); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := reports.RollUp(ctx, db, time.Hour); err != nil {
		t.Fatal(err)
	}
	if n := opens(); n != 1 {
		t.Fatalf("opens with 1002 young = %d, want 1 (1003 waits behind it)", n)
	}
	forktest.MustExec(t, db, `UPDATE campaign_views SET created_at = NOW() - INTERVAL '2 hours' WHERE id = 1002`)
	if err := reports.RollUp(ctx, db, time.Hour); err != nil {
		t.Fatal(err)
	}
	if n := opens(); n != 3 {
		t.Errorf("opens = %d, want 3", n)
	}
}

// In a half-hour time zone, an hourly count lands in the local day that
// holds most of its hour.
func TestDashboardHalfHourZone(t *testing.T) {
	db, a, _ := fixture(t)
	ist, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Skip("no tzdata")
	}
	// 18:00-19:00 UTC is 23:30-00:30 IST.
	forktest.MustExec(t, db, `INSERT INTO fork_send_counts (hour, brand_id, kind, sent, last_sent_at) VALUES ('2026-01-01 18:00Z', $1, 'broadcast', 5, '2026-01-01 18:40Z')`, a)
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, ist)
	for day, want := range map[string]int{"2026-01-01": 0, "2026-01-02": 5} {
		r := reports.ParseDashRange("custom", day, day, ist, now, time.Time{})
		d, err := reports.DashboardData(context.Background(), db, a, r, reports.DashScope{AllLists: true, AllCampaigns: true})
		if err != nil {
			t.Fatal(err)
		}
		if d.Totals.Broadcast != want {
			t.Errorf("%s: %d sent, want %d", day, d.Totals.Broadcast, want)
		}
		if want > 0 && d.Chart.Values["broadcast"][0] != want {
			t.Errorf("%s: chart %v", day, d.Chart.Values["broadcast"])
		}
	}
}
