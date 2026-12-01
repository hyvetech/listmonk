package automation_test

import (
	"context"
	"errors"
	"io"
	"log"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/knadh/listmonk/internal/automation"
	"github.com/knadh/listmonk/internal/forktest"
	"github.com/knadh/listmonk/internal/sequences"
)

var allowAll = func(int, string) bool { return true }

func TestResumeShift(t *testing.T) {
	f := seqFixture(t)
	s := f.newSeq(t, sequences.Sequence{ListID: 101}, 60)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101), (2, 101)`)
	f.runEnroller(t)
	for _, shift := range []bool{false, true} {
		if _, err := f.seqs.SetStatus(s.ID, "paused", f.lk, allowAll); err != nil {
			t.Fatal(err)
		}
		forktest.MustExec(t, f.db, `UPDATE sequences SET paused_at = NOW() - INTERVAL '2 hours' WHERE id = $1`, s.ID)
		var before float64
		_ = f.db.Get(&before, `SELECT EXTRACT(EPOCH FROM next_send_at) FROM sequence_enrollments WHERE subscriber_id = 1`)
		if _, err := f.seqs.SetStatusWith(s.ID, "active", sequences.StatusOpts{Shift: shift}, f.lk, allowAll); err != nil {
			t.Fatal(err)
		}
		var after float64
		_ = f.db.Get(&after, `SELECT EXTRACT(EPOCH FROM next_send_at) FROM sequence_enrollments WHERE subscriber_id = 1`)
		want := 0.0
		if shift {
			want = 7200
		}
		if d := after - before; d < want-5 || d > want+5 {
			t.Errorf("shift=%v: moved %vs, want %v", shift, d, want)
		}
	}
}

func TestEnrollExisting(t *testing.T) {
	f := seqFixture(t)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id, created_at) VALUES
		(1, 101, NOW() - INTERVAL '3 days'), (2, 101, NOW() - INTERVAL '2 days'), (3, 101, NOW() - INTERVAL '1 day'), (4, 101, NOW())`)
	forktest.MustExec(t, f.db, `UPDATE subscribers SET status = 'blocklisted' WHERE id = 4`)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_tags (subscriber_id, tag_id, source) VALUES (1, 2, 'manual'), (2, 2, 'manual'), (3, 2, 'manual')`)
	s := f.newSeq(t, sequences.Sequence{ListID: 101, Trigger: "manual",
		EntryConditions: []byte(`{"type": "has_tag", "tag_id": 2}`)}, 0)
	forktest.MustExec(t, f.db, `DELETE FROM subscriber_tags WHERE subscriber_id = 2`)

	ctx := context.Background()
	n, err := automation.EnrollExisting(ctx, f.db, f.a, s.ID, 2*time.Hour, "manual", "activation")
	if err != nil || n != 2 {
		t.Fatalf("EnrollExisting = %d, %v; want 2 (2 lacks the tag, 4 is blocklisted)", n, err)
	}
	var offs []float64
	_ = f.db.Select(&offs, `SELECT ROUND(EXTRACT(EPOCH FROM next_send_at - NOW()) / 60) FROM sequence_enrollments ORDER BY subscriber_id`)
	// Three subscribers spread over 2h (one a minute apart by position):
	// 1 at 0, 3 at 120 minutes (2 was skipped, keeping its slot).
	if !reflect.DeepEqual(offs, []float64{0, 120}) {
		t.Errorf("first sends in %v minutes, want [0 120]", offs)
	}
	// Running it again enrolls nobody new (no re-entry).
	if n, _ := automation.EnrollExisting(ctx, f.db, f.a, s.ID, 0, "manual", ""); n != 0 {
		t.Errorf("second run enrolled %d", n)
	}
	// Another brand's sequence is "no such sequence".
	if _, err := automation.EnrollExisting(ctx, f.db, f.b, s.ID, 0, "manual", ""); !errors.Is(err, automation.ErrNoSequence) {
		t.Errorf("other brand: %v", err)
	}
}

func TestEnrollmentActions(t *testing.T) {
	f := seqFixture(t)
	s := f.newSeq(t, sequences.Sequence{ListID: 101}, 60, 60, 60)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101)`)
	f.runEnroller(t)
	ctx := context.Background()
	var id int64
	_ = f.db.Get(&id, `SELECT id FROM sequence_enrollments`)

	// Move to step 3: it's next, now.
	if err := automation.MoveEnrollment(ctx, f.db, f.a, s.ID, id, s.Steps[2].ID); err != nil {
		t.Fatal(err)
	}
	var pos int
	var due bool
	_ = f.db.QueryRow(`SELECT last_position_sent, next_send_at <= NOW() + INTERVAL '1 second' FROM sequence_enrollments WHERE id = $1`, id).Scan(&pos, &due)
	if pos != 2 || !due {
		t.Errorf("after move: position %d, due %v", pos, due)
	}
	if err := automation.MoveEnrollment(ctx, f.db, f.a, s.ID, id, 99999); !errors.Is(err, automation.ErrNoStep) {
		t.Errorf("move to another step: %v", err)
	}
	// Not to a step already sent to them.
	forktest.MustExec(t, f.db, `INSERT INTO sequence_sends (enrollment_id, step_id, subscriber_id, campaign_id, status)
		VALUES ($1, $2, 1, $3, 'sent')`, id, s.Steps[0].ID, s.Steps[0].CampaignID)
	if err := automation.MoveEnrollment(ctx, f.db, f.a, s.ID, id, s.Steps[0].ID); !errors.Is(err, automation.ErrStepSent) {
		t.Errorf("move to a sent step: %v", err)
	}

	// Stop, then stopping again is "no such (current) enrollment".
	if err := automation.StopEnrollment(ctx, f.db, f.a, s.ID, id); err != nil {
		t.Fatal(err)
	}
	if err := automation.StopEnrollment(ctx, f.db, f.a, s.ID, id); !errors.Is(err, automation.ErrNoEnrollment) {
		t.Errorf("stop twice: %v", err)
	}
	var reason string
	_ = f.db.Get(&reason, `SELECT stopped_reason FROM sequence_enrollments WHERE id = $1`, id)
	if reason != "manual" {
		t.Errorf("stopped reason %q", reason)
	}

	// Restart for someone who can't be enrolled now: refused, nothing
	// changes.
	forktest.MustExec(t, f.db, `UPDATE subscribers SET status = 'blocklisted' WHERE id = 1`)
	if _, err := automation.RestartEnrollment(ctx, f.db, f.a, s.ID, id, "manual", "restart"); !errors.Is(err, automation.ErrCannotEnroll) {
		t.Errorf("restart a blocklisted subscriber: %v", err)
	}
	forktest.MustExec(t, f.db, `UPDATE subscribers SET status = 'enabled' WHERE id = 1`)

	// Restart: a new enrollment from the first step, even without
	// re-entry.
	ok, err := automation.RestartEnrollment(ctx, f.db, f.a, s.ID, id, "manual", "restart")
	if err != nil || !ok {
		t.Fatalf("restart = %v, %v", ok, err)
	}
	if got := f.enrollments(t, s.ID); len(got) != 2 || got[1].Status != "active" || got[1].Pos != 0 {
		t.Errorf("enrollments after restart %+v", got)
	}

	// Another brand can't touch it.
	if err := automation.StopEnrollment(ctx, f.db, f.b, s.ID, id); !errors.Is(err, automation.ErrNoSequence) {
		t.Errorf("other brand: %v", err)
	}

	rows, total, err := automation.ListEnrollments(ctx, f.db, s.ID, "active", 0, -1, 0, 10)
	if err != nil || total != 1 || len(rows) != 1 || rows[0].Email != "one@x.test" {
		t.Errorf("ListEnrollments = %+v, %d, %v", rows, total, err)
	}
}

