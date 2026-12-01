package sequences_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/goyesql/v2"
	goyesqlx "github.com/knadh/goyesql/v2/sqlx"
	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/internal/conditions"
	"github.com/knadh/listmonk/internal/forktest"
	"github.com/knadh/listmonk/internal/sequences"
	"github.com/lib/pq"
)

// lookup combines the condition lookups with the store's ListOptin.
type lookup struct {
	*conditions.DB
	*sequences.Store
}

// fromOK allows "a@a.test" in brand A only.
func fromOK(a int) sequences.FromCheck {
	return func(brandID int, from string) bool { return brandID == a && from == "a@a.test" }
}

type fx struct {
	db   *sqlx.DB
	st   *sequences.Store
	lk   lookup
	a, b int
}

// fixture: brand A with lists 101 (single opt-in) and 102 (double), tag 1;
// brand B with list 201 and tag 2; subscribers 1-3.
func fixture(t *testing.T) fx {
	t.Helper()
	db := forktest.NewDB(t, true)
	bs, err := brands.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := bs.All()
	a := all[0].ID
	b, err := bs.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"})
	if err != nil {
		t.Fatal(err)
	}
	forktest.MustExec(t, db, `INSERT INTO lists (id, uuid, name, type, optin, brand_id) VALUES
		(101, GEN_RANDOM_UUID(), 'A1', 'public', 'single', $1), (102, GEN_RANDOM_UUID(), 'A2', 'public', 'double', $1),
		(201, GEN_RANDOM_UUID(), 'B1', 'public', 'single', $2)`, a, b.ID)
	forktest.MustExec(t, db, `INSERT INTO tags (id, brand_id, name, slug) VALUES (1, $1, 'T', 't'), (2, $2, 'T', 't')`, a, b.ID)
	forktest.MustExec(t, db, `INSERT INTO templates (name, type, subject, body, is_default) VALUES ('Default', 'campaign', '', '{{ template "content" . }}', TRUE)`)
	forktest.MustExec(t, db, `INSERT INTO subscribers (id, uuid, email, name, status) VALUES
		(1, GEN_RANDOM_UUID(), 'one@x.test', 'One', 'enabled'), (2, GEN_RANDOM_UUID(), 'two@x.test', 'Two', 'enabled'),
		(3, GEN_RANDOM_UUID(), 'three@x.test', 'Three', 'enabled')`)

	st, err := sequences.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	return fx{db: db, st: st, lk: lookup{conditions.NewDB(db), st}, a: a, b: b.ID}
}

func (f fx) create(t *testing.T, q sequences.Sequence) sequences.Sequence {
	t.Helper()
	if q.BrandID == 0 {
		q.BrandID = f.a
	}
	out, err := f.st.Create(q, f.lk)
	if err != nil {
		t.Fatalf("Create(%+v): %v", q, err)
	}
	return out
}

func (f fx) addStep(t *testing.T, seqID int, subject string, pos int) sequences.Step {
	t.Helper()
	st, err := f.st.AddStep(seqID, sequences.NewStep{Step: sequences.Step{Position: pos, DelayValue: 1}, Subject: subject, FromEmail: "a@a.test"}, f.lk)
	if err != nil {
		t.Fatalf("AddStep(%s): %v", subject, err)
	}
	return st
}

func subjects(t *testing.T, f fx, id int) []string {
	t.Helper()
	seq, err := f.st.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i, st := range seq.Steps {
		if st.Position != i+1 {
			t.Errorf("step %d has position %d", i+1, st.Position)
		}
		out = append(out, st.Subject)
	}
	return out
}

func fieldOf(err error) string {
	var fe *sequences.FieldError
	if errors.As(err, &fe) {
		return fe.Field
	}
	return ""
}

