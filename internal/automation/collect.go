package automation

import (
	"context"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

// The collector turns upstream's click and view rows into subscriber
// events. It reads link_clicks and campaign_views forward from a cursor in
// fork_cursors, and never reads rows younger than lag: ids are allocated
// before commit, so a younger row with a lower id may still be in flight.
// It stops at the first row younger than lag, so a slow insert is never
// skipped. Each batch's events and the cursor move are one transaction,
// and source_key makes a re-read harmless.
//
// created_at is the inserting transaction's start time, so an insert held
// open for longer than lag can still be passed over; upstream's inserts are
// single autocommit statements, so this doesn't happen in practice.
//
// Rows without a subscriber (individual tracking off, or the subscriber
// was deleted) or without a campaign brand are skipped for good. Every
// campaign is pinned to a brand when it's created (campaign_brands), long
// before it can be clicked or opened.

// Cursor names in fork_cursors.
const (
	CursorClicks = "link_clicks"
	CursorViews  = "campaign_views"
)

// maxBatchesPerPass bounds one pass, so a large backlog doesn't hold up
// the passes after it.
const maxBatchesPerPass = 20

// source is one tailed table: its cursor, and the CTE that selects the
// events for a batch of its rows (the CTE "batch") and inserts them.
type source struct {
	cursor string
	table  string
	insert string
}

var sources = []source{
	{
		cursor: CursorClicks,
		table:  "link_clicks",
		insert: `
INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref, source_key, created_at)
    SELECT cb.brand_id, r.subscriber_id, 'link_clicked',
        JSONB_BUILD_OBJECT('campaign_id', r.campaign_id, 'link_id', r.link_id, 'url', l.url),
        'lc:' || r.id, COALESCE(r.created_at, NOW())
    FROM batch r
    JOIN campaign_brands cb ON cb.campaign_id = r.campaign_id
    JOIN links l ON l.id = r.link_id
    JOIN subs s ON s.id = r.subscriber_id
    ORDER BY r.id
ON CONFLICT (source_key) DO NOTHING`,
	},
	{
		cursor: CursorViews,
		table:  "campaign_views",
		insert: `
INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref, source_key, created_at)
    SELECT cb.brand_id, r.subscriber_id, 'email_opened',
        JSONB_BUILD_OBJECT('campaign_id', r.campaign_id),
        'cv:' || r.id, COALESCE(r.created_at, NOW())
    FROM batch r
    JOIN campaign_brands cb ON cb.campaign_id = r.campaign_id
    JOIN subs s ON s.id = r.subscriber_id
    ORDER BY r.id
ON CONFLICT (source_key) DO NOTHING`,
	},
}

// Collector reads clicks and views into subscriber_events.
type Collector struct {
	db    *sqlx.DB
	batch int
	lag   time.Duration
}

// NewCollector returns a collector that reads up to batch rows per
// transaction and leaves rows younger than lag for the next pass.
func NewCollector(db *sqlx.DB, batch int, lag time.Duration) *Collector {
	if batch < 1 {
		batch = 1000
	}
	return &Collector{db: db, batch: batch, lag: lag}
}

// Start creates missing cursors at the tables' current ends, so turning
// collection on doesn't turn the whole click and view history into events.
// Existing cursors are kept: after a pause, collection catches up.
func (c *Collector) Start(ctx context.Context) error {
	for _, s := range sources {
		if _, err := c.db.ExecContext(ctx, `INSERT INTO fork_cursors (name, last_id)
			SELECT $1, COALESCE(MAX(id), 0) FROM `+s.table+` ON CONFLICT (name) DO NOTHING`, s.cursor); err != nil {
			return fmt.Errorf("error creating cursor %s: %w", s.cursor, err)
		}
	}
	return nil
}

// Run is one collector pass. It returns the number of rows read.
func (c *Collector) Run(ctx context.Context) (int, error) {
	total := 0
	for _, s := range sources {
		for i := 0; i < maxBatchesPerPass; i++ {
			n, err := c.batchOf(ctx, s)
			total += n
			if err != nil {
				return total, fmt.Errorf("error collecting %s: %w", s.table, err)
			}
			if n < c.batch {
				break
			}
		}
	}
	return total, nil
}

// batchOf reads one batch of a source after its cursor, writes its events
// and moves the cursor, in one transaction. The cursor row is locked, so
// concurrent collectors (other instances) take turns.
func (c *Collector) batchOf(ctx context.Context, s source) (int, error) {
	tx, err := c.db.BeginTxx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var last int64
	if err := tx.GetContext(ctx, &last, `SELECT last_id FROM fork_cursors WHERE name = $1 FOR UPDATE`, s.cursor); err != nil {
		return 0, fmt.Errorf("error reading cursor: %w", err)
	}

	var res struct {
		N   int   `db:"n"`
		Max int64 `db:"max"`
	}

	// head: the next rows after the cursor. batch: head up to (not
	// including) its first row younger than the lag. subs: their
	// subscribers, locked against deletion (the events' foreign key) but
	// skipping any being deleted right now, so the collector never waits on
	// or deadlocks with upstream's bulk deletes; those clicks are dropped
	// with their subscriber (and lost if the delete rolls back, which is
	// accepted).
	q := `
WITH head AS (
    SELECT * FROM ` + s.table + ` WHERE id > $1 ORDER BY id LIMIT $2
),
young AS (
    SELECT MIN(id) AS id FROM head WHERE created_at >= NOW() - MAKE_INTERVAL(secs => $3)
),
batch AS (
    SELECT h.* FROM head h, young WHERE young.id IS NULL OR h.id < young.id
),
subs AS (
    SELECT id FROM subscribers WHERE id IN (SELECT subscriber_id FROM batch) FOR KEY SHARE SKIP LOCKED
),
ins AS (` + s.insert + `)
SELECT COUNT(*) AS n, COALESCE(MAX(id), $1) AS max FROM batch`
	if err := tx.GetContext(ctx, &res, q, last, c.batch, c.lag.Seconds()); err != nil {
		return 0, err
	}

	if _, err := tx.ExecContext(ctx, `UPDATE fork_cursors SET last_id = $2, updated_at = NOW() WHERE name = $1`,
		s.cursor, res.Max); err != nil {
		return 0, fmt.Errorf("error moving cursor: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return res.N, nil
}

// LastRun is when the collector last finished a pass (the oldest cursor
// update), or zero if it never has.
func LastRun(db *sqlx.DB) (time.Time, error) {
	var t *time.Time
	if err := db.Get(&t, `SELECT MIN(updated_at) FROM fork_cursors WHERE name = ANY($1)`,
		pq.Array([]string{CursorClicks, CursorViews})); err != nil {
		return time.Time{}, err
	}
	if t == nil {
		return time.Time{}, nil
	}
	return *t, nil
}
