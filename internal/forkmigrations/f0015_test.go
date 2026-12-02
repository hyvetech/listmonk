package forkmigrations_test

import (
	"io"
	"log"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/knadh/listmonk/internal/forkmigrations"
	"github.com/knadh/listmonk/internal/forktest"
)

type sendCount struct {
	Hour    string `db:"hour"`
	BrandID int    `db:"brand_id"`
	Kind    string `db:"kind"`
	Sent    int    `db:"sent"`
	Last    string `db:"last_sent_at"`
}

func sendCounts(t *testing.T, db interface {
	Select(any, string, ...any) error
}, where string) []sendCount {
	t.Helper()
	var out []sendCount
	if err := db.Select(&out, `SELECT TO_CHAR(hour AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI') AS hour, brand_id, kind, sent,
		TO_CHAR(last_sent_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI') AS last_sent_at
		FROM fork_send_counts `+where+` ORDER BY hour, brand_id, kind`); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestF0015SendCounts(t *testing.T) {
	db := forktest.NewDB(t, true)
	lo := log.New(io.Discard, "", 0)

	var a, b int
	forktest.MustExec(t, db, `INSERT INTO brands (uuid, name, slug, root_url, host)
		VALUES (GEN_RANDOM_UUID(), 'B', 'b', 'https://b.test', 'b.test')`)
	if err := db.Get(&a, `SELECT MIN(id) FROM brands`); err != nil {
		t.Fatal(err)
	}
	if err := db.Get(&b, `SELECT id FROM brands WHERE slug = 'b'`); err != nil {
		t.Fatal(err)
	}

	// A broadcast on brand A (started 10:30, last updated 11:00), a
	// sequence on brand B with two e-mails sent in the 08:00 hour, a
	// broadcast with no brand or lists, and an unsent one.
	forktest.MustExec(t, db, strings.NewReplacer("$1", strconv.Itoa(a), "$2", strconv.Itoa(b)).Replace(`
		INSERT INTO lists (id, uuid, name, type, brand_id) VALUES (101, GEN_RANDOM_UUID(), 'A', 'public', $1), (201, GEN_RANDOM_UUID(), 'B', 'public', $2);
		INSERT INTO subscribers (id, uuid, email, name) VALUES (1, GEN_RANDOM_UUID(), 'one@x.test', 'One');
		INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger, type, sent, started_at, updated_at)
			VALUES (301, GEN_RANDOM_UUID(), 'Broadcast', 's', 'a@a.test', 'x', 'email', 'regular', 5, '2026-01-02 10:30Z', '2026-01-02 11:00Z'),
			       (302, GEN_RANDOM_UUID(), 'Step', 's', 'b@b.test', 'x', 'email', 'sequence', 2, NULL, '2026-01-03 08:50Z'),
			       (303, GEN_RANDOM_UUID(), 'Loose', 's', 'a@a.test', 'x', 'email', 'regular', 0, NULL, '2026-01-01 00:00Z'),
			       (304, GEN_RANDOM_UUID(), 'Draft', 's', 'a@a.test', 'x', 'email', 'regular', 0, NULL, '2026-01-01 00:00Z');
		INSERT INTO campaign_brands (campaign_id, brand_id) VALUES (301, $1), (302, $2);
		INSERT INTO sequences (id, brand_id, list_id, name) VALUES (1, $2, 201, 'S');
		INSERT INTO sequence_steps (id, sequence_id, position, campaign_id) VALUES (1, 1, 1, 302);
		INSERT INTO sequence_enrollments (id, sequence_id, subscriber_id) VALUES (1, 1, 1);
		INSERT INTO sequence_sends (enrollment_id, step_id, subscriber_id, campaign_id, status, sent_at)
			VALUES (1, 1, 1, 302, 'sent', '2026-01-03 08:10Z');
		INSERT INTO sequence_enrollments (id, sequence_id, subscriber_id, status) VALUES (2, 1, 1, 'completed');
		INSERT INTO sequence_sends (enrollment_id, step_id, subscriber_id, campaign_id, status, sent_at)
			VALUES (2, 1, 1, 302, 'sent', '2026-01-03 08:50Z'), (1, 1, 1, 302, 'failed', NULL)
			ON CONFLICT DO NOTHING;`))

	// History is filled in when f0015 runs on a database with sends.
	forktest.MustExec(t, db, `TRUNCATE fork_send_counts;
		UPDATE settings SET value = value - 'f0015' WHERE key = 'fork.migrations'`)
	if err := forkmigrations.Run(db, lo); err != nil {
		t.Fatal(err)
	}
	want := []sendCount{
		{"2026-01-02 10:00", a, "broadcast", 5, "2026-01-02 11:00"},
		{"2026-01-03 08:00", b, "sequence", 2, "2026-01-03 08:50"},
	}
	if got := sendCounts(t, db, ""); !reflect.DeepEqual(got, want) {
		t.Fatalf("history = %+v, want %+v", got, want)
	}

	// Re-running (a lost record) doesn't add it twice.
	forktest.MustExec(t, db, `UPDATE settings SET value = value - 'f0015' WHERE key = 'fork.migrations'`)
	if err := forkmigrations.Run(db, lo); err != nil {
		t.Fatal(err)
	}
	if got := sendCounts(t, db, ""); !reflect.DeepEqual(got, want) {
		t.Fatalf("history after re-run = %+v", got)
	}

	// From now on, increases of campaigns.sent are counted in the current
	// hour; other updates aren't. A campaign with no brand counts as 0.
	forktest.MustExec(t, db, `
		UPDATE campaigns SET sent = sent + 3 WHERE id = 301;
		UPDATE campaigns SET sent = sent + 4 WHERE id = 301;
		UPDATE campaigns SET sent = sent + 1 WHERE id = 302;
		UPDATE campaigns SET sent = 0 WHERE id = 301;
		UPDATE campaigns SET name = 'Renamed' WHERE id = 302;
		UPDATE campaigns SET sent = 2 WHERE id = 303;`)
	var got []struct {
		BrandID int    `db:"brand_id"`
		Kind    string `db:"kind"`
		Sent    int    `db:"sent"`
	}
	if err := db.Select(&got, `SELECT brand_id, kind, sent FROM fork_send_counts
		WHERE hour = DATE_TRUNC('hour', NOW() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AND last_sent_at > NOW() - INTERVAL '1 minute'
		ORDER BY brand_id, kind`); err != nil {
		t.Fatal(err)
	}
	wantNow := []struct {
		BrandID int    `db:"brand_id"`
		Kind    string `db:"kind"`
		Sent    int    `db:"sent"`
	}{{0, "broadcast", 2}, {a, "broadcast", 7}, {b, "sequence", 1}}
	if !reflect.DeepEqual(got, wantNow) {
		t.Errorf("counted now = %+v, want %+v", got, wantNow)
	}
}