func TestCreateValidate(t *testing.T) {
	f := fixture(t)

	seq := f.create(t, sequences.Sequence{Name: " Welcome ", ListID: 101})
	if seq.Name != "Welcome" || seq.Status != sequences.StatusDraft || seq.Trigger != sequences.TriggerOnSubscribe ||
		seq.Timezone != "UTC" || seq.OnResubscribe != "ignore" || seq.ListName != "A1" || string(seq.Goal) != "null" {
		t.Errorf("created %+v", seq)
	}

	full := f.create(t, sequences.Sequence{Name: "Full", ListID: 102, Trigger: sequences.TriggerTagAdded, TriggerTagID: 1,
		EntryConditions: json.RawMessage(`{"all": []}`), ExitConditions: json.RawMessage(`{"type": "has_tag", "tag_id": 1}`),
		Goal: json.RawMessage(`{"type": "clicked"}`), SendWindowStart: "09:00", SendWindowEnd: "17:30", Timezone: "Europe/London"})
	if full.SendWindowStart != "09:00" || full.SendWindowEnd != "17:30" || full.TriggerTagID != 1 || string(full.EntryConditions) != `{"all": []}` {
		t.Errorf("created %+v", full)
	}

	for _, c := range []struct {
		q     sequences.Sequence
		field string
	}{
		{sequences.Sequence{Name: "", ListID: 101}, "name"},
		{sequences.Sequence{Name: "x", ListID: 201}, "list_id"},
		{sequences.Sequence{Name: "x", ListID: 999}, "list_id"},
		{sequences.Sequence{Name: "x", ListID: 101, Trigger: "on_confirm"}, "trigger"},
		{sequences.Sequence{Name: "x", ListID: 101, Trigger: "on_click"}, "trigger"},
		{sequences.Sequence{Name: "x", ListID: 101, Trigger: "tag_added"}, "trigger_tag_id"},
		{sequences.Sequence{Name: "x", ListID: 101, Trigger: "tag_added", TriggerTagID: 2}, "trigger_tag_id"},
		{sequences.Sequence{Name: "x", ListID: 101, OnResubscribe: "maybe"}, "on_resubscribe"},
		{sequences.Sequence{Name: "x", ListID: 101, EntryConditions: json.RawMessage(`{"type": "has_tag", "tag_id": 2}`)}, "entry_conditions"},
		{sequences.Sequence{Name: "x", ListID: 101, ExitConditions: json.RawMessage(`{"all": []}`)}, "exit_conditions"},
		{sequences.Sequence{Name: "x", ListID: 101, Goal: json.RawMessage(`{"not": {"any": []}}`)}, "goal"},
		{sequences.Sequence{Name: "x", ListID: 101, Goal: json.RawMessage(`{"all": [{"type": "clicked"}, {"any": []}]}`)}, "goal"},
		{sequences.Sequence{Name: "x", ListID: 101, Timezone: "Mars/Olympus"}, "timezone"},
		{sequences.Sequence{Name: "x", ListID: 101, SendWindowStart: "09:00"}, "send_window_start"},
		{sequences.Sequence{Name: "x", ListID: 101, SendWindowStart: "9:00", SendWindowEnd: "17:00"}, "send_window_start"},
		{sequences.Sequence{Name: "x", ListID: 101, SendWindowStart: "09:00", SendWindowEnd: "09:00"}, "send_window_end"},
	} {
		c.q.BrandID = f.a
		if _, err := f.st.Create(c.q, f.lk); fieldOf(err) != c.field {
			t.Errorf("Create(%+v) = %v, want a %s error", c.q, err, c.field)
		}
	}

	// A tag trigger is cleared for other triggers.
	q := f.create(t, sequences.Sequence{Name: "y", ListID: 101, TriggerTagID: 1})
	if q.TriggerTagID != 0 {
		t.Errorf("trigger tag kept: %d", q.TriggerTagID)
	}
}

