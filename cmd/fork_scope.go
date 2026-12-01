package main

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/automation"
	"github.com/knadh/listmonk/internal/brands"
	"github.com/labstack/echo/v5"
)

const (
	// brandCookie holds the brand selected in the admin's brand switcher.
	brandCookie = "lm_brand"

	// brandHeader selects the brand for API clients (as does ?brand_id=).
	brandHeader = "X-Listmonk-Brand"
)

// brandScope is middleware for authenticated groups (after auth). It reads
// the selected brand (header, then query, then cookie) and limits the
// user's list permissions to that brand's lists. No brand, or 0, means all
// brands. An unknown brand in the header or query is a 400; an unknown
// brand in the cookie (e.g. a deleted brand) is ignored.
func (a *App) brandScope(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		user, ok := c.Get(auth.UserHTTPCtxKey).(auth.User)
		if !ok {
			return next(c)
		}

		id, explicit, err := requestedBrand(c)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, a.i18n.Ts("globals.messages.invalidFields", "name", "brand"))
		}

		// A brand-restricted user always works in one of their brands:
		// another brand in the header or query is refused; no brand (or one
		// from a stale cookie) falls back to their first brand.
		if allowed := a.availableBrands(user.ID); allowed != nil {
			if brands.RestrictedDenied(c.Request().URL.Path) || brands.RestrictedDenied(c.Path()) {
				return echo.NewHTTPError(http.StatusForbidden, a.i18n.T("brands.errUnrestrictedOnly"))
			}
			if !slices.Contains(allowed, id) {
				if explicit && id != 0 {
					return echo.NewHTTPError(http.StatusForbidden, a.i18n.T("brands.errBrandNotAllowed"))
				}
				if len(allowed) == 0 {
					return echo.NewHTTPError(http.StatusForbidden, a.i18n.T("brands.errBrandNotAllowed"))
				}
				id, explicit = allowed[0], true
			}
		}
		if id == 0 {
			return next(c)
		}

		if _, ok := a.fork.cache.ByID(id); !ok {
			if explicit {
				return a.brandErr(brands.ErrNotFound)
			}
			return next(c)
		}

		listIDs, err := a.fork.brands.ListIDs(id)
		if err != nil {
			return a.brandErr(err)
		}
		user.SetBrandScope(id, listIDs)
		c.Set(auth.UserHTTPCtxKey, user)

		return next(c)
	}
}

// availableBrands returns the brands a user is restricted to that exist,
// or nil if the user may work in every brand. A restricted user whose
// brands were all deleted gets an empty, non-nil slice.
func (a *App) availableBrands(userID int) []int {
	ids := a.fork.cache.UserBrands(userID)
	if ids == nil {
		return nil
	}
	out := []int{}
	for _, id := range ids {
		if _, ok := a.fork.cache.ByID(id); ok {
			out = append(out, id)
		}
	}
	return out
}

// unrestrictedOnly refuses brand-restricted users (e.g. brand management,
// which spans brands).
func (a *App) unrestrictedOnly(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		u := auth.GetUser(c)
		if a.availableBrands(u.ID) != nil {
			return echo.NewHTTPError(http.StatusForbidden, a.i18n.T("brands.errUnrestrictedOnly"))
		}
		return next(c)
	}
}

// requestedBrand returns the brand ID a request selects and whether it was
// selected explicitly (header or query) rather than by the cookie.
func requestedBrand(c *echo.Context) (int, bool, error) {
	if v := c.Request().Header.Get(brandHeader); v != "" {
		id, err := strconv.Atoi(v)
		return id, true, err
	}
	if v := c.QueryParam("brand_id"); v != "" {
		id, err := strconv.Atoi(v)
		return id, true, err
	}
	if ck, err := c.Cookie(brandCookie); err == nil && ck.Value != "" {
		id, err := strconv.Atoi(ck.Value)
		if err != nil {
			return 0, false, nil
		}
		return id, false, nil
	}
	return 0, false, nil
}

// selectedBrand returns the brand the request works in.
func (a *App) selectedBrand(c *echo.Context) (brands.Brand, bool) {
	u := auth.GetUser(c)
	if u.BrandID() == 0 {
		return brands.Brand{}, false
	}
	return a.fork.cache.ByID(u.BrandID())
}

// forkAdminData is the fork's data on every admin page.
type forkAdminData struct {
	// Brands for the switcher; empty when the user isn't logged in.
	Brands []brands.Brand

	// Restricted is true for brand-restricted users: no "All brands".
	Restricted bool

	// Brand is the selected brand; ID 0 means all brands.
	Brand brands.Brand

	// Alerts are the open automation alerts, for users who see them
	// (automations:get, not limited to brands).
	Alerts []automation.Alert

	// CanDismissAlerts is automations:manage.
	CanDismissAlerts bool
}

// forkAdminData returns the switcher data and points the admin JS config
// (From addresses, root URL for form snippets) at the selected brand.
func (a *App) forkAdminData(c *echo.Context, cfg *serverConfig) forkAdminData {
	var out forkAdminData

	user, ok := c.Get(auth.UserHTTPCtxKey).(auth.User)
	if !ok {
		return out
	}

	all, err := a.fork.brands.All()
	if err != nil {
		a.log.Printf("error reading brands: %v", err)
		return out
	}
	if allowed := a.availableBrands(user.ID); allowed != nil {
		out.Restricted = true
		for _, b := range all {
			if slices.Contains(allowed, b.ID) {
				out.Brands = append(out.Brands, b)
			}
		}
	} else {
		out.Brands = all
		if forkHasPerm(user, auth.PermAutomationsGet) {
			alerts, err := automation.OpenAlerts(c.Request().Context(), a.db)
			if err != nil {
				a.log.Printf("error reading automation alerts: %v", err)
			}
			out.Alerts = alerts
			out.CanDismissAlerts = forkHasPerm(user, auth.PermAutomationsManage)
		}
	}

	if b, ok := a.selectedBrand(c); ok {
		out.Brand = b
		cfg.RootURL = b.RootURL
		cfg.FromEmails = b.FromAddresses
		cfg.FromEmail = ""
		if len(b.FromAddresses) > 0 {
			cfg.FromEmail = b.FromAddresses[0]
		}
	}

	return out
}

// forkHasPerm is HasPerm as the route permission middleware decides it: a
// super admin is recognised by UserRole.ID (API-token users don't carry
// UserRoleID, which HasPerm checks).
func forkHasPerm(u auth.User, perm string) bool {
	return u.UserRole.ID == auth.SuperAdminRoleID || u.HasPerm(perm)
}
