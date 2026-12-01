package automation

import (
	"context"
	"fmt"
	"log"
	"sort"

	"github.com/jmoiron/sqlx"
)

// The enroller reads subscriber events (cursor CursorEnroller) and:
//
//   - enrolls subscribers in active (and paused) sequences their event triggers: a
//     subscription (on_subscribe), a confirmation (on_confirm, and
//     on_subscribe on double opt-in lists, whose subscribers only receive
//     e-mail once confirmed), or a tag (tag_added). Only events at or after
//     a sequence's activation count;
//   - stops current enrollments in the sequences of a list the subscriber
//     unsubscribed from;
//   - re-checks the goal and exit conditions of the subscriber's current
//     enrollments, so a purchase stops a sequence straight away.

// CursorEnroller is the enroller's event cursor.
const CursorEnroller = "enroller"

// Enroller is the worker's enrolment pass.
type Enroller struct {
	db    *sqlx.DB
	batch int
	log   *log.Logger

	// Alerts, if set, is told about sequences whose conditions can't be
	// used.
	Alerts Alerter

	// pending are alerts raised by a batch, raised after it commits.
	pending []pendingAlert
}

// NewEnroller returns an enroller reading batch events at a time.
func NewEnroller(db *sqlx.DB, batch int, lg *log.Logger) *Enroller {
	if batch < 1 {
		batch = 1000
	}
	return &Enroller{db: db, batch: batch, log: lg}
}

// Start creates the enroller's cursor at the start of the event log, so
// sequences activated before the worker first ran still get the
// subscriptions since their activation, and resets it if the database was
// restored into a new cluster.
func (e *Enroller) Start(ctx context.Context) error {
	if err := StartCursor(ctx, e.db, CursorEnroller, true); err != nil {
		return err
	}
	reset, err := CheckCursor(ctx, e.db, CursorEnroller)
	if reset {
		e.log.Printf("automation: the event cursor was ahead of this database (restored?) and was reset to now; events since the restore may have been missed")
	}
	return err
}

// Run is one enrolment pass. It returns the number of events read.
func (e *Enroller) Run(ctx context.Context) (int, error) {
	total := 0
	for range maxBatchesPerPass {
		e.pending = nil
		n, err := ConsumeEvents(ctx, e.db, CursorEnroller, e.batch, e.handle)
		raiseAll(ctx, e.Alerts, e.pending, e.log)
		total += n
		if err != nil {
			return total, fmt.Errorf("error enrolling: %w", err)
		}
		if n < e.batch {
			break
		}
	}
	return total, nil
}

