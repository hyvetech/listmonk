package reports

import (
	"context"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	null "gopkg.in/volatiletech/null.v6"
)

// AutoScope is what the Automations overview may show: a brand (0: all)
// and the sequences on the user's lists (AllLists, or ListIDs), and the
// rules the user may see (RuleIDs).
type AutoScope struct {
	BrandID  int
	AllLists bool
	ListIDs  []int
	RuleIDs  []int
}

// AutoTotals are the overview's numbers in a range: subscribers in a
// sequence now, sequence events and e-mails in the range, rule runs.
type AutoTotals struct {
	InSequence int `db:"in_sequence"`
	Entered    int `db:"entered"`
	Completed  int `db:"completed"`
	Converted  int `db:"converted"`
	Exited     int `db:"exited"`
	Sent       int `db:"sent"`
	RuleRuns   int `db:"rule_runs"`
	RuleFailed int `db:"rule_failed"`
}

// ConversionRate is conversions per subscriber who entered, in percent.
func (t AutoTotals) ConversionRate() float64 { return pct(t.Converted, t.Entered) }

// Upcoming is sequence e-mails due in the next hour, day and week (active
// enrollments in active sequences; send windows already applied).
type Upcoming struct {
	Hour int `db:"hour"`
	Day  int `db:"day"`
	Week int `db:"week"`
}

// StepCount is how many of a step's e-mails went out in a range.
type StepCount struct {
	SequenceID int `db:"sequence_id"`
	Position   int `db:"position"`
	Sent       int `db:"sent"`
}

// AutoSequence is a sequence's row on the overview.
type AutoSequence struct {
	ID        int       `db:"id"`
	Name      string    `db:"name"`
	BrandName string    `db:"brand_name"`
	Status    string    `db:"status"`
	Trigger   string    `db:"trigger"`
	ListName  string    `db:"list_name"`
	Active    int       `db:"active"`
	Entered   int       `db:"entered"`
	Completed int       `db:"completed"`
	Converted int       `db:"converted"`
	Sent      int       `db:"sent"`
	Opens     int       `db:"opens"`
	Due24h    int       `db:"due_24h"`
	NextSend  null.Time `db:"next_send"`
	Steps     []StepCount
}

// OpenRate is opens per e-mail sent in the range (as Totals.OpenRate).
func (s AutoSequence) OpenRate() float64 { return pct(s.Opens, s.Sent) }

// CompletionRate and ConversionRate are per subscriber who entered in the
// range, in percent.
func (s AutoSequence) CompletionRate() float64 { return pct(s.Completed, s.Entered) }
func (s AutoSequence) ConversionRate() float64 { return pct(s.Converted, s.Entered) }

// MaxStep is the most e-mails any step sent (the step bars' scale).
func (s AutoSequence) MaxStep() int {
	m := 0
	for _, st := range s.Steps {
		m = max(m, st.Sent)
	}
	return m
}

// RuleStats are a rule's runs in a range, and its last run.
type RuleStats struct {
	RuleID  int       `db:"rule_id"`
	Runs    int       `db:"runs"`
	Failed  int       `db:"failed"`
	Capped  int       `db:"capped"`
	LastRun null.Time `db:"last_run"`
}

// Activity is a recent automation event: a subscriber entering,
// completing, converting in or leaving a sequence, or a rule run.
type Activity struct {
	At           time.Time `db:"at"`
	Kind         string    `db:"kind"`
	SubscriberID int       `db:"subscriber_id"`
	Email        string    `db:"email"`
	Name         string    `db:"name"`
	RefID        int       `db:"ref_id"`
	// Detail is an exit's reason or a failed run's error.
	Detail string `db:"detail"`
	// IsRule is a rule run (RefID is the rule), else a sequence event.
	IsRule bool `db:"is_rule"`
}

// Automations is the Automations overview's data.
type Automations struct {
	Range     DashRange
	Totals    AutoTotals
	Prev      AutoTotals
	Upcoming  Upcoming
	Sequences []AutoSequence
	Rules     map[int]RuleStats
	Activity  []Activity
}

// autoSeqs is the CTE of the sequences in scope ($1 brand, $2 all lists,
// $3 list IDs).
const autoSeqs = `seqs AS (SELECT id FROM sequences WHERE ($1 = 0 OR brand_id = $1) AND ($2 OR list_id = ANY($3::INT[])))`

