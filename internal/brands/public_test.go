package brands_test

import (
	"reflect"
	"testing"

	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/internal/forktest"
	"github.com/knadh/listmonk/models"
)

func TestSubscribableLists(t *testing.T) {
	l := func(id, brand int, uuid, typ, status, optin string) models.List {
		return models.List{Base: models.Base{ID: id}, UUID: uuid, BrandID: brand, Type: typ, Status: status, Optin: optin}
	}
	all := []models.List{
		l(1, 1, "a-single", models.ListTypePublic, models.ListStatusActive, models.ListOptinSingle),
		l(2, 1, "a-double", models.ListTypePublic, models.ListStatusActive, models.ListOptinDouble),
		l(3, 1, "a-private", models.ListTypePrivate, models.ListStatusActive, models.ListOptinSingle),
		l(4, 1, "a-archived", models.ListTypePublic, "archived", models.ListOptinSingle),
		l(5, 2, "b-double", models.ListTypePublic, models.ListStatusActive, models.ListOptinDouble),
	}

	cases := []struct {
		name      string
		uuids     []string
		wantIDs   []int
		wantOptin bool
	}{
		{"own lists", []string{"a-single", "a-double"}, []int{1, 2}, true},
		{"single only", []string{"a-single"}, []int{1}, false},
		{"other brand's list dropped like an unknown one", []string{"a-single", "b-double", "nope"}, []int{1}, false},
		{"only other brand's", []string{"b-double"}, nil, false},
		{"private and inactive dropped", []string{"a-private", "a-archived"}, nil, false},
		{"none", nil, nil, false},
	}
	for _, tc := range cases {
		lists, optin := brands.SubscribableLists(all, 1, tc.uuids)
		var ids []int
		for _, x := range lists {
			ids = append(ids, x.ID)
		}
		if !reflect.DeepEqual(ids, tc.wantIDs) || optin != tc.wantOptin {
			t.Errorf("%s: got %v, %v; want %v, %v", tc.name, ids, optin, tc.wantIDs, tc.wantOptin)
		}
	}
}

func TestPublicCampaignBrandAndArchive(t *testing.T) {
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

	forktest.MustExec(t, db, `INSERT INTO lists (id, uuid, name, type, brand_id) VALUES (101, GEN_RANDOM_UUID(), 'A1', 'public', $1)`, a)
	forktest.MustExec(t, db, `INSERT INTO lists (id, uuid, name, type, brand_id) VALUES (201, GEN_RANDOM_UUID(), 'B1', 'public', $1)`, b.ID)
	// 501: pinned to A, archived. 502: unpinned, B by its list, archived.
	// 503: B, archived but a draft. 504: no brand at all.
	forktest.MustExec(t, db, `
		INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger, status, archive, archive_slug, started_at) VALUES
			(501, '11111111-1111-1111-1111-111111111111', 'CA', 's', 'a@b.test', 'x', 'email', 'finished', true, 'a-news', NOW()),
			(502, '22222222-2222-2222-2222-222222222222', 'CB', 's', 'a@b.test', 'x', 'email', 'finished', true, 'b-news', NOW()),
			(503, '33333333-3333-3333-3333-333333333333', 'CB2', 's', 'a@b.test', 'x', 'email', 'draft', true, NULL, NULL),
			(504, '44444444-4444-4444-4444-444444444444', 'CN', 's', 'a@b.test', 'x', 'email', 'finished', true, NULL, NOW());
		INSERT INTO campaign_lists (campaign_id, list_id, list_name) VALUES (502, 201, 'B1'), (503, 201, 'B1');`)
	forktest.MustExec(t, db, `INSERT INTO campaign_brands (campaign_id, brand_id) VALUES (501, $1)`, a)

	p, err := brands.NewPublic(db)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		uuid, slug string
		brand      int
		found      bool
	}{
		{"11111111-1111-1111-1111-111111111111", "", a, true},
		{"22222222-2222-2222-2222-222222222222", "", b.ID, true},
		{"", "b-news", b.ID, true},
		{"", "a-news", a, true},
		{"44444444-4444-4444-4444-444444444444", "", 0, true},
		{"99999999-9999-9999-9999-999999999999", "", 0, false},
		{"", "nope", 0, false},
		{"", "", 0, false},
	} {
		got, found, err := p.CampaignBrand(tc.uuid, tc.slug)
		if err != nil || got != tc.brand || found != tc.found {
			t.Errorf("CampaignBrand(%q, %q) = %d, %v, %v; want %d, %v", tc.uuid, tc.slug, got, found, err, tc.brand, tc.found)
		}
	}

	for brand, want := range map[int][]int{a: {501}, b.ID: {502}} {
		camps, total, err := p.ArchivedCampaigns(brand, 0, 10, "archive", "")
		if err != nil {
			t.Fatal(err)
		}
		var ids []int
		for _, c := range camps {
			ids = append(ids, c.ID)
		}
		if !reflect.DeepEqual(ids, want) || total != len(want) {
			t.Errorf("ArchivedCampaigns(%d) = %v (total %d), want %v", brand, ids, total, want)
		}
	}
}

