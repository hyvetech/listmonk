-- Sequences, their steps and backing campaigns.

-- name: get-sequences
-- Sequences of a brand ($1; 0 = every brand) on the lists given ($2: all
-- lists, else $3), with status $4 ('' = any), or the one sequence $5
-- (0 = all), with enrollment and send counts.
SELECT s.id, s.uuid, s.brand_id, s.list_id, l.name AS list_name, l.optin::TEXT AS list_optin,
    s.name, s.description, s.status, s.trigger, COALESCE(s.trigger_tag_id, 0) AS trigger_tag_id,
    COALESCE(s.entry_conditions, 'null') AS entry_conditions,
    COALESCE(s.exit_conditions, 'null') AS exit_conditions,
    COALESCE(s.goal, 'null') AS goal,
    s.stop_on_goal, s.allow_reentry, s.on_resubscribe,
    COALESCE(TO_CHAR(s.send_window_start, 'HH24:MI'), '') AS send_window_start,
    COALESCE(TO_CHAR(s.send_window_end, 'HH24:MI'), '') AS send_window_end,
    s.timezone, s.skip_weekends, s.activated_at, s.paused_at, s.created_at, s.updated_at,
    COALESCE(e.active, 0) AS active, COALESCE(e.completed, 0) AS completed,
    COALESCE(e.converted, 0) AS converted, COALESCE(e.enrolled, 0) AS enrolled,
    COALESCE(c.sent, 0) AS sent, COALESCE(c.views, 0) AS views, COALESCE(c.clicks, 0) AS clicks,
    c.last_send
FROM sequences s
JOIN lists l ON l.id = s.list_id
LEFT JOIN LATERAL (
    SELECT COUNT(*) FILTER (WHERE status IN ('active', 'paused')) AS active,
        COUNT(*) FILTER (WHERE completed_at IS NOT NULL) AS completed,
        COUNT(*) FILTER (WHERE converted_at IS NOT NULL) AS converted,
        COUNT(*) AS enrolled
    FROM sequence_enrollments WHERE sequence_id = s.id
) e ON TRUE
LEFT JOIN LATERAL (
    SELECT SUM(cp.sent)::BIGINT AS sent,
        SUM((SELECT COUNT(*) FROM campaign_views WHERE campaign_id = cp.id))::BIGINT AS views,
        SUM((SELECT COUNT(*) FROM link_clicks WHERE campaign_id = cp.id))::BIGINT AS clicks,
        MAX((SELECT MAX(sent_at) FROM sequence_sends WHERE step_id = st.id AND status = 'sent')) AS last_send
    FROM sequence_steps st JOIN campaigns cp ON cp.id = st.campaign_id
    WHERE st.sequence_id = s.id
) c ON TRUE
WHERE ($1 = 0 OR s.brand_id = $1)
    AND ($2 OR s.list_id = ANY($3::INT[]))
    AND ($4 = '' OR s.status::TEXT = $4)
    AND ($5 = 0 OR s.id = $5)
ORDER BY s.brand_id, LOWER(s.name), s.id;

-- name: get-steps
-- A sequence's steps in order, with their campaigns' subject and From
-- address, and their send counts.
SELECT st.id, st.uuid, st.sequence_id, st.position, st.delay_value, st.delay_unit, st.status,
    COALESCE(st.send_conditions, 'null') AS send_conditions,
    COALESCE(st.on_send_actions, 'null') AS on_send_actions,
    st.campaign_id, st.created_at, st.updated_at,
    c.subject, c.from_email, (TRIM(c.body) != '') AS has_body, c.sent,
    (SELECT COUNT(*) FROM sequence_sends WHERE step_id = st.id) AS sends
FROM sequence_steps st JOIN campaigns c ON c.id = st.campaign_id
WHERE st.sequence_id = $1
ORDER BY st.position;

-- name: lock-sequence
SELECT id, brand_id, list_id, status, activated_at FROM sequences WHERE id = $1 FOR UPDATE;

-- name: create-sequence
INSERT INTO sequences (brand_id, list_id, name, description, trigger, trigger_tag_id,
    entry_conditions, exit_conditions, goal, stop_on_goal, allow_reentry, on_resubscribe,
    send_window_start, send_window_end, timezone, skip_weekends)
VALUES ($1, $2, $3, $4, $5::sequence_trigger, NULLIF($6, 0), $7::JSONB, $8::JSONB, $9::JSONB, $10, $11,
    $12::sequence_resubscribe, NULLIF($13, '')::TIME, NULLIF($14, '')::TIME, $15, $16)
RETURNING id;

-- name: update-sequence
UPDATE sequences SET list_id = $2, name = $3, description = $4, trigger = $5::sequence_trigger,
    trigger_tag_id = NULLIF($6, 0), entry_conditions = $7::JSONB, exit_conditions = $8::JSONB, goal = $9::JSONB,
    stop_on_goal = $10, allow_reentry = $11, on_resubscribe = $12::sequence_resubscribe,
    send_window_start = NULLIF($13, '')::TIME, send_window_end = NULLIF($14, '')::TIME,
    timezone = $15, skip_weekends = $16, updated_at = NOW()
WHERE id = $1;

-- name: has-enrollments
SELECT EXISTS (SELECT 1 FROM sequence_enrollments WHERE sequence_id = $1);

