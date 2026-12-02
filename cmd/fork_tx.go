package main

import (
	"encoding/json"
	"net/http"

	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/models"
	"github.com/labstack/echo/v5"
)

// checkTxBrand applies the brand to a transactional message in a brand
// view (a brand-restricted API user always has one): the template must be
// shared or the brand's, the From address the brand's (the install's
// default From becomes the brand's first address), and subscribers looked
// up in the DB must belong to the brand. External (ephemeral) recipients
// carry no subscriber data and are allowed.
func (a *App) checkTxBrand(c *echo.Context, m models.TxMessage) (models.TxMessage, error) {
	u := auth.GetUser(c)
	if !u.BrandScoped() {
		return m, nil
	}
	b, ok := a.selectedBrand(c)
	if !ok {
		return m, a.brandErr(brands.ErrNotFound)
	}

	tb, err := a.fork.brands.TemplateBrand(m.TemplateID)
	if err != nil {
		return m, a.brandErr(err)
	}
	if tb > 0 && tb != b.ID {
		return m, echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errTemplateNotBrand"))
	}

	if !b.AllowsFrom(m.FromEmail) {
		if m.FromEmail != a.cfg.FromEmail || len(b.FromAddresses) == 0 {
			return m, echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errFromNotBrand"))
		}
		m.FromEmail = b.FromAddresses[0]
	}

	if m.SubscriberMode == models.TxSubModeExternal {
		return m, nil
	}

	var ids []int
	ids = append(ids, m.SubscriberIDs...)
	if len(m.SubscriberEmails) > 0 {
		subs, err := a.core.GetSubscribersByEmail(m.SubscriberEmails)
		if err != nil {
			return m, err
		}
		for _, s := range subs {
			ids = append(ids, s.ID)
		}
	}
	if len(ids) > 0 {
		if err := a.hasSubPerm(u, auth.PermTypeGet|auth.PermTypeManage, ids, false); err != nil {
			return m, err
		}
	}
	return m, nil
}

// bounceInScope 404s, in a brand view, a bounce on another brand's
// campaign (or on no campaign).
func (a *App) bounceInScope(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		u := auth.GetUser(c)
		if !u.BrandScoped() {
			return next(c)
		}
		b, err := a.core.GetBounce(getID(c), true, nil) // the handler checks list permissions
		if err != nil {
			return err
		}
		var camp struct {
			ID int `json:"id"`
		}
		if b.Campaign != nil {
			_ = json.Unmarshal(*b.Campaign, &camp)
		}
		own, err := a.fork.subs.BrandCampaigns(u.BrandID(), []int{camp.ID})
		if err != nil {
			return a.brandErr(err)
		}
		if !own[camp.ID] {
			return echo.NewHTTPError(http.StatusNotFound, a.i18n.Ts("globals.messages.notFound", "name", "{globals.terms.bounce}"))
		}
		return next(c)
	}
}

// scopeRunningStats keeps, in a brand view, only the brand's running
// campaigns.
func (a *App) scopeRunningStats(c *echo.Context, in []models.CampaignStats) ([]models.CampaignStats, error) {
	u := auth.GetUser(c)
	if !u.BrandScoped() || len(in) == 0 {
		return in, nil
	}
	ids := make([]int, 0, len(in))
	for _, s := range in {
		ids = append(ids, s.ID)
	}
	own, err := a.fork.subs.BrandCampaigns(u.BrandID(), ids)
	if err != nil {
		return nil, a.brandErr(err)
	}
	out := make([]models.CampaignStats, 0, len(in))
	for _, s := range in {
		if own[s.ID] {
			out = append(out, s)
		}
	}
	return out, nil
}
