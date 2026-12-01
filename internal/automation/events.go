package automation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"
)

// Event consumers read subscriber_events in commit order: by (xid, id),
// only events of transactions older than every transaction still running
// (pg_snapshot_xmin). Every such transaction has ended, so nothing can
// still appear before the cursor: an event committed late by a long import
// is read when it commits, never skipped. Each batch is handled in the
// transaction that moves the cursor, so a failed batch is read again.

// Event is one subscriber_events row.
type Event struct {
	ID           int64           `db:"id"`
	Xid          string          `db:"xid"`
	BrandID      int             `db:"brand_id"`
	SubscriberID int             `db:"subscriber_id"`
	Type         string          `db:"type"`
	Ref          json.RawMessage `db:"ref"`
	CreatedAt    time.Time       `db:"created_at"`
}

// EventRef is the fields of an event's ref that consumers use.
type EventRef struct {
	ListID     int    `json:"list_id"`
	Status     string `json:"status"`
	From       string `json:"from"`
	TagID      int    `json:"tag_id"`
	SequenceID int    `json:"sequence_id"`
	StepID     int    `json:"step_id"`
	CampaignID int    `json:"campaign_id"`
	URL        string `json:"url"`
}

// ParseRef decodes an event's ref (zero values for missing fields).
func (e Event) ParseRef() EventRef {
	var r EventRef
	_ = json.Unmarshal(e.Ref, &r)
	return r
}

// StartCursor creates cursor name if missing: at the start of the event
// log (fromStart) or at its current end.
func StartCursor(ctx context.Context, db *sqlx.DB, name string, fromStart bool) error {
	q := `INSERT INTO fork_cursors (name, last_xid, last_id) VALUES ($1, '0', 0) ON CONFLICT (name) DO NOTHING`
	if !fromStart {
		// Every event of a transaction older than the oldest running one
		// is behind the cursor; everything else is ahead of it.
		q = `INSERT INTO fork_cursors (name, last_xid, last_id)
			VALUES ($1, PG_SNAPSHOT_XMIN(PG_CURRENT_SNAPSHOT()), 0) ON CONFLICT (name) DO NOTHING`
	}
	if _, err := db.ExecContext(ctx, q, name); err != nil {
		return fmt.Errorf("error creating cursor %s: %w", name, err)
	}
	return nil
}

// CheckCursor repairs the event log after the database was restored into
// a new cluster: transaction IDs restart there, so the cursor and the
// restored events carry IDs ahead of every new event, which would sort
// behind them and never be read. If the cursor is ahead of this cluster's
// transaction IDs, the restored events are re-stamped as old (xid 0, read)
// and the cursor is moved to the current end of the log, in one
// transaction. Events written between the restore and this check are
// missed. It reports whether a repair happened.
func CheckCursor(ctx context.Context, db *sqlx.DB, name string) (bool, error) {
	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var stale bool
	if err := tx.GetContext(ctx, &stale, `SELECT last_xid > PG_SNAPSHOT_XMIN(PG_CURRENT_SNAPSHOT()) FROM fork_cursors WHERE name = $1 FOR UPDATE`, name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("error checking cursor %s: %w", name, err)
	}
	if !stale {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE subscriber_events SET xid = '0'
		WHERE xid >= PG_SNAPSHOT_XMIN(PG_CURRENT_SNAPSHOT())`); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE fork_cursors SET last_xid = PG_SNAPSHOT_XMIN(PG_CURRENT_SNAPSHOT()), last_id = 0, updated_at = NOW()
		WHERE last_xid > PG_SNAPSHOT_XMIN(PG_CURRENT_SNAPSHOT())`); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// ConsumeEvents reads up to batch events after cursor name and passes
// them to fn in one transaction with the cursor's move. It returns the
// number of events read; fewer than batch means it's caught up.
func ConsumeEvents(ctx context.Context, db *sqlx.DB, name string, batch int,
	fn func(ctx context.Context, tx *sqlx.Tx, evs []Event) error) (int, error) {
	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	// Another instance holding the cursor is consuming; skip this pass.
	var cur struct {
		Xid string `db:"last_xid"`
		ID  int64  `db:"last_id"`
	}
	if err := tx.GetContext(ctx, &cur, `SELECT last_xid::TEXT AS last_xid, last_id FROM fork_cursors
		WHERE name = $1 FOR UPDATE SKIP LOCKED`, name); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, fmt.Errorf("error reading cursor %s: %w", name, err)
	}

	var evs []Event
	if err := tx.SelectContext(ctx, &evs, `
SELECT id, xid::TEXT AS xid, brand_id, subscriber_id, type::TEXT AS type, ref, created_at
FROM subscriber_events
WHERE (xid, id) > ($1::XID8, $2)
    AND xid < PG_SNAPSHOT_XMIN(PG_CURRENT_SNAPSHOT())
ORDER BY xid, id
LIMIT $3`, cur.Xid, cur.ID, batch); err != nil {
		return 0, err
	}

	if len(evs) > 0 {
		if err := fn(ctx, tx, evs); err != nil {
			return 0, err
		}
		last := evs[len(evs)-1]
		cur.Xid, cur.ID = last.Xid, last.ID
	}
	if _, err := tx.ExecContext(ctx, `UPDATE fork_cursors SET last_xid = $2::XID8, last_id = $3, updated_at = NOW() WHERE name = $1`,
		name, cur.Xid, cur.ID); err != nil {
		return 0, err
	}
	return len(evs), tx.Commit()
}
