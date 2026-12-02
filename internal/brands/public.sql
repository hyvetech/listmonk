-- Public (brand host) lookups. A campaign's brand is its pinned brand, else
-- the brand of its first remaining list, else 0 (as get-campaign-brand).

-- name: get-campaign-brand-by-ref
-- A campaign's ID and brand by UUID ($1) or archive slug ($2). No row if
-- the campaign doesn't exist.
SELECT c.id, COALESCE(
    (SELECT brand_id FROM campaign_brands WHERE campaign_id = c.id),
    (SELECT l.brand_id FROM campaign_lists cl JOIN lists l ON l.id = cl.list_id
        WHERE cl.campaign_id = c.id ORDER BY l.brand_id LIMIT 1),
    0) AS brand_id
FROM campaigns c
WHERE CASE WHEN $1::UUID IS NOT NULL THEN c.uuid = $1::UUID ELSE c.archive_slug = $2 END;

-- name: get-brand-archived-campaigns
-- Upstream's get-archived-campaigns limited to the brand's ($4) campaigns.
-- $5 is upstream's $4 (a list's archive: its UUID, or '').
SELECT COUNT(*) OVER () AS total, campaigns.*,
    ARRAY(SELECT lists.uuid FROM campaign_lists JOIN lists ON lists.id = campaign_lists.list_id
          WHERE campaign_lists.campaign_id = campaigns.id ORDER BY lists.id) AS list_uuids,
    COALESCE(templates.body, (SELECT body FROM templates WHERE is_default = true LIMIT 1), '') AS template_body
    FROM campaigns
    LEFT JOIN templates ON (
        CASE WHEN $3 = 'default' THEN templates.id = campaigns.template_id
        ELSE templates.id = campaigns.archive_template_id END
    )
    WHERE campaigns.archive=true AND campaigns.type='regular' AND campaigns.status=ANY('{running, paused, finished}')
    AND COALESCE(
        (SELECT brand_id FROM campaign_brands WHERE campaign_id = campaigns.id),
        (SELECT l.brand_id FROM campaign_lists cl JOIN lists l ON l.id = cl.list_id
            WHERE cl.campaign_id = campaigns.id ORDER BY l.brand_id LIMIT 1),
        0) = $4
    AND ($5 = '' OR EXISTS (
        SELECT 1 FROM campaign_lists
        JOIN lists ON lists.id = campaign_lists.list_id
        WHERE campaign_lists.campaign_id = campaigns.id AND lists.uuid = NULLIF($5, '')::UUID AND lists.type = 'public'
    ))
    ORDER by campaigns.started_at DESC NULLS LAST, campaigns.id DESC OFFSET $1 LIMIT $2;

-- name: get-link-alias
-- The link UUID a merged install's link UUID ($1) stands for (link_aliases),
-- unless $1 is a link here.
SELECT l.uuid::TEXT FROM link_aliases a JOIN links l ON l.id = a.link_id
    WHERE a.uuid = $1::UUID AND NOT EXISTS (SELECT 1 FROM links WHERE uuid = $1::UUID);
