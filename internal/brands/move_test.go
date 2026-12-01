package brands_test

import (
	"errors"
	"testing"

	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/internal/forktest"
	"github.com/lib/pq"
)

func ids(cs []brands.MoveCampaign) map[int]string {
	out := map[int]string{}
	for _, c := range cs {
		out[c.ID] = c.Reason
	}
	return out
}

func TestMoveList(t *testing.T) {
	db := forktest.NewDB(t, true)
	s, err := brands.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := s.All()
	a := all[0].ID
	b, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test", FromAddresses: pq.StringArray{"Beta <hi@beta.test>"}})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) { forktest.MustExec(t, db, q, args...) }

	// List 101 (moving) and 102 (stays) in A. Subscriber 1 is on 101 only,
	// 2 on both.
	exec(`INSERT INTO lists (id, uuid, name, type, brand_id) VALUES
		(101, GEN_RANDOM_UUID(), 'Move me', 'public', $1), (102, GEN_RANDOM_UUID(), 'Stay', 'public', $1)`, a)
	exec(`INSERT INTO subscribers (id, uuid, email, name, status) VALUES
			(1, GEN_RANDOM_UUID(), 'one@x.test', 'One', 'enabled'), (2, GEN_RANDOM_UUID(), 'two@x.test', 'Two', 'enabled');
		INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101), (2, 101), (2, 102);
		INSERT INTO templates (id, name, type, subject, body) VALUES (301, 'a-only', 'campaign', '', 'x');`)
	exec(`UPDATE templates SET brand_id = $1 WHERE id = 301`, a)

	// Campaigns on list 101:
	// 201 draft, Beta From          → moves
	// 202 finished                  → stays
	// 203 draft, also on list 102   → blocks (other lists)
	// 204 running                   → blocks
	// 205 scheduled, A's From       → blocks (From)
	// 206 draft, Beta From, A's template → blocks (template)
	exec(`INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger, status, template_id) VALUES
		(201, GEN_RANDOM_UUID(), 'c1', 's', 'Beta <hi@beta.test>', 'x', 'email', 'draft', NULL),
		(202, GEN_RANDOM_UUID(), 'c2', 's', 'a@a.test', 'x', 'email', 'finished', NULL),
		(203, GEN_RANDOM_UUID(), 'c3', 's', 'hi@beta.test', 'x', 'email', 'draft', NULL),
		(204, GEN_RANDOM_UUID(), 'c4', 's', 'hi@beta.test', 'x', 'email', 'running', NULL),
		(205, GEN_RANDOM_UUID(), 'c5', 's', 'a@a.test', 'x', 'email', 'scheduled', NULL),
		(206, GEN_RANDOM_UUID(), 'c6', 's', 'hi@beta.test', 'x', 'email', 'draft', 301);
		INSERT INTO campaign_lists (campaign_id, list_id, list_name) VALUES
		(201, 101, 'm'), (202, 101, 'm'), (203, 101, 'm'), (203, 102, 's'), (204, 101, 'm'), (205, 101, 'm'), (206, 101, 'm');`)
	exec(`INSERT INTO campaign_brands (campaign_id, brand_id) SELECT id, $1 FROM campaigns`, a)

	p, err := s.PlanMove(101, b.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.OK || p.FromBrandID != a || p.Subscriptions != 2 || p.LeavingFrom != 1 {
		t.Errorf("plan = %+v", p)
	}
	wantBlocking := map[int]string{203: brands.ReasonOtherLists, 204: brands.ReasonRunning, 205: brands.ReasonFromAddress, 206: brands.ReasonTemplate}
	if got := ids(p.Blocking); len(got) != 4 || got[203] != wantBlocking[203] || got[204] != wantBlocking[204] || got[205] != wantBlocking[205] || got[206] != wantBlocking[206] {
		t.Errorf("blocking = %v", got)
	}
	if got := ids(p.Moving); len(got) != 1 || got[201] != "" {
		t.Errorf("moving = %v", got)
	}
	if got := ids(p.Staying); len(got) != 1 {
		t.Errorf("staying = %v", got)
	}

	if _, err := s.MoveList(101, b.ID, false); !errors.Is(err, brands.ErrMoveBlocked) {
		t.Errorf("blocked move: %v", err)
	}

	// Resolve the blockers, then move.
	exec(`DELETE FROM campaigns WHERE id IN (203, 204, 205, 206)`)
	p, err = s.MoveList(101, b.ID, false)
	if err != nil || !p.OK {
		t.Fatalf("move: %+v, %v", p, err)
	}

	var listBrand, c201, c202 int
	_ = db.Get(&listBrand, `SELECT brand_id FROM lists WHERE id = 101`)
	_ = db.Get(&c201, `SELECT brand_id FROM campaign_brands WHERE campaign_id = 201`)
	_ = db.Get(&c202, `SELECT brand_id FROM campaign_brands WHERE campaign_id = 202`)
	if listBrand != b.ID || c201 != b.ID || c202 != a {
		t.Errorf("after move: list in %d, draft in %d, finished in %d", listBrand, c201, c202)
	}

	// The finished campaign is detached from the moved list (name kept), so
	// the new brand's views don't show it.
	var detached int
	_ = db.Get(&detached, `SELECT COUNT(*) FROM campaign_lists WHERE campaign_id = 202 AND list_id IS NULL AND list_name = 'm'`)
	if detached != 1 {
		t.Errorf("finished campaign not detached from the list")
	}

	// Moving into the same brand isn't OK; unknown list or brand error.
	if p, _ := s.PlanMove(101, b.ID, false); p.OK {
		t.Error("move into the same brand should not be OK")
	}
	if _, err := s.PlanMove(999, b.ID, false); !errors.Is(err, brands.ErrListNotFound) {
		t.Errorf("unknown list: %v", err)
	}
	if _, err := s.PlanMove(101, 999, false); !errors.Is(err, brands.ErrNotFound) {
		t.Errorf("unknown brand: %v", err)
	}
}

// A list with a sequence can't move: the sequence's tags, conditions and
// actions belong to the list's brand.
func TestMoveListWithSequence(t *testing.T) {
	db := forktest.NewDB(t, true)
	s, err := brands.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := s.All()
	a := all[0].ID
	b, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"})
	if err != nil {
		t.Fatal(err)
	}
	forktest.MustExec(t, db, `INSERT INTO lists (id, uuid, name, type, brand_id) VALUES (101, GEN_RANDOM_UUID(), 'L', 'public', $1)`, a)
	forktest.MustExec(t, db, `INSERT INTO sequences (id, brand_id, list_id, name) VALUES (7, $1, 101, 'Welcome')`, a)

	p, err := s.MoveList(101, b.ID, false)
	if !errors.Is(err, brands.ErrMoveBlocked) || p.OK || len(p.Sequences) != 1 || p.Sequences[0].Name != "Welcome" {
		t.Errorf("MoveList = %+v, %v; want blocked by the sequence", p, err)
	}

	forktest.MustExec(t, db, `DELETE FROM sequences`)
	if p, err := s.MoveList(101, b.ID, false); err != nil || !p.OK {
		t.Errorf("MoveList without sequences = %+v, %v", p, err)
	}
}

// A list a rule refers to (in its trigger, conditions or actions) can't
// move: the rule belongs to the list's brand.
func TestMoveListWithRule(t *testing.T) {
	db := forktest.NewDB(t, true)
	s, err := brands.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := s.All()
	a := all[0].ID
	b, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"})
	if err != nil {
		t.Fatal(err)
	}
	forktest.MustExec(t, db, `INSERT INTO lists (id, uuid, name, type, brand_id) VALUES (101, GEN_RANDOM_UUID(), 'L', 'public', $1)`, a)
	forktest.MustExec(t, db, `INSERT INTO rules (brand_id, name, trigger_type, actions, list_ids)
		VALUES ($1, 'Adds to L', 'tag_added', '[{"type": "add_to_list", "list_id": 101}]', '{101}')`, a)

	p, err := s.MoveList(101, b.ID, false)
	if !errors.Is(err, brands.ErrMoveBlocked) || p.OK || len(p.Rules) != 1 || p.Rules[0].Name != "Adds to L" {
		t.Errorf("MoveList = %+v, %v; want blocked by the rule", p, err)
	}

	forktest.MustExec(t, db, `DELETE FROM rules`)
	if p, err := s.MoveList(101, b.ID, false); err != nil || !p.OK {
		t.Errorf("MoveList without rules = %+v, %v", p, err)
	}
}

// With history, finished and cancelled campaigns move with the list (stats
// and all), and the host their e-mails were sent with is recorded, so their
// links keep working there.
func TestMoveListWithHistory(t *testing.T) {
	db := forktest.NewDB(t, true)
	s, err := brands.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := s.All()
	a := all[0]
	b, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test", FromAddresses: pq.StringArray{"Beta <hi@beta.test>"}})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) { forktest.MustExec(t, db, q, args...) }

	exec(`INSERT INTO lists (id, uuid, name, type, brand_id) VALUES (101, GEN_RANDOM_UUID(), 'Move me', 'public', $1)`, a.ID)
	exec(`INSERT INTO templates (id, name, type, subject, body) VALUES (301, 'a-only', 'campaign', '', 'x')`)
	exec(`UPDATE templates SET brand_id = $1 WHERE id = 301`, a.ID)

	// 201 draft → moves; 202 finished, 203 cancelled → move with history;
	// 204 finished with A's own template → blocks (template).
	exec(`INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger, status, template_id) VALUES
		(201, GEN_RANDOM_UUID(), 'c1', 's', 'Beta <hi@beta.test>', 'x', 'email', 'draft', NULL),
		(202, GEN_RANDOM_UUID(), 'c2', 's', 'a@a.test', 'x', 'email', 'finished', NULL),
		(203, GEN_RANDOM_UUID(), 'c3', 's', 'a@a.test', 'x', 'email', 'cancelled', NULL),
		(204, GEN_RANDOM_UUID(), 'c4', 's', 'a@a.test', 'x', 'email', 'finished', 301);
		INSERT INTO campaign_lists (campaign_id, list_id, list_name) VALUES (201, 101, 'm'), (202, 101, 'm'), (203, 101, 'm'), (204, 101, 'm');`)
	exec(`INSERT INTO campaign_brands (campaign_id, brand_id) SELECT id, $1 FROM campaigns`, a.ID)

	p, err := s.PlanMove(101, b.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if p.OK || !p.WithHistory || len(p.Staying) != 0 {
		t.Errorf("plan = %+v", p)
	}
	if got := ids(p.History); len(got) != 2 || got[202] != "" || got[203] != "" {
		t.Errorf("history = %v", got)
	}
	if got := ids(p.Blocking); len(got) != 1 || got[204] != brands.ReasonTemplate {
		t.Errorf("blocking = %v", got)
	}

	// A click on a history campaign, and one on another campaign, already
	// collected as events of brand A.
	exec(`INSERT INTO subscribers (id, uuid, email, name) VALUES (1, GEN_RANDOM_UUID(), 'one@x.test', 'One')`)
	exec(`INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref) VALUES
		($1, 1, 'link_clicked', '{"campaign_id": 202}'), ($1, 1, 'email_opened', '{"campaign_id": 999}')`, a.ID)

	exec(`DELETE FROM campaigns WHERE id = 204`)
	if p, err = s.MoveList(101, b.ID, true); err != nil || !p.OK {
		t.Fatalf("move: %+v, %v", p, err)
	}

	var inB, attached int
	_ = db.Get(&inB, `SELECT COUNT(*) FROM campaign_brands WHERE campaign_id IN (201, 202, 203) AND brand_id = $1`, b.ID)
	_ = db.Get(&attached, `SELECT COUNT(*) FROM campaign_lists WHERE list_id = 101`)
	if inB != 3 || attached != 3 {
		t.Errorf("after move: %d campaigns in the new brand, %d still on the list; want 3, 3", inB, attached)
	}

	// The history campaigns' events go with them.
	var evB, evA int
	_ = db.Get(&evB, `SELECT COUNT(*) FROM subscriber_events WHERE brand_id = $1 AND ref->>'campaign_id' = '202'`, b.ID)
	_ = db.Get(&evA, `SELECT COUNT(*) FROM subscriber_events WHERE brand_id = $1 AND ref->>'campaign_id' = '999'`, a.ID)
	if evB != 1 || evA != 1 {
		t.Errorf("events: %d moved (want 1), %d left (want 1)", evB, evA)
	}

	var hosts []string
	_ = db.Select(&hosts, `SELECT campaign_id || ' ' || host FROM legacy_campaign_hosts ORDER BY campaign_id`)
	if want := []string{"202 " + a.Host, "203 " + a.Host}; len(hosts) != 2 || hosts[0] != want[0] || hosts[1] != want[1] {
		t.Errorf("legacy hosts = %v, want %v", hosts, want)
	}
}
