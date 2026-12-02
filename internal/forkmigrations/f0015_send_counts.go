package forkmigrations

import "github.com/jmoiron/sqlx"

// f0015SendCounts counts e-mails sent per hour, brand and kind (broadcast
// or sequence) for the dashboard. Upstream only keeps a running total per
// campaign (campaigns.sent), so a trigger adds every increase of it to the
// hour it happened in. Both the broadcast manager and the sequence sender
// raise campaigns.sent, so neither needs to change.
//
//   - Hours are whole UTC hours (the browser sums them by its own days).
//   - brand_id is the campaign's (campaign_brands), else its lists' brand,
//     else 0. No foreign key: the trigger must never fail a send.
//   - The upgrade runs with the app stopped (deploy.sh), so no send lands
//     between the history below and the trigger.
//   - History is filled in once, when the table is new: sequence e-mails
//     at the hour each was sent; broadcasts at the hour the campaign
//     started (upstream doesn't record when each went), with its last
//     update as the last send.
func f0015SendCounts(tx *sqlx.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS fork_send_counts (
    hour         TIMESTAMP WITH TIME ZONE NOT NULL,
    brand_id     INTEGER NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN ('broadcast', 'sequence')),
    sent         BIGINT NOT NULL DEFAULT 0,
    last_sent_at TIMESTAMP WITH TIME ZONE NOT NULL,
    PRIMARY KEY (hour, brand_id, kind)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM fork_send_counts) THEN
        RETURN;
    END IF;

    INSERT INTO fork_send_counts (hour, brand_id, kind, sent, last_sent_at)
    SELECT DATE_TRUNC('hour', ss.sent_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', q.brand_id, 'sequence', COUNT(*), MAX(ss.sent_at)
    FROM sequence_sends ss
    JOIN sequence_steps st ON st.id = ss.step_id
    JOIN sequences q ON q.id = st.sequence_id
    WHERE ss.status = 'sent' AND ss.sent_at IS NOT NULL
    GROUP BY 1, 2;

    INSERT INTO fork_send_counts (hour, brand_id, kind, sent, last_sent_at)
    SELECT DATE_TRUNC('hour', COALESCE(c.started_at, c.created_at) AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',
           COALESCE(
               (SELECT brand_id FROM campaign_brands WHERE campaign_id = c.id),
               (SELECT l.brand_id FROM campaign_lists cl JOIN lists l ON l.id = cl.list_id
                   WHERE cl.campaign_id = c.id ORDER BY l.brand_id LIMIT 1),
               0),
           'broadcast', SUM(c.sent), MAX(GREATEST(c.updated_at, COALESCE(c.started_at, c.created_at)))
    FROM campaigns c
    WHERE c.type != 'sequence' AND c.sent > 0
    GROUP BY 1, 2;
END $$;

CREATE OR REPLACE FUNCTION fork_count_sends() RETURNS TRIGGER AS $$
BEGIN
    INSERT INTO fork_send_counts (hour, brand_id, kind, sent, last_sent_at)
    VALUES (
        DATE_TRUNC('hour', NOW() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',
        COALESCE(
            (SELECT brand_id FROM campaign_brands WHERE campaign_id = NEW.id),
            (SELECT l.brand_id FROM campaign_lists cl JOIN lists l ON l.id = cl.list_id
                WHERE cl.campaign_id = NEW.id ORDER BY l.brand_id LIMIT 1),
            0),
        CASE WHEN NEW.type = 'sequence' THEN 'sequence' ELSE 'broadcast' END,
        NEW.sent - OLD.sent,
        NOW())
    ON CONFLICT (hour, brand_id, kind) DO UPDATE
        SET sent = fork_send_counts.sent + EXCLUDED.sent,
            last_sent_at = GREATEST(fork_send_counts.last_sent_at, EXCLUDED.last_sent_at);
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS fork_count_sends ON campaigns;
CREATE TRIGGER fork_count_sends AFTER UPDATE OF sent ON campaigns
    FOR EACH ROW WHEN (NEW.sent > OLD.sent)
    EXECUTE FUNCTION fork_count_sends();
`)
	return err
}
