package merge_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/forktest"
	"github.com/knadh/listmonk/internal/merge"
)

const (
	subUUID    = "a0000000-0000-4000-8000-000000000001"
	dupUUID    = "a0000000-0000-4000-8000-000000000002" // Source UUID of an address that exists here.
	campUUID   = "c0000000-0000-4000-8000-000000000001"
	draftUUID  = "c0000000-0000-4000-8000-000000000002"
	listUUID   = "b0000000-0000-4000-8000-000000000001"
	linkUUID   = "d0000000-0000-4000-8000-000000000001" // New URL.
	sharedLink = "d0000000-0000-4000-8000-000000000002" // URL already tracked here.
	hereLink   = "d0000000-0000-4000-8000-000000000003"
)

// seed builds a source install with a list, two subscribers, a template, a
// finished campaign with views, clicks and a bounce, and a draft. IDs are
// high so that a remapping mistake shows.
func seedSource(t *testing.T, db *sqlx.DB) {
	t.Helper()
	exec(t, db, `
UPDATE settings SET value = '"https://old.gamma.test"' WHERE key = 'app.root_url';
INSERT INTO templates (id, name, type, subject, body, is_default) VALUES (900, 'Gamma', 'campaign', '', '{{ template "content" . }}', true);
INSERT INTO lists (id, uuid, name, type, optin, tags, brand_id) VALUES (500, :listUUID, 'Gamma news', 'public', 'double', '{news}', (SELECT MIN(id) FROM brands));
INSERT INTO subscribers (id, uuid, email, name, attribs, status) VALUES
    (700, :subUUID, 'reader@x.test', 'Reader', '{"city": "Oslo"}', 'enabled'),
    (701, :dupUUID, 'both@x.test', 'Source name', '{}', 'enabled');
INSERT INTO subscriber_lists (subscriber_id, list_id, status, created_at) VALUES
    (700, 500, 'confirmed', '2025-01-02T03:04:05Z'), (701, 500, 'unsubscribed', '2025-02-01T00:00:00Z');
INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger, status, template_id, archive, archive_slug, sent, to_send, tags) VALUES
    (800, :campUUID, 'Issue 1', 'Hi', 'Gamma <hi@gamma.test>', 'x', 'email', 'finished', 900, true, 'issue-1', 2, 2, '{gamma}'),
    (801, :draftUUID, 'Draft', 'Hi', 'Gamma <hi@gamma.test>', 'x', 'email', 'draft', 900, false, NULL, 0, 0, NULL);
INSERT INTO campaign_lists (campaign_id, list_id, list_name) VALUES (800, 500, 'Gamma news'), (800, NULL, 'Deleted list'), (801, 500, 'Gamma news');
INSERT INTO links (id, uuid, url) VALUES (600, :linkUUID, 'https://gamma.test/a'), (601, :sharedLink, 'https://shared.test/');
INSERT INTO campaign_views (campaign_id, subscriber_id, created_at) VALUES (800, 700, '2025-03-01T00:00:00Z'), (800, NULL, '2025-03-02T00:00:00Z');
INSERT INTO link_clicks (campaign_id, link_id, subscriber_id) VALUES (800, 600, 700), (800, 601, 701);
INSERT INTO bounces (subscriber_id, campaign_id, type) VALUES (701, 800, 'soft');
`)
}

// exec runs SQL statements with the UUID constants (:name) inlined (a
// multi-statement query can't take parameters).
func exec(t *testing.T, db *sqlx.DB, q string) {
	t.Helper()
	q = strings.NewReplacer(":listUUID", "'"+listUUID+"'", ":subUUID", "'"+subUUID+"'", ":dupUUID", "'"+dupUUID+"'",
		":campUUID", "'"+campUUID+"'", ":draftUUID", "'"+draftUUID+"'", ":linkUUID", "'"+linkUUID+"'",
		":sharedLink", "'"+sharedLink+"'", ":hereLink", "'"+hereLink+"'").Replace(q)
	forktest.MustExec(t, db, q)
}

