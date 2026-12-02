package automation_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/automation"
	"github.com/knadh/listmonk/internal/conditions"
	"github.com/knadh/listmonk/internal/forktest"
	"github.com/knadh/listmonk/internal/sequences"
	"github.com/knadh/listmonk/internal/tags"
)

// fakeMailer records sends and reports results: failing for subscribers
// in fail (until removed), succeeding otherwise.
type fakeMailer struct {
	onSend  func() // called after a successful push
	mu      sync.Mutex
	sent    [][2]int // campaign, subscriber
	fail    map[int]error
	refuse  map[int]error // returned by Send itself (busy, permanent)
	refused int
}

func (m *fakeMailer) Send(_ context.Context, camp, sub int, onDone func(error)) error {
	m.mu.Lock()
	if err := m.refuse[sub]; err != nil {
		m.refused++
		m.mu.Unlock()
		return err
	}
	err := m.fail[sub]
	if err == nil {
		m.sent = append(m.sent, [2]int{camp, sub})
	}
	m.mu.Unlock()
	if m.onSend != nil {
		m.onSend()
	}
	go onDone(err)
	return nil
}

func (m *fakeMailer) sends() [][2]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][2]int{}, m.sent...)
}

type lookup struct {
	*conditions.DB
	*sequences.Store
}

type sfx struct {
	db     *sqlx.DB
	a, b   int
	seqs   *sequences.Store
	lk     lookup
	tags   *tags.Store
	mailer *fakeMailer
	enr    *automation.Enroller
	snd    *automation.Sender
}

// seqFixture: brand A lists 101 (single opt-in) and 102 (double), tags 1
// and 2; brand B list 201, tag 3; subscribers 1-4. Workers start at the
// beginning of the event log.
func seqFixture(t *testing.T) *sfx {
	t.Helper()
	db, a, b := fixture(t)
	forktest.MustExec(t, db, `INSERT INTO lists (id, uuid, name, type, optin, brand_id) VALUES (102, GEN_RANDOM_UUID(), 'A2', 'public', 'single', $1)`, a)
	// fixture() made 101 double opt-in; make 101 single and 102 double.
	forktest.MustExec(t, db, `UPDATE lists SET optin = 'single' WHERE id = 101; UPDATE lists SET optin = 'double' WHERE id = 102`)
	forktest.MustExec(t, db, `INSERT INTO tags (id, brand_id, name, slug) VALUES (1, $1, 'T1', 't1'), (2, $1, 'T2', 't2'), (3, $2, 'T3', 't3')`, a, b)
	forktest.MustExec(t, db, `INSERT INTO subscribers (id, uuid, email, name, status) VALUES (4, GEN_RANDOM_UUID(), 'four@x.test', 'Four', 'enabled')`)
	forktest.MustExec(t, db, `INSERT INTO templates (name, type, subject, body, is_default) VALUES ('D', 'campaign', '', '{{ template "content" . }}', TRUE)`)

	st, err := sequences.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	tg, err := tags.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	m := &fakeMailer{fail: map[int]error{}, refuse: map[int]error{}}
	f := &sfx{db: db, a: a, b: b, seqs: st, lk: lookup{conditions.NewDB(db), st}, tags: tg, mailer: m,
		enr: automation.NewEnroller(db, 100, log.New(io.Discard, "", 0)),
		snd: automation.NewSender(db, m, tg, 100, log.New(io.Discard, "", 0), nil)}
	ctx := context.Background()
	if err := f.enr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.snd.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.snd.Close)
	return f
}

