// Package forkmigrations runs the fork's database migrations. They are a
// separate track from upstream's semver migrations (cmd/upgrade.go): each
// has a fixed ID, runs once in its own transaction after upstream's
// migrations, and is recorded in settings under `fork.migrations`.
package forkmigrations

import (
	"context"
	"database/sql/driver"
	"fmt"
	"log"

	"github.com/jmoiron/sqlx"
)

const (
	settingsKey = "fork.migrations"

	// Arbitrary constant key for the advisory lock that serialises
	// concurrent runs (e.g. two instances booting at once).
	lockKey = 7_365_201_001
)

type migration struct {
	id string
	fn func(tx *sqlx.Tx) error
}

// migrations is the ordered list of fork migrations. Append only; never
// reorder or rename an ID that has shipped.
var migrations = []migration{
	{"f0001", f0001Brands},
	{"f0002", f0002CampaignBrands},
	{"f0003", f0003TemplateBrands},
	{"f0004", f0004BrandSubscriptions},
	{"f0005", f0005UserBrands},
	{"f0006", f0006TagsEvents},
	{"f0007", f0007Events},
	{"f0008", f0008CampaignTypeSequence},
	{"f0009", f0009Sequences},
	{"f0010", f0010Worker},
	{"f0011", f0011Rules},
	{"f0012", f0012Reports},
	{"f0013", f0013DefaultBrand},
	{"f0014", f0014Consolidation},
	{"f0015", f0015SendCounts},
	{"f0016", f0016EventCounts},
	{"f0017", f0017UniqueOpens},
}

// forkViews, forkTables and forkTypes are the views, tables and types
// created by fork migrations, dropped by Reset. Keep in sync when a
// migration adds one.
var (
	forkViews  = []string{"brand_subscriptions"}
	forkTables = []string{"fork_event_counts", "fork_send_counts", "link_aliases", "legacy_campaign_hosts", "rule_runs", "rules", "fork_alerts", "sequence_sends", "sequence_enrollments", "sequence_steps", "sequences", "fork_cursors", "pending_form_tags", "subscriber_events", "subscriber_tags", "tags", "user_brands", "campaign_brands", "brands"}
	forkTypes  = []string{"rule_run_status", "rule_origin", "sequence_send_status", "enrollment_via", "enrollment_stop_reason", "enrollment_status",
		"sequence_delay_unit", "sequence_step_status", "sequence_resubscribe", "sequence_trigger", "sequence_status",
		"subscriber_event_type", "tag_source"}
	forkFuncs = []string{"fork_subscriptions_inserted", "fork_subscriptions_updated", "fork_count_sends"}
)

// Reset drops every fork table. A non-idempotent --install wipes upstream's
// tables (and the `fork.migrations` record with the settings table) but not
// the fork's, so it calls Reset before Run to start from a clean slate.
func Reset(db *sqlx.DB) error {
	for _, v := range forkViews {
		if _, err := db.Exec(`DROP VIEW IF EXISTS ` + v); err != nil {
			return fmt.Errorf("error dropping fork view %s: %w", v, err)
		}
	}
	for _, t := range forkTables {
		if _, err := db.Exec(`DROP TABLE IF EXISTS ` + t + ` CASCADE`); err != nil {
			return fmt.Errorf("error dropping fork table %s: %w", t, err)
		}
	}
	for _, f := range forkFuncs {
		if _, err := db.Exec(`DROP FUNCTION IF EXISTS ` + f + `() CASCADE`); err != nil {
			return fmt.Errorf("error dropping fork function %s: %w", f, err)
		}
	}
	for _, t := range forkTypes {
		if _, err := db.Exec(`DROP TYPE IF EXISTS ` + t); err != nil {
			return fmt.Errorf("error dropping fork type %s: %w", t, err)
		}
	}
	return nil
}

// Pending returns the IDs of migrations that have not been applied.
func Pending(db *sqlx.DB) ([]string, error) {
	applied, err := appliedIDs(context.Background(), db)
	if err != nil {
		return nil, err
	}

	var out []string
	for _, m := range migrations {
		if !applied[m.id] {
			out = append(out, m.id)
		}
	}
	return out, nil
}

// Run applies pending migrations in order. Each migration and its record
// commit together, so a failure leaves earlier migrations applied and the
// failed one not recorded.
func Run(db *sqlx.DB, lo *log.Logger) error {
	ctx := context.Background()

	conn, err := db.Connx(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	lo.Printf("acquiring fork migration lock")
	if _, err := conn.ExecContext(ctx, `SELECT PG_ADVISORY_LOCK($1)`, lockKey); err != nil {
		return fmt.Errorf("error acquiring fork migration lock: %w", err)
	}
	defer func() {
		if _, err := conn.ExecContext(ctx, `SELECT PG_ADVISORY_UNLOCK($1)`, lockKey); err != nil {
			// Don't return a connection that may still hold the lock to the pool.
			lo.Printf("error releasing fork migration lock, discarding connection: %v", err)
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()

	// Read after taking the lock, on the same connection, so a concurrent
	// run's work is seen.
	applied, err := appliedIDs(ctx, conn)
	if err != nil {
		return err
	}

	for _, m := range migrations {
		if applied[m.id] {
			continue
		}

		lo.Printf("running fork migration %s", m.id)
		if err := runOne(ctx, conn, m); err != nil {
			return fmt.Errorf("error running fork migration %s: %w", m.id, err)
		}
	}

	return nil
}

func runOne(ctx context.Context, conn *sqlx.Conn, m migration) error {
	tx, err := conn.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := m.fn(tx); err != nil {
		return err
	}

	if _, err := tx.Exec(`INSERT INTO settings (key, value) VALUES ($1, JSONB_BUILD_ARRAY($2::TEXT))
		ON CONFLICT (key) DO UPDATE SET value = settings.value || EXCLUDED.value, updated_at = NOW()`,
		settingsKey, m.id); err != nil {
		return err
	}

	return tx.Commit()
}

func appliedIDs(ctx context.Context, q sqlx.QueryerContext) (map[string]bool, error) {
	var ids []string
	if err := sqlx.SelectContext(ctx, q, &ids, `SELECT JSONB_ARRAY_ELEMENTS_TEXT(value) FROM settings WHERE key = $1`, settingsKey); err != nil {
		return nil, fmt.Errorf("error reading applied fork migrations: %w", err)
	}

	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}
