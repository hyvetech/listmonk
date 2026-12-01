package main

import (
	"html/template"
	"net/http"
	"strings"

	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/models"
	"github.com/labstack/echo/v5"
)

// applyBrandBranding makes public pages on a brand host show the brand's
// name, root URL, logo and favicon instead of the install's.
func applyBrandBranding(c *echo.Context, d *tplData) {
	b, ok := brands.RequestBrand(c)
	if !ok {
		return
	}
	r := c.Get("app").(*App).fork.resolver
	d.SiteName, d.RootURL = b.Name, b.RootURL
	d.LogoURL, d.FaviconURL = r.MediaURL(b, b.LogoURL), r.MediaURL(b, b.FaviconURL)
}

// forkTplFuncs are template functions added to upstream's set (public,
// admin and notification templates).
func forkTplFuncs(u *UrlConfig) template.FuncMap {
	return template.FuncMap{
		// AlertKind is the i18n key part of an automation alert's kind.
		"AlertKind": alertKind,

		// HeaderLogo is the logo in the e-mail header (base.html). Brand
		// e-mails carry their own logo, possibly none; others use the
		// install's.
		"HeaderLogo": func(data any) string {
			if d, ok := data.(interface{ HeaderLogoURL() string }); ok {
				return d.HeaderLogoURL()
			}
			return u.LogoURL
		},

		// EmailBrandFooter is the brand's footer in a notification e-mail
		// (the opt-in), if the data carries one.
		"EmailBrandFooter": func(data any) template.HTML {
			if d, ok := data.(interface{ BrandFooterHTML() template.HTML }); ok {
				return d.BrandFooterHTML()
			}
			return ""
		},
	}
}

// validateAdminURL normalises app.admin_url in a settings update. It must
// be empty (single-host mode) or an http(s) URL whose host no brand uses.
func (a *App) validateAdminURL(set *models.Settings) error {
	set.AppAdminURL = strings.TrimSpace(set.AppAdminURL)
	if set.AppAdminURL == "" {
		return nil
	}

	u, host, err := brands.NormalizeRootURL(set.AppAdminURL)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest,
			a.i18n.Ts("globals.messages.invalidFields", "name", "app.admin_url")+": "+err.Error())
	}
	if b, ok := a.fork.cache.ByHost(host); ok {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("brands.errAdminHostIsBrand", "name", b.Name))
	}
	set.AppAdminURL = u

	return nil
}

// checkBrandHost rejects a brand root URL on the admin host. In single-host
// mode the admin shares a host with a brand by design, so it's allowed.
func (a *App) checkBrandHost(rootURL string) error {
	if a.fork.hosts.SingleHost {
		return nil
	}
	_, host, err := brands.NormalizeRootURL(rootURL)
	if err != nil {
		return nil // Reported by the store's validation.
	}
	if host == a.fork.hosts.AdminHost {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("brands.errHostIsAdmin"))
	}
	return nil
}