func newDest(t *testing.T) (*sqlx.DB, int) {
	t.Helper()
	db := forktest.NewDB(t, true)
	var brandID int
	if err := db.Get(&brandID, `INSERT INTO brands (uuid, name, slug, root_url, host) VALUES
		(GEN_RANDOM_UUID(), 'Gamma', 'gamma', 'https://listmonk.gamma.test', 'listmonk.gamma.test') RETURNING id`); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `
INSERT INTO subscribers (uuid, email, name, attribs) VALUES (GEN_RANDOM_UUID(), 'Both@x.test', 'Kept name', '{"kept": true}');
INSERT INTO links (uuid, url) VALUES (:hereLink, 'https://shared.test/');
INSERT INTO campaigns (uuid, name, subject, from_email, body, messenger, status, archive_slug) VALUES
    (GEN_RANDOM_UUID(), 'Here', 's', 'a@a.test', 'x', 'email', 'finished', 'issue-1');
`)
	return db, brandID
}

func TestMerge(t *testing.T) {
	src := forktest.NewDB(t, true)
	seedSource(t, src)
	dst, brandID := newDest(t)
	ctx := context.Background()

	// The event collector's cursors, as a running instance creates them.
	forktest.MustExec(t, dst, `INSERT INTO fork_cursors (name, last_id) VALUES ('link_clicks', 0), ('campaign_views', 0)`)

	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := dst.Get(&n, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}

	// Dry run: the full report, nothing written.
	rep, err := merge.Merge(ctx, src, dst, brandID, true)
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, rep)
	}
	if rep.Lists != 1 || rep.Subscribers != 1 || len(rep.Existing) != 1 || rep.Subscriptions != 2 || rep.Campaigns != 2 ||
		rep.CampaignLists != 3 || rep.Views != 2 || rep.Clicks != 2 || rep.Bounces != 1 || rep.Links != 1 || rep.LinkAliases != 1 ||
		rep.LegacyHost != "old.gamma.test" || rep.RenamedSlugs["issue-1"] != "issue-1-2" {
		t.Errorf("report:\n%s%+v", rep, rep)
	}
	if n := count(`SELECT COUNT(*) FROM lists WHERE uuid = $1`, listUUID); n != 0 {
		t.Fatal("dry run wrote rows")
	}

	if _, err := merge.Merge(ctx, src, dst, brandID, false); err != nil {
		t.Fatal(err)
	}

	// UUIDs in sent e-mails are kept; rows hang together under new IDs.
	if n := count(`SELECT COUNT(*) FROM subscribers s JOIN subscriber_lists sl ON sl.subscriber_id = s.id JOIN lists l ON l.id = sl.list_id
		WHERE s.uuid = $1 AND l.uuid = $2 AND l.brand_id = $3 AND sl.status = 'confirmed' AND sl.created_at = '2025-01-02T03:04:05Z'
		AND s.attribs->>'city' = 'Oslo'`, subUUID, listUUID, brandID); n != 1 {
		t.Error("subscriber, list or subscription not copied as is")
	}
	if n := count(`SELECT COUNT(*) FROM campaigns c JOIN campaign_brands cb ON cb.campaign_id = c.id JOIN templates tp ON tp.id = c.template_id
		WHERE c.uuid = $1 AND cb.brand_id = $2 AND tp.brand_id = $2 AND NOT tp.is_default AND c.sent = 2 AND c.archive_slug = 'issue-1-2'
		AND c.tags = '{gamma}'`, campUUID, brandID); n != 1 {
		t.Error("campaign not copied with its brand, template, stats and renamed slug")
	}
	if n := count(`SELECT COUNT(*) FROM brands b JOIN templates tp ON tp.id = b.default_template_id WHERE b.id = $1 AND tp.name = 'Gamma'`, brandID); n != 1 {
		t.Error("the source's default template isn't the brand's")
	}
	if n := count(`SELECT COUNT(*) FROM campaign_lists cl JOIN campaigns c ON c.id = cl.campaign_id WHERE c.uuid = $1 AND cl.list_id IS NULL AND cl.list_name = 'Deleted list'`, campUUID); n != 1 {
		t.Error("deleted list's campaign_lists row not kept")
	}
	if n := count(`SELECT COUNT(*) FROM campaign_views v JOIN campaigns c ON c.id = v.campaign_id LEFT JOIN subscribers s ON s.id = v.subscriber_id
		WHERE c.uuid = $1 AND (s.uuid = $2 OR v.subscriber_id IS NULL)`, campUUID, subUUID); n != 2 {
		t.Errorf("views: %d of 2", n)
	}

	// The existing address keeps its record, and gets the subscription and
	// its click and bounce.
	if n := count(`SELECT COUNT(*) FROM subscribers s JOIN subscriber_lists sl ON sl.subscriber_id = s.id JOIN lists l ON l.id = sl.list_id
		WHERE s.email = 'Both@x.test' AND s.name = 'Kept name' AND s.attribs = '{"kept": true}' AND l.uuid = $1 AND sl.status = 'unsubscribed'`, listUUID); n != 1 {
		t.Error("existing subscriber overwritten or not subscribed")
	}
	if n := count(`SELECT COUNT(*) FROM bounces b JOIN subscribers s ON s.id = b.subscriber_id WHERE s.email = 'Both@x.test'`); n != 1 {
		t.Error("bounce not moved to the existing subscriber")
	}

	// Links: a new URL keeps its UUID; a URL tracked here gets an alias.
	if n := count(`SELECT COUNT(*) FROM link_clicks lc JOIN links l ON l.id = lc.link_id WHERE l.uuid IN ($1, $2)`, linkUUID, hereLink); n != 2 {
		t.Errorf("clicks on copied links: %d of 2", n)
	}
	if n := count(`SELECT COUNT(*) FROM link_aliases a JOIN links l ON l.id = a.link_id WHERE a.uuid = $1 AND l.uuid = $2`, sharedLink, hereLink); n != 1 {
		t.Error("no alias for the shared URL")
	}

	// Sent campaigns are reachable on the source's old host; drafts weren't
	// sent.
	if n := count(`SELECT COUNT(*) FROM legacy_campaign_hosts h JOIN campaigns c ON c.id = h.campaign_id WHERE h.host = 'old.gamma.test' AND c.uuid IN ($1, $2)`, campUUID, draftUUID); n != 1 {
		t.Errorf("legacy hosts: %d, want 1 (the finished campaign)", n)
	}

	// The collector doesn't turn the copied clicks and views into events
	// (rules would fire on history).
	if n := count(`SELECT COUNT(*) FROM fork_cursors c WHERE (name = 'link_clicks' AND last_id = (SELECT MAX(id) FROM link_clicks))
		OR (name = 'campaign_views' AND last_id = (SELECT MAX(id) FROM campaign_views))`); n != 2 {
		t.Error("collector cursors not moved past the copied clicks and views")
	}

	// Copied subscriptions aren't new subscribe events.
	if n := count(`SELECT COUNT(*) FROM subscriber_events`); n != 0 {
		t.Errorf("%d subscription events written", n)
	}

	// Merging again: the UUIDs exist.
	rep, err = merge.Merge(ctx, src, dst, brandID, true)
	if !errors.Is(err, merge.ErrProblems) || !strings.Contains(strings.Join(rep.Problems, "\n"), "merged already") {
		t.Errorf("second merge: %v\n%s", err, rep)
	}
}

