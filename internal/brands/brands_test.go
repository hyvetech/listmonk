package brands

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/lib/pq"
	"gopkg.in/volatiletech/null.v6"
)

func validBrand() Brand {
	return Brand{
		Name:          "Acme Widgets",
		RootURL:       "https://mail.acme.test",
		FromAddresses: pq.StringArray{"Acme <news@acme.test>"},
	}
}

func TestNormalizeValid(t *testing.T) {
	b := validBrand()
	b.Name = "  Acme Widgets  "
	b.RootURL = "HTTPS://Mail.Acme.TEST:8443/lists/"
	b.LogoURL = " https://cdn.acme.test/logo.png "
	b.Footer = "  1 Main St  "
	b.DefaultTemplateID = null.IntFrom(0)

	got, err := Normalize(b)
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}

	want := map[string]string{
		"name":     "Acme Widgets",
		"slug":     "acme-widgets",
		"root_url": "https://mail.acme.test:8443/lists",
		"host":     "mail.acme.test",
		"logo_url": "https://cdn.acme.test/logo.png",
		"footer":   "1 Main St",
	}
	have := map[string]string{
		"name": got.Name, "slug": got.Slug, "root_url": got.RootURL,
		"host": got.Host, "logo_url": got.LogoURL, "footer": got.Footer,
	}
	if !reflect.DeepEqual(have, want) {
		t.Errorf("got %v, want %v", have, want)
	}
	if got.DefaultTemplateID.Valid {
		t.Errorf("zero default_template_id should become null")
	}
}

func TestNormalizeErrors(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(*Brand)
		field string
	}{
		{"empty name", func(b *Brand) { b.Name = "  " }, "name"},
		{"long name", func(b *Brand) { b.Name = strings.Repeat("a", maxNameLen+1) }, "name"},
		{"templated name", func(b *Brand) { b.Name = "{{ .Subscriber.Name }}" }, "name"},
		{"bad slug", func(b *Brand) { b.Slug = "Acme_Widgets" }, "slug"},
		{"non-latin name, no slug", func(b *Brand) { b.Name = "日本" }, "slug"},
		{"unicode host", func(b *Brand) { b.RootURL = "https://münchen.test" }, "root_url"},
		{"underscore host", func(b *Brand) { b.RootURL = "https://mail_box.test" }, "root_url"},
		{"label too long", func(b *Brand) { b.RootURL = "https://" + strings.Repeat("a", 64) + ".test" }, "root_url"},
		{"dot-dot path", func(b *Brand) { b.RootURL = "https://mail.acme.test/a/../b" }, "root_url"},
		{"encoded dot-dot path", func(b *Brand) { b.RootURL = "https://mail.acme.test/%2e%2e/b" }, "root_url"},
		{"logo with credentials", func(b *Brand) { b.LogoURL = "https://trusted.test@evil.test/x.png" }, "logo_url"},
		{"templated footer", func(b *Brand) { b.Footer = "{{ .Subscriber.Email }}" }, "footer"},
		{"slug from symbols only", func(b *Brand) { b.Name = "!!!" }, "slug"},
		{"missing root url", func(b *Brand) { b.RootURL = "" }, "root_url"},
		{"relative root url", func(b *Brand) { b.RootURL = "mail.acme.test" }, "root_url"},
		{"ftp root url", func(b *Brand) { b.RootURL = "ftp://mail.acme.test" }, "root_url"},
		{"root url with query", func(b *Brand) { b.RootURL = "https://mail.acme.test/?a=1" }, "root_url"},
		{"root url with credentials", func(b *Brand) { b.RootURL = "https://u:p@mail.acme.test" }, "root_url"},
		{"relative logo", func(b *Brand) { b.LogoURL = "/logo.png" }, "logo_url"},
		{"bad favicon", func(b *Brand) { b.FaviconURL = "javascript:alert(1)" }, "favicon_url"},
		{"bad site url", func(b *Brand) { b.SiteURL = "acme.test" }, "site_url"},
		{"invalid from", func(b *Brand) { b.FromAddresses = pq.StringArray{"not an address"} }, "from_addresses"},
		{"templated from", func(b *Brand) { b.FromAddresses = pq.StringArray{"{{ .Subscriber.Name }} <a@acme.test>"} }, "from_addresses"},
		{"long footer", func(b *Brand) { b.Footer = strings.Repeat("x", maxFooterLen+1) }, "footer"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := validBrand()
			c.edit(&b)

			_, err := Normalize(b)
			var fe *FieldError
			if !errors.As(err, &fe) {
				t.Fatalf("want *FieldError, got %v", err)
			}
			if fe.Field != c.field {
				t.Errorf("field = %q, want %q (%v)", fe.Field, c.field, err)
			}
		})
	}
}

