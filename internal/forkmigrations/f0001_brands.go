package forkmigrations

import (
	"encoding/json"
	"fmt"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/brands"
)

// f0001Brands creates the brands table, creates a default brand from the
// install's current settings, and assigns every existing list to it.
func f0001Brands(tx *sqlx.Tx) error {
	if _, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS brands (
    id                  SERIAL PRIMARY KEY,
    uuid                UUID NOT NULL UNIQUE,
    name                TEXT NOT NULL,
    slug                TEXT NOT NULL UNIQUE,
    root_url            TEXT NOT NULL UNIQUE,

    -- Lowercased hostname of root_url (no port). Requests are matched to a
    -- brand by host, so it must be unique across brands.
    host                TEXT NOT NULL UNIQUE,

    logo_url            TEXT NOT NULL DEFAULT '',
    favicon_url         TEXT NOT NULL DEFAULT '',
    site_url            TEXT NOT NULL DEFAULT '',
    from_addresses      TEXT[] NOT NULL DEFAULT '{}',
    default_template_id INTEGER NULL REFERENCES templates(id) ON DELETE SET NULL ON UPDATE CASCADE,
    footer              TEXT NOT NULL DEFAULT '',

    created_at          TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);

ALTER TABLE lists ADD COLUMN IF NOT EXISTS brand_id INTEGER NULL;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'lists_brand_id_fkey') THEN
        ALTER TABLE lists ADD CONSTRAINT lists_brand_id_fkey FOREIGN KEY (brand_id)
            REFERENCES brands(id) ON DELETE RESTRICT ON UPDATE CASCADE;
    END IF;
END $$;
CREATE INDEX IF NOT EXISTS idx_lists_brand_id ON lists(brand_id);
`); err != nil {
		return err
	}

	b, err := defaultBrand(tx)
	if err != nil {
		return err
	}

	if _, err := tx.Exec(`
INSERT INTO brands (uuid, name, slug, root_url, host, logo_url, favicon_url, from_addresses)
    SELECT GEN_RANDOM_UUID(), $1, $2, $3, $4, $5, $6, $7
    WHERE NOT EXISTS (SELECT 1 FROM brands)`,
		b.Name, b.Slug, b.RootURL, b.Host, b.LogoURL, b.FaviconURL, b.FromAddresses); err != nil {
		return fmt.Errorf("error creating default brand: %w", err)
	}

	_, err = tx.Exec(`
UPDATE lists SET brand_id = (SELECT MIN(id) FROM brands) WHERE brand_id IS NULL;
ALTER TABLE lists ALTER COLUMN brand_id SET NOT NULL;`)
	return err
}

// defaultBrand builds the default brand from the current app settings.
func defaultBrand(tx *sqlx.Tx) (brands.Brand, error) {
	var raw []struct {
		Key   string          `db:"key"`
		Value json.RawMessage `db:"value"`
	}
	if err := tx.Select(&raw, `SELECT key, value FROM settings WHERE key IN
		('app.site_name', 'app.root_url', 'app.logo_url', 'app.favicon_url', 'app.from_email')`); err != nil {
		return brands.Brand{}, err
	}

	var (
		str  = map[string]string{}
		from []string
	)
	for _, r := range raw {
		if r.Key == "app.from_email" {
			// An array since v7; a single string before that.
			if err := json.Unmarshal(r.Value, &from); err != nil {
				var s string
				if json.Unmarshal(r.Value, &s) == nil {
					from = []string{s}
				}
			}
			continue
		}
		var s string
		_ = json.Unmarshal(r.Value, &s)
		str[r.Key] = s
	}

	b := brands.DefaultFromSettings(str["app.site_name"], str["app.root_url"],
		str["app.logo_url"], str["app.favicon_url"], from)

	b, err := brands.Normalize(b)
	if err != nil {
		return b, fmt.Errorf("error building default brand: %w", err)
	}
	return b, nil
}
