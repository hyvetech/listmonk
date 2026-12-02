package brands

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/goyesql/v2"
	goyesqlx "github.com/knadh/goyesql/v2/sqlx"
	"github.com/knadh/listmonk/models"
)

//go:embed public.sql
var publicSQL []byte

// Public answers the brand questions of public pages on brand hosts: which
// brand a campaign belongs to, and the brand's archive.
type Public struct {
	q struct {
		CampaignBrand     *sqlx.Stmt `query:"get-campaign-brand-by-ref"`
		ArchivedCampaigns *sqlx.Stmt `query:"get-brand-archived-campaigns"`
		LinkAlias         *sqlx.Stmt `query:"get-link-alias"`
	}
}

// NewPublic prepares the queries on db.
func NewPublic(db *sqlx.DB) (*Public, error) {
	qMap, err := goyesql.ParseBytes(publicSQL)
	if err != nil {
		return nil, fmt.Errorf("error parsing brand public queries: %w", err)
	}

	p := &Public{}
	if err := goyesqlx.ScanToStruct(&p.q, qMap, db.Unsafe()); err != nil {
		return nil, fmt.Errorf("error preparing brand public queries: %w", err)
	}
	return p, nil
}

// LinkAlias returns the link UUID that a merged install's link UUID stands
// for (link_aliases: its URL was already tracked here), or "" if uuid isn't
// an alias.
func (p *Public) LinkAlias(uuid string) (string, error) {
	var out string
	if err := p.q.LinkAlias.Get(&out, uuid); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	return out, nil
}

// CampaignBrand returns the brand of the campaign with the given UUID, or,
// if uuid is empty, archive slug. found is false if there's no such
// campaign; brandID is 0 for a campaign with no brand.
func (p *Public) CampaignBrand(uuid, slug string) (brandID int, found bool, err error) {
	var uu any // NULL rather than '' when looking up by slug.
	if uuid != "" {
		uu = uuid
	}

	var out struct {
		ID      int `db:"id"`
		BrandID int `db:"brand_id"`
	}
	if err := p.q.CampaignBrand.Get(&out, uu, slug); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return out.BrandID, true, nil
}

// ArchivedCampaigns returns a page of the brand's public archive, as
// upstream's GetArchivedCampaigns does for the whole install. tplType is
// upstream's campaign template type ("archive").
// listUUID limits it to one public list's campaigns ("" for all).
func (p *Public) ArchivedCampaigns(brandID, offset, limit int, tplType, listUUID string) (models.Campaigns, int, error) {
	var out models.Campaigns
	if err := p.q.ArchivedCampaigns.Select(&out, offset, limit, tplType, brandID, listUUID); err != nil {
		return nil, 0, err
	}

	total := 0
	if len(out) > 0 {
		total = out[0].Total
	}
	return out, total, nil
}

// SubscribableLists returns the lists among brandLists (the brand's public,
// active lists) whose UUIDs are in uuids, in brandLists' order. Unknown
// UUIDs and other brands' lists are dropped alike, so the result never
// tells which UUIDs exist elsewhere. hasDouble reports whether any of them
// is double opt-in.
func SubscribableLists(brandLists []models.List, brandID int, uuids []string) (lists []models.List, hasDouble bool) {
	want := make(map[string]bool, len(uuids))
	for _, u := range uuids {
		want[u] = true
	}

	lists = []models.List{}
	for _, l := range brandLists {
		if l.BrandID != brandID || !want[l.UUID] ||
			l.Type != models.ListTypePublic || l.Status != models.ListStatusActive {
			continue
		}
		lists = append(lists, l)
		if l.Optin == models.ListOptinDouble {
			hasDouble = true
		}
	}
	return lists, hasDouble
}