type sentAlert struct {
	mu  sync.Mutex
	got []automation.Alert
}

func (s *sentAlert) n() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.got)
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	for range 200 {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("timed out waiting for %s", what)
}

func (s *sentAlert) notify(a automation.Alert) error {
	s.mu.Lock()
	s.got = append(s.got, a)
	s.mu.Unlock()
	return nil
}

func TestAlerts(t *testing.T) {
	f := seqFixture(t)
	sent := &sentAlert{}
	al := automation.NewAlerts(f.db, sent.notify, log.New(io.Discard, "", 0))
	ctx := context.Background()

	for _, c := range []struct {
		err  string
		kind string
	}{
		{"535 5.7.8 Authentication credentials invalid", automation.AlertAuth},
		{"530 must authenticate", automation.AlertAuth},
		{"421 4.7.0 Too many messages, try again later", automation.AlertThrottle},
		{"452 4.3.1 Daily sending quota exceeded", automation.AlertThrottle},
		{"554 your account is suspended for billing reasons", automation.AlertBilling},
		{"550 5.1.1 mailbox unavailable", ""},
		{"421 service not available", ""},
		// Recipients' words and addresses, and port numbers, don't count.
		{"550 5.2.1 mailbox suspended", ""},
		{"550 5.1.1 <billing-dept@x.test>: recipient rejected", ""},
		{"dial tcp 10.0.0.1:535: connection refused", ""},
		{`550 5.1.1 <"your account is suspended"@x.test>: recipient rejected`, ""},
	} {
		al.Result(errors.New(c.err))
		var kinds []string
		_ = f.db.Select(&kinds, `SELECT kind FROM fork_alerts ORDER BY id`)
		has := false
		for _, k := range kinds {
			has = has || k == c.kind
		}
		if c.kind != "" && !has {
			t.Errorf("%q raised %v, want %s", c.err, kinds, c.kind)
		}
	}

	// Repeats count on the open alert, keep its first message, and aren't
	// e-mailed again (e-mails go out in the background).
	al.Result(errors.New("535 bad credentials"))
	var count int
	var msg string
	_ = f.db.QueryRow(`SELECT count, message FROM fork_alerts WHERE kind = $1`, automation.AlertAuth).Scan(&count, &msg)
	if count != 3 || msg != "535 5.7.8 Authentication credentials invalid" {
		t.Errorf("auth alert count %d, message %q", count, msg)
	}
	waitFor(t, func() bool { return sent.n() == 3 }, "3 alert e-mails (auth, throttle, billing)")

	// Dismissed, it stays closed for an hour, then re-opens (and is
	// e-mailed) if it happens again.
	open, _ := automation.OpenAlerts(ctx, f.db)
	for _, a := range open {
		if err := automation.DismissAlert(ctx, f.db, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := automation.DismissAlert(ctx, f.db, open[0].ID); !errors.Is(err, automation.ErrNoAlert) {
		t.Errorf("dismiss twice: %v", err)
	}
	al.Result(errors.New("535 bad credentials"))
	if open, _ := automation.OpenAlerts(ctx, f.db); len(open) != 0 {
		t.Errorf("re-opened within the cool-down: %+v", open)
	}
	forktest.MustExec(t, f.db, `UPDATE fork_alerts SET dismissed_at = NOW() - INTERVAL '2 hours'`)
	al.Result(errors.New("535 bad credentials"))
	if open, _ := automation.OpenAlerts(ctx, f.db); len(open) != 1 {
		t.Errorf("after the cool-down: open %d", len(open))
	}
	waitFor(t, func() bool { return sent.n() == 4 }, "the re-opened alert e-mailed")

	// Addresses are left out of stored messages; long ones are cut on a
	// character boundary.
	if err := al.Raise(ctx, "test", "for someone@x.test: "+string([]rune{'é'})+string(make([]byte, 0))); err != nil {
		t.Fatal(err)
	}
	_ = f.db.Get(&msg, `SELECT message FROM fork_alerts WHERE kind = 'test'`)
	if msg != "for <address>: é" {
		t.Errorf("stored message %q", msg)
	}

	// A failure rate over 20% of at least 50 sends.
	al2 := automation.NewAlerts(f.db, nil, log.New(io.Discard, "", 0))
	for i := range 60 {
		var err error
		if i%4 == 0 {
			err = errors.New("550 no such user")
		}
		al2.Result(err)
	}
	var n int
	_ = f.db.Get(&n, `SELECT COUNT(*) FROM fork_alerts WHERE kind = $1`, automation.AlertFailureRate)
	if n != 1 {
		t.Errorf("failure-rate alerts %d, want 1", n)
	}
}

func TestLagAlert(t *testing.T) {
	f := seqFixture(t)
	al := automation.NewAlerts(f.db, nil, log.New(io.Discard, "", 0))
	ctx := context.Background()
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101)`)
	f.runEnroller(t)
	if err := al.CheckLag(ctx); err != nil {
		t.Fatal(err)
	}
	if open, _ := automation.OpenAlerts(ctx, f.db); len(open) != 0 {
		t.Errorf("lag alert while caught up: %+v", open)
	}

	// An unread event older than 10 minutes.
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (2, 101)`)
	forktest.MustExec(t, f.db, `UPDATE subscriber_events SET created_at = NOW() - INTERVAL '20 minutes' WHERE subscriber_id = 2`)
	if err := al.CheckLag(ctx); err != nil {
		t.Fatal(err)
	}
	if open, _ := automation.OpenAlerts(ctx, f.db); len(open) != 1 || open[0].Kind != automation.AlertLag {
		t.Errorf("lag alert: %+v", open)
	}
}

