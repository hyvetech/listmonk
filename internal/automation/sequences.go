package automation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/conditions"
	"github.com/lib/pq"
)

// Shared by the enroller and the sender: sequences as the worker sees
// them, condition matching over enrollments, and enrollment changes (each
// writing its subscriber event).

// receives is the condition on a subscription (sl, list l) under which
// campaigns reach it: confirmed, or unconfirmed on a single opt-in list.
const receives = "(sl.status = 'confirmed' OR (sl.status = 'unconfirmed' AND l.optin = 'single'))"

// seq is a sequence's settings the worker uses.
type seq struct {
	ID            int             `db:"id"`
	BrandID       int             `db:"brand_id"`
	ListID        int             `db:"list_id"`
	ListOptin     string          `db:"list_optin"`
	Status        string          `db:"status"`
	Trigger       string          `db:"trigger"`
	TriggerTagID  int             `db:"trigger_tag_id"`
	Entry         json.RawMessage `db:"entry_conditions"`
	Exit          json.RawMessage `db:"exit_conditions"`
	Goal          json.RawMessage `db:"goal"`
	StopOnGoal    bool            `db:"stop_on_goal"`
	AllowReentry  bool            `db:"allow_reentry"`
	OnResubscribe string          `db:"on_resubscribe"`
	WinStart      string          `db:"send_window_start"`
	WinEnd        string          `db:"send_window_end"`
	Timezone      string          `db:"timezone"`
	SkipWeekends  bool            `db:"skip_weekends"`
	ActivatedAt   *time.Time      `db:"activated_at"`
	FirstDelay    int64           `db:"first_delay"`

	win Window

	// broken is why the sequence's conditions can't be used (they were
	// valid when saved, but e.g. a referenced object changed); the worker
	// skips such a sequence instead of failing for every sequence.
	broken error
}

// loadSeqs returns the sequences with the given statuses, by ID.
func loadSeqs(ctx context.Context, q sqlx.QueryerContext, statuses ...string) (map[int]*seq, error) {
	var list []*seq
	if err := sqlx.SelectContext(ctx, q, &list, `
SELECT s.id, s.brand_id, s.list_id, l.optin::TEXT AS list_optin, s.status::TEXT AS status, s.trigger::TEXT AS trigger,
    COALESCE(s.trigger_tag_id, 0) AS trigger_tag_id,
    COALESCE(s.entry_conditions, 'null') AS entry_conditions, COALESCE(s.exit_conditions, 'null') AS exit_conditions,
    COALESCE(s.goal, 'null') AS goal, s.stop_on_goal, s.allow_reentry, s.on_resubscribe::TEXT AS on_resubscribe,
    COALESCE(TO_CHAR(s.send_window_start, 'HH24:MI'), '') AS send_window_start,
    COALESCE(TO_CHAR(s.send_window_end, 'HH24:MI'), '') AS send_window_end,
    s.timezone, s.skip_weekends, s.activated_at,
    COALESCE((SELECT EXTRACT(EPOCH FROM MAKE_INTERVAL(
            mins => CASE WHEN st.delay_unit = 'minutes' THEN st.delay_value ELSE 0 END,
            hours => CASE WHEN st.delay_unit = 'hours' THEN st.delay_value ELSE 0 END,
            days => CASE WHEN st.delay_unit = 'days' THEN st.delay_value ELSE 0 END))::BIGINT
        FROM sequence_steps st WHERE st.sequence_id = s.id AND st.status != 'archived'
        ORDER BY st.position LIMIT 1), 0) AS first_delay
FROM sequences s JOIN lists l ON l.id = s.list_id
WHERE s.status::TEXT = ANY($1)`, pq.Array(statuses)); err != nil {
		return nil, err
	}
	out := make(map[int]*seq, len(list))
	for _, s := range list {
		w, err := NewWindow(s.WinStart, s.WinEnd, s.Timezone, s.SkipWeekends)
		if err != nil {
			w = Window{Loc: time.UTC, SkipWeekends: s.SkipWeekends}
		}
		s.win = w
		for _, raw := range []json.RawMessage{s.Entry, s.Exit, s.Goal} {
			if n, err := cond(raw); err != nil {
				s.broken = err
			} else if n != nil {
				if _, err := conditions.Compile(*n, s.BrandID, 1); err != nil {
					s.broken = err
				}
			}
		}
		out[s.ID] = s
	}
	return out, nil
}

