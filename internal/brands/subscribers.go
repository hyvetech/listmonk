package brands

import (
	_ "embed"
	"fmt"

	"github.com/jmoiron/sqlx"
	"github.com/jmoiron/sqlx/types"
	"github.com/knadh/goyesql/v2"
	goyesqlx "github.com/knadh/goyesql/v2/sqlx"
	"github.com/knadh/listmonk/models"
	"github.com/lib/pq"
)

//go:embed subscribers.sql
var subscribersSQL []byte

// Subscribers answers "does this subscriber belong to this brand" and runs
// brand-scoped subscriber actions. Membership is read only through the
// brand_subscriptions view (any subscription to one of the brand's lists),
// so a later move to brand-scoped subscriber records stays contained here.
type Subscribers struct {
	q struct {
		InBrand           *sqlx.Stmt `query:"subscriber-in-brand"`
		InOtherBrand      *sqlx.Stmt `query:"subscriber-in-other-brand"`
		SubscribersBrands *sqlx.Stmt `query:"subscribers-brands"`
		HasLists          *sqlx.Stmt `query:"has-brand-subscriber-lists"`
		Remove            *sqlx.Stmt `query:"remove-brand-subscribers"`
		Unsubscribe       *sqlx.Stmt `query:"unsubscribe-brand-subscribers"`
		UnsubUnconfirmed  *sqlx.Stmt `query:"unsubscribe-brand-unconfirmed"`
		UnsubCampaign     *sqlx.Stmt `query:"unsubscribe-brand-campaign"`
		CampaignIDs       *sqlx.Stmt `query:"get-brand-campaign-ids"`
		DeleteActivity    *sqlx.Stmt `query:"delete-brand-subscriber-activity"`
		DeleteBounces     *sqlx.Stmt `query:"delete-brand-subscriber-bounces"`
		Charts            *sqlx.Stmt `query:"get-brand-subscriber-charts"`
		Export            *sqlx.Stmt `query:"export-brand-subscriber-data"`
		DashboardCounts   *sqlx.Stmt `query:"get-brand-dashboard-counts"`
		DashboardCharts   *sqlx.Stmt `query:"get-brand-dashboard-charts"`
	}
}

// BrandRef is a brand's ID and name.
type BrandRef struct {
	ID   int    `db:"id" json:"id"`
	Name string `db:"name" json:"name"`
}

// NewSubscribers prepares the queries on db.
func NewSubscribers(db *sqlx.DB) (*Subscribers, error) {
	qMap, err := goyesql.ParseBytes(subscribersSQL)
	if err != nil {
		return nil, fmt.Errorf("error parsing brand subscriber queries: %w", err)
	}

	s := &Subscribers{}
	if err := goyesqlx.ScanToStruct(&s.q, qMap, db.Unsafe()); err != nil {
		return nil, fmt.Errorf("error preparing brand subscriber queries: %w", err)
	}
	return s, nil
}

// InBrand reports whether a subscriber belongs to a brand.
func (s *Subscribers) InBrand(subID, brandID int) (bool, error) {
	var ok bool
	err := s.q.InBrand.Get(&ok, subID, brandID)
	return ok, err
}

// HasLists is core.HasSubscriberLists in a brand view: requireAll asks
// for permission on every one of the subscriber's lists in the brand, not
// on lists in other brands.
func (s *Subscribers) HasLists(brandID int, subIDs, listIDs []int, requireAll bool) (map[int]bool, error) {
	var res []struct {
		SubID int  `db:"subscriber_id"`
		Has   bool `db:"has"`
	}
	if err := s.q.HasLists.Select(&res, pq.Array(subIDs), pq.Array(listIDs), requireAll, brandID); err != nil {
		return nil, err
	}
	out := make(map[int]bool, len(res))
	for _, r := range res {
		out[r.SubID] = r.Has
	}
	return out, nil
}

// InOtherBrand reports whether a subscriber belongs to any brand other
// than brandID.
func (s *Subscribers) InOtherBrand(subID, brandID int) (bool, error) {
	var ok bool
	err := s.q.InOtherBrand.Get(&ok, subID, brandID)
	return ok, err
}

// Brands returns the brands any of the subscribers belong to.
func (s *Subscribers) Brands(subIDs []int) ([]BrandRef, error) {
	out := []BrandRef{}
	err := s.q.SubscribersBrands.Select(&out, pq.Array(subIDs))
	return out, err
}

