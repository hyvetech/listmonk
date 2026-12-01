package brands

import "testing"

func TestRestrictedDenied(t *testing.T) {
	cases := map[string]bool{
		"/api/users":              true,
		"/api/users/":             true,
		"/api/users/5":            true,
		"/api/users/5/brands":     true,
		"/api/roles/users":        true,
		"/api/settings":           true,
		"/api/settings/smtp/test": true,
		"/api/admin/reload":       true,
		"/api/maintenance/analytics/views/export": true,
		"/api/logs":               true,
		"/api/events":             true,
		"/webhooks/bounce":        true,
		"/admin/users":            true,
		"/admin/users/roles":      true,
		"/admin/settings":         true,
		"/admin/settings/brands":  true,
		"/api/users/5/twofa":      false,
		"/api/users/5/twofa/totp": false,
		"/api/profile":            false,
		"/admin/user/profile":     false,
		"/api/lists":              false,
		"/api/usersx":             false,
		"/webhooks/service/ses":   false,
		"/api/subscribers":        false,
	}
	for p, want := range cases {
		if got := RestrictedDenied(p); got != want {
			t.Errorf("RestrictedDenied(%q) = %v, want %v", p, got, want)
		}
	}
}