// sortedIDs returns a sequence map's IDs in order (a consistent lock order).
func sortedIDs(m map[int]*seq) []int {
	out := make([]int, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	sort.Ints(out)
	return out
}

// transient reports whether a database error may go away on its own
// (transaction rollback such as a deadlock or serialisation failure,
// insufficient resources, a lock not available, an operator intervention
// such as a statement timeout), so the work should be retried, not
// skipped.
func transient(err error) bool {
	var pe *pq.Error
	if !errors.As(err, &pe) {
		return false
	}
	switch pe.Code.Class() {
	case "40", "53", "55", "57":
		return true
	}
	return false
}

// savepoint runs fn in a savepoint, rolling back only fn's changes if it
// fails, so one sequence's error doesn't undo (or block) the others'.
// Savepoints nest: it's released either way (ROLLBACK TO keeps it), so an
// enclosing savepoint of the same name is the next one rolled back to or
// released.
func savepoint(ctx context.Context, tx *sqlx.Tx, fn func() error) error {
	if _, err := tx.ExecContext(ctx, `SAVEPOINT fork_seq`); err != nil {
		return err
	}
	if err := fn(); err != nil {
		if _, rerr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT fork_seq`); rerr != nil {
			return rerr
		}
		if _, rerr := tx.ExecContext(ctx, `RELEASE SAVEPOINT fork_seq`); rerr != nil {
			return rerr
		}
		return err
	}
	_, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT fork_seq`)
	return err
}

// cond parses a stored condition (nil for none).
func cond(raw json.RawMessage) (*conditions.Node, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	n, err := conditions.Parse(raw)
	if err != nil {
		return nil, err
	}
	return &n, nil
}

// enr is an enrollment and its subscriber.
type enr struct {
	ID           int64 `db:"id"`
	SubscriberID int   `db:"subscriber_id"`
}

// matching returns the current enrollments of sequence s among subs
// (all of them for nil) whose subscribers match condition raw. extra is
// more SQL on the enrollment (e). A condition is only ever evaluated in the
// sequence's brand.
func matching(ctx context.Context, tx *sqlx.Tx, s *seq, raw json.RawMessage, subs []int, extra string) ([]enr, error) {
	n, err := cond(raw)
	if err != nil || n == nil {
		return nil, err
	}
	c, err := conditions.Compile(*n, s.BrandID, 3)
	if err != nil {
		return nil, err
	}
	var out []enr
	q := fmt.Sprintf(`SELECT e.id, e.subscriber_id FROM sequence_enrollments e
JOIN subscribers ON subscribers.id = e.subscriber_id
WHERE e.sequence_id = $1 AND ($2::INT[] IS NULL OR e.subscriber_id = ANY($2::INT[]))
    AND e.status IN ('active', 'paused') %s AND (%s)`, extra, c.SQL)
	var subsArg any
	if subs != nil {
		subsArg = pq.Array(subs)
	}
	err = tx.SelectContext(ctx, &out, q, append([]any{s.ID, subsArg}, c.Args...)...)
	return out, err
}

// lastStep is SQL for the step last sent to an enrollment row (alias a,
// with its id; NULL before any), recorded on exit and conversion events so
// reports credit them to that step. It's the latest send that went out
// (moving an enrollment or skipping a step changes its position, not what
// it was sent).
func lastStep(a string) string {
	return `(SELECT ss.step_id FROM sequence_sends ss WHERE ss.enrollment_id = ` + a + `.id AND ss.status = 'sent'
		ORDER BY ss.sent_at DESC NULLS LAST, ss.id DESC LIMIT 1)`
}

// stop stops enrollments with a reason, writing sequence_exited events.
func stop(ctx context.Context, tx *sqlx.Tx, ids []int64, reason string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
WITH s AS (
    UPDATE sequence_enrollments e SET status = 'stopped', stopped_reason = $2::enrollment_stop_reason,
        next_send_at = NULL, updated_at = NOW()
    FROM sequences q
    WHERE q.id = e.sequence_id AND e.id = ANY($1::BIGINT[]) AND e.status IN ('active', 'paused')
    RETURNING e.id, e.sequence_id, e.subscriber_id, q.brand_id
)
INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref)
    SELECT brand_id, subscriber_id, 'sequence_exited', JSONB_BUILD_OBJECT('sequence_id', sequence_id, 'reason', $2::TEXT,
        'step_id', `+lastStep("s")+`) FROM s`,
		pq.Array(ids), reason)
	return err
}

// convert marks enrollments converted (their goal reached), writing
// sequence_converted events. With stopOnGoal they also end.
func convert(ctx context.Context, tx *sqlx.Tx, ids []int64, stopOnGoal bool) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
WITH c AS (
    UPDATE sequence_enrollments e SET converted_at = NOW(),
        status = (CASE WHEN $2 THEN 'converted' ELSE e.status END),
        next_send_at = (CASE WHEN $2 THEN NULL ELSE e.next_send_at END), updated_at = NOW()
    FROM sequences q
    WHERE q.id = e.sequence_id AND e.id = ANY($1::BIGINT[]) AND e.converted_at IS NULL
    RETURNING e.id, e.sequence_id, e.subscriber_id, q.brand_id
)
INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref)
    SELECT brand_id, subscriber_id, 'sequence_converted', JSONB_BUILD_OBJECT('sequence_id', sequence_id,
        'step_id', `+lastStep("c")+`) FROM c`,
		pq.Array(ids), stopOnGoal)
	return err
}

