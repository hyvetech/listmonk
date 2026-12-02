package forkmigrations

import "github.com/jmoiron/sqlx"

// f0016EventCounts adds hourly opens, unique opens and clicks per brand for
// the dashboard, so long ranges don't scan campaign_views and link_clicks.
//
//   - fork_event_counts: count per UTC hour, brand (the campaign's; 0 when
//     the campaign is gone) and kind (opens, unique_opens, clicks).
//     unique_opens counts a subscriber's first open of a campaign (only
//     with individual tracking, which records the subscriber).
//   - It's kept current by internal/reports RollUp, which reads both tables
//     forward from cursors in fork_cursors (dash_views, dash_clicks). Nothing
//     is added to upstream's tracking inserts.
//   - History is filled in here, and the cursors set past it. The upgrade
//     runs with the app stopped, so nothing is inserted meanwhile.
//   - Indexes for the dashboard's live counts: bounces by campaign and time
//     already exist; subscriber_events gets (type, created_at) for
//     subscriptions and unsubscribes in a range.
func f0016EventCounts(tx *sqlx.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS fork_event_counts (
    hour     TIMESTAMP WITH TIME ZONE NOT NULL,
    brand_id INTEGER NOT NULL,
    kind     TEXT NOT NULL CHECK (kind IN ('opens', 'unique_opens', 'clicks')),
    n        BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (hour, brand_id, kind)
);

CREATE INDEX IF NOT EXISTS idx_subscriber_events_type_time ON subscriber_events(type, created_at);

DO $$
DECLARE
    views_max  BIGINT := (SELECT COALESCE(MAX(id), 0) FROM campaign_views);
    clicks_max BIGINT := (SELECT COALESCE(MAX(id), 0) FROM link_clicks);
BEGIN
    IF EXISTS (SELECT 1 FROM fork_cursors WHERE name IN ('dash_views', 'dash_clicks')) THEN
        RETURN;
    END IF;

    INSERT INTO fork_event_counts (hour, brand_id, kind, n)
    SELECT TO_TIMESTAMP(FLOOR(EXTRACT(EPOCH FROM v.created_at) / 3600) * 3600), COALESCE(cb.brand_id, 0), 'opens', COUNT(*)
    FROM campaign_views v LEFT JOIN campaign_brands cb ON cb.campaign_id = v.campaign_id
    WHERE v.id <= views_max AND v.created_at IS NOT NULL
    GROUP BY 1, 2;

    INSERT INTO fork_event_counts (hour, brand_id, kind, n)
    SELECT TO_TIMESTAMP(FLOOR(EXTRACT(EPOCH FROM f.created_at) / 3600) * 3600), COALESCE(cb.brand_id, 0), 'unique_opens', COUNT(*)
    FROM (
        SELECT DISTINCT ON (campaign_id, subscriber_id) campaign_id, created_at
        FROM campaign_views
        WHERE id <= views_max AND subscriber_id IS NOT NULL AND campaign_id IS NOT NULL AND created_at IS NOT NULL
        ORDER BY campaign_id, subscriber_id, id
    ) f LEFT JOIN campaign_brands cb ON cb.campaign_id = f.campaign_id
    GROUP BY 1, 2;

    INSERT INTO fork_event_counts (hour, brand_id, kind, n)
    SELECT TO_TIMESTAMP(FLOOR(EXTRACT(EPOCH FROM k.created_at) / 3600) * 3600), COALESCE(cb.brand_id, 0), 'clicks', COUNT(*)
    FROM link_clicks k LEFT JOIN campaign_brands cb ON cb.campaign_id = k.campaign_id
    WHERE k.id <= clicks_max AND k.created_at IS NOT NULL
    GROUP BY 1, 2;

    INSERT INTO fork_cursors (name, last_id) VALUES ('dash_views', views_max), ('dash_clicks', clicks_max)
    ON CONFLICT (name) DO NOTHING;
END $$;
`)
	return err
}
