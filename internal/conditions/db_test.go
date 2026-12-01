package conditions_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/internal/conditions"
	"github.com/knadh/listmonk/internal/forktest"
)

// dbFixture: brand A (default) and brand B.
//
//	lists:      101 A, 102 A, 201 B
//	tags:       1 "vip" A, 2 "vip" B
//	campaigns:  501 A, 601 B (pinned); link 1 https://a.test, 2 https://b.test
//
// subscribers (all in A unless noted):
//
//	1 attribs {"plan": {"tier": "gold"}, "age": 30, "city": "London"}; 101 confirmed 40 days ago; tag A; clicked 501/link 1 today; opened 501
//	2 attribs {"age": "30", "city": "50% off"}; 101 unsubscribed, 102 confirmed 3 days ago; also in B (201) with tag B and B clicks/opens
//	3 attribs {}; 102 unconfirmed 10 days ago; clicked 501/link 2 20 days ago
//	4 in B only (201); tag B; clicked 601
func dbFixture(t *testing.T) (*conditions.DB, *sqlx.DB, int, int) {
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
	forktest.MustExec(t, db, `INSERT INTO tags (id, brand_id, name, slug) VALUES (1, $1, 'VIP', 'vip')`, a)
	forktest.MustExec(t, db, `INSERT INTO tags (id, brand_id, name, slug) VALUES (2, $1, 'VIP', 'vip')`, b.ID)
	forktest.MustExec(t, db, `
		INSERT INTO subscribers (id, uuid, email, name, status, attribs) VALUES
			(1, GEN_RANDOM_UUID(), 'one@x.test', 'One', 'enabled', '{"plan": {"tier": "gold"}, "age": 30, "city": "London"}'),
			(2, GEN_RANDOM_UUID(), 'two@x.test', 'Two', 'enabled', '{"age": "30", "city": "50% off"}'),
			(3, GEN_RANDOM_UUID(), 'three@x.test', 'Three', 'enabled', '{}'),
			(4, GEN_RANDOM_UUID(), 'four@x.test', 'Four', 'enabled', '{}');
		INSERT INTO subscriber_lists (subscriber_id, list_id, status, created_at) VALUES
			(1, 101, 'confirmed', NOW() - INTERVAL '40 days'),
			(2, 101, 'unsubscribed', NOW() - INTERVAL '90 days'), (2, 102, 'confirmed', NOW() - INTERVAL '3 days'),
			(2, 201, 'confirmed', NOW() - INTERVAL '100 days'),
			(3, 102, 'unconfirmed', NOW() - INTERVAL '10 days'),
			(4, 201, 'confirmed', NOW() - INTERVAL '100 days');
		INSERT INTO subscriber_tags (subscriber_id, tag_id, source) VALUES (1, 1, 'manual'), (2, 2, 'manual'), (4, 2, 'manual');
		INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger) VALUES
			(501, GEN_RANDOM_UUID(), 'CA', 's', 'a@b.test', 'x', 'email'), (601, GEN_RANDOM_UUID(), 'CB', 's', 'a@b.test', 'x', 'email');
		INSERT INTO links (id, uuid, url) VALUES (1, GEN_RANDOM_UUID(), 'https://a.test'), (2, GEN_RANDOM_UUID(), 'https://b.test');
		INSERT INTO link_clicks (campaign_id, link_id, subscriber_id, created_at) VALUES
			(501, 1, 1, NOW()), (501, 2, 3, NOW() - INTERVAL '20 days'), (601, 1, 2, NOW()), (601, 1, 4, NOW());
		INSERT INTO campaign_views (campaign_id, subscriber_id) VALUES (501, 1), (601, 2);`)
	forktest.MustExec(t, db, `INSERT INTO campaign_brands (campaign_id, brand_id) VALUES (501, $1)`, a)
	forktest.MustExec(t, db, `INSERT INTO campaign_brands (campaign_id, brand_id) VALUES (601, $1)`, b.ID)

	return conditions.NewDB(db), db, a, b.ID
}

// matching returns the IDs of the brand's subscribers matching cond.
func matching(t *testing.T, d *conditions.DB, brandID int, cond string) []int {
	t.Helper()
	n, err := conditions.Parse([]byte(cond))
	if err != nil {
		t.Fatalf("Parse(%s): %v", cond, err)
	}
	if err := conditions.Validate(n, brandID, d); err != nil {
		t.Fatalf("Validate(%s): %v", cond, err)
	}
	total, subs, err := d.Preview(brandID, n, 100, nil)
	if err != nil {
		t.Fatalf("Preview(%s): %v", cond, err)
	}
	ids := []int{}
	for _, s := range subs {
		ids = append(ids, s.ID)
	}
	if total != len(ids) {
		t.Errorf("Preview(%s) total %d, sample %v", cond, total, ids)
	}

	// Matches agrees with Preview for every subscriber.
	for id := 1; id <= 4; id++ {
		ok, err := d.Matches(brandID, id, n)
		if err != nil {
			t.Fatal(err)
		}
		in := false
		for _, x := range ids {
			in = in || x == id
		}
		if ok != in {
			t.Errorf("Matches(%s, %d) = %v, Preview says %v", cond, id, ok, in)
		}
	}
	return ids
}

