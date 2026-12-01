package reports

import (
	"context"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

// SubSend is one step sent (or skipped, or failing) to a subscriber.
type SubSend struct {
	EnrollmentID int64      `db:"enrollment_id" json:"-"`
	StepID       int        `db:"step_id" json:"step_id"`
	Position     int        `db:"position" json:"position"`
	Subject      string     `db:"subject" json:"subject"`
	Status       string     `db:"status" json:"status"`
	SkipReason   *string    `db:"skip_reason" json:"skip_reason"`
	CreatedAt    time.Time  `db:"created_at" json:"created_at"`
	SentAt       *time.Time `db:"sent_at" json:"sent_at"`
	Opened       bool       `db:"opened" json:"opened"`
	Clicked      bool       `db:"clicked" json:"clicked"`
}

// SubEnrollment is a subscriber's enrollment in one of the brand's
// sequences, with its sends.
type SubEnrollment struct {
	ID            int64      `db:"id" json:"id"`
	SequenceID    int        `db:"sequence_id" json:"sequence_id"`
	SequenceName  string     `db:"sequence_name" json:"sequence_name"`
	ListID        int        `db:"list_id" json:"-"`
	Status        string     `db:"status" json:"status"`
	StoppedReason *string    `db:"stopped_reason" json:"stopped_reason"`
	EnrolledVia   string     `db:"enrolled_via" json:"enrolled_via"`
	LastPosition  int        `db:"last_position_sent" json:"last_position_sent"`
	NextSendAt    *time.Time `db:"next_send_at" json:"next_send_at"`
	EnrolledAt    time.Time  `db:"enrolled_at" json:"enrolled_at"`
	CompletedAt   *time.Time `db:"completed_at" json:"completed_at"`
	ConvertedAt   *time.Time `db:"converted_at" json:"converted_at"`
	Sends         []SubSend  `db:"-" json:"sends"`
}

// SubRuleRun is a rule run for a subscriber.
type SubRuleRun struct {
	RuleID    int           `db:"rule_id" json:"rule_id"`
	RuleName  string        `db:"rule_name" json:"rule_name"`
	ListIDs   pq.Int64Array `db:"list_ids" json:"-"`
	Status    string        `db:"status" json:"status"`
	Error     *string       `db:"error" json:"error"`
	CreatedAt time.Time     `db:"created_at" json:"created_at"`
}

// SubscriberAutomation is a subscriber's automation history in a brand.
type SubscriberAutomation struct {
	Enrollments []SubEnrollment `json:"enrollments"`
	RuleRuns    []SubRuleRun    `json:"rule_runs"`
}

// maxHistory is how many enrollments and rule runs are shown (newest).
const maxHistory = 50

// Subscriber returns subscriber subID's enrollments in brand brandID's
// sequences (with each step sent, and whether its e-mail was opened or a
// link clicked) and their latest rule runs in the brand.
func Subscriber(ctx context.Context, db *sqlx.DB, brandID, subID int) (SubscriberAutomation, error) {
	out := SubscriberAutomation{Enrollments: []SubEnrollment{}, RuleRuns: []SubRuleRun{}}
	if err := db.SelectContext(ctx, &out.Enrollments, `SELECT e.id, e.sequence_id, s.name AS sequence_name, s.list_id,
		e.status::TEXT AS status, e.stopped_reason::TEXT AS stopped_reason, e.enrolled_via::TEXT AS enrolled_via,
		e.last_position_sent, e.next_send_at, e.enrolled_at, e.completed_at, e.converted_at
		FROM sequence_enrollments e JOIN sequences s ON s.id = e.sequence_id
		WHERE s.brand_id = $1 AND e.subscriber_id = $2
		ORDER BY e.id DESC LIMIT $3`, brandID, subID, maxHistory); err != nil {
		return out, err
	}

	ids := make([]int64, len(out.Enrollments))
	byID := map[int64]*SubEnrollment{}
	for i := range out.Enrollments {
		e := &out.Enrollments[i]
		e.Sends = []SubSend{}
		ids[i], byID[e.ID] = e.ID, e
	}
	if len(ids) > 0 {
		var sends []SubSend
		if err := db.SelectContext(ctx, &sends, `SELECT ss.enrollment_id, st.id AS step_id, st.position, c.subject,
			ss.status::TEXT AS status, ss.skip_reason, ss.created_at, ss.sent_at,
			EXISTS (SELECT 1 FROM campaign_views v WHERE v.campaign_id = ss.campaign_id AND v.subscriber_id = ss.subscriber_id) AS opened,
			EXISTS (SELECT 1 FROM link_clicks l WHERE l.campaign_id = ss.campaign_id AND l.subscriber_id = ss.subscriber_id) AS clicked
			FROM sequence_sends ss JOIN sequence_steps st ON st.id = ss.step_id JOIN campaigns c ON c.id = ss.campaign_id
			WHERE ss.enrollment_id = ANY($1::BIGINT[])
			ORDER BY ss.enrollment_id, st.position`, pq.Array(ids)); err != nil {
			return out, err
		}
		for _, s := range sends {
			if e := byID[s.EnrollmentID]; e != nil {
				e.Sends = append(e.Sends, s)
			}
		}
	}

	if err := db.SelectContext(ctx, &out.RuleRuns, `SELECT r.rule_id, rl.name AS rule_name, rl.list_ids,
		r.status::TEXT AS status, r.error, r.created_at
		FROM rule_runs r JOIN rules rl ON rl.id = r.rule_id
		WHERE r.subscriber_id = $2 AND r.brand_id = $1
		ORDER BY r.id DESC LIMIT $3`, brandID, subID, maxHistory); err != nil {
		return out, err
	}
	return out, nil
}
