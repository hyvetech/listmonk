-- Brand-scoped subscriber tags. Membership ("subscriber in brand") is read
-- through the brand_subscriptions view only.

-- name: get-tags
-- Tags of a brand ($1), or of every brand ($1 = 0), with subscriber counts.
SELECT t.*, b.name AS brand_name, COALESCE(c.n, 0) AS subscriber_count FROM tags t
    JOIN brands b ON b.id = t.brand_id
    LEFT JOIN (SELECT tag_id, COUNT(*) AS n FROM subscriber_tags GROUP BY tag_id) c ON c.tag_id = t.id
    WHERE ($1 = 0 OR t.brand_id = $1)
    ORDER BY t.brand_id, LOWER(t.name);

-- name: get-tag
SELECT t.*, (SELECT COUNT(*) FROM subscriber_tags WHERE tag_id = t.id) AS subscriber_count
    FROM tags t WHERE t.id = $1;

-- name: create-tag
INSERT INTO tags (brand_id, name, slug, color, description, public_assignable)
    VALUES ($1, $2, $3, $4, $5, $6) RETURNING id;

-- name: update-tag
UPDATE tags SET name = $2, slug = $3, color = $4, description = $5, public_assignable = $6, updated_at = NOW()
    WHERE id = $1;

-- name: delete-tag
DELETE FROM tags WHERE id = $1;

-- name: merge-tags
-- Gives everyone holding tag $1 tag $2 (keeping $1's source), then deletes
-- $1. No events: merging reorganises tags, it isn't a subscriber change.
WITH moved AS (
    INSERT INTO subscriber_tags (subscriber_id, tag_id, source, source_ref, created_at)
        SELECT subscriber_id, $2, source, source_ref, created_at FROM subscriber_tags WHERE tag_id = $1
        ON CONFLICT (subscriber_id, tag_id) DO NOTHING
)
DELETE FROM tags WHERE id = $1;

-- name: resolve-tags
-- IDs of the brand's ($1) tags with the given slugs ($2). With $3, missing
-- ones are created with the given names ($4, same order as $2); DO UPDATE
-- (a no-op) returns rows another transaction creates concurrently, which
-- DO NOTHING would hide. With $5, only publicly assignable tags are
-- returned.
WITH want AS (
    SELECT slug, name FROM UNNEST($2::TEXT[], $4::TEXT[]) AS w(slug, name)
),
created AS (
    INSERT INTO tags (brand_id, name, slug)
        SELECT $1, name, slug FROM want WHERE $3
        ON CONFLICT (brand_id, slug) DO UPDATE SET slug = EXCLUDED.slug
        RETURNING id, public_assignable
)
SELECT id FROM (
    SELECT id, public_assignable FROM tags WHERE brand_id = $1 AND slug IN (SELECT slug FROM want)
    UNION
    SELECT id, public_assignable FROM created
) t WHERE NOT $5 OR public_assignable
ORDER BY id;

-- name: brand-tag-ids
-- The given tag IDs ($2) that belong to the brand ($1).
SELECT id FROM tags WHERE brand_id = $1 AND id = ANY($2::INT[]) ORDER BY id;

-- name: tags-brands
-- Each given tag's brand.
SELECT id, brand_id FROM tags WHERE id = ANY($1::INT[]);

-- name: add-subscriber-tags
-- Adds the brand's ($1) tags ($3) to the subscribers ($2) who belong to the
-- brand, with an event for each tag actually added. Returns how many tags
-- were added and how many of the subscribers belong to the brand.
WITH t AS (
    SELECT id FROM tags WHERE brand_id = $1 AND id = ANY($3::INT[])
),
s AS (
    SELECT DISTINCT subscriber_id FROM brand_subscriptions WHERE brand_id = $1 AND subscriber_id = ANY($2::INT[])
),
ins AS (
    INSERT INTO subscriber_tags (subscriber_id, tag_id, source, source_ref)
        SELECT s.subscriber_id, t.id, $4::tag_source, NULLIF($5, '') FROM s CROSS JOIN t
        ON CONFLICT (subscriber_id, tag_id) DO NOTHING
        RETURNING subscriber_id, tag_id
),
ev AS (
    INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref)
        SELECT $1, subscriber_id, 'tag_added',
            JSONB_BUILD_OBJECT('tag_id', tag_id, 'source', $4::TEXT, 'source_ref', NULLIF($5, ''))
        FROM ins
)
SELECT (SELECT COUNT(*) FROM ins) AS added, (SELECT COUNT(*) FROM s) AS members;

