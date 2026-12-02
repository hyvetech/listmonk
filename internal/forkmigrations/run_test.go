package forkmigrations_test

import (
	"io"
	"log"
	"reflect"
	"testing"

	"github.com/knadh/listmonk/internal/forkmigrations"
	"github.com/knadh/listmonk/internal/forktest"
	"github.com/lib/pq"
)

func TestF0001Brands(t *testing.T) {
	db := forktest.NewDB(t, false)

	// An existing install: customised settings and lists without brands.
	forktest.MustExec(t, db, `
		UPDATE settings SET value = '"Acme News"' WHERE key = 'app.site_name';
		UPDATE settings SET value = '"https://news.acme.test/"' WHERE key = 'app.root_url';
		UPDATE settings SET value = '"https://cdn.acme.test/logo.png"' WHERE key = 'app.logo_url';
		UPDATE settings SET value = '["Acme <news@acme.test>", "{{ .Subscriber.Email }}"]' WHERE key = 'app.from_email';
		INSERT INTO lists (uuid, name, type) VALUES (GEN_RANDOM_UUID(), 'One', 'public'), (GEN_RANDOM_UUID(), 'Two', 'private');`)

	pending, err := forkmigrations.Pending(db)
	if err != nil || !reflect.DeepEqual(pending, []string{"f0001", "f0002", "f0003", "f0004", "f0005", "f0006", "f0007", "f0008", "f0009", "f0010", "f0011", "f0012", "f0013", "f0014", "f0015", "f0016", "f0017"}) {
		t.Fatalf("pending = %v, err %v", pending, err)
	}

	lo := log.New(io.Discard, "", 0)
	if err := forkmigrations.Run(db, lo); err != nil {
		t.Fatalf("Run: %v", err)
	}

	var b struct {
		Name, Slug, RootURL, Host, LogoURL string
		From                               pq.StringArray
	}
	if err := db.QueryRow(`SELECT name, slug, root_url, host, logo_url, from_addresses FROM brands`).
		Scan(&b.Name, &b.Slug, &b.RootURL, &b.Host, &b.LogoURL, &b.From); err != nil {
		t.Fatalf("reading default brand: %v", err)
	}
	if b.Name != "Acme News" || b.Slug != "acme-news" || b.RootURL != "https://news.acme.test" ||
		b.Host != "news.acme.test" || b.LogoURL != "https://cdn.acme.test/logo.png" ||
		!reflect.DeepEqual(b.From, pq.StringArray{"Acme <news@acme.test>"}) {
		t.Errorf("default brand = %+v", b)
	}

	var unassigned int
	if err := db.Get(&unassigned, `SELECT COUNT(*) FROM lists WHERE brand_id IS NULL`); err != nil || unassigned != 0 {
		t.Errorf("unassigned lists = %d, err %v", unassigned, err)
	}

	// brand_id is now required.
	if _, err := db.Exec(`INSERT INTO lists (uuid, name, type) VALUES (GEN_RANDOM_UUID(), 'Three', 'public')`); err == nil {
		t.Error("inserting a list without brand_id should fail")
	}

	// Re-running is a no-op and records nothing new.
	if err := forkmigrations.Run(db, lo); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	var applied string
	if err := db.Get(&applied, `SELECT value::TEXT FROM settings WHERE key = 'fork.migrations'`); err != nil || applied != `["f0001", "f0002", "f0003", "f0004", "f0005", "f0006", "f0007", "f0008", "f0009", "f0010", "f0011", "f0012", "f0013", "f0014", "f0015", "f0016", "f0017"]` {
		t.Errorf("recorded migrations = %s, err %v", applied, err)
	}
	if pending, _ := forkmigrations.Pending(db); len(pending) != 0 {
		t.Errorf("pending after run = %v", pending)
	}
}

func TestF0001LegacyStringFromEmail(t *testing.T) {
	db := forktest.NewDB(t, false)
	forktest.MustExec(t, db, `UPDATE settings SET value = '"Old <old@acme.test>"' WHERE key = 'app.from_email'`)

	if err := forkmigrations.Run(db, log.New(io.Discard, "", 0)); err != nil {
		t.Fatal(err)
	}
	var from pq.StringArray
	if err := db.Get(&from, `SELECT from_addresses FROM brands`); err != nil ||
		!reflect.DeepEqual(from, pq.StringArray{"Old <old@acme.test>"}) {
		t.Errorf("from_addresses = %v, err %v", from, err)
	}
}

