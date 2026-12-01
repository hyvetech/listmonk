package forkmigrations

import "github.com/jmoiron/sqlx"

// f0003TemplateBrands lets a template belong to a brand. NULL (every
// existing template) means shared by all brands.
func f0003TemplateBrands(tx *sqlx.Tx) error {
	_, err := tx.Exec(`
ALTER TABLE templates ADD COLUMN IF NOT EXISTS brand_id INTEGER NULL;
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'templates_brand_id_fkey') THEN
        ALTER TABLE templates ADD CONSTRAINT templates_brand_id_fkey FOREIGN KEY (brand_id)
            REFERENCES brands(id) ON DELETE RESTRICT ON UPDATE CASCADE;
    END IF;
END $$;
CREATE INDEX IF NOT EXISTS idx_templates_brand_id ON templates(brand_id);
`)
	return err
}