func TestStepsAndCampaigns(t *testing.T) {
	f := fixture(t)
	seq := f.create(t, sequences.Sequence{Name: "Welcome", ListID: 101})

	s1 := f.addStep(t, seq.ID, "One", 0)
	f.addStep(t, seq.ID, "Three", 0)
	f.addStep(t, seq.ID, "Two", 2)
	if got := subjects(t, f, seq.ID); !reflect.DeepEqual(got, []string{"One", "Two", "Three"}) {
		t.Errorf("steps %v", got)
	}

	// The backing campaign: a draft of type sequence on the list, pinned to
	// the brand, with the default template and the step's subject.
	var c struct {
		Type   string `db:"type"`
		Status string `db:"status"`
		Name   string `db:"name"`
		List   int    `db:"list_id"`
		Brand  int    `db:"brand_id"`
		Tpl    *int   `db:"template_id"`
	}
	if err := f.db.Get(&c, `SELECT c.type, c.status, c.name, cl.list_id, cb.brand_id, c.template_id FROM campaigns c
		JOIN campaign_lists cl ON cl.campaign_id = c.id JOIN campaign_brands cb ON cb.campaign_id = c.id WHERE c.id = $1`, s1.CampaignID); err != nil {
		t.Fatal(err)
	}
	if c.Type != "sequence" || c.Status != "draft" || c.Name != "Welcome: One" || c.List != 101 || c.Brand != f.a || c.Tpl == nil {
		t.Errorf("campaign %+v", c)
	}

	// Validation: another brand's tag in an action, bad units, too long.
	for _, st := range []sequences.NewStep{
		{Subject: ""},
		{Subject: "x", Step: sequences.Step{DelayUnit: "weeks"}},
		{Subject: "x", Step: sequences.Step{DelayValue: -1}},
		{Subject: "x", Step: sequences.Step{OnSendActions: json.RawMessage(`[{"type": "add_tag", "tag_id": 2}]`)}},
		{Subject: "x", Step: sequences.Step{SendConditions: json.RawMessage(`{"type": "on_list", "list_id": 201}`)}},
		{Subject: "x", Step: sequences.Step{Status: "archived"}},
	} {
		if _, err := f.st.AddStep(seq.ID, st, f.lk); fieldOf(err) == "" {
			t.Errorf("AddStep(%+v) = %v, want a field error", st, err)
		}
	}

	// Update a step.
	up, err := f.st.UpdateStep(seq.ID, s1.ID, sequences.Step{DelayValue: 3, DelayUnit: "hours", Status: "paused",
		OnSendActions: json.RawMessage(`[{"type": "add_tag", "tag_id": 1}]`)}, f.lk)
	if err != nil || up.DelayValue != 3 || up.DelayUnit != "hours" || up.Status != "paused" || !strings.Contains(string(up.OnSendActions), "add_tag") {
		t.Errorf("UpdateStep = %+v, %v", up, err)
	}

	// Moving the sequence to another list moves its campaigns.
	seq.ListID = 102
	if _, err := f.st.Update(seq.ID, seq, f.lk); err != nil {
		t.Fatal(err)
	}
	var lists []int
	if err := f.db.Select(&lists, `SELECT DISTINCT list_id FROM campaign_lists WHERE campaign_id IN
		(SELECT campaign_id FROM sequence_steps WHERE sequence_id = $1)`, seq.ID); err != nil || !reflect.DeepEqual(lists, []int{102}) {
		t.Errorf("campaign lists %v, %v", lists, err)
	}

	// Another brand's list isn't allowed.
	seq.ListID = 201
	if _, err := f.st.Update(seq.ID, seq, f.lk); fieldOf(err) != "list_id" {
		t.Errorf("Update to another brand's list: %v", err)
	}
}

func enroll(t *testing.T, f fx, seqID, sub, lastPos int, status string) {
	t.Helper()
	forktest.MustExec(t, f.db, `INSERT INTO sequence_enrollments (sequence_id, subscriber_id, status, last_position_sent)
		VALUES ($1, $2, $3, $4)`, seqID, sub, status, lastPos)
}

func lastPos(t *testing.T, f fx, sub int) int {
	t.Helper()
	var p int
	if err := f.db.Get(&p, `SELECT last_position_sent FROM sequence_enrollments WHERE subscriber_id = $1`, sub); err != nil {
		t.Fatal(err)
	}
	return p
}

