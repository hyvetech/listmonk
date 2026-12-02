package brands

import (
	"testing"

	"github.com/knadh/listmonk/internal/manager"
)

var defURLs = manager.CampaignURLs{
	RootURL:      "http://localhost:9000",
	UnsubURL:     "http://localhost:9000/subscription/%s/%s",
	ManageURL:    "http://localhost:9000/subscription/%s/%s?manage=true",
	OptinURL:     "http://localhost:9000/subscription/optin/%s?%s",
	MessageURL:   "http://localhost:9000/campaign/%s/%s",
	ViewTrackURL: "http://localhost:9000/campaign/%s/%s/px.png",
	LinkTrackURL: "http://localhost:9000/link/%s/%s/%s",
	ArchiveURL:   "http://localhost:9000/archive",
}

func TestBrandURLs(t *testing.T) {
	r := NewResolver(nil, nil, defURLs, "http://localhost:9000/uploads/", nil)
	got := r.BrandURLs(Brand{RootURL: "https://mail.beta.test"})

	want := manager.CampaignURLs{
		RootURL:      "https://mail.beta.test",
		UnsubURL:     "https://mail.beta.test/subscription/%s/%s",
		ManageURL:    "https://mail.beta.test/subscription/%s/%s?manage=true",
		OptinURL:     "https://mail.beta.test/subscription/optin/%s?%s",
		MessageURL:   "https://mail.beta.test/campaign/%s/%s",
		ViewTrackURL: "https://mail.beta.test/campaign/%s/%s/px.png",
		LinkTrackURL: "https://mail.beta.test/link/%s/%s/%s",
		ArchiveURL:   "https://mail.beta.test/archive",
		MediaFrom:    "http://localhost:9000/uploads/",
		MediaTo:      "https://mail.beta.test/uploads/",
	}
	if got != want {
		t.Errorf("BrandURLs =\n%+v\nwant\n%+v", got, want)
	}
}

func TestBrandURLsEscapesPercent(t *testing.T) {
	r := NewResolver(nil, nil, defURLs, "", nil)
	got := r.BrandURLs(Brand{RootURL: "https://beta.test/a%20b"})

	if got.UnsubURL != "https://beta.test/a%%20b/subscription/%s/%s" {
		t.Errorf("UnsubURL = %q", got.UnsubURL)
	}
	// Not formats: unescaped.
	if got.RootURL != "https://beta.test/a%20b" || got.ArchiveURL != "https://beta.test/a%20b/archive" {
		t.Errorf("RootURL = %q, ArchiveURL = %q", got.RootURL, got.ArchiveURL)
	}
}

func TestBrandURLsMediaNotOnRoot(t *testing.T) {
	// S3 with an absolute public URL: media isn't served by this server.
	for _, prefix := range []string{"", "https://bucket.s3.test/media/", "http://localhost:90001/uploads/"} {
		r := NewResolver(nil, nil, defURLs, prefix, nil)
		if got := r.BrandURLs(Brand{RootURL: "https://mail.beta.test"}); got.MediaFrom != "" || got.MediaTo != "" {
			t.Errorf("prefix %q: media rewrite %q → %q, want none", prefix, got.MediaFrom, got.MediaTo)
		}
	}
}

func TestFooterHTML(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"1 Beta Way", "1 Beta Way"},
		{"Beta Ltd\n1 Beta Way\r\nSpringfield", "Beta Ltd<br>\n1 Beta Way<br>\nSpringfield"},
		{"<b>A & B</b>\n\"x\"", "&lt;b&gt;A &amp; B&lt;/b&gt;<br>\n&#34;x&#34;"},
	}
	for _, c := range cases {
		if got := string(FooterHTML(c.in)); got != c.want {
			t.Errorf("FooterHTML(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestMediaURL(t *testing.T) {
	beta := Brand{RootURL: "https://mail.beta.test"}
	r := NewResolver(nil, nil, defURLs, "http://localhost:9000/uploads/", nil)
	cases := []struct{ in, want string }{
		// An upload from the media library: on the brand's host.
		{"http://localhost:9000/uploads/logo.png", "https://mail.beta.test/uploads/logo.png"},
		// Anything else is left alone.
		{"https://cdn.beta.test/logo.png", "https://cdn.beta.test/logo.png"},
		{"http://localhost:9000/static/logo.svg", "http://localhost:9000/static/logo.svg"},
		{"", ""},
	}
	for _, c := range cases {
		if got := r.MediaURL(beta, c.in); got != c.want {
			t.Errorf("MediaURL(%q) = %q, want %q", c.in, got, c.want)
		}
	}

	// Media not served from the root URL (S3): unchanged.
	s3 := NewResolver(nil, nil, defURLs, "https://bucket.s3.test/media/", nil)
	if got := s3.MediaURL(beta, "https://bucket.s3.test/media/logo.png"); got != "https://bucket.s3.test/media/logo.png" {
		t.Errorf("S3 MediaURL = %q", got)
	}
}
