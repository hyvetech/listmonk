package automation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/actions"
	"github.com/knadh/listmonk/internal/conditions"
	"github.com/knadh/listmonk/internal/rules"
	"github.com/lib/pq"
)

// The rule engine reads subscriber events (cursor CursorRules) and fires
// the enabled rules whose trigger each event matches: of the rule's brand,
// since the rule was enabled. For each, in the transaction that moves the
// cursor, it:
//
//   - skips the subscriber once the rule has run max_runs_per_subscriber
//     times for them, or if they don't match its conditions;
//   - records a capped run (and raises an alert) if the actions would take
//     the subscriber's rule actions in the brand over the hourly cap;
//   - otherwise records the run and runs the actions, each in a savepoint
//     (a failed one is rolled back alone and recorded on the run).
//
// A rule runs at most once per event (rule_runs is unique per rule and
// event). Events its actions write are read on a later batch, so chains
// work and loops are held back by the limits.

// CursorRules is the rule engine's event cursor.
const CursorRules = "rules"

// RuleEngine is the worker's rule pass.
type RuleEngine struct {
	db      *sqlx.DB
	actor   *Actor
	batch   int
	hourCap int
	log     *log.Logger

	// Alerts, if set, is told when a subscriber hits the hourly cap.
	Alerts Alerter

	pending []pendingAlert
}

// NewRuleEngine returns a rule engine reading batch events at a time, with
// hourCap rule actions per subscriber and brand per hour.
func NewRuleEngine(db *sqlx.DB, actor *Actor, batch, hourCap int, lg *log.Logger) *RuleEngine {
	if batch < 1 {
		batch = 1000
	}
	if hourCap < 1 {
		hourCap = 20
	}
	return &RuleEngine{db: db, actor: actor, batch: batch, hourCap: hourCap, log: lg}
}

// Start creates the engine's cursor at the current end of the event log
// (events from before rules existed never fire them), and resets it if
// the database was restored into a new cluster.
func (e *RuleEngine) Start(ctx context.Context) error {
	if err := StartCursor(ctx, e.db, CursorRules, false); err != nil {
		return err
	}
	reset, err := CheckCursor(ctx, e.db, CursorRules)
	if reset {
		e.log.Printf("automation: the rule cursor was ahead of this database (restored?) and was reset to now; events since the restore may have been missed")
	}
	return err
}

// Run is one rule pass. It returns the number of events read.
func (e *RuleEngine) Run(ctx context.Context) (int, error) {
	total := 0
	for range maxBatchesPerPass {
		e.pending = nil
		n, err := ConsumeEvents(ctx, e.db, CursorRules, e.batch, e.handle)
		raiseAll(ctx, e.Alerts, e.pending, e.log)
		total += n
		if err != nil {
			return total, fmt.Errorf("error running rules: %w", err)
		}
		if n < e.batch {
			break
		}
	}
	return total, nil
}

// firing is a rule fired by an event.
type firing struct {
	rule *rules.Rule
	acts []actions.Action
	ev   Event
}

// ruleEvent is an event as rule triggers see it.
func ruleEvent(ev Event) rules.Event {
	r := ev.ParseRef()
	return rules.Event{Type: ev.Type, BrandID: ev.BrandID, CreatedAt: ev.CreatedAt, ListID: r.ListID, TagID: r.TagID,
		SequenceID: r.SequenceID, StepID: r.StepID, CampaignID: r.CampaignID, URL: r.URL}
}

// handle fires the rules for one batch of events.
func (e *RuleEngine) handle(ctx context.Context, tx *sqlx.Tx, evs []Event) error {
	all, err := rules.LoadEnabled(ctx, tx)
	if err != nil {
		return err
	}
	if len(all) == 0 {
		return nil
	}
	byType := map[string][]*rules.Rule{}
	for i := range all {
		byType[all[i].TriggerType] = append(byType[all[i].TriggerType], &all[i])
	}

	var (
		fired   []firing
		listIDs []int
		seqIDs  []int
	)
	for _, ev := range evs {
		re := ruleEvent(ev)
		for _, r := range byType[ev.Type] {
			if !r.Fires(re) {
				continue
			}
			acts := r.ParsedActions()
			fired = append(fired, firing{rule: r, acts: acts, ev: ev})
			for _, a := range acts {
				if a.ListID != 0 {
					listIDs = append(listIDs, a.ListID)
				}
				if a.SequenceID != 0 {
					seqIDs = append(seqIDs, a.SequenceID)
				}
			}
		}
	}
	if len(fired) == 0 {
		return nil
	}

	// Lock what the actions change in the order every change takes it:
	// lists, then sequences (then enrollments, as the actions run).
	seqs, err := lockForActions(ctx, tx, listIDs, seqIDs)
	if err != nil {
		return err
	}

	for _, f := range fired {
		err := savepoint(ctx, tx, func() error { return e.fire(ctx, tx, f, seqs) })
		if err == nil {
			continue
		}
		// A transient error (deadlock, timeout) retries the batch; anything
		// else would fail again, so the run is recorded as failed.
		if transient(err) {
			return err
		}
		e.log.Printf("automation: rule %d, event %d: %v", f.rule.ID, f.ev.ID, err)
		if err := savepoint(ctx, tx, func() error {
			return recordRun(ctx, tx, f, "failed", 0, err.Error())
		}); err != nil {
			if transient(err) {
				return err
			}
			e.log.Printf("automation: rule %d, event %d: error recording the failed run: %v", f.rule.ID, f.ev.ID, err)
		}
	}
	return nil
}

