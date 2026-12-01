package brands_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/knadh/listmonk/internal/brands"
	"github.com/labstack/echo/v5"
)

func TestMiddleware(t *testing.T) {
	s, _ := newStore(t) // Default brand on localhost.
	if _, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"}); err != nil {
		t.Fatal(err)
	}
	cache, err := brands.NewCache(s)
	if err != nil {
		t.Fatal(err)
	}

	newServer := func(h brands.Hosts) *echo.Echo {
		e := echo.New()
		e.Pre(brands.Middleware(cache, h, "/admin"))
		ok := func(c *echo.Context) error {
			b, _ := brands.RequestBrand(c)
			return c.String(http.StatusOK, "brand:"+b.Slug)
		}
		for _, p := range []string{"/", "/admin", "/api/lists", "/api/public/lists", "/subscription/form", "/health"} {
			e.GET(p, ok)
		}
		return e
	}

	type req struct {
		host, path string
		code       int
		body       string
	}
	run := func(t *testing.T, e *echo.Echo, cases []req) {
		t.Helper()
		for _, c := range cases {
			r := httptest.NewRequest(http.MethodGet, c.path, nil)
			r.Host = c.host
			w := httptest.NewRecorder()
			e.ServeHTTP(w, r)
			if w.Code != c.code || (c.body != "" && w.Body.String() != c.body) {
				t.Errorf("%s%s = %d %q, want %d %q", c.host, c.path, w.Code, w.Body.String(), c.code, c.body)
			}
		}
	}

	t.Run("single-host mode", func(t *testing.T) {
		run(t, newServer(brands.Hosts{AdminHost: "localhost", RootHost: "localhost", SingleHost: true}), []req{
			{"localhost:9000", "/admin", 200, "brand:mailing-list"},
			{"localhost:9000", "/subscription/form", 200, "brand:mailing-list"},
			{"Mail.Beta.test", "/subscription/form", 200, "brand:beta"},
			{"mail.beta.test", "/api/public/lists", 200, "brand:beta"},
			{"mail.beta.test", "/admin", 404, ""},
			{"mail.beta.test", "/api/lists", 404, ""},
			{"10.0.0.5:9000", "/admin", 200, "brand:"},
			{"10.0.0.5:9000", "/subscription/form", 404, ""},
			{"10.0.0.5:9000", "/", 302, ""},
		})
	})

	// Changing app.root_url in single-host mode doesn't lock the admin out
	// of the default brand's host; other brands' hosts still don't serve it.
	all, err := s.All()
	if err != nil {
		t.Fatal(err)
	}
	def := 0
	for _, b := range all {
		if b.Slug == "mailing-list" {
			def = b.ID
		}
	}
	t.Run("single-host mode, root URL moved", func(t *testing.T) {
		run(t, newServer(brands.Hosts{AdminHost: "127.0.0.1", RootHost: "127.0.0.1", SingleHost: true, DefaultBrandID: def}), []req{
			{"localhost:9000", "/admin", 200, "brand:mailing-list"},
			{"localhost:9000", "/api/lists", 200, "brand:mailing-list"},
			{"localhost:9000", "/subscription/form", 200, "brand:mailing-list"},
			{"127.0.0.1:9000", "/admin", 200, "brand:"},
			{"mail.beta.test", "/admin", 404, ""},
			{"mail.beta.test", "/api/lists", 404, ""},
		})
		// Without a recorded default brand (or once it's deleted), no brand
		// host serves the admin.
		run(t, newServer(brands.Hosts{AdminHost: "127.0.0.1", RootHost: "127.0.0.1", SingleHost: true}), []req{
			{"localhost:9000", "/admin", 404, ""},
			{"localhost:9000", "/subscription/form", 200, "brand:mailing-list"},
		})
	})

	t.Run("admin URL set", func(t *testing.T) {
		run(t, newServer(brands.Hosts{AdminHost: "admin.acme.test", RootHost: "localhost"}), []req{
			{"admin.acme.test", "/admin", 200, "brand:"},
			{"admin.acme.test", "/api/lists", 200, "brand:"},
			{"admin.acme.test", "/subscription/form", 404, ""},
			{"localhost:9000", "/admin", 404, ""},
			{"localhost:9000", "/subscription/form", 200, "brand:mailing-list"},
			{"mail.beta.test", "/admin", 404, ""},
			{"unknown.test", "/admin", 404, ""},
			{"unknown.test", "/subscription/form", 404, ""},
			{"unknown.test", "/health", 200, "brand:"},
		})
	})
}

