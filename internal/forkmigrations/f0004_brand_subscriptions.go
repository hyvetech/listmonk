package forkmigrations

import "github.com/jmoiron/sqlx"

// f0004BrandSubscriptions adds the brand_subscriptions view: a subscriber
// belongs to a brand if they have a subscription (any status) to one of
// its lists. Every "subscriber in brand" check reads membership through
// this view, so a later move to brand-scoped subscriber records only
// changes the view and its helpers.
func f0004BrandSubscriptions(tx *sqlx.Tx) error {
	_, err := tx.Exec(`
CREATE OR REPLACE VIEW brand_subscriptions AS
    SELECT sl.subscriber_id, l.brand_id, sl.list_id, sl.status, sl.created_at, sl.updated_at
    FROM subscriber_lists sl JOIN lists l ON l.id = sl.list_id;
`)
	return err
}