func TestEvaluate(t *testing.T) {
	d, _, a, b := dbFixture(t)

	for _, c := range []struct {
		brand int
		cond  string
		want  []int
	}{
		// Only the brand's subscribers are ever considered.
		{a, `{"all": []}`, []int{1, 2, 3}},
		{b, `{"all": []}`, []int{2, 4}},
		{a, `{"any": []}`, []int{}},

		{a, `{"type": "has_tag", "tag_id": 1}`, []int{1}},
		{a, `{"type": "lacks_tag", "tag_id": 1}`, []int{2, 3}},
		{b, `{"type": "has_tag", "tag_id": 2}`, []int{2, 4}},

		// Unsubscribed doesn't count as on a list; unconfirmed does.
		{a, `{"type": "on_list", "list_id": 101}`, []int{1}},
		{a, `{"type": "not_on_list", "list_id": 101}`, []int{2, 3}},
		{a, `{"type": "on_list", "list_id": 102}`, []int{2, 3}},

		{a, `{"type": "attribute", "key": "plan.tier", "op": "eq", "value": "gold"}`, []int{1}},
		{a, `{"type": "attribute", "key": "plan.tier", "op": "neq", "value": "gold"}`, []int{2, 3}},
		// A number only matches JSON numbers ("30" as text doesn't); a
		// string compares as text, so it matches both.
		{a, `{"type": "attribute", "key": "age", "op": "eq", "value": 30}`, []int{1}},
		{a, `{"type": "attribute", "key": "age", "op": "eq", "value": "30"}`, []int{1, 2}},
		{a, `{"type": "attribute", "key": "age", "op": "gte", "value": 30}`, []int{1}},
		{a, `{"type": "attribute", "key": "age", "op": "lt", "value": 30}`, []int{}},
		{a, `{"type": "attribute", "key": "city", "op": "contains", "value": "LON"}`, []int{1}},
		{a, `{"type": "attribute", "key": "city", "op": "contains", "value": "%"}`, []int{2}},
		{a, `{"type": "attribute", "key": "city", "op": "not_contains", "value": "lon"}`, []int{2, 3}},
		{a, `{"type": "attribute", "key": "city", "op": "starts_with", "value": "50"}`, []int{2}},
		{a, `{"type": "attribute", "key": "city", "op": "exists"}`, []int{1, 2}},
		{a, `{"type": "attribute", "key": "city", "op": "not_exists"}`, []int{3}},

		// Clicks and opens on the brand's campaigns only: 2's clicks and
		// opens are on B's campaign.
		{a, `{"type": "clicked"}`, []int{1, 3}},
		{a, `{"type": "clicked", "within_days": 7}`, []int{1}},
		{a, `{"type": "clicked", "link_id": 2}`, []int{3}},
		{a, `{"type": "clicked", "url": "https://a.test"}`, []int{1}},
		{a, `{"type": "clicked", "campaign_id": 501, "link_id": 1}`, []int{1}},
		{a, `{"type": "not_clicked"}`, []int{2}},
		{b, `{"type": "clicked"}`, []int{2, 4}},
		{a, `{"type": "opened"}`, []int{1}},
		{a, `{"type": "not_opened", "campaign_id": 501}`, []int{2, 3}},
		{b, `{"type": "opened"}`, []int{2}},

		// Earliest current subscription in the brand: 1 is 40 days, 2 is 3
		// days (the 90-day one is unsubscribed), 3 is 10 days.
		{a, `{"type": "subscribed_for", "op": "more", "days": 30}`, []int{1}},
		{a, `{"type": "subscribed_for", "op": "less", "days": 7}`, []int{2}},
		{a, `{"type": "subscribed_for", "op": "more", "days": 5, "list_id": 102}`, []int{3}},
		{b, `{"type": "subscribed_for", "op": "more", "days": 30}`, []int{2, 4}},

		{a, `{"all": [{"type": "clicked"}, {"not": {"type": "has_tag", "tag_id": 1}}]}`, []int{3}},
		{a, `{"any": [{"type": "has_tag", "tag_id": 1}, {"type": "attribute", "key": "age", "op": "eq", "value": "30"}]}`, []int{1, 2}},
	} {
		if got := matching(t, d, c.brand, c.cond); !reflect.DeepEqual(got, c.want) {
			t.Errorf("brand %d, %s = %v, want %v", c.brand, c.cond, got, c.want)
		}
	}
}

