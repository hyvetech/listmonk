package main

import (
	"errors"
	"net/http"

	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/models"
	"github.com/labstack/echo/v5"
	"gopkg.in/volatiletech/null.v6"
)

// campaignBrand validates a campaign against its brand and returns the
// brand. All of a campaign's lists must belong to one brand (the selected
// one, when a brand is selected), its From address must be one of the
// brand's, and its templates must be shared or the brand's. On an update,
// keepFrom is the campaign's current From address and campID its ID: a
// campaign staying in its brand may keep that address even if it isn't
// one of the brand's (campaigns from before brands, or after the brand's
// addresses changed); a new or changed address must be the brand's.
func (a *App) campaignBrand(c *echo.Context, o campReq, campID int, keepFrom string) (int, error) {
	id, err := a.fork.brands.ListsBrand(o.ListIDs)
	if errors.Is(err, brands.ErrMixedBrands) {
		return 0, echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errCampaignMixedBrands"))
	}
	if err != nil {
		return 0, a.brandErr(err)
	}
	if id == 0 {
		// None of the lists exist; upstream's validation reports it.
		return 0, nil
	}

	u := auth.GetUser(c)
	if sel := u.BrandID(); sel != 0 && sel != id {
		return 0, echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errBrandMismatch"))
	}

	b, ok := a.fork.cache.ByID(id)
	if !ok {
		return 0, a.brandErr(brands.ErrNotFound)
	}
	if !b.AllowsFrom(o.FromEmail) && !a.keepsFrom(campID, id, keepFrom, o.FromEmail) {
		return 0, echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errFromNotBrand"))
	}

	for _, t := range []null.Int{o.TemplateID, o.ArchiveTemplateID} {
		if err := a.checkTemplateBrand(t, id); err != nil {
			return 0, err
		}
	}

	return id, nil
}

// brandDefaultTemplate gives a new campaign without a template its brand's
// default template (upstream would use the install's default). Visual
// campaigns carry their own body and are left alone.
func (a *App) brandDefaultTemplate(o *campReq, brandID int) {
	if (o.TemplateID.Valid && o.TemplateID.Int > 0) || o.ContentType == models.CampaignContentTypeVisual || brandID == 0 {
		return
	}
	if b, ok := a.fork.cache.ByID(brandID); ok && b.DefaultTemplateID.Valid {
		o.TemplateID = b.DefaultTemplateID
	}
}

// keepsFrom reports whether an update keeps campaign campID's current From
// address (keepFrom) in the brand it's already in (brandID).
func (a *App) keepsFrom(campID, brandID int, keepFrom, from string) bool {
	if campID == 0 || keepFrom == "" || from != keepFrom {
		return false
	}
	cur, err := a.fork.brands.CampaignBrand(campID)
	return err == nil && cur == brandID
}

// checkTemplateBrand checks that a template a brand's object uses is
// shared or the brand's own.
func (a *App) checkTemplateBrand(tplID null.Int, brandID int) error {
	if !tplID.Valid || tplID.Int < 1 {
		return nil
	}
	tb, err := a.fork.brands.TemplateBrand(tplID.Int)
	if err != nil {
		return a.brandErr(err)
	}
	if tb > 0 && tb != brandID {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errTemplateNotBrand"))
	}
	return nil
}

// pinCampaignBrand records a campaign's brand after it is saved. On
// failure the campaign still resolves its brand from its lists, so the
// error is only logged.
func (a *App) pinCampaignBrand(campID, brandID int) {
	if brandID == 0 {
		return
	}
	if err := a.fork.brands.SetCampaignBrand(campID, brandID); err != nil {
		a.log.Printf("error setting brand of campaign %d: %v", campID, err)
	}
	a.fork.resolver.Forget(campID)
}

// checkCampaignUse checks templates and a From address used with an
// existing campaign (previews, test sends, archive settings) against the
// campaign's brand, in any view: another brand's template or From address
// must never render or send as this campaign. Zero/empty values are
// skipped.
func (a *App) checkCampaignUse(campID int, from string, tplIDs ...int) error {
	brandID, err := a.fork.brands.CampaignBrand(campID)
	if err != nil {
		return a.brandErr(err)
	}
	if brandID == 0 {
		return nil
	}
	for _, id := range tplIDs {
		if err := a.checkTemplateBrand(null.NewInt(id, id > 0), brandID); err != nil {
			return err
		}
	}
	if from != "" {
		b, ok := a.fork.cache.ByID(brandID)
		if !ok {
			return a.brandErr(brands.ErrNotFound)
		}
		// The campaign's own From address is allowed (as on saving: one it
		// had before brands, kept).
		if !b.AllowsFrom(from) && !a.isCampaignFrom(campID, from) {
			return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errFromNotBrand"))
		}
	}
	return nil
}

// isCampaignFrom reports whether from is campaign campID's stored From
// address.
func (a *App) isCampaignFrom(campID int, from string) bool {
	var cur string
	err := a.db.Get(&cur, `SELECT from_email FROM campaigns WHERE id = $1`, campID)
	return err == nil && cur == from
}
