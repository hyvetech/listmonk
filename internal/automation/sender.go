package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/actions"
	"github.com/knadh/listmonk/internal/tags"
	"github.com/lib/pq"
)

// The sender sends sequence steps that are due.
//
// Each pass claims due enrollments of active sequences (FOR UPDATE SKIP
// LOCKED, so several instances never claim the same one; their sequences
// are share-locked first, in the order step changes lock them), re-checks
// them, and in one transaction records each send as queued and advances its
// enrollment. Only then are the e-mails pushed to upstream's message queue
// (same rendering, messengers, rate limits, headers and tracking as
// broadcasts). A messenger's result marks the send sent, or failed for a
// retry: after 5 minutes, 30 minutes and 2 hours (an exception the owner
// approved for sequence sends), then failed for good. Sends found queued at
// startup (a crash between push and result) are marked failed, never sent
// again: a missed e-mail is better than a duplicate.

// Retry delays after the 1st, 2nd and 3rd failed attempt.
var retryAfter = []time.Duration{5 * time.Minute, 30 * time.Minute, 2 * time.Hour}

// stuckAfter is how long a send may stay queued before startup marks it
// failed.
const stuckAfter = 10 * time.Minute

// ErrNoSequence is returned for a sequence that isn't active or paused in
// the brand.
var ErrNoSequence = errors.New("no such active sequence")

// Mailer sends one step e-mail: a backing campaign to a subscriber,
// reporting the messenger's result to onDone (which isn't called if Send
// returns an error). Send returns ErrBusy (or ctx's error) when the e-mail
// couldn't be queued yet, which doesn't count as an attempt, and a
// Permanent error for one that retrying can't fix.
type Mailer interface {
	Send(ctx context.Context, campaignID, subscriberID int, onDone func(error)) error
}

// ErrBusy is returned by a Mailer whose message queue is full.
var ErrBusy = errors.New("the message queue is busy")

// permanentError is a send failure retrying can't fix.
type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// Permanent marks a send failure as one that retrying can't fix (a
// template that doesn't compile, a messenger that doesn't exist).
func Permanent(err error) error { return permanentError{err} }

// busyRetry is when a send that couldn't be queued is tried again.
const busyRetry = time.Minute

// resultWait is how long a messenger result waits for the recorder before
// it's dropped (the send then stays queued, and is failed at the next
// start).
const resultWait = 10 * time.Second

// Sender is the worker's send pass.
type Sender struct {
	db     *sqlx.DB
	mailer Mailer
	actor  *Actor
	batch  int
	log    *log.Logger

	results chan result
	done    chan struct{}
	wg      sync.WaitGroup
	alerts  Alerter
}

// Alerter raises alerts (Alerts): it's told each send's result, and about
// sequences whose conditions can't be used.
type Alerter interface {
	Result(err error)
	Raise(ctx context.Context, kind, msg string) error
}

type result struct {
	sendID int64
	err    error
}

// NewSender returns a sender of batch enrollments per pass.
func NewSender(db *sqlx.DB, m Mailer, t *tags.Store, batch int, lg *log.Logger, al Alerter) *Sender {
	if batch < 1 {
		batch = 1000
	}
	return &Sender{db: db, mailer: m, actor: NewActor(db, t), batch: batch, log: lg, alerts: al,
		results: make(chan result, 10000), done: make(chan struct{})}
}