// A non-idempotent --install re-runs schema.sql, which wipes upstream's
// tables and the migration record but not the fork's. Reset must leave a
// single fresh default brand built from the new settings.
func TestReinstallResetsForkTables(t *testing.T) {
	db := forktest.NewDB(t, true)
	lo := log.New(io.Discard, "", 0)
	forktest.MustExec(t, db, `INSERT INTO brands (uuid, name, slug, root_url, host)
		VALUES (GEN_RANDOM_UUID(), 'Stale', 'stale', 'https://stale.test', 'stale.test')`)

	forktest.ApplySchema(t, db)
	if err := forkmigrations.Reset(db); err != nil {
		t.Fatal(err)
	}
	if err := forkmigrations.Run(db, lo); err != nil {
		t.Fatal(err)
	}

	var names []string
	if err := db.Select(&names, `SELECT name FROM brands`); err != nil ||
		!reflect.DeepEqual(names, []string{"Mailing list"}) {
		t.Errorf("brands after reinstall = %v, err %v", names, err)
	}

	// schema.sql recreated subscriber_lists; the event triggers are back,
	// and so are the automation settings.
	var trig, sets int
	if err := db.Get(&trig, `SELECT COUNT(*) FROM pg_trigger WHERE tgrelid = 'subscriber_lists'::REGCLASS AND tgname LIKE 'fork_%'`); err != nil || trig != 2 {
		t.Errorf("subscriber_lists fork triggers = %d, err %v", trig, err)
	}
	if err := db.Get(&sets, `SELECT COUNT(*) FROM settings WHERE key LIKE 'automation.%'`); err != nil || sets != 4 {
		t.Errorf("automation settings = %d, err %v", sets, err)
	}
}

func TestF0001IsIdempotentWhenUnrecorded(t *testing.T) {
	db := forktest.NewDB(t, true)

	// Simulate a lost record: the migration must re-run without errors
	// and without creating a second default brand.
	forktest.MustExec(t, db, `DELETE FROM settings WHERE key = 'fork.migrations'`)
	if err := forkmigrations.Run(db, log.New(io.Discard, "", 0)); err != nil {
		t.Fatalf("re-run: %v", err)
	}

	var n int
	if err := db.Get(&n, `SELECT COUNT(*) FROM brands`); err != nil || n != 1 {
		t.Errorf("brands = %d, err %v", n, err)
	}
}

func TestF0002CampaignBrands(t *testing.T) {
	db := forktest.NewDB(t, false)
	lo := log.New(io.Discard, "", 0)

	// Campaigns that exist before brands: one with lists, one whose lists
	// were deleted.
	forktest.MustExec(t, db, `
		INSERT INTO lists (id, uuid, name, type) VALUES (101, GEN_RANDOM_UUID(), 'A', 'public');
		INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger)
			VALUES (201, GEN_RANDOM_UUID(), 'With list', 's', 'a@b.test', 'x', 'email'),
			       (202, GEN_RANDOM_UUID(), 'Orphan', 's', 'a@b.test', 'x', 'email');
		INSERT INTO campaign_lists (campaign_id, list_id, list_name) VALUES (201, 101, 'A'), (202, NULL, 'Gone');`)

	if err := forkmigrations.Run(db, lo); err != nil {
		t.Fatal(err)
	}

	var def int
	if err := db.Get(&def, `SELECT MIN(id) FROM brands`); err != nil {
		t.Fatal(err)
	}
	var got []struct {
		CampaignID int `db:"campaign_id"`
		BrandID    int `db:"brand_id"`
	}
	if err := db.Select(&got, `SELECT campaign_id, brand_id FROM campaign_brands ORDER BY campaign_id`); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].BrandID != def || got[1].BrandID != def {
		t.Errorf("campaign_brands = %+v, want both on brand %d", got, def)
	}

	// Campaigns created later (the installer's sample) are pinned on demand;
	// pinned ones are left alone.
	forktest.MustExec(t, db, `
		INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger)
			VALUES (203, GEN_RANDOM_UUID(), 'Later', 's', 'a@b.test', 'x', 'email');
		INSERT INTO campaign_lists (campaign_id, list_id, list_name) VALUES (203, 101, 'A');`)
	if err := forkmigrations.PinCampaigns(db); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.Get(&n, `SELECT COUNT(*) FROM campaign_brands WHERE brand_id = $1`, def); err != nil || n != 3 {
		t.Errorf("pinned campaigns = %d, err %v", n, err)
	}

	// Re-running f0002 (a lost record) changes nothing.
	forktest.MustExec(t, db, `UPDATE settings SET value = '["f0001"]' WHERE key = 'fork.migrations'`)
	if err := forkmigrations.Run(db, lo); err != nil {
		t.Fatalf("re-run: %v", err)
	}
	if err := db.Get(&n, `SELECT COUNT(*) FROM campaign_brands`); err != nil || n != 3 {
		t.Errorf("campaign_brands after re-run = %d, err %v", n, err)
	}

	var adminURL string
	if err := db.Get(&adminURL, `SELECT value::TEXT FROM settings WHERE key = 'app.admin_url'`); err != nil || adminURL != `""` {
		t.Errorf("app.admin_url = %s, err %v", adminURL, err)
	}

	// A brand with campaigns can't be deleted.
	forktest.MustExec(t, db, `INSERT INTO brands (uuid, name, slug, root_url, host)
		VALUES (GEN_RANDOM_UUID(), 'B', 'b', 'https://b.test', 'b.test');
		UPDATE campaign_brands SET brand_id = (SELECT id FROM brands WHERE slug = 'b') WHERE campaign_id = 202;`)
	if _, err := db.Exec(`DELETE FROM brands WHERE slug = 'b'`); err == nil {
		t.Error("deleting a brand with campaigns should fail")
	}
}