// newSeq creates and activates a sequence with steps (delays in minutes),
// each with content.
func (f *sfx) newSeq(t *testing.T, q sequences.Sequence, delays ...int) sequences.Sequence {
	t.Helper()
	q.BrandID = f.a
	if q.Name == "" {
		q.Name = "S"
	}
	seq, err := f.seqs.Create(q, f.lk)
	if err != nil {
		t.Fatal(err)
	}
	for i, d := range delays {
		if _, err := f.seqs.AddStep(seq.ID, sequences.NewStep{Step: sequences.Step{DelayValue: d, DelayUnit: "minutes"},
			Subject: "Step " + string(rune('A'+i)), FromEmail: "a@a.test"}, f.lk); err != nil {
			t.Fatal(err)
		}
	}
	forktest.MustExec(t, f.db, `UPDATE campaigns SET body = 'Hi' WHERE type = 'sequence'`)
	if _, err := f.seqs.SetStatus(seq.ID, "active", f.lk, func(int, string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	out, _ := f.seqs.Get(seq.ID)
	return out
}

// runEnroller runs the enroller until it has read every event. Events are
// only read once every older transaction in the cluster has ended, so
// other tests' transactions (in other databases) can hold them back for a
// moment.
func (f *sfx) runEnroller(t *testing.T) {
	t.Helper()
	for range 500 {
		if _, err := f.enr.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := f.db.Get(&left, `SELECT COUNT(*) FROM subscriber_events e, fork_cursors c
			WHERE c.name = 'enroller' AND (e.xid, e.id) > (c.last_xid, c.last_id)`); err != nil {
			t.Fatal(err)
		}
		if left == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the enroller didn't catch up")
}

// runSender makes every enrollment due now, sends, and waits for results.
func (f *sfx) runSender(t *testing.T) {
	t.Helper()
	forktest.MustExec(t, f.db, `UPDATE sequence_enrollments SET next_send_at = NOW() - INTERVAL '1 second' WHERE status = 'active'`)
	if _, err := f.snd.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.waitQueued(t)
}

// waitQueued waits until no send is queued (results recorded). Results are
// recorded one transaction (one commit) each, so a slow-fsync Postgres,
// such as Docker's on macOS, takes seconds for TestConcurrentSenders' 150
// per round.
func (f *sfx) waitQueued(t *testing.T) {
	t.Helper()
	var n int
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		_ = f.db.Get(&n, `SELECT COUNT(*) FROM sequence_sends WHERE status = 'queued'`)
		if n == 0 {
			return
		}
	}
	t.Fatalf("%d sends still queued after 30s", n)
}

type enrollment struct {
	Sub    int    `db:"subscriber_id"`
	Status string `db:"status"`
	Reason string `db:"reason"`
	Pos    int    `db:"last_position_sent"`
}

func (f *sfx) enrollments(t *testing.T, seqID int) []enrollment {
	t.Helper()
	var out []enrollment
	if err := f.db.Select(&out, `SELECT subscriber_id, status::TEXT AS status, COALESCE(stopped_reason::TEXT, '') AS reason, last_position_sent
		FROM sequence_enrollments WHERE sequence_id = $1 ORDER BY subscriber_id, id`, seqID); err != nil {
		t.Fatal(err)
	}
	return out
}

func subsOf(es []enrollment, status string) []int {
	out := []int{}
	for _, e := range es {
		if status == "" || e.Status == status {
			out = append(out, e.Sub)
		}
	}
	sort.Ints(out)
	return out
}

func TestEnrollTriggers(t *testing.T) {
	f := seqFixture(t)
	exec := func(q string, args ...any) { forktest.MustExec(t, f.db, q, args...) }

	// Before activation: not enrolled.
	exec(`INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (4, 101)`)
	time.Sleep(10 * time.Millisecond)

	onSub := f.newSeq(t, sequences.Sequence{ListID: 101}, 60)
	onDouble := f.newSeq(t, sequences.Sequence{ListID: 102}, 0)
	onConfirm := f.newSeq(t, sequences.Sequence{ListID: 102, Trigger: "on_confirm"}, 0)
	onTag := f.newSeq(t, sequences.Sequence{ListID: 101, Trigger: "tag_added", TriggerTagID: 1}, 0)

	exec(`INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101), (2, 102)`)
	if _, err := f.tags.Add(f.a, []int{1, 3}, []int{1}, "manual", ""); err != nil { // 3 isn't on 101
		t.Fatal(err)
	}
	exec(`INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (3, 101)`)
	f.runEnroller(t)

	if got := subsOf(f.enrollments(t, onSub.ID), ""); !reflect.DeepEqual(got, []int{1, 3}) {
		t.Errorf("on_subscribe: %v, want [1 3] (4 subscribed before activation)", got)
	}
	// Subscriber 3's tag came before it joined the list: no tag enrollment.
	if got := subsOf(f.enrollments(t, onTag.ID), ""); !reflect.DeepEqual(got, []int{1}) {
		t.Errorf("tag_added: %v, want [1]", got)
	}
	// Double opt-in: nobody until confirmed.
	if got := subsOf(f.enrollments(t, onDouble.ID), ""); len(got) != 0 {
		t.Errorf("on_subscribe, double opt-in, unconfirmed: %v", got)
	}

	exec(`UPDATE subscriber_lists SET status = 'confirmed' WHERE subscriber_id = 2 AND list_id = 102`)
	f.runEnroller(t)
	for _, s := range []sequences.Sequence{onDouble, onConfirm} {
		if got := subsOf(f.enrollments(t, s.ID), ""); !reflect.DeepEqual(got, []int{2}) {
			t.Errorf("sequence %d after confirmation: %v, want [2]", s.ID, got)
		}
	}

	// The first send is the first step's delay after the trigger.
	var gap float64
	if err := f.db.Get(&gap, `SELECT EXTRACT(EPOCH FROM e.next_send_at - ev.created_at) FROM sequence_enrollments e
		JOIN subscriber_events ev ON ev.subscriber_id = e.subscriber_id AND ev.type = 'subscribed'
		WHERE e.sequence_id = $1 AND e.subscriber_id = 1`, onSub.ID); err != nil || gap < 3599 || gap > 3601 {
		t.Errorf("next send %vs after the subscription (%v), want 3600", gap, err)
	}

	// Each enrollment wrote a sequence_entered event.
	var n int
	_ = f.db.Get(&n, `SELECT COUNT(*) FROM subscriber_events WHERE type = 'sequence_entered'`)
	if n != 5 {
		t.Errorf("sequence_entered events: %d, want 5", n)
	}

	// Reading again changes nothing.
	f.runEnroller(t)
	_ = f.db.Get(&n, `SELECT COUNT(*) FROM sequence_enrollments`)
	if n != 5 {
		t.Errorf("enrollments after a re-run: %d", n)
	}
}

func TestEnrollRules(t *testing.T) {
	f := seqFixture(t)
	exec := func(q string, args ...any) { forktest.MustExec(t, f.db, q, args...) }

	entry := f.newSeq(t, sequences.Sequence{Name: "entry", ListID: 101, EntryConditions: json.RawMessage(`{"type": "has_tag", "tag_id": 2}`)}, 0)
	once := f.newSeq(t, sequences.Sequence{Name: "once", ListID: 101}, 0)
	again := f.newSeq(t, sequences.Sequence{Name: "again", ListID: 101, AllowReentry: true}, 0)
	restart := f.newSeq(t, sequences.Sequence{Name: "restart", ListID: 101, OnResubscribe: "restart"}, 0)

	// The tag is added in the same transaction as the subscription (a
	// subscriber only holds a brand's tags while in the brand), so the
	// entry check sees it.
	exec(`BEGIN; INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101), (2, 101);
		INSERT INTO subscriber_tags (subscriber_id, tag_id, source) VALUES (2, 2, 'manual'); COMMIT;`)
	// Blocklisted subscribers are never enrolled.
	exec(`UPDATE subscribers SET status = 'blocklisted' WHERE id = 3`)
	exec(`INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (3, 101)`)
	f.runEnroller(t)

	if got := subsOf(f.enrollments(t, entry.ID), ""); !reflect.DeepEqual(got, []int{2}) {
		t.Errorf("entry conditions: %v, want [2]", got)
	}

	// Unsubscribing stops them all.
	exec(`UPDATE subscriber_lists SET status = 'unsubscribed' WHERE subscriber_id = 1 AND list_id = 101`)
	f.runEnroller(t)
	for _, s := range []sequences.Sequence{once, again, restart} {
		if es := f.enrollments(t, s.ID); len(es) != 2 || es[0].Status != "stopped" || es[0].Reason != "unsubscribed" {
			t.Errorf("%s after unsubscribe: %+v", s.Name, es)
		}
	}

	// Resubscribing: "once" (ignore, no re-entry) and "again" (ignore,
	// re-entry allowed) don't restart; "restart" does.
	exec(`UPDATE subscriber_lists SET status = 'unconfirmed' WHERE subscriber_id = 1 AND list_id = 101`)
	f.runEnroller(t)
	for _, c := range []struct {
		s    sequences.Sequence
		want int
	}{{once, 1}, {again, 1}, {restart, 2}} {
		var n int
		_ = f.db.Get(&n, `SELECT COUNT(*) FROM sequence_enrollments WHERE sequence_id = $1 AND subscriber_id = 1`, c.s.ID)
		if n != c.want {
			t.Errorf("%s: subscriber 1 has %d enrollments, want %d", c.s.Name, n, c.want)
		}
	}

	// A tag trigger re-fires: re-entry only where allowed, never twice at
	// once.
	tagOnce := f.newSeq(t, sequences.Sequence{Name: "tag once", ListID: 101, Trigger: "tag_added", TriggerTagID: 1}, 0)
	tagAgain := f.newSeq(t, sequences.Sequence{Name: "tag again", ListID: 101, Trigger: "tag_added", TriggerTagID: 1, AllowReentry: true}, 0)
	for range 2 {
		if _, err := f.tags.Add(f.a, []int{2}, []int{1}, "manual", ""); err != nil {
			t.Fatal(err)
		}
		f.runEnroller(t)
		f.runSender(t) // completes the one-step enrollments
		if _, err := f.tags.Remove(f.a, []int{2}, []int{1}, "manual", ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		s    sequences.Sequence
		want int
	}{{tagOnce, 1}, {tagAgain, 2}} {
		if n := len(f.enrollments(t, c.s.ID)); n != c.want {
			t.Errorf("%s: %d enrollments, want %d", c.s.Name, n, c.want)
		}
	}
}

func TestExitAndGoalOnEvents(t *testing.T) {
	f := seqFixture(t)
	s := f.newSeq(t, sequences.Sequence{ListID: 101,
		ExitConditions: json.RawMessage(`{"type": "has_tag", "tag_id": 1}`),
		Goal:           json.RawMessage(`{"type": "has_tag", "tag_id": 2}`), StopOnGoal: true}, 60, 60)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101), (2, 101)`)
	f.runEnroller(t)

	// A tag event ends the enrollment straight away, not at the next send.
	if _, err := f.tags.Add(f.a, []int{1}, []int{1}, "manual", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.tags.Add(f.a, []int{2}, []int{2}, "manual", ""); err != nil {
		t.Fatal(err)
	}
	f.runEnroller(t)
	es := f.enrollments(t, s.ID)
	if es[0].Status != "stopped" || es[0].Reason != "exit_condition" || es[1].Status != "converted" {
		t.Errorf("enrollments %+v, want 1 stopped (exit), 2 converted", es)
	}
	var types []string
	_ = f.db.Select(&types, `SELECT type::TEXT FROM subscriber_events WHERE type IN ('sequence_exited', 'sequence_converted') ORDER BY subscriber_id`)
	if !reflect.DeepEqual(types, []string{"sequence_exited", "sequence_converted"}) {
		t.Errorf("events %v", types)
	}
}

func TestSendSteps(t *testing.T) {
	f := seqFixture(t)
	s := f.newSeq(t, sequences.Sequence{ListID: 101}, 0, 30, 30)
	steps := s.Steps
	// Step 2 adds tag 1 after it's sent; step 3 only goes to tag 2 holders.
	if _, err := f.seqs.UpdateStep(s.ID, steps[1].ID, sequences.Step{DelayValue: 30, DelayUnit: "minutes",
		OnSendActions: json.RawMessage(`[{"type": "add_tag", "tag_id": 1}]`)}, f.lk); err != nil {
		t.Fatal(err)
	}
	if _, err := f.seqs.UpdateStep(s.ID, steps[2].ID, sequences.Step{DelayValue: 30, DelayUnit: "minutes",
		SendConditions: json.RawMessage(`{"type": "has_tag", "tag_id": 2}`)}, f.lk); err != nil {
		t.Fatal(err)
	}

	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101), (2, 101)`)
	if _, err := f.tags.Add(f.a, []int{2}, []int{2}, "manual", ""); err != nil {
		t.Fatal(err)
	}
	f.runEnroller(t)

	// Step 1 (no delay): due at once.
	if _, err := f.snd.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.waitQueued(t)
	if got := len(f.mailer.sends()); got != 2 {
		t.Fatalf("sent %d, want 2", got)
	}
	// Next: step 2, 30 minutes on.
	var wait float64
	_ = f.db.Get(&wait, `SELECT EXTRACT(EPOCH FROM MIN(next_send_at) - NOW()) FROM sequence_enrollments WHERE sequence_id = $1`, s.ID)
	if wait < 1790 || wait > 1800 {
		t.Errorf("next send in %vs, want 1800", wait)
	}

	f.runSender(t) // step 2 (+ tag 1)
	f.runSender(t) // step 3: only subscriber 2; 1 skips it, and both complete

	var sends []struct {
		Sub    int    `db:"subscriber_id"`
		Pos    int    `db:"position"`
		Status string `db:"status"`
		Reason string `db:"reason"`
	}
	_ = f.db.Select(&sends, `SELECT ss.subscriber_id, st.position, ss.status::TEXT AS status, COALESCE(ss.skip_reason, '') AS reason
		FROM sequence_sends ss JOIN sequence_steps st ON st.id = ss.step_id ORDER BY ss.subscriber_id, st.position`)
	got := []string{}
	for _, x := range sends {
		got = append(got, string(rune('0'+x.Sub))+":"+string(rune('0'+x.Pos))+":"+x.Status+x.Reason)
	}
	want := []string{"1:1:sent", "1:2:sent", "1:3:skippedcondition", "2:1:sent", "2:2:sent", "2:3:sent"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sends %v, want %v", got, want)
	}
	if es := f.enrollments(t, s.ID); subsOf(es, "completed") == nil || len(subsOf(es, "completed")) != 2 {
		t.Errorf("enrollments %+v, want both completed", es)
	}

	// Sent counts on the step campaigns, step_sent events, the action's tag.
	var sent []int
	_ = f.db.Select(&sent, `SELECT c.sent FROM sequence_steps st JOIN campaigns c ON c.id = st.campaign_id WHERE st.sequence_id = $1 ORDER BY st.position`, s.ID)
	if !reflect.DeepEqual(sent, []int{2, 2, 1}) {
		t.Errorf("campaign sent counts %v", sent)
	}
	var n int
	_ = f.db.Get(&n, `SELECT COUNT(*) FROM subscriber_events WHERE type = 'step_sent'`)
	if n != 5 {
		t.Errorf("step_sent events %d, want 5", n)
	}
	_ = f.db.Get(&n, `SELECT COUNT(*) FROM subscriber_tags WHERE tag_id = 1 AND source = 'sequence'`)
	if n != 2 {
		t.Errorf("tags added by the step: %d, want 2", n)
	}
	_ = f.db.Get(&n, `SELECT COUNT(*) FROM subscriber_events WHERE type = 'sequence_completed'`)
	if n != 2 {
		t.Errorf("sequence_completed events %d", n)
	}
}

func TestSendChecks(t *testing.T) {
	f := seqFixture(t)
	s := f.newSeq(t, sequences.Sequence{ListID: 101, Goal: json.RawMessage(`{"type": "has_tag", "tag_id": 2}`), StopOnGoal: true}, 0, 0)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101), (2, 101), (3, 101), (4, 101)`)
	f.runEnroller(t)

	// Changes the enroller hasn't seen yet are caught at send time.
	forktest.MustExec(t, f.db, `UPDATE subscribers SET status = 'blocklisted' WHERE id = 1;
		DELETE FROM subscriber_lists WHERE subscriber_id = 2;
		INSERT INTO subscriber_tags (subscriber_id, tag_id, source) VALUES (3, 2, 'manual')`)
	// A paused step is skipped.
	if _, err := f.seqs.UpdateStep(s.ID, s.Steps[0].ID, sequences.Step{Status: "paused"}, f.lk); err != nil {
		t.Fatal(err)
	}
	f.runSender(t)

	es := f.enrollments(t, s.ID)
	got := []string{}
	for _, e := range es {
		got = append(got, e.Status+":"+e.Reason)
	}
	want := []string{"stopped:blocklisted", "stopped:list_removed", "converted:", "active:"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("enrollments %v, want %v", got, want)
	}
	if len(f.mailer.sends()) != 0 {
		t.Errorf("sent %v; step 1 is paused", f.mailer.sends())
	}
	var reason string
	_ = f.db.Get(&reason, `SELECT skip_reason FROM sequence_sends WHERE subscriber_id = 4`)
	if reason != "step_paused" {
		t.Errorf("skip reason %q", reason)
	}

	// A paused sequence sends nothing.
	if _, err := f.seqs.SetStatus(s.ID, "paused", f.lk, func(int, string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	f.runSender(t)
	if len(f.mailer.sends()) != 0 {
		t.Error("a paused sequence sent")
	}
}

func TestRetries(t *testing.T) {
	f := seqFixture(t)
	f.newSeq(t, sequences.Sequence{ListID: 101}, 0)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101)`)
	f.runEnroller(t)
	f.mailer.fail[1] = errors.New("421 4.7.0 try again later")

	type send struct {
		Status   string  `db:"status"`
		Attempts int     `db:"attempts"`
		Code     string  `db:"code"`
		Retry    float64 `db:"retry"`
	}
	get := func() send {
		var s send
		if err := f.db.Get(&s, `SELECT status::TEXT AS status, attempts, COALESCE(error_code, '') AS code,
			COALESCE(EXTRACT(EPOCH FROM next_attempt_at - NOW()), -1) AS retry FROM sequence_sends`); err != nil {
			t.Fatal(err)
		}
		return s
	}

	f.runSender(t)
	for i, wantRetry := range []float64{300, 1800, 7200, -1} {
		s := get()
		if s.Status != "failed" || s.Attempts != i+1 || s.Code != "421" || (wantRetry < 0) != (s.Retry < 0) ||
			(wantRetry > 0 && (s.Retry < wantRetry-10 || s.Retry > wantRetry)) {
			t.Fatalf("after attempt %d: %+v, want a retry in %vs", i+1, s, wantRetry)
		}
		if wantRetry < 0 {
			break
		}
		forktest.MustExec(t, f.db, `UPDATE sequence_sends SET next_attempt_at = NOW() - INTERVAL '1 second'`)
		if _, err := f.snd.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		f.waitQueued(t)
	}

	// A retry that succeeds is sent once; the enrollment isn't advanced
	// again.
	forktest.MustExec(t, f.db, `UPDATE sequence_sends SET next_attempt_at = NOW(), attempts = 1, status = 'failed'`)
	delete(f.mailer.fail, 1)
	if _, err := f.snd.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.waitQueued(t)
	if s := get(); s.Status != "sent" || s.Attempts != 2 {
		t.Errorf("after a successful retry: %+v", s)
	}
	if n := len(f.mailer.sends()); n != 1 {
		t.Errorf("sent %d times", n)
	}

	// A retry for someone who unsubscribed meanwhile is dropped.
	forktest.MustExec(t, f.db, `UPDATE sequence_sends SET status = 'failed', next_attempt_at = NOW();
		UPDATE subscriber_lists SET status = 'unsubscribed'`)
	if _, err := f.snd.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := get(); s.Status != "failed" || s.Retry >= 0 {
		t.Errorf("retry after unsubscribe: %+v", s)
	}
}