// A campaign recorded in legacy_campaign_hosts keeps its public URLs on the
// host its e-mails were sent with, as its brand's; nothing else of the
// brand is served there.
func TestMiddlewareLegacyCampaigns(t *testing.T) {
	s, exec := newStore(t) // Default brand on localhost.
	beta, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"})
	if err != nil {
		t.Fatal(err)
	}
	const (
		camp  = "6f1c1f1e-0000-4000-8000-000000000001" // Beta's, sent with old.acme.test and localhost.
		other = "6f1c1f1e-0000-4000-8000-000000000002" // Beta's, not recorded.
		sub   = "7a1c1f1e-0000-4000-8000-000000000009"
		link  = "8b1c1f1e-0000-4000-8000-000000000003"
	)
	exec(`INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger, status) VALUES
		(1, $1, 'c', 's', 'a@a.test', 'x', 'email', 'finished'), (2, $2, 'd', 's', 'a@a.test', 'x', 'email', 'finished')`, camp, other)
	exec(`INSERT INTO campaign_brands (campaign_id, brand_id) VALUES (1, $1), (2, $1)`, beta.ID)
	exec(`INSERT INTO legacy_campaign_hosts (campaign_id, host) VALUES (1, 'old.acme.test'), (1, 'localhost')`)
	cache, err := brands.NewCache(s)
	if err != nil {
		t.Fatal(err)
	}

	e := echo.New()
	e.Pre(brands.Middleware(cache, brands.Hosts{AdminHost: "old.acme.test", RootHost: "localhost"}, "/admin"))
	ok := func(c *echo.Context) error {
		b, _ := brands.RequestBrand(c)
		return c.String(http.StatusOK, "brand:"+b.Slug)
	}
	for _, p := range []string{"/subscription/:c/:s", "/campaign/:c/:s", "/campaign/:c/:s/px.png", "/link/:l/:c/:s", "/subscription/form", "/admin"} {
		e.GET(p, ok)
		e.POST(p, ok)
	}

	cases := []struct {
		method, host, path string
		code               int
		body               string
	}{
		// The admin host (the install's old address).
		{"GET", "old.acme.test", "/subscription/" + camp + "/" + sub + "?x=1", 302, ""},
		{"GET", "old.acme.test", "/campaign/" + camp + "/" + sub, 302, ""},
		{"POST", "old.acme.test", "/subscription/" + camp + "/" + sub, 200, "brand:beta"},
		{"GET", "old.acme.test", "/campaign/" + camp + "/" + sub + "/px.png", 200, "brand:beta"},
		{"GET", "old.acme.test", "/link/" + link + "/" + camp + "/" + sub, 200, "brand:beta"},
		{"GET", "OLD.acme.test:443", "/link/" + link + "/" + camp + "/" + sub, 200, "brand:beta"},
		{"GET", "old.acme.test", "/admin", 200, "brand:"},
		// Not recorded, or not a campaign URL: as before.
		{"GET", "old.acme.test", "/link/" + link + "/" + other + "/" + sub, 404, ""},
		{"GET", "old.acme.test", "/subscription/form", 404, ""},
		{"GET", "unknown.test", "/link/" + link + "/" + camp + "/" + sub, 404, ""},
		// Another brand's host (the default brand's) it was sent with.
		{"GET", "localhost:9000", "/link/" + link + "/" + camp + "/" + sub, 200, "brand:beta"},
		{"GET", "localhost:9000", "/subscription/form", 200, "brand:mailing-list"},
		// Encoded paths never match.
		{"GET", "old.acme.test", "/link/" + link + "/" + camp + "%2F/" + sub, 404, ""},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		r.Host = c.host
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		if w.Code != c.code || (c.body != "" && w.Body.String() != c.body) {
			t.Errorf("%s %s%s = %d %q, want %d %q", c.method, c.host, c.path, w.Code, w.Body.String(), c.code, c.body)
		}
	}

	r := httptest.NewRequest("GET", "/subscription/"+camp+"/"+sub+"?x=1", nil)
	r.Host = "old.acme.test"
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	if loc := w.Header().Get("Location"); loc != "https://mail.beta.test/subscription/"+camp+"/"+sub+"?x=1" {
		t.Errorf("redirect to %q", loc)
	}
}