func TestMergeProblems(t *testing.T) {
	src := forktest.NewDB(t, true)
	dst, brandID := newDest(t)
	ctx := context.Background()

	forktest.MustExec(t, src, `
INSERT INTO campaigns (uuid, name, subject, from_email, body, messenger, status) VALUES (GEN_RANDOM_UUID(), 'Busy', 's', 'a@a.test', 'x', 'email', 'running');
INSERT INTO tags (brand_id, name, slug) VALUES ((SELECT MIN(id) FROM brands), 'T', 't');
INSERT INTO media (uuid, provider, filename, thumb) VALUES (GEN_RANDOM_UUID(), 'filesystem', 'logo.png', 'thumb_logo.png');`)
	forktest.MustExec(t, dst, `INSERT INTO media (uuid, provider, filename, thumb) VALUES (GEN_RANDOM_UUID(), 'filesystem', 'logo.png', 'thumb_logo.png')`)

	// An overdue scheduled campaign would go out the moment the merge
	// commits; one with a From the brand doesn't have can't be sent.
	forktest.MustExec(t, src, `INSERT INTO campaigns (uuid, name, subject, from_email, body, messenger, status, send_at) VALUES
		(GEN_RANDOM_UUID(), 'Overdue', 's', 'hi@gamma.test', 'x', 'email', 'scheduled', NOW() - INTERVAL '1 hour'),
		(GEN_RANDOM_UUID(), 'Wrong From', 's', 'other@else.test', 'x', 'email', 'scheduled', NOW() + INTERVAL '1 day')`)
	forktest.MustExec(t, dst, `UPDATE brands SET from_addresses = '{"Gamma <hi@gamma.test>"}' WHERE id = $1`, brandID)

	// A source that was itself split into brands.
	forktest.MustExec(t, src, `INSERT INTO brands (uuid, name, slug, root_url, host) VALUES (GEN_RANDOM_UUID(), 'Second', 'second', 'https://two.test', 'two.test')`)

	rep, err := merge.Merge(ctx, src, dst, brandID, false)
	got := strings.Join(rep.Problems, "\n")
	for _, want := range []string{"Busy", "tags", "logo.png", "Overdue", "Wrong From", "2 brands"} {
		if !strings.Contains(got, want) {
			t.Errorf("no problem mentioning %q", want)
		}
	}
	if !errors.Is(err, merge.ErrProblems) {
		t.Errorf("Merge = %v, problems:\n%s", err, got)
	}

	if _, err := merge.Merge(ctx, src, dst, 9999, true); !errors.Is(err, merge.ErrProblems) {
		t.Errorf("unknown brand: %v", err)
	}

	// A source not upgraded with this build: other upstream or fork
	// migrations.
	forktest.MustExec(t, src, `INSERT INTO settings (key, value) VALUES ('migrations', '["v6.2.0"]')
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`)
	if rep, err := merge.Merge(ctx, src, dst, brandID, true); !errors.Is(err, merge.ErrProblems) || !strings.Contains(strings.Join(rep.Problems, ""), "--upgrade") {
		t.Errorf("old upstream schema: %v, %v", err, rep.Problems)
	}
	forktest.MustExec(t, src, `DELETE FROM settings WHERE key = 'migrations'`)
	forktest.MustExec(t, src, `UPDATE settings SET value = '["f0001"]' WHERE key = 'fork.migrations'`)
	if rep, err := merge.Merge(ctx, src, dst, brandID, true); !errors.Is(err, merge.ErrProblems) || !strings.Contains(strings.Join(rep.Problems, ""), "--upgrade") {
		t.Errorf("old fork schema: %v, %v", err, rep.Problems)
	}
}