// AutomationsData returns the overview for range r in scope s.
func AutomationsData(ctx context.Context, db *sqlx.DB, s AutoScope, r DashRange) (Automations, error) {
	out := Automations{Range: r, Rules: map[int]RuleStats{}}
	lists := pq.Array(s.ListIDs)
	rules := pq.Array(s.RuleIDs)

	totals := func(from, to time.Time) (AutoTotals, error) {
		var t AutoTotals
		err := db.GetContext(ctx, &t, `
WITH `+autoSeqs+`,
ev AS (
    SELECT e.type::TEXT AS type, COUNT(*) AS n FROM subscriber_events e
    WHERE e.type IN ('sequence_entered', 'sequence_completed', 'sequence_converted', 'sequence_exited')
        AND e.created_at >= $4 AND e.created_at < $5 AND ($1 = 0 OR e.brand_id = $1)
        AND e.ref->>'sequence_id' IN (SELECT id::TEXT FROM seqs)
    GROUP BY 1
)
SELECT
    (SELECT COUNT(*) FROM sequence_enrollments e WHERE e.status = 'active' AND e.sequence_id IN (SELECT id FROM seqs)) AS in_sequence,
    COALESCE((SELECT n FROM ev WHERE type = 'sequence_entered'), 0) AS entered,
    COALESCE((SELECT n FROM ev WHERE type = 'sequence_completed'), 0) AS completed,
    COALESCE((SELECT n FROM ev WHERE type = 'sequence_converted'), 0) AS converted,
    COALESCE((SELECT n FROM ev WHERE type = 'sequence_exited'), 0) AS exited,
    (SELECT COUNT(*) FROM sequence_sends ss JOIN sequence_steps st ON st.id = ss.step_id
        WHERE ss.status = 'sent' AND ss.sent_at >= $4 AND ss.sent_at < $5 AND st.sequence_id IN (SELECT id FROM seqs)) AS sent,
    (SELECT COUNT(*) FROM rule_runs rr WHERE rr.rule_id = ANY($6::INT[]) AND rr.created_at >= $4 AND rr.created_at < $5) AS rule_runs,
    (SELECT COUNT(*) FROM rule_runs rr WHERE rr.rule_id = ANY($6::INT[]) AND rr.status = 'failed'
        AND rr.created_at >= $4 AND rr.created_at < $5) AS rule_failed`,
			s.BrandID, s.AllLists, lists, from, to, rules)
		return t, err
	}

	var err error
	if out.Totals, err = totals(r.From, r.To); err != nil {
		return out, err
	}
	if r.HasPrev() {
		if out.Prev, err = totals(r.PrevFrom, r.From); err != nil {
			return out, err
		}
	}

	if err := db.GetContext(ctx, &out.Upcoming, `
WITH `+autoSeqs+`
SELECT COUNT(*) FILTER (WHERE e.next_send_at < NOW() + INTERVAL '1 hour') AS hour,
       COUNT(*) FILTER (WHERE e.next_send_at < NOW() + INTERVAL '1 day') AS day,
       COUNT(*) FILTER (WHERE e.next_send_at < NOW() + INTERVAL '7 days') AS week
FROM sequence_enrollments e JOIN sequences q ON q.id = e.sequence_id
WHERE e.status = 'active' AND q.status = 'active' AND q.id IN (SELECT id FROM seqs)`,
		s.BrandID, s.AllLists, lists); err != nil {
		return out, err
	}

	out.Sequences = []AutoSequence{}
	if err := db.SelectContext(ctx, &out.Sequences, `
WITH `+autoSeqs+`,
ev AS (
    SELECT e.ref->>'sequence_id' AS seq, e.type::TEXT AS type, COUNT(*) AS n FROM subscriber_events e
    WHERE e.type IN ('sequence_entered', 'sequence_completed', 'sequence_converted')
        AND e.created_at >= $4 AND e.created_at < $5 AND ($1 = 0 OR e.brand_id = $1)
        AND e.ref->>'sequence_id' IN (SELECT id::TEXT FROM seqs)
    GROUP BY 1, 2
)
SELECT q.id, q.name, b.name AS brand_name, q.status::TEXT AS status, q.trigger::TEXT AS trigger, l.name AS list_name,
    (SELECT COUNT(*) FROM sequence_enrollments e WHERE e.sequence_id = q.id AND e.status = 'active') AS active,
    COALESCE((SELECT n FROM ev WHERE seq = q.id::TEXT AND type = 'sequence_entered'), 0) AS entered,
    COALESCE((SELECT n FROM ev WHERE seq = q.id::TEXT AND type = 'sequence_completed'), 0) AS completed,
    COALESCE((SELECT n FROM ev WHERE seq = q.id::TEXT AND type = 'sequence_converted'), 0) AS converted,
    (SELECT COUNT(*) FROM sequence_sends ss JOIN sequence_steps st ON st.id = ss.step_id
        WHERE st.sequence_id = q.id AND ss.status = 'sent' AND ss.sent_at >= $4 AND ss.sent_at < $5) AS sent,
    (SELECT COUNT(DISTINCT (v.campaign_id, v.subscriber_id)) FILTER (WHERE v.subscriber_id IS NOT NULL)
            + COUNT(*) FILTER (WHERE v.subscriber_id IS NULL)
        FROM campaign_views v JOIN sequence_steps st ON st.campaign_id = v.campaign_id
        WHERE st.sequence_id = q.id AND v.created_at >= $4 AND v.created_at < $5) AS opens,
    (SELECT COUNT(*) FROM sequence_enrollments e WHERE e.sequence_id = q.id AND e.status = 'active'
        AND q.status = 'active' AND e.next_send_at < NOW() + INTERVAL '1 day') AS due_24h,
    (SELECT MIN(e.next_send_at) FROM sequence_enrollments e WHERE e.sequence_id = q.id AND e.status = 'active'
        AND q.status = 'active') AS next_send
FROM sequences q JOIN brands b ON b.id = q.brand_id JOIN lists l ON l.id = q.list_id
WHERE q.id IN (SELECT id FROM seqs) AND q.status != 'archived'
ORDER BY (q.status = 'active') DESC, active DESC, q.name`,
		s.BrandID, s.AllLists, lists, r.From, r.To); err != nil {
		return out, err
	}

	// Each sequence's steps (not archived), with their e-mails in the range.
	var steps []StepCount
	if err := db.SelectContext(ctx, &steps, `
WITH `+autoSeqs+`
SELECT st.sequence_id, st.position,
    (SELECT COUNT(*) FROM sequence_sends ss WHERE ss.step_id = st.id AND ss.status = 'sent'
        AND ss.sent_at >= $4 AND ss.sent_at < $5) AS sent
FROM sequence_steps st
WHERE st.sequence_id IN (SELECT id FROM seqs) AND st.status != 'archived'
ORDER BY st.sequence_id, st.position`,
		s.BrandID, s.AllLists, lists, r.From, r.To); err != nil {
		return out, err
	}
	byID := map[int]int{}
	for i, q := range out.Sequences {
		byID[q.ID] = i
	}
	for _, st := range steps {
		if i, ok := byID[st.SequenceID]; ok {
			out.Sequences[i].Steps = append(out.Sequences[i].Steps, st)
		}
	}

	// Per rule, by its (rule_id, created_at) index (f0017).
	var rs []RuleStats
	if err := db.SelectContext(ctx, &rs, `
SELECT r.id AS rule_id,
    (SELECT COUNT(*) FROM rule_runs rr WHERE rr.rule_id = r.id AND rr.created_at >= $2 AND rr.created_at < $3) AS runs,
    (SELECT COUNT(*) FROM rule_runs rr WHERE rr.rule_id = r.id AND rr.status = 'failed' AND rr.created_at >= $2 AND rr.created_at < $3) AS failed,
    (SELECT COUNT(*) FROM rule_runs rr WHERE rr.rule_id = r.id AND rr.status = 'capped' AND rr.created_at >= $2 AND rr.created_at < $3) AS capped,
    (SELECT MAX(rr.created_at) FROM rule_runs rr WHERE rr.rule_id = r.id) AS last_run
FROM rules r
WHERE r.id = ANY($1::INT[])`, rules, r.From, r.To); err != nil {
		return out, err
	}
	for _, x := range rs {
		out.Rules[x.RuleID] = x
	}

	// The 20 latest sequence events and rule runs of the last 30 days (not
	// range-bound; bounded so the scan stays short).
	out.Activity = []Activity{}
	if err := db.SelectContext(ctx, &out.Activity, `
WITH `+autoSeqs+`
SELECT * FROM (
    (SELECT e.created_at AS at, e.type::TEXT AS kind, e.subscriber_id, s.email, q.name, q.id AS ref_id,
        COALESCE(e.ref->>'reason', '') AS detail, FALSE AS is_rule
    FROM subscriber_events e
    JOIN sequences q ON q.id::TEXT = e.ref->>'sequence_id'
    JOIN subscribers s ON s.id = e.subscriber_id
    WHERE e.type IN ('sequence_entered', 'sequence_completed', 'sequence_converted', 'sequence_exited')
        AND e.created_at > NOW() - INTERVAL '30 days'
        AND ($1 = 0 OR e.brand_id = $1) AND q.id IN (SELECT id FROM seqs)
    ORDER BY e.created_at DESC LIMIT 20)
    UNION ALL
    (SELECT rr.created_at, 'rule_' || rr.status::TEXT, rr.subscriber_id, s.email, r.name, r.id, COALESCE(rr.error, ''), TRUE
    FROM rule_runs rr JOIN rules r ON r.id = rr.rule_id JOIN subscribers s ON s.id = rr.subscriber_id
    WHERE rr.rule_id = ANY($4::INT[]) AND rr.created_at > NOW() - INTERVAL '30 days'
    ORDER BY rr.created_at DESC LIMIT 20)
) a ORDER BY at DESC LIMIT 20`, s.BrandID, s.AllLists, lists, rules); err != nil {
		return out, err
	}

	return out, nil
}
