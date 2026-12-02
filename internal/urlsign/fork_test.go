package urlsign

import (
	"net/url"
	"testing"
	"time"
)

// A link on a brand root with its own path verifies on the path the
// request arrives with (the proxy strips the prefix), as upstream's do.
func TestWithBasePath(t *testing.T) {
	s := New([]byte("0123456789abcdef0123456789abcdef"), true, 0, "/news")
	b := s.WithBasePath("/brand/")

	signed := b.Sign("https://mail.brand.test/brand/subscription/a/b", time.Time{})
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/subscription/a/b"
	if _, ok := s.Verify(u); !ok {
		t.Fatalf("brand link with its prefix stripped doesn't verify: %s", signed)
	}

	// The original keeps its own prefix.
	if s.basePath != "/news" {
		t.Fatalf("WithBasePath changed the original: %q", s.basePath)
	}
}