// lockForActions key-share-locks the lists and then the sequences actions
// will change, in ID order, and returns the active and paused sequences
// (read after locking, so as committed).
func lockForActions(ctx context.Context, tx *sqlx.Tx, listIDs, seqIDs []int) (map[int]*seq, error) {
	slices.Sort(listIDs)
	slices.Sort(seqIDs)
	if len(listIDs) > 0 {
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM lists WHERE id = ANY($1::INT[]) ORDER BY id FOR KEY SHARE`,
			pq.Array(slices.Compact(listIDs))); err != nil {
			return nil, err
		}
	}
	if len(seqIDs) == 0 {
		return map[int]*seq{}, nil
	}
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM sequences WHERE id = ANY($1::INT[]) ORDER BY id FOR KEY SHARE`,
		pq.Array(slices.Compact(seqIDs))); err != nil {
		return nil, err
	}
	return loadSeqs(ctx, tx, "active", "paused")
}

// fire applies one rule to one event's subscriber.
func (e *RuleEngine) fire(ctx context.Context, tx *sqlx.Tx, f firing, seqs map[int]*seq) error {
	r, sub := f.rule, f.ev.SubscriberID
	if len(f.acts) == 0 {
		return nil
	}

	// Only runs that did their work count: a failed one (an action's
	// object gone, a subscriber who couldn't be enrolled) may run again.
	if r.MaxRuns > 0 {
		var n int
		if err := tx.GetContext(ctx, &n, `SELECT COUNT(*) FROM rule_runs WHERE rule_id = $1 AND subscriber_id = $2
			AND status = 'done'`, r.ID, sub); err != nil {
			return err
		}
		if n >= r.MaxRuns {
			return nil
		}
	}

	if ok, err := ruleMatches(ctx, tx, r, sub); err != nil || !ok {
		return err
	}

	var used int
	if err := tx.GetContext(ctx, &used, `SELECT COALESCE(SUM(actions), 0) FROM rule_runs
		WHERE subscriber_id = $1 AND brand_id = $2 AND created_at > NOW() - INTERVAL '1 hour' AND status != 'capped'`,
		sub, r.BrandID); err != nil {
		return err
	}
	if used+len(f.acts) > e.hourCap {
		// Recorded (and alerted) once an hour per rule and subscriber, so
		// a loop doesn't write a row for every event.
		var seen bool
		if err := tx.GetContext(ctx, &seen, `SELECT EXISTS (SELECT 1 FROM rule_runs WHERE rule_id = $1 AND subscriber_id = $2
			AND status = 'capped' AND created_at > NOW() - INTERVAL '1 hour')`, r.ID, sub); err != nil || seen {
			return err
		}
		e.pending = append(e.pending, pendingAlert{AlertRuleCap, fmt.Sprintf(
			"Rule %d (%s) was held back for subscriber %d: their rule actions reached the hourly cap of %d. Rules and sequences that trigger each other in a loop are the usual cause.",
			r.ID, r.Name, sub, e.hourCap)})
		return recordRun(ctx, tx, f, "capped", 0, "")
	}

	// Claim the run first: if it exists, the rule already ran on the event.
	var runID int64
	if err := tx.GetContext(ctx, &runID, `INSERT INTO rule_runs (rule_id, event_id, brand_id, subscriber_id, status, actions)
		VALUES ($1, $2, $3, $4, 'done', $5) ON CONFLICT (rule_id, event_id) DO NOTHING RETURNING id`,
		r.ID, f.ev.ID, r.BrandID, sub, len(f.acts)); err != nil {
		if isNoRows(err) {
			return nil
		}
		return err
	}

	source := "rule"
	if r.Origin == rules.OriginLink {
		source = "link"
	}
	errs, err := e.actor.runAll(ctx, tx, f.acts, r.BrandID, sub, source, "rule", fmt.Sprintf("rule:%d", r.ID), seqs)
	if err != nil {
		return err
	}
	if len(errs) > 0 {
		// A subscriber who can't be enrolled (already in the sequence,
		// re-entry off, entry conditions) is noted, but the run did its
		// work: it counts towards the run limit.
		status := "done"
		msgs := make([]string, len(errs))
		for i, err := range errs {
			msgs[i] = err.Error()
			if !errors.Is(err, ErrCannotEnroll) {
				status = "failed"
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE rule_runs SET status = $2::rule_run_status, error = $3 WHERE id = $1`,
			runID, status, clip(strings.Join(msgs, "; "), 2000)); err != nil {
			return err
		}
	}
	return nil
}

// ruleMatches reports whether the subscriber matches the rule's conditions
// (true if it has none), in the rule's brand.
func ruleMatches(ctx context.Context, tx *sqlx.Tx, r *rules.Rule, subID int) (bool, error) {
	n, err := r.ParsedConditions()
	if err != nil {
		return false, err
	}
	if n == nil {
		return true, nil
	}
	c, err := conditions.Compile(*n, r.BrandID, 2)
	if err != nil {
		return false, err
	}
	var ok bool
	err = tx.GetContext(ctx, &ok, `SELECT EXISTS (SELECT 1 FROM subscribers WHERE subscribers.id = $1 AND (`+c.SQL+`))`,
		append([]any{subID}, c.Args...)...)
	return ok, err
}

// recordRun records a run that ran no actions (capped, or failed before
// running any).
func recordRun(ctx context.Context, tx *sqlx.Tx, f firing, status string, n int, msg string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO rule_runs (rule_id, event_id, brand_id, subscriber_id, status, actions, error)
		VALUES ($1, $2, $3, $4, $5::rule_run_status, $6, NULLIF($7, '')) ON CONFLICT (rule_id, event_id) DO NOTHING`,
		f.rule.ID, f.ev.ID, f.rule.BrandID, f.ev.SubscriberID, status, n, clip(msg, 2000))
	return err
}

func isNoRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
