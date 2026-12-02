package reports_test

import (
	"context"
	"testing"
	"time"

	"github.com/knadh/listmonk/internal/forktest"
	"github.com/knadh/listmonk/internal/reports"
)

func TestAutomationsData(t *testing.T) {
	db, a, b := fixture(t)
	ctx := context.Background()

	// Sequence 7 (brand A, list 101, steps 71 and 72): 1 and 2 active
	// (2's next e-mail in 30 minutes), 3 completed. Step 71 sent to 1, 2
	// and 3, step 72 to 3. Events: 3 entered, 1 completed, 1 converted,
	// 1 exited. A rule with a failed run.
	forktest.MustExec(t, db, `UPDATE sequences SET status = 'active' WHERE id = 7`)
	forktest.MustExec(t, db, `INSERT INTO sequence_enrollments (id, sequence_id, subscriber_id, status, next_send_at) VALUES
		(1, 7, 1, 'active', NOW() + INTERVAL '3 days'), (2, 7, 2, 'active', NOW() + INTERVAL '30 minutes'), (3, 7, 3, 'completed', NULL)`)
	forktest.MustExec(t, db, `INSERT INTO sequence_sends (enrollment_id, step_id, subscriber_id, campaign_id, status, sent_at) VALUES
		(1, 71, 1, 801, 'sent', NOW()), (2, 71, 2, 801, 'sent', NOW()), (3, 71, 3, 801, 'sent', NOW()), (3, 72, 3, 802, 'sent', NOW())`)
	forktest.MustExec(t, db, `INSERT INTO campaign_views (campaign_id, subscriber_id) VALUES (801, 1), (801, 1), (802, NULL)`)
	forktest.MustExec(t, db, `INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref) VALUES
		($1, 1, 'sequence_entered', '{"sequence_id": 7}'), ($1, 2, 'sequence_entered', '{"sequence_id": 7}'),
		($1, 3, 'sequence_entered', '{"sequence_id": 7}'), ($1, 3, 'sequence_completed', '{"sequence_id": 7}'),
		($1, 2, 'sequence_converted', '{"sequence_id": 7}'), ($1, 4, 'sequence_exited', '{"sequence_id": 7, "reason": "manual"}')`, a)
	forktest.MustExec(t, db, `INSERT INTO rules (id, brand_id, name, enabled, trigger_type, actions) VALUES (61, $1, 'R', true, 'tag_added', '[]')`, a)
	forktest.MustExec(t, db, `INSERT INTO rule_runs (rule_id, event_id, brand_id, subscriber_id, status, error)
		VALUES (61, (SELECT MAX(id) FROM subscriber_events), $1, 1, 'failed', 'boom')`, a)

	r := reports.ParseDashRange("7d", "", "", time.UTC, time.Now().Add(time.Minute), time.Time{})
	d, err := reports.AutomationsData(ctx, db, reports.AutoScope{BrandID: a, AllLists: true, RuleIDs: []int{61}}, r)
	if err != nil {
		t.Fatal(err)
	}
	want := reports.AutoTotals{InSequence: 2, Entered: 3, Completed: 1, Converted: 1, Exited: 1, Sent: 4, RuleRuns: 1, RuleFailed: 1}
	if d.Totals != want {
		t.Errorf("totals = %+v, want %+v", d.Totals, want)
	}
	if d.Upcoming != (reports.Upcoming{Hour: 1, Day: 1, Week: 2}) {
		t.Errorf("upcoming = %+v", d.Upcoming)
	}
	if len(d.Sequences) != 1 {
		t.Fatalf("sequences = %+v", d.Sequences)
	}
	q := d.Sequences[0]
	if q.Active != 2 || q.Entered != 3 || q.Completed != 1 || q.Converted != 1 || q.Sent != 4 || q.Opens != 2 || q.Due24h != 1 || !q.NextSend.Valid {
		t.Errorf("sequence = %+v", q)
	}
	if len(q.Steps) != 2 || q.Steps[0].Sent != 3 || q.Steps[1].Sent != 1 || q.MaxStep() != 3 {
		t.Errorf("steps = %+v", q.Steps)
	}
	if rs := d.Rules[61]; rs.Runs != 1 || rs.Failed != 1 || !rs.LastRun.Valid {
		t.Errorf("rule = %+v", rs)
	}
	if len(d.Activity) != 7 || !d.Activity[0].IsRule || d.Activity[0].Kind != "rule_failed" || d.Activity[0].Detail != "boom" {
		t.Errorf("activity = %+v", d.Activity)
	}

	// Not the user's list, or another brand: nothing.
	for _, s := range []reports.AutoScope{{BrandID: a, ListIDs: []int{201}}, {BrandID: b, AllLists: true}} {
		d, err := reports.AutomationsData(ctx, db, s, r)
		if err != nil {
			t.Fatal(err)
		}
		if d.Totals != (reports.AutoTotals{}) || len(d.Sequences) != 0 || len(d.Activity) != 0 {
			t.Errorf("scope %+v: %+v %d %d", s, d.Totals, len(d.Sequences), len(d.Activity))
		}
	}
}