// checkExitAndGoal re-checks the goal and exit conditions of sequence s for
// the current enrollments of subs (all for nil): a reached goal converts,
// a matched exit condition stops. It returns the stopped enrollments.
func checkExitAndGoal(ctx context.Context, tx *sqlx.Tx, s *seq, subs []int) (map[int64]bool, error) {
	ended := map[int64]bool{}

	if goal, err := matching(ctx, tx, s, s.Goal, subs, "AND e.converted_at IS NULL"); err != nil {
		return nil, fmt.Errorf("goal of sequence %d: %w", s.ID, err)
	} else if len(goal) > 0 {
		if err := convert(ctx, tx, ids(goal), s.StopOnGoal); err != nil {
			return nil, err
		}
		if s.StopOnGoal {
			for _, e := range goal {
				ended[e.ID] = true
			}
		}
	}

	exit, err := matching(ctx, tx, s, s.Exit, subs, "")
	if err != nil {
		return nil, fmt.Errorf("exit conditions of sequence %d: %w", s.ID, err)
	}
	var stopIDs []int64
	for _, e := range exit {
		if !ended[e.ID] {
			stopIDs = append(stopIDs, e.ID)
			ended[e.ID] = true
		}
	}
	return ended, stop(ctx, tx, stopIDs, "exit_condition")
}

func ids(es []enr) []int64 {
	out := make([]int64, len(es))
	for i, e := range es {
		out[i] = e.ID
	}
	return out
}

// Enrollment modes: whether a subscriber's earlier enrollments in the
// sequence allow a new one.
const (
	modeNormal  = "normal"  // allowed if the sequence allows re-entry
	modeRestart = "restart" // allowed (a resubscribe with on_resubscribe=restart)
	modeFresh   = "fresh"   // only if never enrolled (a resubscribe with ignore)
)

// candidate is a subscriber to enroll in a sequence.
type candidate struct {
	SubscriberID int
	At           time.Time // when the trigger happened
	Mode         string
	Ref          string
}

// enroll enrolls candidates in sequence s (via: trigger, rule, manual,
// api), keeping only those who receive its list, aren't blocklisted, match
// its entry conditions, and whose earlier enrollments allow it. Each
// enrollment's first send is the first step's delay after its trigger,
// moved into the send window. It returns the subscribers enrolled.
func enroll(ctx context.Context, tx *sqlx.Tx, s *seq, cands []candidate, via string) ([]int, error) {
	if len(cands) == 0 {
		return nil, nil
	}
	subs := make([]int, len(cands))
	next := make([]time.Time, len(cands))
	modes := make([]string, len(cands))
	refs := make([]string, len(cands))
	for i, c := range cands {
		subs[i] = c.SubscriberID
		next[i] = s.win.Next(c.At.Add(time.Duration(s.FirstDelay) * time.Second))
		modes[i] = c.Mode
		refs[i] = c.Ref
	}

	entry := "TRUE"
	args := []any{s.ID, pq.Array(subs), pq.Array(next), pq.Array(modes), pq.Array(refs), s.ListID, s.AllowReentry, via, s.BrandID}
	if n, err := cond(s.Entry); err != nil {
		return nil, fmt.Errorf("entry conditions of sequence %d: %w", s.ID, err)
	} else if n != nil {
		c, err := conditions.Compile(*n, s.BrandID, len(args)+1)
		if err != nil {
			return nil, err
		}
		entry = c.SQL
		args = append(args, c.Args...)
	}

	var out []int
	err := tx.SelectContext(ctx, &out, `
WITH c AS (
    SELECT * FROM UNNEST($2::INT[], $3::TIMESTAMPTZ[], $4::TEXT[], $5::TEXT[]) AS c(sub, next_at, mode, ref)
),
ok AS (
    SELECT DISTINCT ON (c.sub) c.* FROM c
    JOIN subscribers ON subscribers.id = c.sub AND subscribers.status != 'blocklisted'
    JOIN subscriber_lists sl ON sl.subscriber_id = c.sub AND sl.list_id = $6
    JOIN lists l ON l.id = sl.list_id
    WHERE `+receives+`
        AND NOT EXISTS (
            SELECT 1 FROM sequence_enrollments e WHERE e.sequence_id = $1 AND e.subscriber_id = c.sub
            AND (e.status IN ('active', 'paused') OR c.mode = 'fresh' OR (c.mode = 'normal' AND NOT $7)))
        AND (`+entry+`)
    ORDER BY c.sub, c.next_at
),
ins AS (
    INSERT INTO sequence_enrollments (sequence_id, subscriber_id, enrolled_via, source_ref, next_send_at)
        SELECT $1, sub, $8::enrollment_via, NULLIF(ref, ''), next_at FROM ok
    ON CONFLICT (sequence_id, subscriber_id) WHERE status IN ('active', 'paused') DO NOTHING
    RETURNING subscriber_id
),
ev AS (
    INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref)
        SELECT $9, subscriber_id, 'sequence_entered', JSONB_BUILD_OBJECT('sequence_id', $1::INT, 'via', $8::TEXT) FROM ins
)
SELECT subscriber_id FROM ins`, args...)
	return out, err
}

func intArray(v []int) any { return pq.Array(v) }
