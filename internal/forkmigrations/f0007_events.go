package forkmigrations

import "github.com/jmoiron/sqlx"

// f0007Events adds event collection:
//
//   - fork_cursors: how far the collector (internal/automation) has read
//     link_clicks and campaign_views.
//   - Triggers on subscriber_lists that write subscribed, confirmed and
//     unsubscribed events in the same transaction as the change, so every
//     path (public forms, admin, imports, bounces) is captured without
//     touching upstream code, and the confirmed event's time is a reliable
//     "confirmed at" (the statement's time). They're statement-level, with
//     no exception block: a subtransaction per statement would use an
//     xid per row in the importer's one-row-per-statement transactions.
//     Their insert can't fail on valid data (lists.brand_id is NOT NULL and
//     the subscriber exists), so an error means a bug and fails the write
//     rather than losing events silently.
//   - automation.* settings (no settings UI yet).
func f0007Events(tx *sqlx.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS fork_cursors (
    name       TEXT PRIMARY KEY,
    last_id    BIGINT NOT NULL DEFAULT 0,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);

-- New subscriptions: subscribed, and confirmed when inserted confirmed.
-- Rows inserted as unsubscribed (e.g. imported) aren't events.
CREATE OR REPLACE FUNCTION fork_subscriptions_inserted() RETURNS TRIGGER AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM fork_new_subs WHERE status != 'unsubscribed') THEN
        RETURN NULL;
    END IF;

    INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref, created_at)
    SELECT l.brand_id, n.subscriber_id, e.type::subscriber_event_type,
           JSONB_BUILD_OBJECT('list_id', n.list_id, 'status', n.status), STATEMENT_TIMESTAMP()
    FROM fork_new_subs n
    JOIN lists l ON l.id = n.list_id
    CROSS JOIN LATERAL (VALUES (1, 'subscribed'), (2, 'confirmed')) AS e(ord, type)
    WHERE n.status != 'unsubscribed' AND (e.ord = 1 OR n.status = 'confirmed')
    ORDER BY n.subscriber_id, n.list_id, e.ord;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

-- Status changes:
--   to confirmed:    confirmed (after subscribed if it was unsubscribed)
--   to unsubscribed: unsubscribed
--   unsubscribed to unconfirmed: subscribed (a resubscribe)
-- "from" is the previous status. Only rows whose status changed are
-- expanded (mass updates such as blocklisting rewrite unchanged rows too).
CREATE OR REPLACE FUNCTION fork_subscriptions_updated() RETURNS TRIGGER AS $$
BEGIN
    INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref, created_at)
    WITH changed AS (
        SELECT n.subscriber_id, n.list_id, o.status AS old_status, n.status AS new_status
        FROM fork_new_subs n
        JOIN fork_old_subs o ON o.subscriber_id = n.subscriber_id AND o.list_id = n.list_id
        WHERE o.status IS DISTINCT FROM n.status
    )
    SELECT l.brand_id, c.subscriber_id, e.type::subscriber_event_type,
           JSONB_BUILD_OBJECT('list_id', c.list_id, 'status', c.new_status, 'from', c.old_status), STATEMENT_TIMESTAMP()
    FROM changed c
    JOIN lists l ON l.id = c.list_id
    CROSS JOIN LATERAL (VALUES (1, 'subscribed'), (2, 'confirmed'), (3, 'unsubscribed')) AS e(ord, type)
    WHERE (e.ord = 1 AND c.old_status = 'unsubscribed')
       OR (e.ord = 2 AND c.new_status = 'confirmed')
       OR (e.ord = 3 AND c.new_status = 'unsubscribed')
    ORDER BY c.subscriber_id, c.list_id, e.ord;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS fork_subscriptions_inserted ON subscriber_lists;
CREATE TRIGGER fork_subscriptions_inserted AFTER INSERT ON subscriber_lists
    REFERENCING NEW TABLE AS fork_new_subs
    FOR EACH STATEMENT EXECUTE FUNCTION fork_subscriptions_inserted();

DROP TRIGGER IF EXISTS fork_subscriptions_updated ON subscriber_lists;
CREATE TRIGGER fork_subscriptions_updated AFTER UPDATE ON subscriber_lists
    REFERENCING OLD TABLE AS fork_old_subs NEW TABLE AS fork_new_subs
    FOR EACH STATEMENT EXECUTE FUNCTION fork_subscriptions_updated();

INSERT INTO settings (key, value) VALUES
    ('automation.enabled', 'true'),
    ('automation.interval', '"30s"'),
    ('automation.batch_size', '1000')
ON CONFLICT (key) DO NOTHING;
`)
	return err
}
