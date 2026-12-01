package forkmigrations

import "github.com/jmoiron/sqlx"

// f0010Worker adds what the automation worker needs to enrol and send:
//
//   - subscriber_events (xid, id) index and fork_cursors.last_xid: event
//     consumers read events in commit order by (xid, id), taking only
//     events of transactions older than every running one, so an event
//     committed late (a long import) is never skipped.
//   - sequence_sends.queued_at: when a send was (re)queued, for crash
//     recovery.
//   - fork_alerts: failures the owner must see (SMTP authentication,
//     throttling, billing, a high failure rate), shown in the admin until
//     dismissed.
func f0010Worker(tx *sqlx.Tx) error {
	_, err := tx.Exec(`
CREATE INDEX IF NOT EXISTS idx_subscriber_events_xid ON subscriber_events(xid, id);
ALTER TABLE fork_cursors ADD COLUMN IF NOT EXISTS last_xid XID8 NOT NULL DEFAULT '0';
ALTER TABLE sequence_sends ADD COLUMN IF NOT EXISTS queued_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW();
CREATE INDEX IF NOT EXISTS idx_sends_queued ON sequence_sends(queued_at) WHERE status = 'queued';
-- The sender's due enrollments per sequence.
CREATE INDEX IF NOT EXISTS idx_enrollments_seq_due ON sequence_enrollments(sequence_id, next_send_at) WHERE status = 'active';

CREATE TABLE IF NOT EXISTS fork_alerts (
    id           SERIAL PRIMARY KEY,
    kind         TEXT NOT NULL,
    message      TEXT NOT NULL,
    count        INTEGER NOT NULL DEFAULT 1,
    created_at   TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    last_seen_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    dismissed_at TIMESTAMP WITH TIME ZONE NULL
);
-- One open alert per kind: repeats bump its count.
CREATE UNIQUE INDEX IF NOT EXISTS idx_fork_alerts_open ON fork_alerts(kind) WHERE dismissed_at IS NULL;
`)
	return err
}
