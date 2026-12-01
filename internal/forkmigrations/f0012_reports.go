package forkmigrations

import "github.com/jmoiron/sqlx"

// f0012Reports adds indexes for reports: a sequence's enrollment,
// completion, conversion, exit and send events in a date range (sequence
// report), and a brand's tag and click events (funnel report).
// (Exit and conversion events now also carry the step last sent, so they
// can be credited to it; earlier ones have none.)
func f0012Reports(tx *sqlx.Tx) error {
	_, err := tx.Exec(`
CREATE INDEX IF NOT EXISTS idx_subscriber_events_seq ON subscriber_events ((ref->>'sequence_id'), type, created_at)
    WHERE type IN ('sequence_entered', 'sequence_completed', 'sequence_converted', 'sequence_exited', 'step_sent');
-- Funnel stages: a brand's tag-added events of a tag, link clicks of an
-- e-mail, over time.
CREATE INDEX IF NOT EXISTS idx_subscriber_events_tag ON subscriber_events(brand_id, (ref->>'tag_id'), created_at)
    WHERE type = 'tag_added';
CREATE INDEX IF NOT EXISTS idx_subscriber_events_click ON subscriber_events(brand_id, (ref->>'campaign_id'), created_at)
    WHERE type = 'link_clicked';
`)
	return err
}
