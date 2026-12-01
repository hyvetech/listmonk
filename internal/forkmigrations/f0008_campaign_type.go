package forkmigrations

import "github.com/jmoiron/sqlx"

// f0008CampaignTypeSequence adds the `sequence` campaign type: the backing
// campaign of a sequence step. It's on its own because a new enum value
// can't be used in the transaction that adds it (f0009 uses it).
func f0008CampaignTypeSequence(tx *sqlx.Tx) error {
	_, err := tx.Exec(`ALTER TYPE campaign_type ADD VALUE IF NOT EXISTS 'sequence'`)
	return err
}