// Reordering, inserting and deleting steps keep current enrollments on the
// step they last received.
func TestEnrollmentsKeepTheirPlace(t *testing.T) {
	f := fixture(t)
	seq := f.create(t, sequences.Sequence{Name: "S", ListID: 101})
	a := f.addStep(t, seq.ID, "A", 0)
	b := f.addStep(t, seq.ID, "B", 0)
	c := f.addStep(t, seq.ID, "C", 0)
	enroll(t, f, seq.ID, 1, 2, "active")    // received B
	enroll(t, f, seq.ID, 2, 0, "active")    // nothing yet
	enroll(t, f, seq.ID, 3, 1, "completed") // not current: untouched

	if err := f.st.Reorder(seq.ID, []int{c.ID, b.ID, a.ID}); err != nil {
		t.Fatal(err)
	}
	if got := subjects(t, f, seq.ID); !reflect.DeepEqual(got, []string{"C", "B", "A"}) {
		t.Errorf("order %v", got)
	}
	if p := lastPos(t, f, 1); p != 2 {
		t.Errorf("after reorder: subscriber 1 at %d, want 2 (still B)", p)
	}

	// Insert before B: subscriber 1 stays after B (now 3), so it gets the
	// new step only if it's after B.
	f.addStep(t, seq.ID, "New", 1)
	if p := lastPos(t, f, 1); p != 3 {
		t.Errorf("after insert: subscriber 1 at %d, want 3 (B)", p)
	}
	if p := lastPos(t, f, 2); p != 0 {
		t.Errorf("subscriber 2 at %d, want 0", p)
	}
	if p := lastPos(t, f, 3); p != 1 {
		t.Errorf("completed enrollment moved to %d", p)
	}

	// Delete B (no sends): subscriber 1 now points at the step before it.
	if archived, err := f.st.DeleteStep(seq.ID, b.ID); err != nil || archived {
		t.Fatalf("DeleteStep = %v, %v", archived, err)
	}
	if got := subjects(t, f, seq.ID); !reflect.DeepEqual(got, []string{"New", "C", "A"}) {
		t.Errorf("order %v", got)
	}
	if p := lastPos(t, f, 1); p != 2 {
		t.Errorf("after delete: subscriber 1 at %d, want 2 (C)", p)
	}
	var n int
	if err := f.db.Get(&n, `SELECT COUNT(*) FROM campaigns WHERE id = $1`, b.CampaignID); err != nil || n != 0 {
		t.Errorf("deleted step's campaign remains: %d, %v", n, err)
	}

	// A step with sends is archived, not deleted.
	var enrID int
	_ = f.db.Get(&enrID, `SELECT id FROM sequence_enrollments WHERE subscriber_id = 1`)
	forktest.MustExec(t, f.db, `INSERT INTO sequence_sends (enrollment_id, step_id, subscriber_id, campaign_id, status)
		VALUES ($1, $2, 1, $3, 'sent')`, enrID, a.ID, a.CampaignID)
	if archived, err := f.st.DeleteStep(seq.ID, a.ID); err != nil || !archived {
		t.Errorf("DeleteStep with sends = %v, %v; want archived", archived, err)
	}
	if _, err := f.st.UpdateStep(seq.ID, a.ID, sequences.Step{Status: "active"}, f.lk); !errors.Is(err, sequences.ErrStatus) {
		t.Errorf("updating an archived step: %v", err)
	}

	// Reorder must list every step once.
	for _, ids := range [][]int{{c.ID}, {c.ID, c.ID, a.ID}, {c.ID, a.ID, 99999}} {
		if err := f.st.Reorder(seq.ID, ids); fieldOf(err) != "steps" {
			t.Errorf("Reorder(%v) = %v", ids, err)
		}
	}
}

