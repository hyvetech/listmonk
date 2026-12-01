package brands

import "testing"

func TestRequestHost(t *testing.T) {
	cases := map[string]string{
		"Mail.Acme.test":       "mail.acme.test",
		"mail.acme.test:8443":  "mail.acme.test",
		"mail.acme.test.":      "mail.acme.test",
		"mail.acme.test.:9000": "mail.acme.test",
		"[::1]:9000":           "::1",
		"[::1]":                "::1",
		"127.0.0.1:9000":       "127.0.0.1",
		"":                     "",
		"a.com..":              "",
		"a.com:1:1":            "",
		"a_b.com":              "",
	}
	for in, want := range cases {
		if got := RequestHost(in); got != want {
			t.Errorf("RequestHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHostsIsAdmin(t *testing.T) {
	single := Hosts{AdminHost: "news.acme.test", RootHost: "news.acme.test", SingleHost: true}
	strict := Hosts{AdminHost: "admin.acme.test", RootHost: "news.acme.test"}
	strictRootNotBrand := Hosts{AdminHost: "admin.acme.test", RootHost: "old.acme.test"}

	cases := []struct {
		name    string
		h       Hosts
		host    string
		isBrand bool
		want    bool
	}{
		{"single: root host, also a brand", single, "news.acme.test", true, true},
		{"single: other brand host", single, "beta.test", true, false},
		{"single: unknown host serves the admin", single, "10.0.0.5", false, true},
		{"single: malformed host doesn't", single, "", false, false},
		{"strict: admin host", strict, "admin.acme.test", false, true},
		{"strict: root host that is a brand", strict, "news.acme.test", true, false},
		{"strict: unknown host", strict, "10.0.0.5", false, false},
		{"strict: root host that isn't a brand", strictRootNotBrand, "old.acme.test", false, true},
	}
	for _, c := range cases {
		if got := c.h.IsAdmin(c.host, c.isBrand); got != c.want {
			t.Errorf("%s: IsAdmin = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestAllowed(t *testing.T) {
	type hostKind struct{ admin, brand bool }
	var (
		adminOnly = hostKind{true, false}
		brandOnly = hostKind{false, true}
		both      = hostKind{true, true}
		unknown   = hostKind{false, false}
	)

	cases := []struct {
		path, raw string
		k         hostKind
		want      bool
	}{
		// Admin area.
		{"/admin", "", brandOnly, false},
		{"/admin/login", "", brandOnly, false},
		{"/admin/static/main.js", "", brandOnly, false},
		{"/api/settings", "", brandOnly, false},
		{"/api", "", brandOnly, false},
		{"/auth/oidc", "", brandOnly, false},
		{"/admin/campaigns", "", adminOnly, true},
		{"/api/settings", "", both, true},
		// An escaped path is checked too.
		{"/api/settings", "/ap%69/settings", brandOnly, false},

		// Public area.
		{"/api/public/subscription", "", brandOnly, true},
		{"/api/public/subscription", "", adminOnly, false},
		{"/subscription/form", "", adminOnly, false},
		{"/subscription/form", "", brandOnly, true},
		{"/link/a/b/c", "", adminOnly, false},
		{"/campaign/a/b/px.png", "", brandOnly, true},
		{"/archive", "", adminOnly, false},
		{"/archive.xml", "", adminOnly, false},
		{"/", "", adminOnly, false},
		{"/", "", both, true},

		// Not prefix lookalikes.
		{"/administrator", "", brandOnly, true},
		{"/apis", "", brandOnly, true},
		{"/linked", "", adminOnly, true},

		// Shared.
		{"/public/static/style.css", "", brandOnly, true},
		{"/public/static/style.css", "", adminOnly, true},
		{"/uploads/a.png", "", brandOnly, true},
		{"/webhooks/service/ses", "", brandOnly, true},
		{"/webhooks/bounce", "", brandOnly, false},
		{"/webhooks/bounce", "", adminOnly, true},
		{"/robots.txt", "", adminOnly, true},

		// Unknown hosts answer /health only.
		{"/health", "", unknown, true},
		{"/public/static/style.css", "", unknown, false},
		{"/subscription/form", "", unknown, false},
		{"/admin", "", unknown, false},
	}
	for _, c := range cases {
		if got := Allowed(c.path, c.raw, c.k.admin, c.k.brand); got != c.want {
			t.Errorf("Allowed(%q, %q, admin=%v, brand=%v) = %v, want %v", c.path, c.raw, c.k.admin, c.k.brand, got, c.want)
		}
	}
}