// The sender waits for the send window, whatever made a send due outside
// it (a shift on resume, a window changed meanwhile).
func TestSendWaitsForWindow(t *testing.T) {
	f := seqFixture(t)
	s := f.newSeq(t, sequences.Sequence{ListID: 101}, 0)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101)`)
	f.runEnroller(t)
	h := (time.Now().UTC().Hour() + 2) % 24
	forktest.MustExec(t, f.db, `UPDATE sequences SET send_window_start = MAKE_TIME($2, 0, 0), send_window_end = MAKE_TIME($2, 59, 0), timezone = 'UTC'
		WHERE id = $1`, s.ID, h)
	f.runSender(t)
	var wait float64
	_ = f.db.Get(&wait, `SELECT EXTRACT(EPOCH FROM next_send_at - NOW()) FROM sequence_enrollments`)
	if len(f.mailer.sends()) != 0 || wait < 3000 {
		t.Errorf("sent outside the window (next send in %vs)", wait)
	}
}

// Exit and conversion events record the step last sent, for reports.
func TestExitEventsRecordStep(t *testing.T) {
	f := seqFixture(t)
	s := f.newSeq(t, sequences.Sequence{ListID: 101}, 60, 60)
	forktest.MustExec(t, f.db, `INSERT INTO subscriber_lists (subscriber_id, list_id) VALUES (1, 101), (2, 101)`)
	f.runEnroller(t)
	// Subscriber 1 was sent step 1, then moved on to step 2 (position 2,
	// never sent): the exit is credited to step 1.
	forktest.MustExec(t, f.db, `INSERT INTO sequence_sends (enrollment_id, step_id, subscriber_id, campaign_id, status, sent_at)
		SELECT e.id, $1, 1, $2, 'sent', NOW() FROM sequence_enrollments e WHERE e.subscriber_id = 1`, s.Steps[0].ID, s.Steps[0].CampaignID)
	forktest.MustExec(t, f.db, `UPDATE sequence_enrollments SET last_position_sent = 2 WHERE subscriber_id = 1`)
	ctx := context.Background()
	var ids []int64
	_ = f.db.Select(&ids, `SELECT id FROM sequence_enrollments ORDER BY subscriber_id`)
	for _, id := range ids {
		if err := automation.StopEnrollment(ctx, f.db, f.a, s.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	if err := f.db.Select(&got, `SELECT COALESCE(ref->>'step_id', '-') FROM subscriber_events
		WHERE type = 'sequence_exited' ORDER BY subscriber_id`); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != strconv.Itoa(s.Steps[0].ID) || got[1] != "-" {
		t.Fatalf("exit steps = %v, want [%d -]", got, s.Steps[0].ID)
	}
}