func TestStatusAndActivation(t *testing.T) {
	f := fixture(t)
	seq := f.create(t, sequences.Sequence{Name: "S", ListID: 101})
	from := fromOK(f.a)

	// Nothing to send yet.
	p, err := f.st.SetStatus(seq.ID, sequences.StatusActive, f.lk, from)
	if !errors.Is(err, sequences.ErrNotReady) || len(p) != 1 || p[0].Field != "steps" {
		t.Fatalf("activate empty = %+v, %v", p, err)
	}

	st := f.addStep(t, seq.ID, "Hello", 0)
	p, _ = f.st.SetStatus(seq.ID, sequences.StatusActive, f.lk, from)
	if fields := problemFields(p); !reflect.DeepEqual(fields, []string{"body"}) {
		t.Errorf("problems %v, want body", fields)
	}

	forktest.MustExec(t, f.db, `UPDATE campaigns SET body = '<p>Hi</p>', from_email = 'b@b.test' WHERE id = $1`, st.CampaignID)
	p, _ = f.st.SetStatus(seq.ID, sequences.StatusActive, f.lk, from)
	if fields := problemFields(p); !reflect.DeepEqual(fields, []string{"from_email"}) {
		t.Errorf("problems %v, want from_email", fields)
	}

	// A tag used by an action was deleted since: reported, not an error.
	forktest.MustExec(t, f.db, `UPDATE campaigns SET from_email = 'a@a.test' WHERE id = $1`, st.CampaignID)
	forktest.MustExec(t, f.db, `INSERT INTO tags (id, brand_id, name, slug) VALUES (9, $1, 'Gone', 'gone')`, f.a)
	if _, err := f.st.UpdateStep(seq.ID, st.ID, sequences.Step{OnSendActions: json.RawMessage(`[{"type": "add_tag", "tag_id": 9}]`)}, f.lk); err != nil {
		t.Fatal(err)
	}
	forktest.MustExec(t, f.db, `DELETE FROM tags WHERE id = 9`)
	p, _ = f.st.SetStatus(seq.ID, sequences.StatusActive, f.lk, from)
	if fields := problemFields(p); !reflect.DeepEqual(fields, []string{"on_send_actions"}) || p[0].StepID != st.ID {
		t.Errorf("problems %+v, want on_send_actions on the step", p)
	}
	if _, err := f.st.UpdateStep(seq.ID, st.ID, sequences.Step{}, f.lk); err != nil {
		t.Fatal(err)
	}

	if p, err := f.st.SetStatus(seq.ID, sequences.StatusActive, f.lk, from); err != nil || len(p) != 0 {
		t.Fatalf("activate = %+v, %v", p, err)
	}
	got, _ := f.st.Get(seq.ID)
	if got.Status != "active" || got.ActivatedAt == nil {
		t.Errorf("after activation %+v", got)
	}

	// Pause, resume, archive, restore.
	for _, c := range []struct {
		to, want string
		err      error
	}{
		{"draft", "active", sequences.ErrStatus},
		{"paused", "paused", nil},
		{"active", "active", nil},
		{"archived", "archived", nil},
		{"active", "archived", sequences.ErrStatus},
		{"paused", "paused", nil}, // restored as paused: it was active before
	} {
		_, err := f.st.SetStatus(seq.ID, c.to, f.lk, from)
		if !errors.Is(err, c.err) {
			t.Errorf("SetStatus(%s) = %v, want %v", c.to, err, c.err)
		}
		got, _ := f.st.Get(seq.ID)
		if got.Status != c.want {
			t.Errorf("after SetStatus(%s): %s, want %s", c.to, got.Status, c.want)
		}
		if (got.Status == "paused") != (got.PausedAt != nil) {
			t.Errorf("status %s with paused_at %v", got.Status, got.PausedAt)
		}
	}

	// Archiving stops current enrollments.
	enroll(t, f, seq.ID, 1, 0, "active")
	enroll(t, f, seq.ID, 2, 1, "completed")
	if _, err := f.st.SetStatus(seq.ID, "archived", f.lk, from); err != nil {
		t.Fatal(err)
	}
	var stopped []string
	_ = f.db.Select(&stopped, `SELECT status || ':' || COALESCE(stopped_reason::TEXT, '') FROM sequence_enrollments ORDER BY subscriber_id`)
	if !reflect.DeepEqual(stopped, []string{"stopped:sequence_archived", "completed:"}) {
		t.Errorf("enrollments %v", stopped)
	}

	// An archived sequence can't be edited.
	if _, err := f.st.Update(seq.ID, got, f.lk); !errors.Is(err, sequences.ErrStatus) {
		t.Errorf("Update archived: %v", err)
	}
	if _, err := f.st.AddStep(seq.ID, sequences.NewStep{Subject: "x"}, f.lk); !errors.Is(err, sequences.ErrStatus) {
		t.Errorf("AddStep archived: %v", err)
	}

	// A never-activated archived sequence comes back as a draft.
	d := f.create(t, sequences.Sequence{Name: "D", ListID: 101})
	_, _ = f.st.SetStatus(d.ID, "archived", f.lk, from)
	_, _ = f.st.SetStatus(d.ID, "paused", f.lk, from)
	if got, _ := f.st.Get(d.ID); got.Status != "draft" {
		t.Errorf("restored never-active sequence is %s", got.Status)
	}
}