// Sends found queued at startup are failed for good, never re-sent.
func TestCrashRecovery(t *testing.T) {
	f := seqFixture(t)
	f.newSeq(t, sequences.Sequence{ListID: 101}, 0)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101), (2, 101)`)
	f.runEnroller(t)
	f.runSender(t)
	forktest.MustExec(t, f.db, `UPDATE sequence_sends SET status = 'queued', queued_at = NOW() - INTERVAL '11 minutes' WHERE subscriber_id = 1;
		UPDATE sequence_sends SET status = 'queued', queued_at = NOW() WHERE subscriber_id = 2`)

	s2 := automation.NewSender(f.db, f.mailer, f.tags, 100, log.New(io.Discard, "", 0), nil)
	if err := s2.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	var got []string
	_ = f.db.Select(&got, `SELECT status::TEXT || ':' || COALESCE(next_attempt_at::TEXT, '-') FROM sequence_sends ORDER BY subscriber_id`)
	if !reflect.DeepEqual(got, []string{"failed:-", "queued:-"}) {
		t.Errorf("sends after restart %v (a recent queued send may still be in flight elsewhere)", got)
	}
}

// Two senders (two instances) never send the same step twice.
func TestConcurrentSenders(t *testing.T) {
	f := seqFixture(t)
	f.newSeq(t, sequences.Sequence{ListID: 101}, 0, 0)
	forktest.MustExec(t, f.db, `INSERT INTO subscribers (id, uuid, email, name, status)
		SELECT 100 + i, GEN_RANDOM_UUID(), 'c' || i || '@x.test', 'C', 'enabled' FROM GENERATE_SERIES(1, 300) i;
		INSERT INTO subscriber_lists (subscriber_id, list_id) SELECT 100 + i, 101 FROM GENERATE_SERIES(1, 300) i`)
	f.runEnroller(t)

	s2 := automation.NewSender(f.db, f.mailer, f.tags, 50, log.New(io.Discard, "", 0), nil)
	if err := s2.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	for range 2 {
		var wg sync.WaitGroup
		for _, s := range []*automation.Sender{f.snd, s2} {
			wg.Add(1)
			go func(s *automation.Sender) {
				defer wg.Done()
				if _, err := s.Run(context.Background()); err != nil {
					t.Error(err)
				}
			}(s)
		}
		wg.Wait()
		f.waitQueued(t)
		forktest.MustExec(t, f.db, `UPDATE sequence_enrollments SET next_send_at = NOW() WHERE status = 'active'`)
	}

	seen := map[[2]int]int{}
	for _, s := range f.mailer.sends() {
		seen[s]++
	}
	if len(f.mailer.sends()) != 600 || len(seen) != 600 {
		t.Errorf("sent %d (%d distinct), want 600 once each", len(f.mailer.sends()), len(seen))
	}
}

// Enrolling directly (an action, the API) follows the same rules.
func TestEnrollSubscribers(t *testing.T) {
	f := seqFixture(t)
	s := f.newSeq(t, sequences.Sequence{ListID: 101, Trigger: "manual"}, 0)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101), (2, 102)`)
	got, err := automation.EnrollSubscribers(context.Background(), f.db, f.a, s.ID, []int{1, 2, 3}, "api", "")
	if err != nil || !reflect.DeepEqual(got, []int{1}) {
		t.Errorf("EnrollSubscribers = %v, %v; want [1] (2 isn't on the list, 3 isn't subscribed)", got, err)
	}
	if _, err := automation.EnrollSubscribers(context.Background(), f.db, f.b, s.ID, []int{1}, "api", ""); !errors.Is(err, automation.ErrNoSequence) {
		t.Errorf("another brand's sequence: %v", err)
	}
}

