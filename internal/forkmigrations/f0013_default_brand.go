package forkmigrations

import "github.com/jmoiron/sqlx"

// f0013DefaultBrand records the default brand: the one the install was
// migrated into (or created with). In single-host mode (no app.admin_url)
// its host also serves the admin, so changing app.root_url never locks the
// admin out of the install's original address. It's recorded once, so no
// other brand can become "default" later (say, after it's deleted): another
// business's domain never serves the admin.
func f0013DefaultBrand(tx *sqlx.Tx) error {
	_, err := tx.Exec(`
INSERT INTO settings (key, value)
    SELECT 'fork.default_brand_id', TO_JSONB(MIN(id)) FROM brands HAVING MIN(id) IS NOT NULL
ON CONFLICT (key) DO NOTHING;
`)
	return err
}