-- name: remove-subscriber-tags
-- Removes the brand's ($1) tags ($3) from the subscribers ($2), with an
-- event for each tag actually removed. Returns how many were removed.
WITH del AS (
    DELETE FROM subscriber_tags st USING tags t
        WHERE t.id = st.tag_id AND t.brand_id = $1 AND st.tag_id = ANY($3::INT[]) AND st.subscriber_id = ANY($2::INT[])
        RETURNING st.subscriber_id, st.tag_id
),
ev AS (
    INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref)
        SELECT $1, subscriber_id, 'tag_removed',
            JSONB_BUILD_OBJECT('tag_id', tag_id, 'source', $4::TEXT, 'source_ref', NULLIF($5, ''))
        FROM del
)
SELECT COUNT(*) FROM del;

-- name: get-subscriber-tags
-- A subscriber's ($1) tags in a brand ($2), or in every brand ($2 = 0).
SELECT t.*, b.name AS brand_name, 0 AS subscriber_count FROM subscriber_tags st
    JOIN tags t ON t.id = st.tag_id JOIN brands b ON b.id = t.brand_id
    WHERE st.subscriber_id = $1 AND ($2 = 0 OR t.brand_id = $2)
    ORDER BY t.brand_id, LOWER(t.name);

-- name: lock-subscriber
SELECT id FROM subscribers WHERE id = $1 FOR UPDATE;

-- name: add-pending-form-tags
-- Holds the brand's ($1) tags ($3) for a subscriber ($2) until they confirm
-- one of the lists ($4, the brand's). Lists they've already confirmed get
-- no hold: no opt-in e-mail goes out for them, so a later confirmation of
-- another list mustn't count as consent.
INSERT INTO pending_form_tags (subscriber_id, tag_id, list_id)
    SELECT $2, t.id, l.id FROM tags t CROSS JOIN lists l
    WHERE t.brand_id = $1 AND t.id = ANY($3::INT[]) AND l.brand_id = $1 AND l.id = ANY($4::INT[])
    AND NOT EXISTS (SELECT 1 FROM subscriber_lists sl
        WHERE sl.subscriber_id = $2 AND sl.list_id = l.id AND sl.status = 'confirmed')
    ON CONFLICT DO NOTHING;

-- name: apply-pending-form-tags
-- Adds the subscriber's ($2) held form tags of the brand ($1) whose list
-- they have now confirmed, with events, and drops every held tag that was
-- applied. Returns how many were added.
WITH ready AS (
    SELECT DISTINCT pt.tag_id FROM pending_form_tags pt
        JOIN tags t ON t.id = pt.tag_id AND t.brand_id = $1 AND t.public_assignable
        JOIN subscriber_lists sl ON sl.subscriber_id = pt.subscriber_id AND sl.list_id = pt.list_id AND sl.status = 'confirmed'
        WHERE pt.subscriber_id = $2
),
done AS (
    DELETE FROM pending_form_tags WHERE subscriber_id = $2 AND tag_id IN (SELECT tag_id FROM ready)
),
ins AS (
    INSERT INTO subscriber_tags (subscriber_id, tag_id, source)
        SELECT $2, tag_id, 'form' FROM ready
        ON CONFLICT (subscriber_id, tag_id) DO NOTHING
        RETURNING subscriber_id, tag_id
),
ev AS (
    INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref)
        SELECT $1, subscriber_id, 'tag_added', JSONB_BUILD_OBJECT('tag_id', tag_id, 'source', 'form', 'source_ref', NULL)
        FROM ins
)
SELECT COUNT(*) FROM ins;

-- name: export-subscriber-tags
-- The tags of subscribers ($1, by ID, or $3, one by UUID) in a brand ($2),
-- or in every brand ($2 = 0), for exports.
SELECT st.subscriber_id, t.name, b.slug AS brand_slug, st.source, st.created_at
    FROM subscriber_tags st
    JOIN tags t ON t.id = st.tag_id JOIN brands b ON b.id = t.brand_id
    WHERE (st.subscriber_id = ANY($1::INT[])
        OR st.subscriber_id = (SELECT id FROM subscribers WHERE uuid = NULLIF($3, '')::UUID))
    AND ($2 = 0 OR t.brand_id = $2)
    ORDER BY st.subscriber_id, b.slug, LOWER(t.name);
