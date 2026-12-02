-- Subscriber membership and brand-scoped subscriber actions. Membership
-- ("subscriber belongs to brand") is read only through the
-- brand_subscriptions view.

-- name: subscriber-in-brand
SELECT EXISTS (SELECT 1 FROM brand_subscriptions WHERE subscriber_id = $1 AND brand_id = $2);

-- name: subscriber-in-other-brand
SELECT EXISTS (SELECT 1 FROM brand_subscriptions WHERE subscriber_id = $1 AND brand_id != $2);

-- name: has-brand-subscriber-lists
-- has-subscriber-list (queries/subscribers.sql) in a brand view: requireAll
-- ($3) covers only the brand's ($4) lists. Lists in other brands are left to
-- the brand guards on shared fields.
SELECT s.id AS subscriber_id,
    EXISTS (SELECT 1 FROM subscriber_lists sl WHERE sl.subscriber_id = s.id AND sl.list_id = ANY($2))
    AND (NOT $3 OR NOT EXISTS (
        SELECT 1 FROM subscriber_lists sl JOIN lists l ON l.id = sl.list_id
        WHERE sl.subscriber_id = s.id AND l.brand_id = $4 AND NOT (sl.list_id = ANY($2))
    )) AS has
FROM subscribers s WHERE s.id = ANY($1);

-- name: subscribers-brands
-- Brands that any of the given subscribers belong to.
SELECT DISTINCT b.id, b.name FROM brand_subscriptions bs JOIN brands b ON b.id = bs.brand_id
    WHERE bs.subscriber_id = ANY($1::INT[]) ORDER BY b.name;

-- name: remove-brand-subscribers
-- Removes subscribers from a brand: deletes their subscriptions to the brand's
-- lists and their tags (also held form tags) and events in the brand, then deletes those who
-- belong to no other brand. Returns the number of subscribers removed from
-- the brand and the number deleted. All parts run on the same snapshot, so
-- "no other brand" is checked against other brands' lists rather than
-- against the rows being deleted.
WITH removed AS (
    DELETE FROM subscriber_lists sl USING lists l
        WHERE l.id = sl.list_id AND l.brand_id = $2 AND sl.subscriber_id = ANY($1::INT[])
        RETURNING sl.subscriber_id
),
untagged AS (
    DELETE FROM subscriber_tags st USING tags t
        WHERE t.id = st.tag_id AND t.brand_id = $2 AND st.subscriber_id = ANY($1::INT[])
),
unlogged AS (
    DELETE FROM subscriber_events WHERE brand_id = $2 AND subscriber_id = ANY($1::INT[])
),
unheld AS (
    DELETE FROM pending_form_tags pt USING tags t
        WHERE t.id = pt.tag_id AND t.brand_id = $2 AND pt.subscriber_id = ANY($1::INT[])
),
deleted AS (
    DELETE FROM subscribers s
        WHERE s.id IN (SELECT subscriber_id FROM removed)
        AND NOT EXISTS (SELECT 1 FROM brand_subscriptions bs WHERE bs.subscriber_id = s.id AND bs.brand_id != $2)
        RETURNING s.id
)
SELECT (SELECT COUNT(DISTINCT subscriber_id) FROM removed) AS removed, (SELECT COUNT(*) FROM deleted) AS deleted;

-- name: unsubscribe-brand-subscribers
-- Unsubscribes subscribers from all of a brand's lists (the brand-view
-- "blocklist"). Never touches the global blocklisted status.
UPDATE subscriber_lists sl SET status = 'unsubscribed', updated_at = NOW()
    FROM lists l
    WHERE l.id = sl.list_id AND l.brand_id = $2 AND sl.subscriber_id = ANY($1::INT[])
    AND sl.status != 'unsubscribed';

