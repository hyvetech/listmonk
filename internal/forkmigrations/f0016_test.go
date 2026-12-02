package forkmigrations_test

import (
	"io"
	"log"
	"testing"

	"github.com/knadh/listmonk/internal/forkmigrations"
	"github.com/knadh/listmonk/internal/forktest"
)

func TestF0016EventCounts(t *testing.T) {
	db := forktest.NewDB(t, true)
	lo := log.New(io.Discard, "", 0)

	var a int
	if err := db.Get(&a, `SELECT MIN(id) FROM brands`); err != nil {
		t.Fatal(err)
	}

	// Two opens by one subscriber and one by another on a branded campaign,
	// an anonymous open on a campaign with no brand, and a click.
	forktest.MustExec(t, db, `
		INSERT INTO subscribers (id, uuid, email, name) VALUES (1, GEN_RANDOM_UUID(), 'one@x.test', 'One'), (2, GEN_RANDOM_UUID(), 'two@x.test', 'Two');
		INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger) VALUES
			(301, GEN_RANDOM_UUID(), 'A', 's', 'a@a.test', 'x', 'email'), (302, GEN_RANDOM_UUID(), 'Loose', 's', 'a@a.test', 'x', 'email');
		INSERT INTO links (id, uuid, url) VALUES (1, GEN_RANDOM_UUID(), 'https://a.test');
		INSERT INTO campaign_views (campaign_id, subscriber_id, created_at) VALUES
			(301, 1, '2026-01-02 10:10Z'), (301, 1, '2026-01-02 10:20Z'), (301, 2, '2026-01-02 11:05Z'), (302, NULL, '2026-01-02 10:15Z');
		INSERT INTO link_clicks (campaign_id, link_id, subscriber_id, created_at) VALUES (301, 1, 1, '2026-01-02 10:30Z');`)
	forktest.MustExec(t, db, `DELETE FROM campaign_brands WHERE campaign_id = 302`)
	forktest.MustExec(t, db, `INSERT INTO campaign_brands (campaign_id, brand_id) VALUES (301, $1) ON CONFLICT (campaign_id) DO UPDATE SET brand_id = EXCLUDED.brand_id`, a)

	// History is filled in when f0016 runs on a database with opens.
	forktest.MustExec(t, db, `TRUNCATE fork_event_counts; DELETE FROM fork_cursors WHERE name IN ('dash_views', 'dash_clicks');
		UPDATE settings SET value = value - 'f0016' WHERE key = 'fork.migrations'`)
	if err := forkmigrations.Run(db, lo); err != nil {
		t.Fatal(err)
	}

	type row struct {
		Hour    string `db:"hour"`
		BrandID int    `db:"brand_id"`
		Kind    string `db:"kind"`
		N       int    `db:"n"`
	}
	read := func() []row {
		var out []row
		if err := db.Select(&out, `SELECT TO_CHAR(hour AT TIME ZONE 'UTC', 'HH24') AS hour, brand_id, kind, n
			FROM fork_event_counts ORDER BY hour, brand_id, kind`); err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := []row{
		{"10", 0, "opens", 1},
		{"10", a, "clicks", 1}, {"10", a, "opens", 2}, {"10", a, "unique_opens", 1},
		{"11", a, "opens", 1}, {"11", a, "unique_opens", 1},
	}
	got := read()
	if len(got) != len(want) {
		t.Fatalf("counts = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("counts = %+v, want %+v", got, want)
		}
	}

	var cur int
	if err := db.Get(&cur, `SELECT last_id FROM fork_cursors WHERE name = 'dash_views'`); err != nil || cur == 0 {
		t.Errorf("views cursor = %d, err %v", cur, err)
	}

	// f0017 recounts unique opens with the anonymous one (hour 10, brand 0).
	forktest.MustExec(t, db, `UPDATE settings SET value = value - 'f0017' WHERE key = 'fork.migrations'`)
	if err := forkmigrations.Run(db, lo); err != nil {
		t.Fatal(err)
	}
	var anon int
	if err := db.Get(&anon, `SELECT COALESCE(SUM(n), 0) FROM fork_event_counts WHERE kind = 'unique_opens' AND brand_id = 0`); err != nil || anon != 1 {
		t.Errorf("anonymous unique opens = %d, err %v", anon, err)
	}
	want = append(want[:1], append([]row{{"10", 0, "unique_opens", 1}}, want[1:]...)...)
	if got := read(); len(got) != len(want) {
		t.Fatalf("after f0017 = %+v, want %+v", got, want)
	}

	// A lost record re-runs f0016 without counting twice.
	forktest.MustExec(t, db, `UPDATE settings SET value = value - 'f0016' WHERE key = 'fork.migrations'`)
	if err := forkmigrations.Run(db, lo); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != len(want) || got[3] != want[3] {
		t.Errorf("after re-run = %+v", got)
	}
}