func TestSubscriberUnsubscribeUnconfirmed(t *testing.T) {
	subs, state, a, b := subsFixture(t)

	// Subscriber 3 has an unconfirmed subscription in B only.
	if err := subs.UnsubscribeUnconfirmed(a, 3); err != nil {
		t.Fatal(err)
	}
	if got := state("3"); got != "201:unconfirmed" {
		t.Errorf("after A: subscriber 3 = %q", got)
	}
	for _, id := range []int{2, 3} {
		if err := subs.UnsubscribeUnconfirmed(b, id); err != nil {
			t.Fatal(err)
		}
	}
	for q, want := range map[string]string{
		"2": "101:confirmed,201:confirmed",
		"3": "201:unsubscribed",
	} {
		if got := state(q); got != want {
			t.Errorf("subscriber %s = %q, want %q", q, got, want)
		}
	}
}

// A campaign whose lists span two brands (possible before brands) only
// unsubscribes from the brand's lists.
func TestSubscriberUnsubscribeCampaign(t *testing.T) {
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
		INSERT INTO subscribers (id, uuid, email, name, status) VALUES (1, GEN_RANDOM_UUID(), 'one@x.test', 'One', 'enabled');
		INSERT INTO subscriber_lists (subscriber_id, list_id, status) VALUES (1, 101, 'confirmed'), (1, 102, 'confirmed'), (1, 201, 'confirmed');
		INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger) VALUES
			(501, '11111111-1111-1111-1111-111111111111', 'C', 's', 'a@b.test', 'x', 'email');
		INSERT INTO campaign_lists (campaign_id, list_id, list_name) VALUES (501, 101, 'A1'), (501, 201, 'B1');`)

	subs, err := brands.NewSubscribers(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := subs.UnsubscribeCampaign(a, 1, "11111111-1111-1111-1111-111111111111"); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := db.Get(&got, `SELECT STRING_AGG(list_id || ':' || status, ',' ORDER BY list_id) FROM subscriber_lists WHERE subscriber_id = 1`); err != nil {
		t.Fatal(err)
	}
	if want := "101:unsubscribed,102:confirmed,201:confirmed"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestLinkAlias(t *testing.T) {
	db := forktest.NewDB(t, true)
	p, err := brands.NewPublic(db)
	if err != nil {
		t.Fatal(err)
	}
	const (
		here  = "11111111-0000-4000-8000-000000000001"
		alias = "22222222-0000-4000-8000-000000000002"
		none  = "33333333-0000-4000-8000-000000000003"
	)
	forktest.MustExec(t, db, `INSERT INTO links (id, uuid, url) VALUES (1, $1, 'https://x.test/')`, here)
	forktest.MustExec(t, db, `INSERT INTO link_aliases (uuid, link_id) VALUES ($1, 1)`, alias)

	for _, c := range []struct{ in, want string }{{alias, here}, {here, ""}, {none, ""}} {
		if got, err := p.LinkAlias(c.in); err != nil || got != c.want {
			t.Errorf("LinkAlias(%s) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
}