-- name: unsubscribe-brand-unconfirmed
-- Unsubscribes a subscriber's unconfirmed subscriptions to the brand's
-- lists (the unsubscribe link in a brand's opt-in e-mail).
UPDATE subscriber_lists sl SET status = 'unsubscribed', updated_at = NOW()
    FROM lists l
    WHERE l.id = sl.list_id AND l.brand_id = $2 AND sl.subscriber_id = $1
    AND sl.status = 'unconfirmed';

-- name: unsubscribe-brand-campaign
-- Unsubscribes a subscriber from a campaign's lists ($3, campaign UUID) that
-- belong to the brand (upstream's unsubscribe-by-campaign, brand-limited).
UPDATE subscriber_lists sl SET status = 'unsubscribed', updated_at = NOW()
    FROM lists l
    WHERE l.id = sl.list_id AND l.brand_id = $2 AND sl.subscriber_id = $1
    AND sl.status != 'unsubscribed'
    AND sl.list_id IN (SELECT cl.list_id FROM campaign_lists cl JOIN campaigns c ON c.id = cl.campaign_id WHERE c.uuid = $3::UUID);

-- name: get-brand-campaign-ids
-- The given campaigns that belong to the brand.
SELECT campaign_id FROM campaign_brands WHERE brand_id = $1 AND campaign_id = ANY($2::INT[]);

-- name: delete-brand-subscriber-bounces
-- Deletes a subscriber's bounces on the brand's campaigns.
DELETE FROM bounces WHERE subscriber_id = $1
    AND campaign_id IN (SELECT campaign_id FROM campaign_brands WHERE brand_id = $2);

-- name: delete-brand-subscriber-activity
-- Deletes a subscriber's views and clicks on the brand's campaigns. $3 is
-- 'campaign_views' or 'link_clicks'.
WITH v AS (
    DELETE FROM campaign_views WHERE $3 = 'campaign_views' AND subscriber_id = $1
        AND campaign_id IN (SELECT campaign_id FROM campaign_brands WHERE brand_id = $2)
),
c AS (
    DELETE FROM link_clicks WHERE $3 = 'link_clicks' AND subscriber_id = $1
        AND campaign_id IN (SELECT campaign_id FROM campaign_brands WHERE brand_id = $2)
)
SELECT TRUE;

-- name: get-brand-subscriber-charts
-- get-subscriber-charts (queries/subscribers.sql) limited to the brand's campaigns.
-- $3, $4: upstream's list permission filter (all lists, permitted list IDs).
WITH weeks AS (
    SELECT GENERATE_SERIES(DATE_TRUNC('week', CURRENT_DATE - INTERVAL '12 months'),
                           DATE_TRUNC('week', CURRENT_DATE), INTERVAL '1 week')::DATE AS date
), camps AS (
    SELECT campaign_id FROM campaign_brands WHERE brand_id = $2
), views AS (
    SELECT DATE_TRUNC('week', created_at)::DATE AS date, COUNT(*) AS count
    FROM campaign_views
    WHERE subscriber_id = $1 AND campaign_id IN (SELECT campaign_id FROM camps)
        AND ($3 OR EXISTS (
            SELECT 1 FROM campaign_lists WHERE campaign_id = campaign_views.campaign_id AND list_id = ANY($4::INT[])
        ))
        AND created_at >= CURRENT_DATE - INTERVAL '12 months' AND created_at <= NOW()
    GROUP BY date
), clicks AS (
    SELECT DATE_TRUNC('week', created_at)::DATE AS date, COUNT(*) AS count
    FROM link_clicks
    WHERE subscriber_id = $1 AND campaign_id IN (SELECT campaign_id FROM camps)
        AND ($3 OR EXISTS (
            SELECT 1 FROM campaign_lists WHERE campaign_id = link_clicks.campaign_id AND list_id = ANY($4::INT[])
        ))
        AND created_at >= CURRENT_DATE - INTERVAL '12 months' AND created_at <= NOW()
    GROUP BY date
)
SELECT JSON_BUILD_OBJECT(
    'campaign_views', JSON_AGG(JSON_BUILD_OBJECT('date', w.date, 'count', COALESCE(v.count, 0)) ORDER BY w.date),
    'link_clicks', JSON_AGG(JSON_BUILD_OBJECT('date', w.date, 'count', COALESCE(c.count, 0)) ORDER BY w.date)
)
FROM weeks w LEFT JOIN views v ON v.date = w.date LEFT JOIN clicks c ON c.date = w.date;

-- name: export-brand-subscriber-data
-- export-subscriber-data (queries/subscribers.sql) limited to the brand: its
-- lists' subscriptions and its campaigns' views and clicks. $4, $5: upstream's
-- list permission filter (all lists, permitted list IDs).
WITH prof AS (
    SELECT id, uuid, email, name, attribs, status, created_at, updated_at FROM subscribers WHERE
    CASE WHEN $1 > 0 THEN id = $1 ELSE uuid = $2 END
),
subs AS (
    SELECT subscriber_lists.status AS subscription_status,
            (CASE WHEN lists.type = 'private' THEN 'Private list' ELSE lists.name END) as name,
            lists.type, subscriber_lists.created_at
    FROM lists
    LEFT JOIN subscriber_lists ON (subscriber_lists.list_id = lists.id)
    WHERE subscriber_lists.subscriber_id = (SELECT id FROM prof) AND lists.brand_id = $3
        AND ($4 OR lists.id = ANY($5::INT[]))
),
camps AS (
    SELECT campaign_id FROM campaign_brands WHERE brand_id = $3
),
views AS (
    SELECT subject as campaign, COUNT(subscriber_id) as views FROM campaign_views
        LEFT JOIN campaigns ON (campaigns.id = campaign_views.campaign_id)
        WHERE subscriber_id = (SELECT id FROM prof) AND campaign_views.campaign_id IN (SELECT campaign_id FROM camps)
        AND ($4 OR EXISTS (
            SELECT 1 FROM campaign_lists WHERE campaign_id = campaign_views.campaign_id AND list_id = ANY($5::INT[])
        ))
        GROUP BY campaigns.id ORDER BY campaigns.id
),
clicks AS (
    SELECT url, COUNT(subscriber_id) as clicks FROM link_clicks
        LEFT JOIN links ON (links.id = link_clicks.link_id)
        WHERE subscriber_id = (SELECT id FROM prof) AND link_clicks.campaign_id IN (SELECT campaign_id FROM camps)
        AND ($4 OR EXISTS (
            SELECT 1 FROM campaign_lists WHERE campaign_id = link_clicks.campaign_id AND list_id = ANY($5::INT[])
        ))
        GROUP BY links.id ORDER BY links.id
)
SELECT (SELECT email FROM prof) as email,
        COALESCE((SELECT JSON_AGG(t) FROM prof t), '{}') AS profile,
        COALESCE((SELECT JSON_AGG(t) FROM subs t), '[]') AS subscriptions,
        COALESCE((SELECT JSON_AGG(t) FROM views t), '[]') AS campaign_views,
        COALESCE((SELECT JSON_AGG(t) FROM clicks t), '[]') AS link_clicks;

-- name: get-brand-dashboard-counts
-- mat_dashboard_counts (schema.sql) for one brand, computed live.
WITH subs AS (
    SELECT s.status, COUNT(*) AS num FROM subscribers s
        WHERE s.id IN (SELECT subscriber_id FROM brand_subscriptions WHERE brand_id = $1)
        GROUP BY s.status
), l AS (
    SELECT * FROM lists WHERE brand_id = $1
), c AS (
    SELECT * FROM campaigns WHERE id IN (SELECT campaign_id FROM campaign_brands WHERE brand_id = $1)
)
SELECT JSON_BUILD_OBJECT(
    'subscribers', JSON_BUILD_OBJECT(
        'total', COALESCE((SELECT SUM(num) FROM subs), 0),
        'blocklisted', COALESCE((SELECT num FROM subs WHERE status = 'blocklisted'), 0),
        'orphans', 0
    ),
    'lists', JSON_BUILD_OBJECT(
        'total', (SELECT COUNT(*) FROM l),
        'private', (SELECT COUNT(*) FROM l WHERE type = 'private'),
        'public', (SELECT COUNT(*) FROM l WHERE type = 'public'),
        'optin_single', (SELECT COUNT(*) FROM l WHERE optin = 'single'),
        'optin_double', (SELECT COUNT(*) FROM l WHERE optin = 'double')
    ),
    -- Sequence step campaigns aren't campaigns to the dashboard (they're
    -- always drafts), but their sends count as messages.
    'campaigns', JSON_BUILD_OBJECT(
        'total', (SELECT COUNT(*) FROM c WHERE type != 'sequence'),
        'by_status', COALESCE((SELECT JSON_OBJECT_AGG(status, num) FROM (SELECT status, COUNT(*) AS num FROM c WHERE type != 'sequence' GROUP BY status) r), '{}')
    ),
    'messages', COALESCE((SELECT SUM(sent) FROM c), 0)
);

-- name: get-brand-dashboard-charts
-- mat_dashboard_charts (schema.sql) for one brand's campaigns, computed live:
-- daily views and clicks over the 30 days up to the latest one.
WITH camps AS (
    SELECT campaign_id FROM campaign_brands WHERE brand_id = $1
),
clicks AS (
    SELECT JSON_AGG(ROW_TO_JSON(row)) FROM (
        WITH d AS (
            SELECT created_at::DATE AS to_date, created_at::DATE - INTERVAL '30 DAY' AS from_date
            FROM link_clicks WHERE campaign_id IN (SELECT campaign_id FROM camps) ORDER BY id DESC LIMIT 1
        )
        SELECT COUNT(*) AS count, created_at::DATE AS date FROM link_clicks
            WHERE campaign_id IN (SELECT campaign_id FROM camps)
            AND created_at >= (SELECT from_date FROM d) AND created_at < (SELECT to_date FROM d) + INTERVAL '1 day'
            GROUP BY date ORDER BY date
    ) row
),
views AS (
    SELECT JSON_AGG(ROW_TO_JSON(row)) FROM (
        WITH d AS (
            SELECT created_at::DATE AS to_date, created_at::DATE - INTERVAL '30 DAY' AS from_date
            FROM campaign_views WHERE campaign_id IN (SELECT campaign_id FROM camps) ORDER BY id DESC LIMIT 1
        )
        SELECT COUNT(*) AS count, created_at::DATE AS date FROM campaign_views
            WHERE campaign_id IN (SELECT campaign_id FROM camps)
            AND created_at >= (SELECT from_date FROM d) AND created_at < (SELECT to_date FROM d) + INTERVAL '1 day'
            GROUP BY date ORDER BY date
    ) row
)
SELECT JSON_BUILD_OBJECT('link_clicks', COALESCE((SELECT * FROM clicks), '[]'),
                         'campaign_views', COALESCE((SELECT * FROM views), '[]'));
