package brands_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/internal/forktest"
)

// subsFixture: brand A (default, lists 101, 102) and brand B (list 201).
// Subscriber 1 is in A only, 2 in A and B, 3 in B only, 4 in no list.
func subsFixture(t *testing.T) (*brands.Subscribers, func(string) string, int, int) {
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

	forktest.MustExec(t, db, `INSERT INTO lists (id, uuid, name, type, brand_id) VALUES
		(101, GEN_RANDOM_UUID(), 'A1', 'public', $1), (102, GEN_RANDOM_UUID(), 'A2', 'public', $1)`, a)
	forktest.MustExec(t, db, `INSERT INTO lists (id, uuid, name, type, brand_id) VALUES (201, GEN_RANDOM_UUID(), 'B1', 'public', $1)`, b.ID)
	forktest.MustExec(t, db, `
		INSERT INTO subscribers (id, uuid, email, name, status) VALUES
			(1, GEN_RANDOM_UUID(), 'one@x.test', 'One', 'enabled'), (2, GEN_RANDOM_UUID(), 'two@x.test', 'Two', 'enabled'),
			(3, GEN_RANDOM_UUID(), 'three@x.test', 'Three', 'enabled'), (4, GEN_RANDOM_UUID(), 'four@x.test', 'Four', 'enabled');
		INSERT INTO subscriber_lists (subscriber_id, list_id, status) VALUES
			(1, 101, 'confirmed'), (1, 102, 'confirmed'), (2, 101, 'confirmed'), (2, 201, 'confirmed'), (3, 201, 'unconfirmed');
		INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger) VALUES
			(501, GEN_RANDOM_UUID(), 'CA', 's', 'a@b.test', 'x', 'email'), (502, GEN_RANDOM_UUID(), 'CB', 's', 'a@b.test', 'x', 'email');`)
	forktest.MustExec(t, db, `INSERT INTO campaign_brands (campaign_id, brand_id) VALUES (501, $1)`, a)
	forktest.MustExec(t, db, `INSERT INTO campaign_brands (campaign_id, brand_id) VALUES (502, $1)`, b.ID)
	forktest.MustExec(t, db, `
		INSERT INTO campaign_views (campaign_id, subscriber_id) VALUES (501, 2), (502, 2), (502, 2);
		INSERT INTO links (id, uuid, url) VALUES (1, GEN_RANDOM_UUID(), 'https://a.test'), (2, GEN_RANDOM_UUID(), 'https://b.test');
		INSERT INTO link_clicks (campaign_id, link_id, subscriber_id) VALUES (501, 1, 2), (502, 2, 2);`)

	subs, err := brands.NewSubscribers(db)
	if err != nil {
		t.Fatal(err)
	}

	// state returns "id:list:status,..." for a subscriber, or "gone".
	state := func(q string) string {
		var out string
		if err := db.Get(&out, `SELECT COALESCE((SELECT STRING_AGG(sl.list_id || ':' || sl.status, ',' ORDER BY sl.list_id)
			FROM subscriber_lists sl WHERE sl.subscriber_id = s.id), '-') FROM subscribers s WHERE s.id = `+q); err != nil {
			return "gone"
		}
		return out
	}
	return subs, state, a, b.ID
}

func TestSubscriberMembership(t *testing.T) {
	subs, _, a, b := subsFixture(t)

	cases := []struct {
		sub             int
		inA, otherThanA bool
	}{
		{1, true, false}, {2, true, true}, {3, false, true}, {4, false, false},
	}
	for _, c := range cases {
		if got, err := subs.InBrand(c.sub, a); err != nil || got != c.inA {
			t.Errorf("InBrand(%d, A) = %v, %v", c.sub, got, err)
		}
		if got, err := subs.InOtherBrand(c.sub, a); err != nil || got != c.otherThanA {
			t.Errorf("InOtherBrand(%d, A) = %v, %v", c.sub, got, err)
		}
	}

	refs, err := subs.Brands([]int{2, 3})
	if err != nil || len(refs) != 2 {
		t.Errorf("Brands = %v, %v", refs, err)
	}
	if refs, _ := subs.Brands([]int{4}); len(refs) != 0 {
		t.Errorf("Brands(no lists) = %v", refs)
	}
	_ = b
}

