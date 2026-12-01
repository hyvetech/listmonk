-- name: get-brands
SELECT b.*, (SELECT COUNT(*) FROM lists WHERE lists.brand_id = b.id) AS list_count,
    (SELECT COUNT(*) FROM campaign_brands cb WHERE cb.brand_id = b.id) AS campaign_count,
    (SELECT COUNT(*) FROM templates t WHERE t.brand_id = b.id) AS template_count
    FROM brands b
    WHERE ($1 = 0 OR b.id = $1)
    ORDER BY b.name, b.id;

-- name: create-brand
INSERT INTO brands (uuid, name, slug, root_url, host, logo_url, favicon_url, site_url,
                    from_addresses, default_template_id, footer)
    VALUES (GEN_RANDOM_UUID(), $1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
    RETURNING id;

-- name: update-brand
-- The slug is not updatable: brand-specific subscriber attributes are keyed by it.
UPDATE brands SET
    name = $2, root_url = $3, host = $4, logo_url = $5, favicon_url = $6,
    site_url = $7, from_addresses = $8, default_template_id = $9, footer = $10,
    updated_at = NOW()
    WHERE id = $1;

-- name: delete-brand
-- Deletes a brand unless it is the last one. Returns the number of deleted rows.
-- Lists reference brands with ON DELETE RESTRICT, so a brand with lists errors.
-- FOR UPDATE locks every brand row so that concurrent deletes serialise and
-- can't both see two brands and leave none.
WITH d AS (
    DELETE FROM brands WHERE id = $1
        AND (SELECT COUNT(*) FROM (SELECT id FROM brands FOR UPDATE) b) > 1
    RETURNING id
)
SELECT COUNT(*) FROM d;

-- name: count-brands
SELECT COUNT(*) FROM brands;

-- name: get-single-brand-id
-- Returns the brand ID if exactly one brand exists, else 0.
SELECT CASE WHEN COUNT(*) = 1 THEN MIN(id) ELSE 0 END FROM brands;

-- name: brand-exists
SELECT EXISTS (SELECT 1 FROM brands WHERE id = $1);

-- name: get-template-type
SELECT type FROM templates WHERE id = $1;

-- name: get-lists-brands
-- Distinct brands of the given lists.
SELECT DISTINCT brand_id FROM lists WHERE id = ANY($1::INT[]) ORDER BY brand_id;

-- name: get-campaign-brand
-- A campaign's pinned brand, else the brand of its first remaining list, else 0.
SELECT COALESCE(
    (SELECT brand_id FROM campaign_brands WHERE campaign_id = $1),
    (SELECT l.brand_id FROM campaign_lists cl JOIN lists l ON l.id = cl.list_id
        WHERE cl.campaign_id = $1 ORDER BY l.brand_id LIMIT 1),
    0);

-- name: set-campaign-brand
INSERT INTO campaign_brands (campaign_id, brand_id) VALUES ($1, $2)
    ON CONFLICT (campaign_id) DO UPDATE SET brand_id = EXCLUDED.brand_id;

-- name: get-brand-list-ids
SELECT id FROM lists WHERE brand_id = $1 ORDER BY id;

-- name: get-template-brand
-- A template's brand: 0 if shared, -1 if the template doesn't exist.
SELECT COALESCE((SELECT COALESCE(brand_id, 0) FROM templates WHERE id = $1), -1);

-- name: set-template-brand
UPDATE templates SET brand_id = NULLIF($2, 0) WHERE id = $1;

-- name: get-all-user-brands
SELECT user_id, brand_id FROM user_brands ORDER BY user_id, brand_id;

-- name: delete-user-brands
DELETE FROM user_brands WHERE user_id = $1;

-- name: insert-user-brands
INSERT INTO user_brands (user_id, brand_id) SELECT $1, UNNEST($2::INT[]) ON CONFLICT DO NOTHING;

-- name: user-exists
SELECT EXISTS (SELECT 1 FROM users WHERE id = $1);

-- name: get-legacy-campaigns
-- Campaigns whose e-mails were sent with another host than their brand's
-- (see legacy.go), with their brand.
SELECT l.host, c.uuid::TEXT AS uuid, cb.brand_id
    FROM legacy_campaign_hosts l
    JOIN campaigns c ON c.id = l.campaign_id
    JOIN campaign_brands cb ON cb.campaign_id = l.campaign_id;
