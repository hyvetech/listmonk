package forkmigrations

import "github.com/jmoiron/sqlx"

// f0005UserBrands restricts admin users to brands. A user without rows
// may work in every brand, so a brand users are restricted to can't be
// deleted (RESTRICT): cascading would silently lift their restriction.
func f0005UserBrands(tx *sqlx.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS user_brands (
    user_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE ON UPDATE CASCADE,
    brand_id INTEGER NOT NULL REFERENCES brands(id) ON DELETE RESTRICT ON UPDATE CASCADE,
    PRIMARY KEY (user_id, brand_id)
);
CREATE INDEX IF NOT EXISTS idx_user_brands_brand_id ON user_brands(brand_id);
`)
	return err
}
