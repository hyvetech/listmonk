package forkmigrations

import "github.com/jmoiron/sqlx"

// pinCampaignsSQL pins every campaign without a brand to the brand most of
// its lists belong to (lowest brand ID on a tie). Campaigns whose lists
// were all deleted take the default brand.
const pinCampaignsSQL = `
INSERT INTO campaign_brands (campaign_id, brand_id)
    SELECT c.id, COALESCE(
        (SELECT l.brand_id FROM campaign_lists cl JOIN lists l ON l.id = cl.list_id
            WHERE cl.campaign_id = c.id
            GROUP BY l.brand_id ORDER BY COUNT(*) DESC, l.brand_id LIMIT 1),
        (SELECT MIN(id) FROM brands))
    FROM campaigns c
    WHERE NOT EXISTS (SELECT 1 FROM campaign_brands cb WHERE cb.campaign_id = c.id)
    ON CONFLICT (campaign_id) DO NOTHING`

// f0002CampaignBrands pins every campaign to a brand, so its e-mails use
// that brand's URLs even after its lists are deleted, and adds the
// app.admin_url setting (empty: single-host mode).
func f0002CampaignBrands(tx *sqlx.Tx) error {
	if _, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS campaign_brands (
    campaign_id INTEGER PRIMARY KEY REFERENCES campaigns(id) ON DELETE CASCADE ON UPDATE CASCADE,
    brand_id    INTEGER NOT NULL REFERENCES brands(id) ON DELETE RESTRICT ON UPDATE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_campaign_brands_brand_id ON campaign_brands(brand_id);

INSERT INTO settings (key, value) VALUES ('app.admin_url', '""') ON CONFLICT (key) DO NOTHING;
`); err != nil {
		return err
	}

	_, err := tx.Exec(pinCampaignsSQL)
	return err
}

// PinCampaigns pins campaigns created outside the API (the installer's
// sample campaign) to a brand.
func PinCampaigns(db sqlx.Execer) error {
	_, err := db.Exec(pinCampaignsSQL)
	return err
}