-- name: move-step-campaigns
-- Points a sequence's step campaigns at its (new) list $2.
UPDATE campaign_lists cl SET list_id = $2, list_name = (SELECT name FROM lists WHERE id = $2)
    FROM sequence_steps st
    WHERE st.sequence_id = $1 AND cl.campaign_id = st.campaign_id;

-- name: set-status
-- Sets a sequence's status: activated_at on first activation, paused_at
-- while paused.
UPDATE sequences SET status = $2::sequence_status,
    activated_at = (CASE WHEN $2 = 'active' THEN COALESCE(activated_at, NOW()) ELSE activated_at END),
    paused_at = (CASE WHEN $2 = 'paused' THEN NOW() ELSE NULL END),
    updated_at = NOW()
WHERE id = $1;

-- name: stop-enrollments
-- Stops a sequence's current enrollments with reason $2.
UPDATE sequence_enrollments SET status = 'stopped', stopped_reason = $2::enrollment_stop_reason,
    next_send_at = NULL, updated_at = NOW()
WHERE sequence_id = $1 AND status IN ('active', 'paused');

-- name: step-campaign-ids
SELECT campaign_id FROM sequence_steps WHERE sequence_id = $1;

-- name: delete-sequence
DELETE FROM sequences WHERE id = $1;

-- name: delete-step-campaigns
DELETE FROM campaigns WHERE id = ANY($1::INT[]) AND type = 'sequence';

-- name: create-step-campaign
-- A step's backing campaign: a draft of type `sequence` on the sequence's
-- list ($4), pinned to its brand ($5), with the brand's default template
-- (or the install's). Its body is written in the campaign editor.
WITH camp AS (
    INSERT INTO campaigns (uuid, type, name, subject, from_email, body, content_type, messenger, template_id, tags)
    VALUES (GEN_RANDOM_UUID(), 'sequence', $1, $2, $3, '', 'richtext', 'email',
        COALESCE(
            (SELECT t.id FROM brands b JOIN templates t ON t.id = b.default_template_id AND t.type = 'campaign' WHERE b.id = $5),
            (SELECT id FROM templates WHERE is_default = TRUE AND type = 'campaign' LIMIT 1)),
        '{}')
    RETURNING id
),
cl AS (
    INSERT INTO campaign_lists (campaign_id, list_id, list_name)
        SELECT camp.id, l.id, l.name FROM camp, lists l WHERE l.id = $4
),
cb AS (
    INSERT INTO campaign_brands (campaign_id, brand_id) SELECT id, $5 FROM camp
)
SELECT id FROM camp;

-- name: insert-step
INSERT INTO sequence_steps (sequence_id, position, delay_value, delay_unit, status, send_conditions, on_send_actions, campaign_id)
VALUES ($1, $2, $3, $4::sequence_delay_unit, $5::sequence_step_status, $6::JSONB, $7::JSONB, $8)
RETURNING id;

-- name: update-step
UPDATE sequence_steps SET delay_value = $3, delay_unit = $4::sequence_delay_unit, status = $5::sequence_step_status,
    send_conditions = $6::JSONB, on_send_actions = $7::JSONB, updated_at = NOW()
WHERE id = $2 AND sequence_id = $1;

-- name: archive-step
UPDATE sequence_steps SET status = 'archived', updated_at = NOW() WHERE id = $2 AND sequence_id = $1;

-- name: delete-step
DELETE FROM sequence_steps WHERE id = $2 AND sequence_id = $1 RETURNING campaign_id;

-- name: renumber-steps
-- Renumbers a sequence's ($1) steps: step IDs $2 get positions $3. Current
-- enrollments keep their place: one that last received the step at old
-- position p now points at that step's new position (or, if that step was
-- deleted, at the nearest earlier remaining step's).
WITH new AS (
    SELECT UNNEST($2::INT[]) AS id, UNNEST($3::INT[]) AS position
),
old AS (
    SELECT st.id, st.position AS old_pos, new.position AS new_pos
    FROM sequence_steps st JOIN new ON new.id = st.id
    WHERE st.sequence_id = $1
),
enr AS (
    UPDATE sequence_enrollments e SET last_position_sent = COALESCE(
        (SELECT new_pos FROM old WHERE old.old_pos <= e.last_position_sent ORDER BY old.old_pos DESC LIMIT 1), 0)
    WHERE e.sequence_id = $1 AND e.last_position_sent > 0 AND e.status IN ('active', 'paused')
)
UPDATE sequence_steps st SET position = old.new_pos, updated_at = NOW()
    FROM old WHERE st.id = old.id AND st.position != old.new_pos;

-- name: list-optin
SELECT optin::TEXT FROM lists WHERE id = $1;

-- name: campaign-step
-- Whether campaign $1 is a sequence step's, and its sequence and list.
SELECT (c.type = 'sequence') AS is_step, COALESCE(st.sequence_id, 0) AS sequence_id, COALESCE(s.list_id, 0) AS list_id
FROM campaigns c
LEFT JOIN sequence_steps st ON st.campaign_id = c.id
LEFT JOIN sequences s ON s.id = st.sequence_id
WHERE c.id = $1;

-- name: sequences-on-lists
SELECT name FROM sequences WHERE list_id = ANY($1::INT[]) ORDER BY name;

-- name: sequences-with-tag
-- Names of the sequences a tag triggers.
SELECT name FROM sequences WHERE trigger_tag_id = $1 ORDER BY name;