// Remove removes subscribers from a brand: their subscriptions to the
// brand's lists go, and those who then belong to no other brand are
// deleted. It returns how many were removed from the brand and how many
// were deleted.
//
// Later phases (tags, sequence enrollments, events) add their brand-scoped
// rows to this removal.
func (s *Subscribers) Remove(brandID int, subIDs []int) (removed, deleted int, err error) {
	var out struct {
		Removed int `db:"removed"`
		Deleted int `db:"deleted"`
	}
	if err := s.q.Remove.Get(&out, pq.Array(subIDs), brandID); err != nil {
		return 0, 0, err
	}
	return out.Removed, out.Deleted, nil
}

// Unsubscribe unsubscribes subscribers from all of a brand's lists. It
// never sets the global blocklisted status.
func (s *Subscribers) Unsubscribe(brandID int, subIDs []int) error {
	_, err := s.q.Unsubscribe.Exec(pq.Array(subIDs), brandID)
	return err
}

// UnsubscribeUnconfirmed unsubscribes a subscriber's unconfirmed
// subscriptions to the brand's lists.
func (s *Subscribers) UnsubscribeUnconfirmed(brandID, subID int) error {
	_, err := s.q.UnsubUnconfirmed.Exec(subID, brandID)
	return err
}

// UnsubscribeCampaign unsubscribes a subscriber from the lists of a
// campaign (by UUID) that belong to the brand.
func (s *Subscribers) UnsubscribeCampaign(brandID, subID int, campUUID string) error {
	_, err := s.q.UnsubCampaign.Exec(subID, brandID, campUUID)
	return err
}

// BrandCampaigns returns the set of the given campaign IDs that belong to
// the brand.
func (s *Subscribers) BrandCampaigns(brandID int, campIDs []int) (map[int]bool, error) {
	var ids []int
	if err := s.q.CampaignIDs.Select(&ids, brandID, pq.Array(campIDs)); err != nil {
		return nil, err
	}
	out := make(map[int]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// DeleteBounces deletes a subscriber's bounces on the brand's campaigns.
func (s *Subscribers) DeleteBounces(brandID, subID int) error {
	_, err := s.q.DeleteBounces.Exec(subID, brandID)
	return err
}

// DeleteActivity deletes a subscriber's views ("campaign_views") or clicks
// ("link_clicks") on the brand's campaigns.
func (s *Subscribers) DeleteActivity(brandID, subID int, typ string) error {
	_, err := s.q.DeleteActivity.Exec(subID, brandID, typ)
	return err
}

// Charts returns a subscriber's weekly views and clicks on the brand's
// campaigns, in the shape of upstream's get-subscriber-charts. allLists and
// listIDs are upstream's list permission filter.
func (s *Subscribers) Charts(brandID, subID int, allLists bool, listIDs []int) (types.JSONText, error) {
	var out types.JSONText
	err := s.q.Charts.Get(&out, subID, brandID, allLists, pq.Array(listIDs))
	return out, err
}

// Export returns a subscriber's export data limited to the brand: the
// shared profile, the brand's subscriptions, and views and clicks on the
// brand's campaigns. Either id or uuid identifies the subscriber. allLists
// and listIDs are upstream's list permission filter.
func (s *Subscribers) Export(brandID, id int, uuid string, allLists bool, listIDs []int) (models.SubscriberExportProfile, error) {
	var uu any // NULL rather than '' when exporting by ID.
	if uuid != "" {
		uu = uuid
	}
	var out models.SubscriberExportProfile
	err := s.q.Export.Get(&out, id, uu, brandID, allLists, pq.Array(listIDs))
	return out, err
}

// DashboardCounts returns the dashboard counts for a brand, in the shape of
// upstream's mat_dashboard_counts.
func (s *Subscribers) DashboardCounts(brandID int) (types.JSONText, error) {
	var out types.JSONText
	err := s.q.DashboardCounts.Get(&out, brandID)
	return out, err
}

// DashboardCharts returns the dashboard charts for a brand's campaigns, in
// the shape of upstream's mat_dashboard_charts.
func (s *Subscribers) DashboardCharts(brandID int) (types.JSONText, error) {
	var out types.JSONText
	err := s.q.DashboardCharts.Get(&out, brandID)
	return out, err
}
