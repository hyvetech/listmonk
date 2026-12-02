package reports

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/jmoiron/sqlx"
)

// RollUpLag is how old a tracking row must be before it's counted: ids are
// allocated before commit, so a younger row with a lower id may still be in
// flight (as in internal/automation's collector). Rows stop at the first
// younger one, so none is skipped.
const RollUpLag = time.Minute

// rollUpBatch and rollUpMaxBatches bound one RollUp.
const (
	rollUpBatch      = 20000
	rollUpMaxBatches = 10
)

// rollUpLock is an advisory lock key, so concurrent dashboard loads (or
// instances) don't count the same rows twice.
const rollUpLock = 7_365_201_016

type rollUpSource struct {
	cursor string
	table  string
	// insert adds the counts of rows $1 < id <= $2.
	insert string
}

var rollUpSources = []rollUpSource{
	{
		cursor: "dash_views",
		table:  "campaign_views",
		insert: `
INSERT INTO fork_event_counts (hour, brand_id, kind, n)
SELECT hour, brand_id, kind, SUM(n) FROM (
    SELECT TO_TIMESTAMP(FLOOR(EXTRACT(EPOCH FROM v.created_at) / 3600) * 3600) AS hour,
           COALESCE(cb.brand_id, 0) AS brand_id, 'opens' AS kind, COUNT(*) AS n
    FROM campaign_views v LEFT JOIN campaign_brands cb ON cb.campaign_id = v.campaign_id
    WHERE v.id > $1 AND v.id <= $2 AND v.created_at IS NOT NULL
    GROUP BY 1, 2
    UNION ALL
    SELECT TO_TIMESTAMP(FLOOR(EXTRACT(EPOCH FROM v.created_at) / 3600) * 3600),
           COALESCE(cb.brand_id, 0), 'unique_opens', COUNT(*)
    FROM campaign_views v LEFT JOIN campaign_brands cb ON cb.campaign_id = v.campaign_id
    WHERE v.id > $1 AND v.id <= $2 AND v.created_at IS NOT NULL
        AND (v.subscriber_id IS NULL OR v.campaign_id IS NULL OR NOT EXISTS (SELECT 1 FROM campaign_views e
            WHERE e.subscriber_id = v.subscriber_id AND e.campaign_id = v.campaign_id AND e.id < v.id))
    GROUP BY 1, 2
) x GROUP BY 1, 2, 3
ON CONFLICT (hour, brand_id, kind) DO UPDATE SET n = fork_event_counts.n + EXCLUDED.n`,
	},
	{
		cursor: "dash_clicks",
		table:  "link_clicks",
		insert: `
INSERT INTO fork_event_counts (hour, brand_id, kind, n)
SELECT TO_TIMESTAMP(FLOOR(EXTRACT(EPOCH FROM k.created_at) / 3600) * 3600), COALESCE(cb.brand_id, 0), 'clicks', COUNT(*)
FROM link_clicks k LEFT JOIN campaign_brands cb ON cb.campaign_id = k.campaign_id
WHERE k.id > $1 AND k.id <= $2 AND k.created_at IS NOT NULL
GROUP BY 1, 2
ON CONFLICT (hour, brand_id, kind) DO UPDATE SET n = fork_event_counts.n + EXCLUDED.n`,
	},
}

// RollUp adds the opens and clicks recorded since the last roll-up to
// fork_event_counts (f0016). It returns at once if another roll-up is
// running. Each batch's counts and its cursor move are one transaction.
func RollUp(ctx context.Context, db *sqlx.DB, lag time.Duration) error {
	for _, src := range rollUpSources {
		for range rollUpMaxBatches {
			done, err := rollUpBatchOnce(ctx, db, src, lag)
			if errors.Is(err, errRollUpBusy) {
				return nil
			}
			if err != nil {
				return err
			}
			if done {
				break
			}
		}
	}
	return nil
}

var errRollUpBusy = errors.New("roll-up running elsewhere")

// rollUpBatchOnce counts one batch; done is true when it's caught up.
func rollUpBatchOnce(ctx context.Context, db *sqlx.DB, src rollUpSource, lag time.Duration) (done bool, err error) {
	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var locked bool
	if err := tx.GetContext(ctx, &locked, `SELECT PG_TRY_ADVISORY_XACT_LOCK($1)`, rollUpLock); err != nil {
		return false, err
	}
	if !locked {
		return true, errRollUpBusy
	}

	var cur int64
	if err := tx.GetContext(ctx, &cur, `SELECT last_id FROM fork_cursors WHERE name = $1`, src.cursor); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil // f0016 hasn't run.
		}
		return false, err
	}

	// The batch ends before the first row younger than lag.
	var upto sql.NullInt64
	if err := tx.GetContext(ctx, &upto, `
WITH r AS (SELECT id, created_at FROM `+src.table+` WHERE id > $1 ORDER BY id LIMIT $2),
young AS (SELECT MIN(id) AS id FROM r WHERE created_at > NOW() - MAKE_INTERVAL(secs => $3))
SELECT MAX(r.id) FROM r, young WHERE young.id IS NULL OR r.id < young.id`,
		cur, rollUpBatch, lag.Seconds()); err != nil {
		return false, err
	}
	if !upto.Valid {
		return true, nil
	}

	if _, err := tx.ExecContext(ctx, src.insert, cur, upto.Int64); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE fork_cursors SET last_id = $2, updated_at = NOW() WHERE name = $1`, src.cursor, upto.Int64); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return false, nil
}
