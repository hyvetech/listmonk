package brands

import (
	"net/http"
	"strings"

	"github.com/labstack/echo/v5"
)

// Hosts decides what a request host may serve.
//
// The admin (UI, API, login, OIDC) is served on the admin host only. Brand
// hosts serve their public pages (subscription form, opt-in, unsubscribe,
// archive, tracking). Until app.admin_url is set (single-host mode), the
// admin is also served on any host that isn't a brand host, so that
// upgrading never locks anyone out of the admin. The host of app.root_url,
// when it isn't a brand host, always serves the admin too: it's the
// install's own address and the one media URLs point at.
type Hosts struct {
	// AdminHost is the host of app.admin_url, or of app.root_url in
	// single-host mode.
	AdminHost string

	// RootHost is the host of app.root_url.
	RootHost string

	// SingleHost is true while app.admin_url is not set.
	SingleHost bool

	// DefaultBrandID is the default brand (fork.default_brand_id: the one
	// the install was migrated into), whose host also serves the admin in
	// single-host mode. 0 for none.
	DefaultBrandID int
}

// IsAdmin reports whether host serves the admin. isBrand says whether host
// is a brand host.
func (h Hosts) IsAdmin(host string, isBrand bool) bool {
	if host == "" {
		return false
	}
	if host == h.AdminHost {
		return true
	}
	return !isBrand && (h.SingleHost || host == h.RootHost)
}

// ServesAdmin reports whether a request host serves the admin: IsAdmin,
// and in single-host mode also the default brand's host (the install's
// original address), so changing app.root_url never locks the admin out of
// it. Other brands' hosts never serve the admin.
func ServesAdmin(c *Cache, h Hosts, rawHost string) bool {
	host := RequestHost(rawHost)
	b, isBrand := c.ByHost(rawHost)
	if h.IsAdmin(host, isBrand) {
		return true
	}
	return h.SingleHost && isBrand && h.DefaultBrandID != 0 && b.ID == h.DefaultBrandID
}

type area int

const (
	areaShared area = iota // Static assets, uploads, webhooks, health.
	areaAdmin              // Admin UI, authenticated API, auth flows.
	areaPublic             // Subscriber-facing pages and tracking.
)

// Allowed reports whether a request for path may be served on a host that
// is (or isn't) an admin host and a brand host. Hosts that are neither only
// answer /health. rawPath is the request's escaped path (r.URL.RawPath),
// checked too so that an encoded path can't slip past the prefix match.
func Allowed(path, rawPath string, admin, brand bool) bool {
	if path == "/health" {
		return true
	}
	if !admin && !brand {
		return false
	}

	for _, p := range []string{path, rawPath} {
		if p == "" {
			continue
		}
		switch classify(p) {
		case areaAdmin:
			if !admin {
				return false
			}
		case areaPublic:
			if !brand {
				return false
			}
		}
	}

	return true
}

func classify(p string) area {
	switch {
	case hasSegPrefix(p, "/api/public"):
		return areaPublic
	// The authenticated bounce webhook is admin; the public provider
	// webhooks (/webhooks/service/*) stay shared, so existing webhook URLs
	// on the old root URL keep working.
	case hasSegPrefix(p, "/admin"), hasSegPrefix(p, "/api"), hasSegPrefix(p, "/auth"), p == "/webhooks/bounce":
		return areaAdmin
	case p == "/",
		hasSegPrefix(p, "/subscription"),
		hasSegPrefix(p, "/link"),
		hasSegPrefix(p, "/campaign"),
		hasSegPrefix(p, "/archive"),
		p == "/archive.xml":
		return areaPublic
	}
	return areaShared
}

// hasSegPrefix reports whether p is prefix or starts with prefix + "/".
func hasSegPrefix(p, prefix string) bool {
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

// ctxBrand is the echo context key holding the request's brand on brand
// hosts.
const ctxBrand = "fork.brand"

// Middleware resolves the request host (register with echo's Pre). Brand
// hosts serve their public pages and get the brand set on the context (see
// RequestBrand); admin hosts serve the admin and API; other hosts only
// answer /health. Legacy campaign URLs are the exception (legacy.go). On an admin host that isn't a brand host, "/" redirects
// to adminPath. The Host header is used as is: X-Forwarded-Host is not
// trusted, so a reverse proxy must preserve Host.
func Middleware(c *Cache, h Hosts, adminPath string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(ctx *echo.Context) error {
			r := ctx.Request()

			b, isBrand := c.ByHost(r.Host)
			isAdmin := ServesAdmin(c, h, r.Host)

			// A campaign sent with this host before it moved brand or
			// install (see legacy.go).
			if lb, redirect, ok := c.legacyBrand(r); ok && (!isBrand || lb.ID != b.ID) {
				if redirect {
					return legacyRedirect(ctx, lb)
				}
				b, isBrand = lb, true
			}

			if isAdmin && !isBrand && r.URL.Path == "/" {
				return ctx.Redirect(http.StatusFound, adminPath)
			}
			if !Allowed(r.URL.Path, r.URL.RawPath, isAdmin, isBrand) {
				return ctx.String(http.StatusNotFound, "404 page not found")
			}

			if isBrand {
				ctx.Set(ctxBrand, b)
			}
			return next(ctx)
		}
	}
}

// RequestBrand returns the brand of a request on a brand host.
func RequestBrand(ctx *echo.Context) (Brand, bool) {
	b, ok := ctx.Get(ctxBrand).(Brand)
	return b, ok
}