// A paused sequence still enrolls; its subscribers wait for the resume.
func TestPausedSequenceEnrolls(t *testing.T) {
	f := seqFixture(t)
	s := f.newSeq(t, sequences.Sequence{ListID: 101}, 0)
	if _, err := f.seqs.SetStatus(s.ID, "paused", f.lk, func(int, string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101)`)
	f.runEnroller(t)
	if got := subsOf(f.enrollments(t, s.ID), "active"); !reflect.DeepEqual(got, []int{1}) {
		t.Errorf("enrollments while paused: %v", got)
	}
	f.runSender(t)
	if len(f.mailer.sends()) != 0 {
		t.Error("a paused sequence sent")
	}
}

// A busy message queue puts sends back without counting an attempt; a
// permanent error isn't retried.
func TestBusyAndPermanent(t *testing.T) {
	f := seqFixture(t)
	f.newSeq(t, sequences.Sequence{ListID: 101}, 0)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101), (2, 101), (3, 101)`)
	f.runEnroller(t)
	// Sends go in subscriber order; 2 finds the queue busy, so 2 and 3
	// are put back.
	f.mailer.refuse[1] = automation.Permanent(errors.New("template error"))
	f.mailer.refuse[2] = automation.ErrBusy
	f.runSender(t)

	var got []string
	_ = f.db.Select(&got, `SELECT subscriber_id || ':' || status || ':' || attempts || ':' ||
		CASE WHEN next_attempt_at IS NULL THEN '-' WHEN next_attempt_at < NOW() + INTERVAL '2 minutes' THEN 'soon' ELSE 'later' END
		FROM sequence_sends ORDER BY subscriber_id`)
	want := []string{"1:failed:1:-", "2:failed:0:soon", "3:failed:0:soon"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sends %v, want %v", got, want)
	}

	// When the queue frees up, they go out and count one attempt.
	delete(f.mailer.refuse, 2)
	forktest.MustExec(t, f.db, `UPDATE sequence_sends SET next_attempt_at = NOW() WHERE status = 'failed' AND next_attempt_at IS NOT NULL`)
	if _, err := f.snd.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.waitQueued(t)
	got = nil
	_ = f.db.Select(&got, `SELECT subscriber_id || ':' || status || ':' || attempts FROM sequence_sends WHERE subscriber_id > 1 ORDER BY subscriber_id`)
	if !reflect.DeepEqual(got, []string{"2:sent:1", "3:sent:1"}) {
		t.Errorf("after the queue frees up: %v", got)
	}
}

