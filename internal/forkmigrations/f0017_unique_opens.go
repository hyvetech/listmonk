package forkmigrations

import "github.com/jmoiron/sqlx"

// f0017UniqueOpens recounts fork_event_counts' unique_opens (f0016) as the
// dashboard's open rate needs them: a subscriber's first open of each
// e-mail, plus every open recorded without a subscriber (individual
// tracking off) or whose campaign is gone, which can't be told apart. f0016 left the anonymous ones
// out, so installs that tracked anonymously showed an open rate near zero.
// Rows past the dash_views cursor are counted by reports.RollUp, which
// counts the same way. It also indexes rule runs by rule and time for the
// Automations overview's per-rule numbers.
func f0017UniqueOpens(tx *sqlx.Tx) error {
	_, err := tx.Exec(`
CREATE INDEX IF NOT EXISTS idx_rule_runs_rule_time ON rule_runs(rule_id, created_at);

DELETE FROM fork_event_counts WHERE kind = 'unique_opens';

INSERT INTO fork_event_counts (hour, brand_id, kind, n)
SELECT TO_TIMESTAMP(FLOOR(EXTRACT(EPOCH FROM f.created_at) / 3600) * 3600), COALESCE(cb.brand_id, 0), 'unique_opens', COUNT(*)
FROM (
    SELECT DISTINCT ON (campaign_id, subscriber_id) campaign_id, created_at
    FROM campaign_views
    WHERE id <= (SELECT COALESCE(MAX(last_id), 0) FROM fork_cursors WHERE name = 'dash_views')
        AND subscriber_id IS NOT NULL AND campaign_id IS NOT NULL AND created_at IS NOT NULL
    ORDER BY campaign_id, subscriber_id, id
) f LEFT JOIN campaign_brands cb ON cb.campaign_id = f.campaign_id
GROUP BY 1, 2
ON CONFLICT (hour, brand_id, kind) DO UPDATE SET n = fork_event_counts.n + EXCLUDED.n;

INSERT INTO fork_event_counts (hour, brand_id, kind, n)
SELECT TO_TIMESTAMP(FLOOR(EXTRACT(EPOCH FROM v.created_at) / 3600) * 3600), COALESCE(cb.brand_id, 0), 'unique_opens', COUNT(*)
FROM campaign_views v LEFT JOIN campaign_brands cb ON cb.campaign_id = v.campaign_id
WHERE v.id <= (SELECT COALESCE(MAX(last_id), 0) FROM fork_cursors WHERE name = 'dash_views')
    AND (v.subscriber_id IS NULL OR v.campaign_id IS NULL) AND v.created_at IS NOT NULL
GROUP BY 1, 2
ON CONFLICT (hour, brand_id, kind) DO UPDATE SET n = fork_event_counts.n + EXCLUDED.n;
`)
	return err
}
