package automation_test

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/knadh/listmonk/internal/automation"
	"github.com/knadh/listmonk/internal/conditions"
	"github.com/knadh/listmonk/internal/forktest"
	"github.com/knadh/listmonk/internal/rules"
	"github.com/knadh/listmonk/internal/sequences"
)

type ruleLookup struct {
	*conditions.DB
	*rules.Store
}

// fakeAlerts records raised alerts.
type fakeAlerts struct {
	mu    sync.Mutex
	kinds []string
}

func (f *fakeAlerts) Result(error) {}
func (f *fakeAlerts) Raise(_ context.Context, kind, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kinds = append(f.kinds, kind)
	return nil
}

type rfx struct {
	*sfx
	rules  *rules.Store
	rlk    ruleLookup
	eng    *automation.RuleEngine
	alerts *fakeAlerts
}

// ruleFixture is seqFixture with a rule engine (hourly cap 6), started at
// the end of the event log. Subscribers 1-3 are on list 101 (brand A),
// subscriber 3 also on 201 (brand B).
func ruleFixture(t *testing.T) *rfx {
	t.Helper()
	f := seqFixture(t)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id, status) VALUES
		(1, 101, 'confirmed'), (2, 101, 'confirmed'), (3, 101, 'confirmed'), (3, 201, 'confirmed')`)
	st := rules.NewStore(f.db)
	r := &rfx{sfx: f, rules: st, rlk: ruleLookup{conditions.NewDB(f.db), st}, alerts: &fakeAlerts{}}
	r.eng = automation.NewRuleEngine(f.db, automation.NewActor(f.db, f.tags), 100, 6, log.New(io.Discard, "", 0))
	r.eng.Alerts = r.alerts
	if err := r.eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return r
}

// runRules runs the engine until it has read every event (see
// runEnroller).
func (f *rfx) runRules(t *testing.T) {
	t.Helper()
	for range 500 {
		if _, err := f.eng.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := f.db.Get(&left, `SELECT COUNT(*) FROM subscriber_events e, fork_cursors c
			WHERE c.name = 'rules' AND (e.xid, e.id) > (c.last_xid, c.last_id)`); err != nil {
			t.Fatal(err)
		}
		if left == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the rule engine didn't catch up")
}

func (f *rfx) newRule(t *testing.T, r rules.Rule) rules.Rule {
	t.Helper()
	if r.BrandID == 0 {
		r.BrandID = f.a
	}
	if r.Name == "" {
		r.Name = "R"
	}
	r.Enabled = true
	out, err := f.rules.Create(r, f.rlk)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func acts(s string) json.RawMessage { return json.RawMessage(s) }

func (f *rfx) tag(t *testing.T, brand, sub, tag int) {
	t.Helper()
	if _, err := f.tags.Add(brand, []int{sub}, []int{tag}, "manual", ""); err != nil {
		t.Fatal(err)
	}
}

func (f *rfx) untag(t *testing.T, brand, sub, tag int) {
	t.Helper()
	if _, err := f.tags.Remove(brand, []int{sub}, []int{tag}, "manual", ""); err != nil {
		t.Fatal(err)
	}
}

// hasTag returns the tag's source and ref on the subscriber ("" if not
// tagged).
func (f *rfx) hasTag(t *testing.T, sub, tag int) string {
	t.Helper()
	var src []string
	if err := f.db.Select(&src, `SELECT source::TEXT || ' ' || COALESCE(source_ref, '') FROM subscriber_tags
		WHERE subscriber_id = $1 AND tag_id = $2`, sub, tag); err != nil {
		t.Fatal(err)
	}
	if len(src) == 0 {
		return ""
	}
	return src[0]
}

type run struct {
	Sub     int    `db:"subscriber_id"`
	Status  string `db:"status"`
	Actions int    `db:"actions"`
	Error   string `db:"error"`
}

func (f *rfx) runs(t *testing.T, ruleID int) []run {
	t.Helper()
	var out []run
	if err := f.db.Select(&out, `SELECT subscriber_id, status::TEXT AS status, actions, COALESCE(error, '') AS error
		FROM rule_runs WHERE rule_id = $1 ORDER BY id`, ruleID); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRuleFires(t *testing.T) {
	f := ruleFixture(t)
	seq := f.newSeq(t, sequences.Sequence{ListID: 101, Trigger: "manual"}, 60)
	r := f.newRule(t, rules.Rule{TriggerType: rules.EvTagAdded, TriggerTagID: 1, MaxRuns: 1,
		Actions: acts(`[{"type": "add_tag", "tag_id": 2}, {"type": "enroll_in_sequence", "sequence_id": ` + itoa(seq.ID) + `}]`)})
	// Brand B's rule on any tag never sees brand A's events.
	rb := f.newRule(t, rules.Rule{BrandID: f.b, TriggerType: rules.EvTagAdded, Actions: acts(`[{"type": "add_tag", "tag_id": 3}]`)})

	f.tag(t, f.a, 1, 1)
	f.tag(t, f.a, 2, 2) // Another tag: no run.
	f.runRules(t)

	if got := f.hasTag(t, 1, 2); got != "rule rule:"+itoa(r.ID) {
		t.Fatalf("tag 2 on subscriber 1: %q", got)
	}
	var via string
	if err := f.db.Get(&via, `SELECT enrolled_via::TEXT || ' ' || source_ref FROM sequence_enrollments
		WHERE sequence_id = $1 AND subscriber_id = 1`, seq.ID); err != nil {
		t.Fatalf("not enrolled: %v", err)
	}
	if via != "rule rule:"+itoa(r.ID) {
		t.Fatalf("enrolled via %q", via)
	}
	if got := f.runs(t, r.ID); !reflect.DeepEqual(got, []run{{Sub: 1, Status: "done", Actions: 2}}) {
		t.Fatalf("runs: %+v", got)
	}
	if got := f.runs(t, rb.ID); len(got) != 0 {
		t.Fatalf("brand B's rule ran on brand A's events: %+v", got)
	}
	if f.hasTag(t, 3, 3) != "" {
		t.Fatal("brand B's rule tagged")
	}

	// Read again: nothing runs twice.
	f.runRules(t)
	if got := f.runs(t, r.ID); len(got) != 1 {
		t.Fatalf("runs after a second pass: %+v", got)
	}
}

func TestRuleLimits(t *testing.T) {
	f := ruleFixture(t)
	once := f.newRule(t, rules.Rule{Name: "once", TriggerType: rules.EvTagAdded, TriggerTagID: 1, MaxRuns: 1,
		Actions: acts(`[{"type": "remove_tag", "tag_id": 2}]`)})

	// Two tag_added events for subscriber 1: the rule runs once.
	f.tag(t, f.a, 1, 1)
	f.runRules(t)
	f.untag(t, f.a, 1, 1)
	f.tag(t, f.a, 1, 1)
	f.runRules(t)
	if got := f.runs(t, once.ID); len(got) != 1 {
		t.Fatalf("max runs 1: %+v", got)
	}

	// No run limit, two actions per run, hourly cap 6 (including the one
	// action above): runs 2 and 3 fit (5 actions), the next is capped.
	f.newRule(t, rules.Rule{Name: "many", TriggerType: rules.EvTagAdded, TriggerTagID: 2, MaxRuns: 0,
		Actions: acts(`[{"type": "remove_tag", "tag_id": 1}, {"type": "add_tag", "tag_id": 1}]`)})
	// More events past the cap record one capped run, not one each.
	for range 5 {
		f.tag(t, f.a, 1, 2)
		f.untag(t, f.a, 1, 2)
	}
	f.runRules(t)
	var got []run
	if err := f.db.Select(&got, `SELECT r.subscriber_id, r.status::TEXT AS status, r.actions, '' AS error
		FROM rule_runs r JOIN rules ON rules.id = r.rule_id WHERE rules.name = 'many' ORDER BY r.id`); err != nil {
		t.Fatal(err)
	}
	want := []run{{1, "done", 2, ""}, {1, "done", 2, ""}, {1, "capped", 0, ""}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("capped runs: %+v", got)
	}
	if !reflectContains(f.alerts.kinds, automation.AlertRuleCap) {
		t.Fatalf("no cap alert: %v", f.alerts.kinds)
	}
	// The cap is per subscriber: subscriber 2 isn't held back.
	f.tag(t, f.a, 2, 2)
	f.runRules(t)
	var n int
	_ = f.db.Get(&n, `SELECT COUNT(*) FROM rule_runs r JOIN rules ON rules.id = r.rule_id
		WHERE rules.name = 'many' AND r.subscriber_id = 2 AND r.status = 'done'`)
	if n != 1 {
		t.Fatalf("subscriber 2's runs: %d", n)
	}
}

func reflectContains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func TestRuleConditionsAndFailures(t *testing.T) {
	f := ruleFixture(t)
	draft, err := f.seqs.Create(sequences.Sequence{BrandID: f.a, Name: "Draft", ListID: 101, Trigger: "manual"}, f.lk)
	if err != nil {
		t.Fatal(err)
	}
	cond := f.newRule(t, rules.Rule{Name: "cond", TriggerType: rules.EvTagAdded, TriggerTagID: 1,
		Conditions: json.RawMessage(`{"type": "has_tag", "tag_id": 2}`),
		Actions:    acts(`[{"type": "add_to_list", "list_id": 102}]`)})
	fail := f.newRule(t, rules.Rule{Name: "fail", TriggerType: rules.EvTagAdded, TriggerTagID: 1, MaxRuns: 1,
		Actions: acts(`[{"type": "enroll_in_sequence", "sequence_id": ` + itoa(draft.ID) + `}, {"type": "add_tag", "tag_id": 2}]`)})

	// Subscriber 1 has no tag 2 when tagged 1: the condition rule skips
	// (and isn't recorded), the failing rule fails its first action and
	// still runs its second.
	f.tag(t, f.a, 1, 1)
	f.runRules(t)
	if got := f.runs(t, cond.ID); len(got) != 0 {
		t.Fatalf("condition not met but ran: %+v", got)
	}
	got := f.runs(t, fail.ID)
	if len(got) != 1 || got[0].Status != "failed" || !strings.Contains(got[0].Error, "enroll_in_sequence") {
		t.Fatalf("failed run: %+v", got)
	}
	if f.hasTag(t, 1, 2) == "" {
		t.Fatal("the second action didn't run")
	}

	// A failed run doesn't use up the subscriber's runs: the next event
	// runs it again (and fails again: the sequence is still a draft).
	f.untag(t, f.a, 1, 1)
	f.tag(t, f.a, 1, 1)
	f.runRules(t)
	if got := f.runs(t, fail.ID); len(got) != 2 {
		t.Fatalf("runs after a failure: %+v", got)
	}

	// An enrollment that doesn't happen (not on the sequence's list) is a
	// failure, not a silent success; so is an action on a deleted list.
	seq := f.newSeq(t, sequences.Sequence{ListID: 102, Trigger: "manual"}, 60)
	forktest.MustExec(t, f.db, `INSERT INTO lists (id, uuid, name, type, optin, brand_id) VALUES (103, GEN_RANDOM_UUID(), 'A3', 'public', 'single', $1)`, f.a)
	noop := f.newRule(t, rules.Rule{Name: "noop", TriggerType: rules.EvTagAdded, TriggerTagID: 2,
		Actions: acts(`[{"type": "enroll_in_sequence", "sequence_id": ` + itoa(seq.ID) + `}, {"type": "add_to_list", "list_id": 103}]`)})
	forktest.MustExec(t, f.db, `DELETE FROM lists WHERE id = 103`)
	f.tag(t, f.a, 3, 2)
	f.runRules(t)
	got = f.runs(t, noop.ID)
	if len(got) != 1 || got[0].Status != "failed" || !strings.Contains(got[0].Error, "can't be enrolled") || !strings.Contains(got[0].Error, "no such list") {
		t.Fatalf("no-op actions: %+v", got)
	}

	// Only "can't be enrolled" (already in the sequence): noted, but done,
	// so the run limit holds.
	once := f.newRule(t, rules.Rule{Name: "once", TriggerType: rules.EvTagRemoved, TriggerTagID: 2, MaxRuns: 1,
		Actions: acts(`[{"type": "enroll_in_sequence", "sequence_id": ` + itoa(seq.ID) + `}]`)})
	f.untag(t, f.a, 3, 2)
	f.tag(t, f.a, 3, 2)
	f.untag(t, f.a, 3, 2)
	f.runRules(t)
	got = f.runs(t, once.ID)
	if len(got) != 1 || got[0].Status != "done" || !strings.Contains(got[0].Error, "can't be enrolled") {
		t.Fatalf("can't-enroll run: %+v", got)
	}

	// Subscriber 2 has tag 2: the condition rule adds them to 102 (a new
	// unconfirmed subscription).
	f.tag(t, f.a, 2, 2)
	f.tag(t, f.a, 2, 1)
	f.runRules(t)
	var status string
	if err := f.db.Get(&status, `SELECT status::TEXT FROM subscriber_lists WHERE subscriber_id = 2 AND list_id = 102`); err != nil || status != "unconfirmed" {
		t.Fatalf("add_to_list: %q %v", status, err)
	}
}

func TestRuleChainAndEnabling(t *testing.T) {
	f := ruleFixture(t)
	// Events before a rule is enabled never fire it.
	f.tag(t, f.a, 1, 1)
	f.runRules(t)
	r1 := f.newRule(t, rules.Rule{Name: "r1", TriggerType: rules.EvTagAdded, TriggerTagID: 1, Actions: acts(`[{"type": "add_tag", "tag_id": 2}]`)})
	r2 := f.newRule(t, rules.Rule{Name: "r2", TriggerType: rules.EvTagAdded, TriggerTagID: 2, Actions: acts(`[{"type": "add_to_list", "list_id": 102}]`)})
	f.runRules(t)
	if len(f.runs(t, r1.ID)) != 0 {
		t.Fatal("fired on an event from before it was enabled")
	}

	// A chain: r1's tag fires r2 on a later batch.
	f.tag(t, f.a, 2, 1)
	f.runRules(t)
	f.runRules(t)
	if len(f.runs(t, r1.ID)) != 1 || len(f.runs(t, r2.ID)) != 1 {
		t.Fatalf("chain: r1 %+v, r2 %+v", f.runs(t, r1.ID), f.runs(t, r2.ID))
	}

	// Disabled, then enabled again: events in between don't fire it.
	if _, err := f.rules.SetEnabled(r1.ID, false); err != nil {
		t.Fatal(err)
	}
	f.tag(t, f.a, 3, 1)
	time.Sleep(10 * time.Millisecond)
	if _, err := f.rules.SetEnabled(r1.ID, true); err != nil {
		t.Fatal(err)
	}
	f.runRules(t)
	if len(f.runs(t, r1.ID)) != 1 {
		t.Fatalf("fired on an event from while it was disabled: %+v", f.runs(t, r1.ID))
	}
}

func TestRuleExplain(t *testing.T) {
	f := ruleFixture(t)
	r := f.newRule(t, rules.Rule{TriggerType: rules.EvTagAdded, TriggerTagID: 1, MaxRuns: 1,
		Conditions: json.RawMessage(`{"all": [{"type": "has_tag", "tag_id": 1}, {"type": "has_tag", "tag_id": 2}]}`),
		Actions:    acts(`[{"type": "add_to_list", "list_id": 102}]`)})
	m := conditions.NewDB(f.db)

	// Unknown, and another brand's subscriber: not found alike.
	for _, email := range []string{"nobody@x.test", "four@x.test"} {
		ex, err := f.rules.Explain(r, email, 6, nil, m)
		if err != nil || ex.Found {
			t.Fatalf("%s: %+v %v", email, ex, err)
		}
	}

	f.tag(t, f.a, 1, 1)
	ex, err := f.rules.Explain(r, "ONE@x.test", 6, nil, m)
	if err != nil {
		t.Fatal(err)
	}
	if !ex.Found || ex.LastEvent == nil || ex.Fires || ex.Conditions == nil || ex.Conditions.Matches ||
		len(ex.Conditions.Children) != 2 || !ex.Conditions.Children[0].Matches || ex.Conditions.Children[1].Matches {
		t.Fatalf("explanation: %+v (conditions %+v)", ex, ex.Conditions)
	}

	f.tag(t, f.a, 1, 2)
	f.runRules(t)
	if ex, _ = f.rules.Explain(r, "one@x.test", 6, nil, m); ex.Runs != 1 || ex.Fires || !ex.LastEvent.Ran {
		t.Fatalf("after a run: %+v", ex)
	}
	// A user limited to other lists doesn't find subscriber 1 (on 101,
	// and on 102 by the rule).
	if ex, _ = f.rules.Explain(r, "one@x.test", 6, []int{103}, m); ex.Found {
		t.Fatal("found a subscriber outside the user's lists")
	}
	runs, total, err := f.rules.Runs(r.ID, 0, 10, []int{103})
	if err != nil || len(runs) != 0 || total != 0 {
		t.Fatalf("runs outside the user's lists: %v %d %v", runs, total, err)
	}
	if runs, total, _ = f.rules.Runs(r.ID, 0, 10, nil); len(runs) != 1 || total != 1 || runs[0].Email != "one@x.test" {
		t.Fatalf("runs: %+v %d", runs, total)
	}
}

func TestRuleStore(t *testing.T) {
	f := ruleFixture(t)
	seq := f.newSeq(t, sequences.Sequence{ListID: 101, Trigger: "tag_added", TriggerTagID: 2}, 60)
	r := f.newRule(t, rules.Rule{TriggerType: rules.EvSequenceCompleted, TriggerSequenceID: seq.ID,
		Conditions: json.RawMessage(`{"type": "on_list", "list_id": 102}`),
		Actions:    acts(`[{"type": "add_tag", "tag_id": 1}]`)})
	// list_ids: the condition's list and the trigger sequence's list.
	if r.EnabledAt == nil || !reflect.DeepEqual([]int64(r.ListIDs), []int64{101, 102}) {
		t.Fatalf("created: %+v", r)
	}

	// Another brand's object is refused like a missing one.
	bad := r
	bad.Actions = acts(`[{"type": "add_tag", "tag_id": 3}]`)
	if _, err := f.rules.Update(r.ID, bad, f.rlk); err == nil {
		t.Fatal("saved another brand's tag")
	}

	// A cycle: tag 1 → this rule's sibling tags 2 → the sequence → its
	// completion → r adds tag 1.
	loop := rules.Rule{BrandID: f.a, Name: "loop", Enabled: true, TriggerType: rules.EvTagAdded, TriggerTagID: 1,
		Actions: acts(`[{"type": "add_tag", "tag_id": 2}]`)}
	path, err := f.rules.CycleThrough(loop)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range path {
		got = append(got, a.Kind+":"+a.Name)
	}
	if !reflect.DeepEqual(got, []string{"rule:loop", "sequence:S", "rule:R", "rule:loop"}) {
		t.Fatalf("cycle: %v", got)
	}

	// Triggers in use are named (the handlers refuse deletion), and the
	// database refuses it too.
	if names, _ := f.rules.TriggeredBySequence(seq.ID); !reflect.DeepEqual(names, []string{"R"}) {
		t.Fatalf("triggered by sequence: %v", names)
	}
	tr := f.newRule(t, rules.Rule{Name: "T", TriggerType: rules.EvTagRemoved, TriggerTagID: 2, Actions: acts(`[{"type": "add_tag", "tag_id": 1}]`)})
	if names, _ := f.rules.TriggeredByTag(2); !reflect.DeepEqual(names, []string{"T"}) {
		t.Fatalf("triggered by tag: %v", names)
	}
	if _, err := f.db.Exec(`DELETE FROM tags WHERE id = 2`); err == nil {
		t.Fatal("deleted a rule's trigger tag")
	}
	if err := f.rules.Delete(tr.ID); err != nil {
		t.Fatal(err)
	}

	// A rule on a campaign's link goes with the campaign. Its list
	// dependencies include the campaign's lists.
	forktest.MustExec(t, f.db, `INSERT INTO campaign_lists (campaign_id, list_id, list_name) VALUES (501, 102, 'A2')`)
	link := f.newRule(t, rules.Rule{Name: "link", TriggerType: rules.EvLinkClicked, TriggerCampaignID: 501, TriggerURL: "https://a.test",
		Actions: acts(`[{"type": "add_tag", "tag_id": 1}]`)})
	read, act, err := f.rules.RefLists(link)
	if err != nil || !reflect.DeepEqual(read, []int{102}) || len(act) != 0 {
		t.Fatalf("ref lists: %v %v %v", read, act, err)
	}
	if !reflect.DeepEqual([]int64(link.ListIDs), []int64{102}) {
		t.Fatalf("list_ids: %v", link.ListIDs)
	}
	forktest.MustExec(t, f.db, `DELETE FROM campaigns WHERE id = 501`)
	if _, err := f.rules.Get(link.ID); err == nil {
		t.Fatal("the link rule outlived its campaign")
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