func problemFields(p []sequences.Problem) []string {
	var out []string
	for _, x := range p {
		out = append(out, x.Field)
	}
	return out
}

func TestDeleteAndList(t *testing.T) {
	f := fixture(t)
	s1 := f.create(t, sequences.Sequence{Name: "B one", ListID: 101})
	s2 := f.create(t, sequences.Sequence{Name: "A two", ListID: 102})
	s3 := f.create(t, sequences.Sequence{Name: "Other brand", ListID: 201, BrandID: f.b})
	st := f.addStep(t, s1.ID, "x", 0)

	got, err := f.st.List(sequences.Filter{BrandID: f.a, AllLists: true})
	if err != nil || len(got) != 2 || got[0].ID != s2.ID || got[1].ID != s1.ID {
		t.Errorf("List(A) = %+v, %v", got, err)
	}
	got, _ = f.st.List(sequences.Filter{AllLists: false, ListIDs: []int{102, 201}})
	if len(got) != 2 || got[0].ID != s2.ID || got[1].ID != s3.ID {
		t.Errorf("List(lists 102, 201) = %+v", got)
	}
	got, _ = f.st.List(sequences.Filter{AllLists: true, Status: "active"})
	if len(got) != 0 {
		t.Errorf("List(active) = %+v", got)
	}

	// The list can't be deleted while a sequence uses it.
	if _, err := f.db.Exec(`DELETE FROM lists WHERE id = 101`); err == nil {
		t.Error("deleted a sequence's list")
	}

	// With enrollments: can't delete (archive instead), nor change list.
	enroll(t, f, s1.ID, 1, 0, "stopped")
	if err := f.st.Delete(s1.ID); !errors.Is(err, sequences.ErrHasEnrollments) {
		t.Errorf("Delete with enrollments: %v", err)
	}
	s1.ListID = 102
	if _, err := f.st.Update(s1.ID, s1, f.lk); !errors.Is(err, sequences.ErrHasEnrollments) {
		t.Errorf("list change with enrollments: %v", err)
	}

	// Without: deleted with its steps and their campaigns.
	forktest.MustExec(t, f.db, `DELETE FROM sequence_enrollments`)
	if err := f.st.Delete(s1.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = f.db.Get(&n, `SELECT COUNT(*) FROM campaigns WHERE id = $1`, st.CampaignID)
	if n != 0 {
		t.Error("step campaign not deleted")
	}
	if _, err := f.st.Get(s1.ID); !errors.Is(err, sequences.ErrNotFound) {
		t.Errorf("Get deleted: %v", err)
	}
	if err := f.st.Delete(s1.ID); !errors.Is(err, sequences.ErrNotFound) {
		t.Errorf("Delete twice: %v", err)
	}
}

// Upstream's broadcast manager (queries/campaigns.sql next-campaigns)
// never picks up a step campaign, even one set running by hand.
func TestManagerSkipsStepCampaigns(t *testing.T) {
	f := fixture(t)
	seq := f.create(t, sequences.Sequence{Name: "S", ListID: 101})
	st := f.addStep(t, seq.ID, "x", 0)
	forktest.MustExec(t, f.db, `UPDATE campaigns SET status = 'running' WHERE id = $1`, st.CampaignID)
	forktest.MustExec(t, f.db, `INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger, status)
		VALUES (900, GEN_RANDOM_UUID(), 'Broadcast', 's', 'a@a.test', 'x', 'email', 'running');
		INSERT INTO campaign_lists (campaign_id, list_id, list_name) VALUES (900, 101, 'A1')`)

	qMap, err := goyesql.ParseFile("../../queries/campaigns.sql")
	if err != nil {
		t.Fatal(err)
	}
	// The fork edits these upstream queries; they must still prepare.
	var q struct {
		NextCampaigns   *sqlx.Stmt `query:"next-campaigns"`
		DeleteCampaigns *sqlx.Stmt `query:"delete-campaigns"`
	}
	if err := goyesqlx.ScanToStruct(&q, goyesql.Queries{"next-campaigns": qMap["next-campaigns"],
		"delete-campaigns": qMap["delete-campaigns"]}, f.db); err != nil {
		t.Fatalf("preparing campaign queries: %v", err)
	}

	// The campaigns index hides step campaigns unless asked (type=all, or
	// type=sequence). query-campaigns is a template (%order%).
	query := strings.ReplaceAll(qMap["query-campaigns"].Query, "%order%", "c.id")
	for typ, want := range map[string][]int{"": {900}, "all": {st.CampaignID, 900}, "sequence": {st.CampaignID}, "regular": {900}} {
		var ids []int
		if err := f.db.Select(&ids, `SELECT id FROM (`+strings.TrimRight(strings.TrimSpace(query), ";")+`) x ORDER BY id`,
			0, pq.StringArray{}, pq.StringArray{}, "", typ, true, pq.Array([]int{}), 0, 0); err != nil {
			t.Fatalf("query-campaigns(%q): %v", typ, err)
		}
		if !reflect.DeepEqual(ids, want) {
			t.Errorf("query-campaigns(type %q) = %v, want %v", typ, ids, want)
		}
	}
	var got []int
	rows, err := q.NextCampaigns.Queryx(pq.Int64Array{}, pq.Int64Array{}, pq.Int64Array{})
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		m := map[string]any{}
		if err := rows.MapScan(m); err != nil {
			t.Fatal(err)
		}
		got = append(got, int(m["id"].(int64)))
	}
	if !reflect.DeepEqual(got, []int{900}) {
		t.Errorf("next-campaigns picked %v, want only the broadcast 900", got)
	}

	// Deleting every campaign leaves the step's.
	if _, err := q.DeleteCampaigns.Exec(pq.Array([]int{st.CampaignID, 900}), "", true, pq.Array([]int{}),
		pq.StringArray{}, pq.StringArray{}, ""); err != nil {
		t.Fatal(err)
	}
	var left []int
	_ = f.db.Select(&left, `SELECT id FROM campaigns ORDER BY id`)
	if !reflect.DeepEqual(left, []int{st.CampaignID}) {
		t.Errorf("after delete-campaigns: %v, want only the step's", left)
	}
}