// Another brand's objects are refused, and even a hand-built condition
// (skipping validation) can't read another brand's data.
func TestCrossBrand(t *testing.T) {
	d, _, a, _ := dbFixture(t)

	for _, s := range []string{
		`{"type": "has_tag", "tag_id": 2}`,
		`{"type": "on_list", "list_id": 201}`,
		`{"type": "clicked", "campaign_id": 601}`,
	} {
		n, _ := conditions.Parse([]byte(s))
		if err := conditions.Validate(n, a, d); err == nil || !strings.Contains(err.Error(), "unknown") {
			t.Errorf("Validate(%s) in A = %v", s, err)
		}
	}

	for _, s := range []string{
		`{"type": "has_tag", "tag_id": 2}`,
		`{"type": "on_list", "list_id": 201}`,
		`{"type": "clicked", "campaign_id": 601}`,
		`{"type": "opened", "campaign_id": 601}`,
	} {
		n, _ := conditions.Parse([]byte(s))
		_, subs, err := d.Preview(a, n, 100, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(subs) != 0 {
			t.Errorf("unvalidated %s in A matched %v", s, subs)
		}
	}
}

// Inlined SQL (for upstream's search) gives the same result as the
// parameterised one.
// Unconfirmed subscriptions to double opt-in lists don't count (campaigns
// don't reach them); preview can be limited to some lists.
func TestOptinAndPreviewLists(t *testing.T) {
	d, db, a, _ := dbFixture(t)
	forktest.MustExec(t, db, `INSERT INTO lists (id, uuid, name, type, optin, brand_id) VALUES (103, GEN_RANDOM_UUID(), 'A3', 'public', 'double', $1)`, a)
	forktest.MustExec(t, db, `INSERT INTO subscriber_lists (subscriber_id, list_id, status, created_at) VALUES (1, 103, 'unconfirmed', NOW() - INTERVAL '500 days'), (3, 103, 'confirmed', NOW())`)

	if got := matching(t, d, a, `{"type": "on_list", "list_id": 103}`); !reflect.DeepEqual(got, []int{3}) {
		t.Errorf("on_list double = %v", got)
	}
	// 1's 500-day unconfirmed double opt-in row doesn't make it older.
	if got := matching(t, d, a, `{"type": "subscribed_for", "op": "more", "days": 100}`); len(got) != 0 {
		t.Errorf("subscribed_for = %v", got)
	}

	n, _ := conditions.Parse([]byte(`{"all": []}`))
	total, subs, err := d.Preview(a, n, 100, []int{102})
	if err != nil {
		t.Fatal(err)
	}
	var ids []int
	for _, s := range subs {
		ids = append(ids, s.ID)
	}
	if total != 2 || !reflect.DeepEqual(ids, []int{2, 3}) {
		t.Errorf("preview on list 102 = %d, %v", total, ids)
	}
}

func TestInlineAgainstDB(t *testing.T) {
	d, db, a, _ := dbFixture(t)
	cond := `{"all": [{"type": "on_list", "list_id": 102}, {"type": "attribute", "key": "city", "op": "contains", "value": "50% o"},
		{"type": "attribute", "key": "city", "op": "neq", "value": "it's \\ %order%"}]}`
	n, _ := conditions.Parse([]byte(cond))
	c, err := conditions.Compile(n, a, 1)
	if err != nil {
		t.Fatal(err)
	}
	sql, err := c.Inline()
	if err != nil {
		t.Fatal(err)
	}
	var ids []int
	if err := db.Select(&ids, "SELECT subscribers.id FROM subscribers WHERE "+sql+" ORDER BY subscribers.id"); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	if want := matching(t, d, a, cond); !reflect.DeepEqual(ids, want) {
		t.Errorf("inline = %v, parameterised = %v", ids, want)
	}
}

// Sequence conditions read the brand's sequences' enrollments only.
func TestSequenceConditions(t *testing.T) {
	d, db, a, b := dbFixture(t)
	forktest.MustExec(t, db, `INSERT INTO sequences (id, brand_id, list_id, name) VALUES (1, $1, 101, 'A'), (2, $2, 201, 'B')`, a, b)
	forktest.MustExec(t, db, `INSERT INTO sequence_enrollments (sequence_id, subscriber_id, status, completed_at, converted_at) VALUES
		(1, 1, 'active', NULL, NULL),
		(1, 2, 'completed', NOW(), NULL),
		(1, 3, 'stopped', NULL, NOW()),
		(1, 3, 'paused', NULL, NULL),
		(2, 2, 'active', NULL, NULL)`)

	for _, c := range []struct {
		brand int
		cond  string
		want  []int
	}{
		{a, `{"type": "in_sequence", "sequence_id": 1}`, []int{1, 3}},
		{a, `{"type": "completed_sequence", "sequence_id": 1}`, []int{2}},
		{a, `{"type": "converted_in_sequence", "sequence_id": 1}`, []int{3}},
		{a, `{"not": {"type": "in_sequence", "sequence_id": 1}}`, []int{2}},
		{b, `{"type": "in_sequence", "sequence_id": 2}`, []int{2}},
	} {
		if got := matching(t, d, c.brand, c.cond); !reflect.DeepEqual(got, c.want) {
			t.Errorf("brand %d %s = %v, want %v", c.brand, c.cond, got, c.want)
		}
	}

	// Another brand's sequence is unknown.
	n, _ := conditions.Parse([]byte(`{"type": "in_sequence", "sequence_id": 2}`))
	if err := conditions.Validate(n, a, d); err == nil || !strings.Contains(err.Error(), "unknown sequence 2") {
		t.Errorf("Validate(other brand's sequence) = %v", err)
	}
}