func TestNormalizeFromAddresses(t *testing.T) {
	got, err := NormalizeFromAddresses([]string{
		" Acme <News@acme.test> ", "", "news@ACME.test", "Support <support@acme.test>",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := pq.StringArray{"Acme <News@acme.test>", "Support <support@acme.test>"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	many := make([]string, maxFromAddresses+1)
	for i := range many {
		many[i] = strings.Repeat("a", i+1) + "@acme.test"
	}
	if _, err := NormalizeFromAddresses(many); err == nil {
		t.Errorf("want error for more than %d addresses", maxFromAddresses)
	}
}

func TestSlugify(t *testing.T) {
	for in, want := range map[string]string{
		"Acme Widgets":            "acme-widgets",
		"  --Hello, World!-":      "hello-world",
		"Ünïcode only":            "n-code-only",
		strings.Repeat("ab ", 40): strings.TrimRight(strings.Repeat("ab-", 20), "-"),
		"!!!":                     "",
	} {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDefaultFromSettings(t *testing.T) {
	b := DefaultFromSettings("My List", "http://localhost:9000/", "not a url", "",
		[]string{"listmonk <noreply@example.test>", "{{ .Subscriber.Email }}", "bad"})

	got, err := Normalize(b)
	if err != nil {
		t.Fatalf("default brand must validate: %v", err)
	}
	if got.Name != "My List" || got.Slug != "my-list" || got.RootURL != "http://localhost:9000" || got.Host != "localhost" {
		t.Errorf("unexpected brand %+v", got)
	}
	if got.LogoURL != "" {
		t.Errorf("invalid logo URL should be dropped, got %q", got.LogoURL)
	}
	if !reflect.DeepEqual(got.FromAddresses, pq.StringArray{"listmonk <noreply@example.test>"}) {
		t.Errorf("from addresses = %v", got.FromAddresses)
	}

	// Unusable settings fall back to defaults.
	b = DefaultFromSettings("", "", "", "", nil)
	if got, err := Normalize(b); err != nil || got.Name != defaultBrandName || got.RootURL != defaultBrandRootURL {
		t.Errorf("fallback brand = %+v, err %v", got, err)
	}
	b = DefaultFromSettings("???", "http://x.test", "", "", nil)
	if got, err := Normalize(b); err != nil || got.Slug != "default" {
		t.Errorf("symbol-only site name should get the default slug, got %+v, err %v", got, err)
	}
}

func TestNormalizeRootURLHosts(t *testing.T) {
	cases := []struct{ in, root, host string }{
		{"https://Mail.Acme.TEST./", "https://mail.acme.test", "mail.acme.test"},
		{"https://xn--mnchen-3ya.test:8443/x/", "https://xn--mnchen-3ya.test:8443/x", "xn--mnchen-3ya.test"},
		{"http://localhost:9000", "http://localhost:9000", "localhost"},
		{"http://192.168.1.10:9000", "http://192.168.1.10:9000", "192.168.1.10"},
		{"http://[::1]:9000/", "http://[::1]:9000", "::1"},
		{"http://[2001:DB8::1]", "http://[2001:db8::1]", "2001:db8::1"},
	}
	for _, c := range cases {
		root, host, err := NormalizeRootURL(c.in)
		if err != nil || root != c.root || host != c.host {
			t.Errorf("NormalizeRootURL(%q) = %q, %q, %v; want %q, %q", c.in, root, host, err, c.root, c.host)
		}
	}
}
