package forkmigrations

import "github.com/jmoiron/sqlx"

// f0014Consolidation supports consolidating installs into one:
//   - legacy_campaign_hosts: hosts a campaign's e-mails were sent with
//     before it moved to another brand (--move-list --with-history) or
//     install (--merge-instance). On those hosts the campaign's public URLs
//     keep working as its brand's.
//   - link_aliases: tracked link UUIDs from a merged install whose URL was
//     already tracked here (links.url is unique), pointing at the existing
//     link, so the links in e-mails it sent keep redirecting.
func f0014Consolidation(tx *sqlx.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS legacy_campaign_hosts (
    campaign_id INTEGER NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE ON UPDATE CASCADE,
    host        TEXT NOT NULL,
    PRIMARY KEY (campaign_id, host)
);

CREATE TABLE IF NOT EXISTS link_aliases (
    uuid    UUID NOT NULL PRIMARY KEY,
    link_id INTEGER NOT NULL REFERENCES links(id) ON DELETE CASCADE ON UPDATE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_link_aliases_link_id ON link_aliases(link_id);
`)
	return err
}