func TestSubscriberRemove(t *testing.T) {
	subs, state, a, b := subsFixture(t)

	// Removing 1 (A only) and 2 (A and B) from A: 1 is deleted, 2 keeps B.
	// 3 (B only) isn't in A and is untouched.
	removed, deleted, err := subs.Remove(a, []int{1, 2, 3})
	if err != nil || removed != 2 || deleted != 1 {
		t.Fatalf("Remove = %d removed, %d deleted, %v", removed, deleted, err)
	}
	for q, want := range map[string]string{"1": "gone", "2": "201:confirmed", "3": "201:unconfirmed", "4": "-"} {
		if got := state(q); got != want {
			t.Errorf("subscriber %s = %q, want %q", q, got, want)
		}
	}

	// Now 2 is in B only: removing it from B deletes it.
	if _, deleted, err := subs.Remove(b, []int{2}); err != nil || deleted != 1 || state("2") != "gone" {
		t.Errorf("Remove(B, 2): deleted %d, %v, state %q", deleted, err, state("2"))
	}
}

func TestSubscriberUnsubscribe(t *testing.T) {
	subs, state, a, _ := subsFixture(t)
	if err := subs.Unsubscribe(a, []int{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{
		"1": "101:unsubscribed,102:unsubscribed",
		"2": "101:unsubscribed,201:confirmed",
		"3": "201:unconfirmed",
	} {
		if got := state(q); got != want {
			t.Errorf("subscriber %s = %q, want %q", q, got, want)
		}
	}
}

func TestSubscriberBrandActivity(t *testing.T) {
	subs, _, a, b := subsFixture(t)

	own, err := subs.BrandCampaigns(b, []int{501, 502, 999})
	if err != nil || !reflect.DeepEqual(own, map[int]bool{502: true}) {
		t.Errorf("BrandCampaigns = %v, %v", own, err)
	}

	// Charts count only the brand's campaigns.
	sum := func(brand int, key string) int {
		raw, err := subs.Charts(brand, 2)
		if err != nil {
			t.Fatal(err)
		}
		var ch map[string][]struct{ Count int }
		_ = json.Unmarshal(raw, &ch)
		n := 0
		for _, p := range ch[key] {
			n += p.Count
		}
		return n
	}
	if sum(a, "campaign_views") != 1 || sum(b, "campaign_views") != 2 || sum(b, "link_clicks") != 1 {
		t.Errorf("charts: A views %d, B views %d, B clicks %d", sum(a, "campaign_views"), sum(b, "campaign_views"), sum(b, "link_clicks"))
	}

	// Export: shared profile, the brand's subscriptions and activity only.
	exp, err := subs.Export(b, 2, "")
	if err != nil {
		t.Fatal(err)
	}
	var lists, views, clicks []map[string]any
	_ = json.Unmarshal(exp.Subscriptions, &lists)
	_ = json.Unmarshal(exp.CampaignViews, &views)
	_ = json.Unmarshal(exp.LinkClicks, &clicks)
	if len(lists) != 1 || lists[0]["name"] != "B1" || len(views) != 1 || len(clicks) != 1 || clicks[0]["url"] != "https://b.test" {
		t.Errorf("export = %s %s %s", exp.Subscriptions, exp.CampaignViews, exp.LinkClicks)
	}

	// Deleting activity in B leaves A's.
	if err := subs.DeleteActivity(b, 2, "campaign_views"); err != nil {
		t.Fatal(err)
	}
	if sum(b, "campaign_views") != 0 || sum(a, "campaign_views") != 1 || sum(b, "link_clicks") != 1 {
		t.Errorf("after delete: A views %d, B views %d, B clicks %d", sum(a, "campaign_views"), sum(b, "campaign_views"), sum(b, "link_clicks"))
	}
}
