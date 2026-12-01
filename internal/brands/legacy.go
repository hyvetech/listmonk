package brands

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/labstack/echo/v5"
)

// Legacy campaign hosts.
//
// When an install is split into brands (--move-list --with-history) or
// merged into another (--merge-instance), e-mails already sent link to the
// host they were sent with, which may now be the admin host, another
// brand's host, or no host at all. legacy_campaign_hosts records those
// campaigns and hosts. On a recorded host, a recorded campaign's public URLs
// are served as the campaign's (current) brand; nothing else of that brand
// is reachable there:
//   - GET /subscription/:campUUID/:subUUID (unsubscribe, preferences) and
//     GET /campaign/:campUUID/:subUUID (view in browser) redirect to the
//     brand's host, so the page's relative form actions work there.
//   - POST /subscription/:campUUID/:subUUID (one-click unsubscribe, which
//     mail providers may not send through a redirect), link clicks and the
//     view pixel are served in place.

// legacyCampaigns maps host → campaign UUID → brand ID.
type legacyCampaigns map[string]map[string]int

var reLegacyUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// legacyPath returns the campaign UUID in a public campaign URL path, and
// whether a GET for it is redirected to the brand's host rather than served
// in place.
func legacyPath(path string) (campUUID string, redirect, ok bool) {
	seg := strings.Split(strings.TrimPrefix(path, "/"), "/")
	switch {
	case len(seg) == 3 && seg[0] == "subscription":
		campUUID, redirect = seg[1], true
	case len(seg) == 3 && seg[0] == "campaign":
		campUUID, redirect = seg[1], true
	case len(seg) == 4 && seg[0] == "campaign" && seg[3] == "px.png":
		campUUID = seg[1]
	case len(seg) == 4 && seg[0] == "link":
		campUUID = seg[2]
	default:
		return "", false, false
	}
	if !reLegacyUUID.MatchString(campUUID) {
		return "", false, false
	}
	return strings.ToLower(campUUID), redirect, true
}

// legacyBrand returns the brand a request for a legacy campaign URL is
// served as: the campaign's brand, if the campaign was sent with the
// request's host. Encoded paths never match (UUIDs need no encoding), so
// what's checked here is what the router matches.
func (c *Cache) legacyBrand(r *http.Request) (Brand, bool, bool) {
	if r.URL.RawPath != "" {
		return Brand{}, false, false
	}
	uuid, redirect, ok := legacyPath(r.URL.Path)
	if !ok {
		return Brand{}, false, false
	}

	host := RequestHost(r.Host)
	c.mu.RLock()
	id, ok := c.legacy[host][uuid]
	b, found := c.byID[id]
	c.mu.RUnlock()
	if !ok || !found {
		return Brand{}, false, false
	}
	return b, redirect && r.Method == http.MethodGet, true
}

// legacyRedirect redirects a request to the same path and query on a
// brand's root URL.
func legacyRedirect(ctx *echo.Context, b Brand) error {
	return ctx.Redirect(http.StatusFound, strings.TrimRight(b.RootURL, "/")+ctx.Request().URL.RequestURI())
}

// legacyCampaigns reads the legacy campaign hosts.
func (s *Store) legacyCampaigns() (legacyCampaigns, error) {
	var rows []struct {
		Host    string `db:"host"`
		UUID    string `db:"uuid"`
		BrandID int    `db:"brand_id"`
	}
	if err := s.q.GetLegacyCampaigns.Select(&rows); err != nil {
		return nil, err
	}
	out := legacyCampaigns{}
	for _, r := range rows {
		if out[r.Host] == nil {
			out[r.Host] = map[string]int{}
		}
		out[r.Host][strings.ToLower(r.UUID)] = r.BrandID
	}
	return out, nil
}