// handle applies one batch of events.
func (e *Enroller) handle(ctx context.Context, tx *sqlx.Tx, evs []Event) error {
	// Lock, then read: settings edited meanwhile are read as committed.
	if _, err := tx.ExecContext(ctx, `SELECT id FROM sequences WHERE status IN ('active', 'paused')
		ORDER BY id FOR KEY SHARE`); err != nil {
		return err
	}
	seqs, err := loadSeqs(ctx, tx, "active", "paused")
	if err != nil {
		return err
	}
	if len(seqs) == 0 {
		return nil
	}
	order := sortedIDs(seqs)
	// A sequence whose conditions can't be used is skipped (and its events
	// with it), not allowed to block every other sequence.
	for _, id := range order {
		if s := seqs[id]; s.broken != nil {
			e.log.Printf("automation: sequence %d is skipped: its conditions can't be used: %v", id, s.broken)
			e.alert(ctx, id, fmt.Sprintf("Sequence %d's conditions can't be used (%v), so it enrolls nobody until they're fixed.", id, s.broken))
			delete(seqs, id)
		}
	}

	var (
		byList = map[int][]*seq{}
		byTag  = map[int][]*seq{}
		cands  = map[int][]candidate{}
		unsubs = map[int][]int{} // list -> subscribers
		subs   = map[int]bool{}  // subscribers with any event
	)
	for _, s := range seqs {
		byList[s.ListID] = append(byList[s.ListID], s)
		if s.Trigger == "tag_added" {
			byTag[s.TriggerTagID] = append(byTag[s.TriggerTagID], s)
		}
	}

	// Paused sequences enroll too: their subscribers wait until it's
	// resumed (with overdue e-mails sent or shifted, as chosen then).
	add := func(s *seq, ev Event, mode string) {
		if s.ActivatedAt == nil || ev.CreatedAt.Before(*s.ActivatedAt) || ev.BrandID != s.BrandID {
			return
		}
		cands[s.ID] = append(cands[s.ID], candidate{
			SubscriberID: ev.SubscriberID, At: ev.CreatedAt, Mode: mode, Ref: fmt.Sprintf("event:%d", ev.ID),
		})
	}

	for _, ev := range evs {
		subs[ev.SubscriberID] = true
		r := ev.ParseRef()

		switch ev.Type {
		case "subscribed":
			for _, s := range byList[r.ListID] {
				// On a double opt-in list, wait for the confirmation.
				if s.Trigger != "on_subscribe" || s.ListOptin == "double" {
					continue
				}
				add(s, ev, subscribeMode(s, r))
			}

		case "confirmed":
			for _, s := range byList[r.ListID] {
				if s.Trigger == "on_confirm" || (s.Trigger == "on_subscribe" && s.ListOptin == "double") {
					add(s, ev, subscribeMode(s, r))
				}
			}

		case "tag_added":
			for _, s := range byTag[r.TagID] {
				add(s, ev, modeNormal)
			}

		case "unsubscribed":
			unsubs[r.ListID] = append(unsubs[r.ListID], ev.SubscriberID)
		}
	}

	// Per sequence, in ID order, each in a savepoint: an error in one
	// sequence is logged and doesn't stop the others.
	list := make([]int, 0, len(subs))
	for id := range subs {
		list = append(list, id)
	}
	sort.Ints(list)
	for _, id := range order {
		s, ok := seqs[id]
		if !ok {
			continue
		}
		if err := savepoint(ctx, tx, func() error { return e.apply(ctx, tx, s, unsubs[s.ListID], cands[id], list) }); err != nil {
			// A transient error (deadlock, timeout) retries the batch;
			// anything else would fail again, so the sequence skips
			// these events.
			if transient(err) {
				return err
			}
			e.log.Printf("automation: sequence %d: these events are skipped for it: %v", id, err)
			e.alert(ctx, id, fmt.Sprintf("Sequence %d couldn't process events (%v); they were skipped for it.", id, err))
		}
	}
	return nil
}

// apply applies a batch's events to one sequence: unsubscribes stop, then
// new enrollments, then goals and exit conditions for everyone with an
// event.
func (e *Enroller) apply(ctx context.Context, tx *sqlx.Tx, s *seq, unsubs []int, cands []candidate, subs []int) error {
	if len(unsubs) > 0 {
		var stopIDs []int64
		if err := tx.SelectContext(ctx, &stopIDs, `SELECT id FROM sequence_enrollments
			WHERE sequence_id = $1 AND subscriber_id = ANY($2::INT[]) AND status IN ('active', 'paused')`,
			s.ID, intArray(unsubs)); err != nil {
			return err
		}
		if err := stop(ctx, tx, stopIDs, "unsubscribed"); err != nil {
			return err
		}
	}
	if _, err := enroll(ctx, tx, s, cands, "trigger"); err != nil {
		return err
	}
	if string(s.Goal) == "null" && string(s.Exit) == "null" {
		return nil
	}
	_, err := checkExitAndGoal(ctx, tx, s, subs)
	return err
}

// alert queues a sequence's alert, raised after the batch.
func (e *Enroller) alert(_ context.Context, seqID int, msg string) {
	e.pending = append(e.pending, pendingAlert{AlertSequence(seqID), msg})
}

// subscribeMode is how a subscription or confirmation event may enroll: a
// resubscribe (from unsubscribed) restarts the sequence or, with
// on_resubscribe=ignore, only enrolls someone never enrolled.
func subscribeMode(s *seq, r EventRef) string {
	if r.From != "unsubscribed" {
		return modeNormal
	}
	if s.OnResubscribe == "restart" {
		return modeRestart
	}
	return modeFresh
}