// An active sequence keeps an active step; an archived one can't change.
func TestLastActiveStep(t *testing.T) {
	f := fixture(t)
	seq := f.create(t, sequences.Sequence{Name: "S", ListID: 101})
	a := f.addStep(t, seq.ID, "A", 0)
	b := f.addStep(t, seq.ID, "B", 0)
	forktest.MustExec(t, f.db, `UPDATE campaigns SET body = 'x', from_email = 'a@a.test'`)
	if _, err := f.st.SetStatus(seq.ID, "active", f.lk, fromOK(f.a)); err != nil {
		t.Fatal(err)
	}

	if _, err := f.st.UpdateStep(seq.ID, a.ID, sequences.Step{Status: "paused"}, f.lk); err != nil {
		t.Fatalf("pausing one of two active steps: %v", err)
	}
	if _, err := f.st.UpdateStep(seq.ID, b.ID, sequences.Step{Status: "paused"}, f.lk); !errors.Is(err, sequences.ErrLastActiveStep) {
		t.Errorf("pausing the last active step: %v", err)
	}
	if _, err := f.st.DeleteStep(seq.ID, b.ID); !errors.Is(err, sequences.ErrLastActiveStep) {
		t.Errorf("deleting the last active step: %v", err)
	}
	if _, err := f.st.DeleteStep(seq.ID, a.ID); err != nil {
		t.Errorf("deleting a paused step: %v", err)
	}

	// Paused, the sequence can lose its last step.
	if _, err := f.st.SetStatus(seq.ID, "paused", f.lk, fromOK(f.a)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.UpdateStep(seq.ID, b.ID, sequences.Step{Status: "paused"}, f.lk); err != nil {
		t.Errorf("pausing a step of a paused sequence: %v", err)
	}
	if _, err := f.st.SetStatus(seq.ID, "archived", f.lk, fromOK(f.a)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.DeleteStep(seq.ID, b.ID); !errors.Is(err, sequences.ErrStatus) {
		t.Errorf("deleting a step of an archived sequence: %v", err)
	}
}