// A retry due outside its sequence's send window waits for the window.
func TestRetryWaitsForWindow(t *testing.T) {
	f := seqFixture(t)
	s := f.newSeq(t, sequences.Sequence{ListID: 101}, 0)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101)`)
	f.runEnroller(t)
	f.mailer.fail[1] = errors.New("421 try later")
	f.runSender(t)
	delete(f.mailer.fail, 1)

	// A window that's closed now: the hour starting two hours from now.
	h := (time.Now().UTC().Hour() + 2) % 24
	forktest.MustExec(t, f.db, `UPDATE sequences SET send_window_start = MAKE_TIME($2, 0, 0), send_window_end = MAKE_TIME($2, 59, 0), timezone = 'UTC'
		WHERE id = $1`, s.ID, h)
	forktest.MustExec(t, f.db, `UPDATE sequence_sends SET next_attempt_at = NOW()`)
	if _, err := f.snd.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	var wait float64
	_ = f.db.Get(&wait, `SELECT EXTRACT(EPOCH FROM next_attempt_at - NOW()) FROM sequence_sends`)
	if len(f.mailer.sends()) != 0 || wait < 3000 {
		t.Errorf("retried outside the window (next attempt in %vs)", wait)
	}
}

// A sequence whose stored conditions can't be used is skipped; the others
// go on.
func TestBrokenSequenceIsolated(t *testing.T) {
	f := seqFixture(t)
	bad := f.newSeq(t, sequences.Sequence{Name: "bad", ListID: 101}, 0)
	good := f.newSeq(t, sequences.Sequence{Name: "good", ListID: 101}, 0)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101)`)
	f.runEnroller(t)

	// Broken after enrollment: its e-mails are put off, the good one's sent.
	forktest.MustExec(t, f.db, `UPDATE sequences SET exit_conditions = '{"type": "no_such_type"}' WHERE id = $1`, bad.ID)
	f.runSender(t)
	if got := f.mailer.sends(); len(got) != 1 {
		t.Errorf("sends %v, want the good sequence's only", got)
	}
	var wait float64
	_ = f.db.Get(&wait, `SELECT EXTRACT(EPOCH FROM next_send_at - NOW()) FROM sequence_enrollments WHERE sequence_id = $1`, bad.ID)
	if wait < 3500 {
		t.Errorf("broken sequence's enrollment due in %vs, want put off an hour", wait)
	}

	// Broken before enrollment: the good one still enrolls.
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (2, 101)`)
	f.runEnroller(t)
	if got := subsOf(f.enrollments(t, good.ID), ""); !reflect.DeepEqual(got, []int{1, 2}) {
		t.Errorf("good sequence enrollments %v", got)
	}
	if got := subsOf(f.enrollments(t, bad.ID), ""); !reflect.DeepEqual(got, []int{1}) {
		t.Errorf("bad sequence enrollments %v", got)
	}
}

// A worker stopping right after a push doesn't put that send back (it
// would be sent twice): only sends not pushed are.
func TestStopAfterPush(t *testing.T) {
	f := seqFixture(t)
	f.newSeq(t, sequences.Sequence{ListID: 101}, 0)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101), (2, 101)`)
	f.runEnroller(t)

	ctx, cancel := context.WithCancel(context.Background())
	f.mailer.onSend = cancel // the first push stops the worker
	if _, err := f.snd.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	f.waitQueued(t)
	var got []string
	_ = f.db.Select(&got, `SELECT subscriber_id || ':' || status || ':' || attempts FROM sequence_sends ORDER BY subscriber_id`)
	if !reflect.DeepEqual(got, []string{"1:sent:1", "2:failed:0"}) {
		t.Errorf("sends %v, want 1 sent once and 2 put back", got)
	}
}

