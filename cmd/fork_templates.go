package main

import (
	"net/http"

	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/models"
	"github.com/labstack/echo/v5"
	"gopkg.in/volatiletech/null.v6"
)

// scopeTemplates drops other brands' templates when a brand is selected.
// Shared templates (no brand) are always kept.
func (a *App) scopeTemplates(c *echo.Context, tpls []models.Template) []models.Template {
	u := auth.GetUser(c)
	sel := u.BrandID()
	if sel == 0 {
		return tpls
	}

	out := make([]models.Template, 0, len(tpls))
	for _, t := range tpls {
		if !t.BrandID.Valid || t.BrandID.Int == sel {
			out = append(out, t)
		}
	}
	return out
}

// templateInScope 404s a template route (:id) for another brand's
// template when a brand is selected.
func (a *App) templateInScope(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		u := auth.GetUser(c)
		sel := u.BrandID()
		if sel == 0 {
			return next(c)
		}

		tb, err := a.fork.brands.TemplateBrand(getID(c))
		if err != nil {
			return a.brandErr(err)
		}
		if tb > 0 && tb != sel {
			return echo.NewHTTPError(http.StatusNotFound, a.i18n.Ts("globals.messages.notFound", "name", "{globals.terms.template}"))
		}
		// Shared templates render every brand's campaigns: a brand view can
		// read and preview them, not change them.
		if tb == 0 && c.Request().Method != http.MethodGet {
			return echo.NewHTTPError(http.StatusForbidden, a.i18n.T("brands.errSharedTemplate"))
		}
		return next(c)
	}
}

// setNewTemplateBrand gives a new template the selected brand. Templates
// created in "All brands" are shared. If the brand can't be set, the
// template is deleted rather than left shared with every brand.
func (a *App) setNewTemplateBrand(c *echo.Context, tplID int) (null.Int, error) {
	u := auth.GetUser(c)
	sel := u.BrandID()
	if sel == 0 {
		return null.Int{}, nil
	}
	if err := a.fork.brands.SetTemplateBrand(tplID, sel); err != nil {
		a.log.Printf("error setting brand of template %d: %v", tplID, err)
		if err := a.core.DeleteTemplate(tplID); err != nil {
			a.log.Printf("error deleting template %d: %v", tplID, err)
		}
		return null.Int{}, a.brandErr(err)
	}
	return null.IntFrom(sel), nil
}
