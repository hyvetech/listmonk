package reports

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"
)

// SubEvent is one of a subscriber's events in a brand, with the names of
// the objects it refers to (empty when the object is gone).
type SubEvent struct {
	ID        int64           `db:"id" json:"id"`
	Type      string          `db:"type" json:"type"`
	Ref       json.RawMessage `db:"ref" json:"ref"`
	CreatedAt time.Time       `db:"created_at" json:"created_at"`

	TagName      string `db:"tag_name" json:"tag_name"`
	ListName     string `db:"list_name" json:"list_name"`
	CampaignName string `db:"campaign_name" json:"campaign_name"`
	SequenceName string `db:"sequence_name" json:"sequence_name"`
	StepPosition int    `db:"step_position" json:"step_position"`
}

// MaxEventsPage is the most events SubscriberEvents returns at once.
const MaxEventsPage = 100

// SubscriberEvents returns a subscriber's events in a brand, newest first:
// up to limit (at most MaxEventsPage) events older than event before (all
// for before <= 0). The referenced tag, list, campaign, sequence and step
// are read only if they're the brand's.
func SubscriberEvents(ctx context.Context, db *sqlx.DB, brandID, subID int, before int64, limit int) ([]SubEvent, error) {
	if limit < 1 || limit > MaxEventsPage {
		limit = MaxEventsPage
	}

	out := []SubEvent{}
	err := db.SelectContext(ctx, &out, `
SELECT e.id, e.type::TEXT AS type, e.ref, e.created_at,
    COALESCE(t.name, '') AS tag_name, COALESCE(l.name, '') AS list_name,
    COALESCE(c.name, '') AS campaign_name, COALESCE(q.name, '') AS sequence_name,
    COALESCE(st.position, 0) AS step_position
FROM subscriber_events e
LEFT JOIN tags t ON t.id = `+refID("tag_id")+` AND t.brand_id = e.brand_id
LEFT JOIN lists l ON l.id = `+refID("list_id")+` AND l.brand_id = e.brand_id
LEFT JOIN campaign_brands cb ON cb.campaign_id = `+refID("campaign_id")+` AND cb.brand_id = e.brand_id
LEFT JOIN campaigns c ON c.id = cb.campaign_id
LEFT JOIN sequences q ON q.id = `+refID("sequence_id")+` AND q.brand_id = e.brand_id
LEFT JOIN sequence_steps st ON st.id = `+refID("step_id")+` AND st.sequence_id = q.id
WHERE e.brand_id = $1 AND e.subscriber_id = $2 AND ($3 <= 0 OR e.id < $3)
ORDER BY e.id DESC
LIMIT $4`, brandID, subID, before, limit)
	return out, err
}

// refID is an ID in an event's ref, as SQL: NULL unless it's a number, so
// one malformed ref can't fail the whole history.
func refID(key string) string {
	return fmt.Sprintf(`(CASE WHEN (e.ref->>'%[1]s') ~ '^[0-9]{1,18}$' THEN (e.ref->>'%[1]s')::BIGINT END)`, key)
}