// After a restore into a new cluster, the restored events (stamped with
// the old cluster's higher transaction IDs) are marked read and the cursor
// moves to now, so new events are read again.
func TestCursorAfterRestore(t *testing.T) {
	f := seqFixture(t)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101)`)
	f.runEnroller(t)

	// Simulate: every event and the cursor are far ahead of this cluster.
	forktest.MustExec(t, f.db, `UPDATE subscriber_events SET xid = (xid::TEXT::BIGINT + 1000000000)::TEXT::XID8`)
	forktest.MustExec(t, f.db, `UPDATE fork_cursors SET last_xid = (last_xid::TEXT::BIGINT + 1000000000)::TEXT::XID8 WHERE name = 'enroller'`)

	ctx := context.Background()
	if reset, err := automation.CheckCursor(ctx, f.db, automation.CursorEnroller); err != nil || !reset {
		t.Fatalf("CheckCursor = %v, %v", reset, err)
	}
	if reset, _ := automation.CheckCursor(ctx, f.db, automation.CursorEnroller); reset {
		t.Error("repaired twice")
	}

	s := f.newSeq(t, sequences.Sequence{ListID: 101}, 0)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (2, 101)`)
	f.runEnroller(t)
	// Only the new subscription enrolls: the restored one isn't replayed.
	if got := subsOf(f.enrollments(t, s.ID), ""); !reflect.DeepEqual(got, []int{2}) {
		t.Errorf("enrollments %v, want [2]", got)
	}
}
