package automation_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/automation"
	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/internal/forktest"
)

// fixture: brand A (default) with list 101 (A), brand B with list 201;
// subscribers 1-3; campaign 501 pinned to A, 601 to B; links 1, 2.
func fixture(t *testing.T) (*sqlx.DB, int, int) {
	t.Helper()
	db := forktest.NewDB(t, true)
	st, err := brands.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := st.All()
	a := all[0].ID
	b, err := st.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"})
	if err != nil {
		t.Fatal(err)
	}
	forktest.MustExec(t, db, `INSERT INTO lists (id, uuid, name, type, optin, brand_id) VALUES
		(101, GEN_RANDOM_UUID(), 'A1', 'public', 'double', $1), (201, GEN_RANDOM_UUID(), 'B1', 'public', 'single', $2)`, a, b.ID)
	forktest.MustExec(t, db, `
		INSERT INTO subscribers (id, uuid, email, name, status) VALUES
			(1, GEN_RANDOM_UUID(), 'one@x.test', 'One', 'enabled'),
			(2, GEN_RANDOM_UUID(), 'two@x.test', 'Two', 'enabled'),
			(3, GEN_RANDOM_UUID(), 'three@x.test', 'Three', 'enabled');
		INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger) VALUES
			(501, GEN_RANDOM_UUID(), 'CA', 's', 'a@b.test', 'x', 'email'), (601, GEN_RANDOM_UUID(), 'CB', 's', 'a@b.test', 'x', 'email');
		INSERT INTO links (id, uuid, url) VALUES (1, GEN_RANDOM_UUID(), 'https://a.test'), (2, GEN_RANDOM_UUID(), 'https://b.test');`)
	forktest.MustExec(t, db, `INSERT INTO campaign_brands (campaign_id, brand_id) VALUES (501, $1), (601, $2)
		ON CONFLICT (campaign_id) DO UPDATE SET brand_id = EXCLUDED.brand_id`, a, b.ID)
	return db, a, b.ID
}

type event struct {
	Brand int             `db:"brand_id"`
	Sub   int             `db:"subscriber_id"`
	Type  string          `db:"type"`
	Ref   json.RawMessage `db:"ref"`
	Key   *string         `db:"source_key"`
}

// eventsAfter returns the events with id > after, in id order, and the
// last id.
func eventsAfter(t *testing.T, db *sqlx.DB, after int64) ([]event, int64) {
	t.Helper()
	var out []event
	if err := db.Select(&out, `SELECT brand_id, subscriber_id, type::TEXT AS type, ref, source_key
		FROM subscriber_events WHERE id > $1 ORDER BY id`, after); err != nil {
		t.Fatal(err)
	}
	var last int64
	if err := db.Get(&last, `SELECT COALESCE(MAX(id), 0) FROM subscriber_events`); err != nil {
		t.Fatal(err)
	}
	return out, last
}

func types(ev []event) []string {
	out := make([]string, len(ev))
	for i, e := range ev {
		out[i] = e.Type
	}
	return out
}