// Start marks sends stuck in queued (a crash between push and result)
// failed for good, and starts recording results.
func (s *Sender) Start(ctx context.Context) error {
	res, err := s.db.ExecContext(ctx, `UPDATE sequence_sends SET status = 'failed', next_attempt_at = NULL,
		error = 'interrupted: the result of the send is unknown, so it is not sent again'
		WHERE status = 'queued' AND queued_at < NOW() - MAKE_INTERVAL(secs => $1)`, stuckAfter.Seconds())
	if err != nil {
		return fmt.Errorf("error recovering queued sends: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.log.Printf("automation: %d sequence send(s) were interrupted and marked failed", n)
	}
	s.wg.Add(1)
	go s.record()
	return nil
}

// Close stops recording results, after recording those already received.
// Results arriving later are dropped; those sends stay queued until the
// next start marks them failed. Call it after the campaign manager has been
// closed, so results it reported meanwhile are recorded.
func (s *Sender) Close() {
	close(s.done)
	s.wg.Wait()
}

// onDone is the messenger callback for a send. It runs on upstream's
// message worker, so it waits at most resultWait for the recorder.
func (s *Sender) onDone(id int64) func(error) {
	return func(err error) {
		t := time.NewTimer(resultWait)
		defer t.Stop()
		select {
		case s.results <- result{id, err}:
		case <-s.done:
			s.log.Printf("automation: stopping: the result of sequence send %d isn't recorded", id)
		case <-t.C:
			s.log.Printf("automation: the result of sequence send %d was dropped (the recorder is behind)", id)
		}
	}
}

// record records send results as they arrive, and those received before
// Close.
func (s *Sender) record() {
	defer s.wg.Done()
	rec := func(r result) {
		if err := s.recordResult(context.Background(), r.sendID, r.err); err != nil {
			s.log.Printf("automation: error recording sequence send %d: %v", r.sendID, err)
		}
	}
	for {
		select {
		case <-s.done:
			for {
				select {
				case r := <-s.results:
					rec(r)
				default:
					return
				}
			}
		case r := <-s.results:
			rec(r)
		}
	}
}

// Run is one send pass: retries due, then steps due. It returns the
// number of e-mails pushed.
func (s *Sender) Run(ctx context.Context) (int, error) {
	n, err := s.retry(ctx)
	if err != nil {
		return n, err
	}
	for range maxBatchesPerPass {
		m, claimed, err := s.sendDue(ctx)
		n += m
		if err != nil || claimed < s.batch {
			return n, err
		}
	}
	return n, nil
}

// step is a sequence step as the sender sees it.
type step struct {
	ID         int             `db:"id"`
	SequenceID int             `db:"sequence_id"`
	Position   int             `db:"position"`
	Status     string          `db:"status"`
	Delay      int64           `db:"delay"`
	Conditions json.RawMessage `db:"send_conditions"`
	CampaignID int             `db:"campaign_id"`
}

// claimed is a claimed enrollment with what decides its fate.
type claimed struct {
	ID           int64  `db:"id"`
	SequenceID   int    `db:"sequence_id"`
	SubscriberID int    `db:"subscriber_id"`
	LastPos      int    `db:"last_position_sent"`
	SubStatus    string `db:"sub_status"`
	ListStatus   string `db:"list_status"` // "" if not on the list
	Receives     bool   `db:"receives"`
}

// queuedSend is a send to push after the claim commits.
type queuedSend struct {
	ID           int64  `db:"id"`
	CampaignID   int    `db:"campaign_id"`
	SubscriberID int    `db:"subscriber_id"`
	Status       string `db:"status"`
}

// sendDue claims up to a batch of due enrollments, advances them and sends
// their steps. It returns the e-mails pushed and enrollments claimed.
func (s *Sender) sendDue(ctx context.Context) (int, int, error) {
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	// Share-lock the sequences with due enrollments (step changes lock
	// them for update, so a reorder never interleaves with a claim).
	var seqIDs []int
	if err := tx.SelectContext(ctx, &seqIDs, `SELECT s.id FROM sequences s
		WHERE s.status = 'active' AND EXISTS (SELECT 1 FROM sequence_enrollments e
			WHERE e.sequence_id = s.id AND e.status = 'active' AND e.next_send_at <= NOW())
		ORDER BY s.id FOR SHARE OF s SKIP LOCKED`); err != nil {
		return 0, 0, err
	}
	if len(seqIDs) == 0 {
		return 0, 0, nil
	}

	var cl []claimed
	if err := tx.SelectContext(ctx, &cl, `
WITH due AS (
    SELECT e.id FROM sequence_enrollments e
    WHERE e.sequence_id = ANY($1::INT[]) AND e.status = 'active' AND e.next_send_at <= NOW()
    ORDER BY e.next_send_at LIMIT $2
    FOR UPDATE OF e SKIP LOCKED
)
SELECT e.id, e.sequence_id, e.subscriber_id, e.last_position_sent,
    sub.status::TEXT AS sub_status, COALESCE(sl.status::TEXT, '') AS list_status,
    COALESCE(`+receives+`, FALSE) AS receives
FROM due JOIN sequence_enrollments e ON e.id = due.id
JOIN sequences q ON q.id = e.sequence_id
JOIN subscribers sub ON sub.id = e.subscriber_id
LEFT JOIN subscriber_lists sl ON sl.subscriber_id = e.subscriber_id AND sl.list_id = q.list_id
LEFT JOIN lists l ON l.id = sl.list_id`, pq.Array(seqIDs), s.batch); err != nil {
		return 0, 0, err
	}
	if len(cl) == 0 {
		return 0, 0, nil
	}
	claimedN := len(cl)

	// Hold the claimed subscribers against deletion now (sends and events
	// reference them), skipping any being deleted: a subscriber delete
	// locks the subscriber and then its enrollments, so waiting for it here
	// while holding enrollments could deadlock. Skipped enrollments go
	// with their subscriber.
	subIDs := make([]int, len(cl))
	for i, e := range cl {
		subIDs[i] = e.SubscriberID
	}
	var held []int
	if err := tx.SelectContext(ctx, &held, `SELECT id FROM subscribers WHERE id = ANY($1::INT[]) ORDER BY id
		FOR KEY SHARE SKIP LOCKED`, pq.Array(subIDs)); err != nil {
		return 0, claimedN, err
	}
	isHeld := make(map[int]bool, len(held))
	for _, id := range held {
		isHeld[id] = true
	}
	kept := cl[:0]
	for _, e := range cl {
		if isHeld[e.SubscriberID] {
			kept = append(kept, e)
		}
	}
	cl = kept

	seqs, err := loadSeqs(ctx, tx, "active")
	if err != nil {
		return 0, claimedN, err
	}
	var steps []step
	if err := tx.SelectContext(ctx, &steps, `SELECT id, sequence_id, position, status::TEXT AS status,
		EXTRACT(EPOCH FROM MAKE_INTERVAL(
			mins => CASE WHEN delay_unit = 'minutes' THEN delay_value ELSE 0 END,
			hours => CASE WHEN delay_unit = 'hours' THEN delay_value ELSE 0 END,
			days => CASE WHEN delay_unit = 'days' THEN delay_value ELSE 0 END))::BIGINT AS delay,
		COALESCE(send_conditions, 'null') AS send_conditions, campaign_id
		FROM sequence_steps WHERE sequence_id = ANY($1::INT[]) AND status != 'archived'
		ORDER BY sequence_id, position`, pq.Array(seqIDs)); err != nil {
		return 0, claimedN, err
	}
	stepsOf := map[int][]step{}
	for _, st := range steps {
		stepsOf[st.SequenceID] = append(stepsOf[st.SequenceID], st)
	}

	p := plan{now: time.Now(), stops: map[string][]int64{}}

	// Checks that end an enrollment, before anything is sent.
	bySeq := map[int][]claimed{}
	for _, e := range cl {
		switch {
		case e.SubStatus == "blocklisted":
			p.stops["blocklisted"] = append(p.stops["blocklisted"], e.ID)
		case e.ListStatus == "":
			p.stops["list_removed"] = append(p.stops["list_removed"], e.ID)
		case e.ListStatus == "unsubscribed":
			p.stops["unsubscribed"] = append(p.stops["unsubscribed"], e.ID)
		case !e.Receives:
			// Unconfirmed on a double opt-in list (confirmed earlier,
			// since moved back): it no longer receives the list's e-mail.
			p.stops["list_removed"] = append(p.stops["list_removed"], e.ID)
		default:
			bySeq[e.SequenceID] = append(bySeq[e.SequenceID], e)
		}
	}
	for reason, ids := range p.stops {
		if err := stop(ctx, tx, ids, reason); err != nil {
			return 0, claimedN, err
		}
	}

	// Per sequence, in ID order, each in a savepoint: a sequence whose
	// conditions fail is put off for an hour (logged), not allowed to fail
	// or hold up the others.
	ids := make([]int, 0, len(bySeq))
	for id := range bySeq {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	var alerts []pendingAlert
	for _, seqID := range ids {
		es, q := bySeq[seqID], seqs[seqID]
		if q == nil {
			continue
		}
		// Outside the send window (after a shift on resume, or a window
		// changed since these fell due): wait for it.
		if next := q.win.Next(p.now); next.After(p.now.Add(time.Minute)) {
			if err := postpone(ctx, tx, es, next.Sub(p.now)); err != nil {
				return 0, claimedN, err
			}
			continue
		}
		var sp plan
		err := q.broken
		if err == nil {
			err = savepoint(ctx, tx, func() error {
				var err error
				sp, err = planSeq(ctx, tx, q, es, stepsOf[seqID], p.now)
				return err
			})
		}
		if transient(err) {
			return 0, claimedN, err // Rolled back; claimed again next pass.
		}
		if err != nil {
			s.log.Printf("automation: sequence %d: its e-mails are put off for an hour: %v", seqID, err)
			alerts = append(alerts, pendingAlert{AlertSequence(seqID),
				fmt.Sprintf("Sequence %d can't send: %v. Its e-mails are put off an hour at a time until it's fixed.", seqID, err)})
			if err := postpone(ctx, tx, es, time.Hour); err != nil {
				return 0, claimedN, err
			}
			continue
		}
		p.merge(sp)
	}

	queued, err := p.apply(ctx, tx)
	if err != nil {
		return 0, claimedN, err
	}
	if err := tx.Commit(); err != nil {
		return 0, claimedN, err
	}
	raiseAll(ctx, s.alerts, alerts, s.log)

	return s.push(ctx, queued), claimedN, nil
}

// nextStep is the first step (not archived) after position pos.
func nextStep(steps []step, pos int) (step, bool) {
	for _, st := range steps {
		if st.Position > pos {
			return st, true
		}
	}
	return step{}, false
}

// pendingAlert is an alert to raise once a transaction is over (raising
// takes another connection; never while holding the worker's locks).
type pendingAlert struct{ kind, msg string }

// raiseAll raises pending alerts (al may be nil).
func raiseAll(ctx context.Context, al Alerter, as []pendingAlert, lg *log.Logger) {
	if al == nil {
		return
	}
	for _, a := range as {
		if err := al.Raise(ctx, a.kind, a.msg); err != nil {
			lg.Printf("automation: error raising an alert: %v", err)
		}
	}
}

// planSeq decides the claimed enrollments es of sequence q: goal and exit
// conditions first, then each enrollment's next step (skipped if paused or
// its send conditions don't hold) or the end of the sequence.
func planSeq(ctx context.Context, tx *sqlx.Tx, q *seq, es []claimed, steps []step, now time.Time) (plan, error) {
	p := plan{now: now}
	subs := make([]int, len(es))
	for i, e := range es {
		subs[i] = e.SubscriberID
	}
	ended, err := checkExitAndGoal(ctx, tx, q, subs)
	if err != nil {
		return p, err
	}

	atStep := map[int][]claimed{}
	for _, e := range es {
		if ended[e.ID] {
			continue
		}
		st, ok := nextStep(steps, e.LastPos)
		if !ok {
			p.complete(e)
			continue
		}
		atStep[st.ID] = append(atStep[st.ID], e)
	}
	for _, st := range steps {
		es := atStep[st.ID]
		if len(es) == 0 {
			continue
		}
		pass := map[int]bool{}
		if st.Status == "active" && string(st.Conditions) != "null" {
			subs := make([]int, len(es))
			for i, e := range es {
				subs[i] = e.SubscriberID
			}
			m, err := matching(ctx, tx, q, st.Conditions, subs, "")
			if err != nil {
				return p, fmt.Errorf("send conditions of step %d: %w", st.ID, err)
			}
			for _, x := range m {
				pass[x.SubscriberID] = true
			}
		}
		for _, e := range es {
			switch {
			case st.Status == "paused":
				p.skip(e, st, "step_paused")
			case string(st.Conditions) != "null" && !pass[e.SubscriberID]:
				p.skip(e, st, "condition")
			default:
				p.send(e, st)
			}
			p.advance(e, st, steps, q.win)
		}
	}
	return p, nil
}

// postpone puts enrollments off by d.
func postpone(ctx context.Context, tx *sqlx.Tx, es []claimed, d time.Duration) error {
	ids := make([]int64, len(es))
	for i, e := range es {
		ids[i] = e.ID
	}
	_, err := tx.ExecContext(ctx, `UPDATE sequence_enrollments SET next_send_at = NOW() + MAKE_INTERVAL(secs => $2), updated_at = NOW()
		WHERE id = ANY($1::BIGINT[])`, pq.Array(ids), d.Seconds())
	return err
}

// plan collects a claim's outcome, applied in one go.
type plan struct {
	now   time.Time
	stops map[string][]int64

	sendEnr, sendStep, sendSub, sendCamp []int64
	skipReason                           []string

	advID      []int64
	advPos     []int
	advNext    []*time.Time
	completeID []int64
}

func (p *plan) add(e claimed, st step, reason string) {
	p.sendEnr = append(p.sendEnr, e.ID)
	p.sendStep = append(p.sendStep, int64(st.ID))
	p.sendSub = append(p.sendSub, int64(e.SubscriberID))
	p.sendCamp = append(p.sendCamp, int64(st.CampaignID))
	p.skipReason = append(p.skipReason, reason)
}

func (p *plan) send(e claimed, st step)                { p.add(e, st, "") }
func (p *plan) skip(e claimed, st step, reason string) { p.add(e, st, reason) }

// advance moves e past step st: to the next step's time (its delay from
// now, in the window), or to the end of the sequence.
func (p *plan) advance(e claimed, st step, steps []step, w Window) {
	next, ok := nextStep(steps, st.Position)
	if !ok {
		p.advID = append(p.advID, e.ID)
		p.advPos = append(p.advPos, st.Position)
		p.advNext = append(p.advNext, nil)
		p.completeID = append(p.completeID, e.ID)
		return
	}
	t := w.Next(p.now.Add(time.Duration(next.Delay) * time.Second))
	p.advID = append(p.advID, e.ID)
	p.advPos = append(p.advPos, st.Position)
	p.advNext = append(p.advNext, &t)
}

// complete ends an enrollment with nothing left to send.
func (p *plan) complete(e claimed) {
	p.advID = append(p.advID, e.ID)
	p.advPos = append(p.advPos, e.LastPos)
	p.advNext = append(p.advNext, nil)
	p.completeID = append(p.completeID, e.ID)
}

// apply writes the plan: sends (queued or skipped), enrollment moves and
// completions. It returns the queued sends.
func (p *plan) apply(ctx context.Context, tx *sqlx.Tx) ([]queuedSend, error) {
	var queued []queuedSend
	if len(p.sendEnr) > 0 {
		// A send already recorded for an enrollment and step (a step moved
		// after it was sent) is never sent again.
		if err := tx.SelectContext(ctx, &queued, `
INSERT INTO sequence_sends (enrollment_id, step_id, subscriber_id, campaign_id, status, skip_reason)
    SELECT e, st, sub, camp, (CASE WHEN reason = '' THEN 'queued' ELSE 'skipped' END)::sequence_send_status, NULLIF(reason, '')
    FROM UNNEST($1::BIGINT[], $2::BIGINT[], $3::BIGINT[], $4::BIGINT[], $5::TEXT[]) AS x(e, st, sub, camp, reason)
ON CONFLICT (enrollment_id, step_id) DO NOTHING
RETURNING id, campaign_id, subscriber_id, status`,
			pq.Array(p.sendEnr), pq.Array(p.sendStep), pq.Array(p.sendSub), pq.Array(p.sendCamp), pq.Array(p.skipReason)); err != nil {
			return nil, err
		}
	}

	if len(p.advID) > 0 {
		strs := make([]string, len(p.advNext))
		for i, t := range p.advNext {
			if t != nil {
				strs[i] = t.UTC().Format(time.RFC3339Nano)
			}
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE sequence_enrollments e SET last_position_sent = x.pos,
    next_send_at = NULLIF(x.next, '')::TIMESTAMPTZ, updated_at = NOW()
FROM UNNEST($1::BIGINT[], $2::INT[], $3::TEXT[]) AS x(id, pos, next)
WHERE e.id = x.id`, pq.Array(p.advID), pq.Array(p.advPos), pq.Array(strs)); err != nil {
			return nil, err
		}
	}

	if len(p.completeID) > 0 {
		if _, err := tx.ExecContext(ctx, `
WITH c AS (
    UPDATE sequence_enrollments e SET status = 'completed', completed_at = NOW(), next_send_at = NULL, updated_at = NOW()
    FROM sequences q WHERE q.id = e.sequence_id AND e.id = ANY($1::BIGINT[]) AND e.status = 'active'
    RETURNING e.sequence_id, e.subscriber_id, q.brand_id
)
INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref)
    SELECT brand_id, subscriber_id, 'sequence_completed', JSONB_BUILD_OBJECT('sequence_id', sequence_id) FROM c`,
			pq.Array(p.completeID)); err != nil {
			return nil, err
		}
	}

	out := queued[:0]
	for _, q := range queued {
		if q.Status == "queued" {
			out = append(out, q)
		}
	}
	return out, nil
}

// push sends queued sends. When the message queue is busy (or the worker
// stops), the rest are put back for a retry shortly, without counting an
// attempt; other errors are failed attempts. It returns the number pushed.
func (s *Sender) push(ctx context.Context, qs []queuedSend) int {
	n := 0
	for i, q := range qs {
		if ctx.Err() != nil {
			s.requeue(qs[i:])
			break
		}
		// Only a push that didn't happen is put back: a pushed e-mail
		// waits for its result, whatever happens to ctx meanwhile.
		err := s.mailer.Send(ctx, q.CampaignID, q.SubscriberID, s.onDone(q.ID))
		if errors.Is(err, ErrBusy) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			s.requeue(qs[i:])
			break
		}
		if err != nil {
			if err := s.recordResult(context.Background(), q.ID, err); err != nil {
				s.log.Printf("automation: error recording sequence send %d: %v", q.ID, err)
			}
			continue
		}
		n++
	}
	return n
}

// requeue puts sends that couldn't be queued back for a retry shortly,
// without counting an attempt.
func (s *Sender) requeue(qs []queuedSend) {
	ids := make([]int64, len(qs))
	for i, q := range qs {
		ids[i] = q.ID
	}
	if _, err := s.db.Exec(`UPDATE sequence_sends SET status = 'failed', next_attempt_at = NOW() + MAKE_INTERVAL(secs => $2),
		error = 'not sent yet: the message queue was busy'
		WHERE id = ANY($1::BIGINT[]) AND status = 'queued'`, pq.Array(ids), busyRetry.Seconds()); err != nil {
		s.log.Printf("automation: error putting back %d sequence send(s): %v", len(ids), err)
	}
}

// errorCode is the SMTP reply code in an error ("" if none).
func errorCode(err error) string {
	return smtpCode(err.Error())
}

// recordResult marks a send sent (counting it on its campaign, writing a
// step_sent event and running its step's actions) or failed (with a retry
// time while attempts remain).
func (s *Sender) recordResult(ctx context.Context, id int64, sendErr error) error {
	if sendErr != nil {
		msg := sendErr.Error()
		if len(msg) > 1000 {
			msg = msg[:1000]
		}
		var pe permanentError
		permanent := errors.As(sendErr, &pe)
		res, err := s.db.ExecContext(ctx, `UPDATE sequence_sends SET status = 'failed', attempts = attempts + 1,
			error = $2, error_code = NULLIF($3, ''),
			next_attempt_at = (CASE WHEN $7 THEN NULL ELSE (CASE attempts + 1 WHEN 1 THEN NOW() + MAKE_INTERVAL(secs => $4)
				WHEN 2 THEN NOW() + MAKE_INTERVAL(secs => $5) WHEN 3 THEN NOW() + MAKE_INTERVAL(secs => $6) ELSE NULL END) END)
			WHERE id = $1 AND status = 'queued'`,
			id, msg, errorCode(sendErr), retryAfter[0].Seconds(), retryAfter[1].Seconds(), retryAfter[2].Seconds(), permanent)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 && s.alerts != nil {
			s.alerts.Result(sendErr)
		}
		return nil
	}
	if s.alerts != nil {
		s.alerts.Result(nil)
	}

	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var sent struct {
		BrandID      int             `db:"brand_id"`
		SubscriberID int             `db:"subscriber_id"`
		StepID       int             `db:"step_id"`
		SequenceID   int             `db:"sequence_id"`
		Actions      json.RawMessage `db:"on_send_actions"`
	}
	if err := tx.GetContext(ctx, &sent, `
WITH s AS (
    UPDATE sequence_sends SET status = 'sent', sent_at = NOW(), attempts = attempts + 1, error = NULL, next_attempt_at = NULL
    WHERE id = $1 AND status = 'queued'
    RETURNING step_id, subscriber_id, campaign_id
),
c AS (
    UPDATE campaigns SET sent = sent + 1, to_send = to_send + 1 FROM s WHERE campaigns.id = s.campaign_id
)
SELECT q.brand_id, s.subscriber_id, s.step_id, q.id AS sequence_id, COALESCE(st.on_send_actions, 'null') AS on_send_actions
FROM s JOIN sequence_steps st ON st.id = s.step_id JOIN sequences q ON q.id = st.sequence_id`, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil // Not queued any more (already recorded).
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref)
		VALUES ($1, $2, 'step_sent', JSONB_BUILD_OBJECT('sequence_id', $3::INT, 'step_id', $4::INT))`,
		sent.BrandID, sent.SubscriberID, sent.SequenceID, sent.StepID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	acts, err := actions.Parse(sent.Actions)
	if err != nil {
		return fmt.Errorf("actions of step %d: %w", sent.StepID, err)
	}
	ref := fmt.Sprintf("step:%d", sent.StepID)
	for _, err := range s.actor.Run(ctx, acts, sent.BrandID, sent.SubscriberID, tags.SourceSequence, "trigger", ref) {
		s.log.Printf("automation: step %d, subscriber %d: %v", sent.StepID, sent.SubscriberID, err)
	}
	return nil
}

// retry re-sends failed sends whose retry time has come, if their
// subscriber still receives the sequence's list; others fail for good.
func (s *Sender) retry(ctx context.Context) (int, error) {
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var due []struct {
		queuedSend
		OK         bool `db:"ok"`
		SequenceID int  `db:"sequence_id"`
	}
	if err := tx.SelectContext(ctx, &due, `
WITH d AS (
    -- Retries wait while their sequence is paused.
    SELECT ss.id FROM sequence_sends ss
    JOIN sequence_enrollments e ON e.id = ss.enrollment_id
    JOIN sequences q ON q.id = e.sequence_id AND q.status = 'active'
    WHERE ss.status = 'failed' AND ss.next_attempt_at <= NOW()
    ORDER BY ss.next_attempt_at LIMIT $1 FOR UPDATE OF ss SKIP LOCKED
)
SELECT ss.id, ss.campaign_id, ss.subscriber_id, ss.status::TEXT AS status, q.id AS sequence_id,
    (sub.status != 'blocklisted' AND COALESCE(`+receives+`, FALSE) AND e.status IN ('active', 'completed')
        AND st.status = 'active') AS ok
FROM d JOIN sequence_sends ss ON ss.id = d.id
JOIN sequence_steps st ON st.id = ss.step_id
JOIN sequence_enrollments e ON e.id = ss.enrollment_id
JOIN sequences q ON q.id = e.sequence_id
JOIN subscribers sub ON sub.id = ss.subscriber_id
LEFT JOIN subscriber_lists sl ON sl.subscriber_id = ss.subscriber_id AND sl.list_id = q.list_id
LEFT JOIN lists l ON l.id = sl.list_id`, s.batch); err != nil {
		return 0, err
	}
	if len(due) == 0 {
		return 0, nil
	}

	seqs, err := loadSeqs(ctx, tx, "active")
	if err != nil {
		return 0, err
	}

	// A retry outside its sequence's send window waits for the window.
	now := time.Now()
	var retry, drop, laterIDs []int64
	var later []string
	var qs []queuedSend
	for _, d := range due {
		if !d.OK {
			drop = append(drop, d.ID)
			continue
		}
		if q := seqs[d.SequenceID]; q != nil {
			if next := q.win.Next(now); next.After(now.Add(time.Minute)) {
				laterIDs = append(laterIDs, d.ID)
				later = append(later, next.UTC().Format(time.RFC3339Nano))
				continue
			}
		}
		retry = append(retry, d.ID)
		qs = append(qs, d.queuedSend)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sequence_sends ss SET next_attempt_at = x.at::TIMESTAMPTZ
		FROM UNNEST($1::BIGINT[], $2::TEXT[]) AS x(id, at) WHERE ss.id = x.id`, pq.Array(laterIDs), pq.Array(later)); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sequence_sends SET status = 'queued', queued_at = NOW(), next_attempt_at = NULL
		WHERE id = ANY($1::BIGINT[])`, pq.Array(retry)); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sequence_sends SET next_attempt_at = NULL,
		error = COALESCE(error, '') || ' (not retried: the subscriber no longer receives the sequence, or the step is paused or archived)'
		WHERE id = ANY($1::BIGINT[])`, pq.Array(drop)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return s.push(ctx, qs), nil
}

// merge adds another plan's sends and moves.
func (p *plan) merge(o plan) {
	p.sendEnr = append(p.sendEnr, o.sendEnr...)
	p.sendStep = append(p.sendStep, o.sendStep...)
	p.sendSub = append(p.sendSub, o.sendSub...)
	p.sendCamp = append(p.sendCamp, o.sendCamp...)
	p.skipReason = append(p.skipReason, o.skipReason...)
	p.advID = append(p.advID, o.advID...)
	p.advPos = append(p.advPos, o.advPos...)
	p.advNext = append(p.advNext, o.advNext...)
	p.completeID = append(p.completeID, o.completeID...)
}
