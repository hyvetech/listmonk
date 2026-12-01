package brands

import "strings"

// restrictedPrefixes are install-wide areas that span brands: users and
// roles (a restricted user could create an unrestricted one), settings
// (every brand's SMTP), logs and events (every brand's send errors and
// addresses), maintenance (exports and deletes across brands), app reload,
// and the authenticated bounce webhook.
var restrictedPrefixes = []string{
	"/api/users", "/api/roles", "/api/settings", "/api/admin", "/api/maintenance",
	"/api/logs", "/api/events", "/webhooks/bounce",
	"/admin/users", "/admin/settings",
}

// RestrictedDenied reports whether a brand-restricted user is refused a
// request: anything (read or write) in an install-wide area, whatever their
// role. Their own 2FA endpoints are allowed.
func RestrictedDenied(p string) bool {
	if strings.HasSuffix(p, "/twofa") || strings.HasSuffix(p, "/twofa/totp") {
		return false
	}
	for _, prefix := range restrictedPrefixes {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return true
		}
	}
	return false
}