func ref(t *testing.T, e event) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(e.Ref, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSubscriptionEvents(t *testing.T) {
	db, a, b := fixture(t)
	_, last := eventsAfter(t, db, 0)

	steps := []struct {
		name string
		sql  string
		want []string
	}{
		{"insert unconfirmed", `INSERT INTO subscriber_lists (subscriber_id, list_id, status) VALUES (1, 101, 'unconfirmed')`, []string{"subscribed"}},
		{"confirm", `UPDATE subscriber_lists SET status = 'confirmed' WHERE subscriber_id = 1 AND list_id = 101`, []string{"confirmed"}},
		{"same status, other column", `UPDATE subscriber_lists SET meta = '{"x": 1}', status = 'confirmed' WHERE subscriber_id = 1`, nil},
		{"unsubscribe", `UPDATE subscriber_lists SET status = 'unsubscribed' WHERE subscriber_id = 1 AND list_id = 101`, []string{"unsubscribed"}},
		{"resubscribe unconfirmed", `UPDATE subscriber_lists SET status = 'unconfirmed' WHERE subscriber_id = 1 AND list_id = 101`, []string{"subscribed"}},
		{"unsubscribe again", `UPDATE subscriber_lists SET status = 'unsubscribed' WHERE subscriber_id = 1 AND list_id = 101`, []string{"unsubscribed"}},
		{"resubscribe confirmed", `UPDATE subscriber_lists SET status = 'confirmed' WHERE subscriber_id = 1 AND list_id = 101`, []string{"subscribed", "confirmed"}},
		{"insert confirmed", `INSERT INTO subscriber_lists (subscriber_id, list_id, status) VALUES (2, 101, 'confirmed')`, []string{"subscribed", "confirmed"}},
		{"insert unsubscribed", `INSERT INTO subscriber_lists (subscriber_id, list_id, status) VALUES (3, 101, 'unsubscribed')`, nil},
		{"upsert without change", `INSERT INTO subscriber_lists (subscriber_id, list_id, status) VALUES (2, 101, 'confirmed')
			ON CONFLICT (subscriber_id, list_id) DO UPDATE SET status = EXCLUDED.status`, nil},
		{"upsert with change", `INSERT INTO subscriber_lists (subscriber_id, list_id, status) VALUES (3, 101, 'unconfirmed')
			ON CONFLICT (subscriber_id, list_id) DO UPDATE SET status = EXCLUDED.status`, []string{"subscribed"}},
		{"conflict, do nothing", `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (3, 101) ON CONFLICT DO NOTHING`, nil},
		{"delete", `DELETE FROM subscriber_lists WHERE subscriber_id = 3 AND list_id = 101`, nil},
		{"other brand's list", `INSERT INTO subscriber_lists (subscriber_id, list_id, status) VALUES (1, 201, 'unconfirmed')`, []string{"subscribed"}},
	}
	for _, s := range steps {
		forktest.MustExec(t, db, s.sql)
		var ev []event
		ev, last = eventsAfter(t, db, last)
		if got := types(ev); !reflect.DeepEqual(got, s.want) && !(len(got) == 0 && len(s.want) == 0) {
			t.Errorf("%s: events %v, want %v", s.name, got, s.want)
		}

		switch s.name {
		case "resubscribe confirmed":
			r := ref(t, ev[0])
			if r["list_id"] != float64(101) || r["from"] != "unsubscribed" || r["status"] != "confirmed" || ev[0].Brand != a || ev[0].Sub != 1 {
				t.Errorf("%s: event %+v ref %v", s.name, ev[0], r)
			}
		case "other brand's list":
			if ev[0].Brand != b {
				t.Errorf("event in brand %d, want %d", ev[0].Brand, b)
			}
		}
	}
}

// One statement inserting many rows (as the importer does) writes every
// event in the same transaction as the subscriptions.
func TestSubscriptionEventsBulk(t *testing.T) {
	db, a, _ := fixture(t)
	forktest.MustExec(t, db, `
		BEGIN;
		INSERT INTO subscribers (id, uuid, email, name, status)
			SELECT 1000 + i, GEN_RANDOM_UUID(), 'bulk' || i || '@x.test', 'B', 'enabled' FROM GENERATE_SERIES(1, 10000) i;
		INSERT INTO subscriber_lists (subscriber_id, list_id, status)
			SELECT id, 101, 'unconfirmed' FROM subscribers WHERE email LIKE 'bulk%';
		COMMIT;`)

	var n, xids, brandsN int
	if err := db.QueryRow(`SELECT COUNT(*), COUNT(DISTINCT xid), COUNT(DISTINCT brand_id) FROM subscriber_events
		WHERE type = 'subscribed' AND brand_id = $1`, a).Scan(&n, &xids, &brandsN); err != nil {
		t.Fatal(err)
	}
	if n != 10000 || xids != 1 || brandsN != 1 {
		t.Errorf("events %d (xids %d, brands %d), want 10000 in one transaction", n, xids, brandsN)
	}

	// A rolled-back import writes no events.
	forktest.MustExec(t, db, `
		BEGIN;
		INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101);
		ROLLBACK;`)
	var after int
	if err := db.Get(&after, `SELECT COUNT(*) FROM subscriber_events`); err != nil || after != 10000 {
		t.Errorf("events after rollback = %d (%v), want 10000", after, err)
	}
}

// Events carry the time of the statement that made the change, not the
// start of its transaction (an import can run for minutes).
func TestSubscriptionEventsTime(t *testing.T) {
	db, _, _ := fixture(t)
	tx, err := db.Beginx()
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101)`,
		`SELECT PG_SLEEP(0.3)`,
		`INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (2, 101)`,
	} {
		if _, err := tx.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var gap float64
	if err := db.Get(&gap, `SELECT EXTRACT(EPOCH FROM MAX(created_at) - MIN(created_at)) FROM subscriber_events`); err != nil || gap < 0.25 {
		t.Errorf("events %vs apart (%v), want the statements' times", gap, err)
	}
}

func click(t *testing.T, db *sqlx.DB, campaign any, link int, sub any, age string) {
	t.Helper()
	forktest.MustExec(t, db, `INSERT INTO link_clicks (campaign_id, link_id, subscriber_id, created_at)
		VALUES ($1, $2, $3, NOW() - $4::INTERVAL)`, campaign, link, sub, age)
}

func view(t *testing.T, db *sqlx.DB, campaign, sub any, age string) {
	t.Helper()
	forktest.MustExec(t, db, `INSERT INTO campaign_views (campaign_id, subscriber_id, created_at)
		VALUES ($1, $2, NOW() - $3::INTERVAL)`, campaign, sub, age)
}

func collected(t *testing.T, db *sqlx.DB) []event {
	t.Helper()
	var out []event
	if err := db.Select(&out, `SELECT brand_id, subscriber_id, type::TEXT AS type, ref, source_key
		FROM subscriber_events WHERE source_key IS NOT NULL ORDER BY id`); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCollector(t *testing.T) {
	db, a, b := fixture(t)
	ctx := context.Background()

	// History before the cursors exist isn't collected.
	click(t, db, 501, 1, 1, "1 hour")
	view(t, db, 501, 1, "1 hour")

	c := automation.NewCollector(db, 2, 30*time.Second)
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx); err != nil { // Idempotent.
		t.Fatal(err)
	}

	click(t, db, 501, 1, 1, "5 minutes")   // A
	click(t, db, 601, 2, 2, "5 minutes")   // B
	click(t, db, 501, 1, nil, "5 minutes") // no subscriber (tracking off)
	click(t, db, nil, 1, 3, "5 minutes")   // no campaign
	click(t, db, 501, 2, 3, "4 minutes")   // A
	view(t, db, 501, 2, "5 minutes")
	view(t, db, 601, nil, "5 minutes")

	n, err := c.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 7 {
		t.Errorf("read %d rows, want 7 (in batches of 2)", n)
	}

	got := collected(t, db)
	want := []struct {
		brand, sub int
		typ        string
	}{{a, 1, "link_clicked"}, {b, 2, "link_clicked"}, {a, 3, "link_clicked"}, {a, 2, "email_opened"}}
	if len(got) != len(want) {
		t.Fatalf("events %+v, want %d", got, len(want))
	}
	for i, w := range want {
		if got[i].Brand != w.brand || got[i].Sub != w.sub || got[i].Type != w.typ {
			t.Errorf("event %d = %+v, want %+v", i, got[i], w)
		}
	}
	r := ref(t, got[2])
	if r["campaign_id"] != float64(501) || r["link_id"] != float64(2) || r["url"] != "https://b.test" {
		t.Errorf("click ref = %v", r)
	}

	// Re-reading from the start writes nothing new.
	forktest.MustExec(t, db, `UPDATE fork_cursors SET last_id = 0`)
	if _, err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if again := collected(t, db); len(again) != len(want)+2 { // +2: the history rows, now read.
		t.Errorf("after re-read: %d events, want %d", len(again), len(want)+2)
	}

	last, err := automation.LastRun(db)
	if err != nil || time.Since(last) > time.Minute {
		t.Errorf("LastRun = %v, %v", last, err)
	}
}

// Rows younger than the lag wait, and so do the rows after them, so a
// slow insert (lower id, committed later) is never skipped.
func TestCollectorLag(t *testing.T) {
	db, _, _ := fixture(t)
	ctx := context.Background()
	c := automation.NewCollector(db, 100, 30*time.Second)
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}

	click(t, db, 501, 1, 1, "5 minutes")
	click(t, db, 501, 1, 2, "0 seconds") // young
	click(t, db, 501, 1, 3, "5 minutes") // older, but after a young row

	if _, err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got := collected(t, db); len(got) != 1 || got[0].Sub != 1 {
		t.Fatalf("events %+v, want only subscriber 1's", got)
	}

	// Once the young row is old enough, both are read.
	forktest.MustExec(t, db, `UPDATE link_clicks SET created_at = NOW() - INTERVAL '1 minute'`)
	if _, err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got := collected(t, db); len(got) != 3 {
		t.Errorf("events %+v, want 3", got)
	}
}

// Two collectors (two instances) never write an event twice or skip one.
func TestCollectorConcurrent(t *testing.T) {
	db, _, _ := fixture(t)
	ctx := context.Background()
	c1 := automation.NewCollector(db, 3, 0)
	c2 := automation.NewCollector(db, 3, 0)
	if err := c1.Start(ctx); err != nil {
		t.Fatal(err)
	}
	forktest.MustExec(t, db, `INSERT INTO link_clicks (campaign_id, link_id, subscriber_id, created_at)
		SELECT 501, 1, 1 + (i % 3), NOW() - INTERVAL '1 hour' FROM GENERATE_SERIES(1, 200) i`)

	errs := make(chan error, 2)
	for _, c := range []*automation.Collector{c1, c2} {
		go func(c *automation.Collector) {
			for i := 0; i < 10; i++ {
				if _, err := c.Run(ctx); err != nil {
					errs <- err
					return
				}
			}
			errs <- nil
		}(c)
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	var n, distinct int
	if err := db.QueryRow(`SELECT COUNT(*), COUNT(DISTINCT source_key) FROM subscriber_events WHERE type = 'link_clicked'`).
		Scan(&n, &distinct); err != nil {
		t.Fatal(err)
	}
	if n != 200 || distinct != 200 {
		t.Errorf("events %d (distinct %d), want 200", n, distinct)
	}
}

// A row without created_at is still read; a subscriber being deleted is
// skipped without waiting for the delete.
func TestCollectorEdgeRows(t *testing.T) {
	db, _, _ := fixture(t)
	ctx := context.Background()
	c := automation.NewCollector(db, 100, 30*time.Second)
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	forktest.MustExec(t, db, `INSERT INTO link_clicks (campaign_id, link_id, subscriber_id, created_at) VALUES (501, 1, 1, NULL)`)
	click(t, db, 501, 1, 2, "5 minutes")
	click(t, db, 501, 1, 3, "5 minutes")

	del, err := db.Beginx()
	if err != nil {
		t.Fatal(err)
	}
	defer del.Rollback()
	if _, err := del.Exec(`DELETE FROM subscribers WHERE id = 3`); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := c.Run(ctx)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the collector waited on a subscriber being deleted")
	}
	del.Rollback()

	got := collected(t, db)
	if len(got) != 2 || got[0].Sub != 1 || got[1].Sub != 2 {
		t.Errorf("events %+v, want subscribers 1 and 2", got)
	}
}

// One pass reads at most maxBatchesPerPass (20) batches; the rest wait.
func TestCollectorPassCap(t *testing.T) {
	db, _, _ := fixture(t)
	ctx := context.Background()
	c := automation.NewCollector(db, 2, 0)
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	forktest.MustExec(t, db, `INSERT INTO campaign_views (campaign_id, subscriber_id, created_at)
		SELECT 501, 1, NOW() - INTERVAL '1 hour' FROM GENERATE_SERIES(1, 50)`)
	if n, err := c.Run(ctx); err != nil || n != 40 {
		t.Errorf("first pass read %d (%v), want 40", n, err)
	}
	if n, err := c.Run(ctx); err != nil || n != 10 {
		t.Errorf("second pass read %d (%v), want 10", n, err)
	}
}

func TestWorker(t *testing.T) {
	var order []string
	var runs atomic.Int32
	w := automation.NewWorker(time.Hour, log.New(io.Discard, "", 0),
		automation.Pass{Name: "a", Run: func(context.Context) (int, error) {
			order = append(order, "a")
			return 0, errors.New("boom")
		}},
		automation.Pass{Name: "b", Run: func(context.Context) (int, error) {
			order = append(order, "b")
			runs.Add(1)
			return 1, nil
		}},
	)

	// A failing pass doesn't stop the next.
	w.RunOnce(context.Background())
	if !reflect.DeepEqual(order, []string{"a", "b"}) {
		t.Errorf("order %v", order)
	}

	// Start runs once straight away; Close waits for it and stops.
	w.Start()
	deadline := time.Now().Add(5 * time.Second)
	for runs.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	w.Close()
	if runs.Load() != 2 {
		t.Errorf("runs = %d, want 2", runs.Load())
	}

	// Start again, and Close again, do nothing.
	w.Start()
	w.Close()
	time.Sleep(50 * time.Millisecond)
	if runs.Load() != 2 {
		t.Errorf("runs after second Start = %d, want 2", runs.Load())
	}

	// Closed before starting: never starts.
	w2 := automation.NewWorker(time.Hour, log.New(io.Discard, "", 0), automation.Pass{Name: "c", Run: func(context.Context) (int, error) {
		runs.Add(1)
		return 0, nil
	}})
	w2.Close()
	w2.Start()
	w2.Close()
	time.Sleep(50 * time.Millisecond)
	if runs.Load() != 2 {
		t.Errorf("a worker closed before Start ran")
	}

	// A cancelled context runs nothing.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	order = nil
	w.RunOnce(ctx)
	if len(order) != 0 {
		t.Errorf("ran %v after cancel", order)
	}
}