// TestMergeJSONNull copies rows whose NOT NULL JSONB columns hold a JSON
// null (which upstream's API lets in), using the column's default here.
func TestMergeJSONNull(t *testing.T) {
	src := forktest.NewDB(t, true)
	seedSource(t, src)
	forktest.MustExec(t, src, `UPDATE subscribers SET attribs = 'null'::JSONB WHERE id = 700;
		UPDATE campaigns SET headers = 'null'::JSONB WHERE id = 800;
		UPDATE subscriber_lists SET meta = 'null'::JSONB WHERE subscriber_id = 700`)
	dst, brandID := newDest(t)

	if rep, err := merge.Merge(context.Background(), src, dst, brandID, false); err != nil {
		t.Fatalf("merge: %v\n%s", err, rep)
	}
	var attribs, headers, meta string
	if err := dst.Get(&attribs, `SELECT attribs::TEXT FROM subscribers WHERE uuid = $1`, subUUID); err != nil {
		t.Fatal(err)
	}
	if err := dst.Get(&headers, `SELECT headers::TEXT FROM campaigns WHERE uuid = $1`, campUUID); err != nil {
		t.Fatal(err)
	}
	if err := dst.Get(&meta, `SELECT sl.meta::TEXT FROM subscriber_lists sl JOIN subscribers s ON s.id = sl.subscriber_id WHERE s.uuid = $1`, subUUID); err != nil {
		t.Fatal(err)
	}
	if attribs != "{}" || headers != "[]" || meta != "{}" {
		t.Errorf("attribs %s, headers %s, meta %s; want the column defaults", attribs, headers, meta)
	}
}
