// Package brands holds the brand model, its validation, and its storage.
// A brand is a separate audience with its own domain, branding, and lists.
package brands

import (
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/knadh/listmonk/models"
	"github.com/lib/pq"
	"gopkg.in/volatiletech/null.v6"
)

const (
	maxNameLen          = 200
	maxSlugLen          = 60
	maxURLLen           = 2000
	maxFooterLen        = 5000
	maxFromAddresses    = 50
	defaultBrandName    = "Default"
	defaultBrandRootURL = "http://localhost:9000"
)

var (
	reSlug        = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	reSlugInvalid = regexp.MustCompile(`[^a-z0-9]+`)

	// A DNS name: dot-separated labels of letters, digits and inner hyphens.
	reHostname = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
)

// Brand is a separate audience served on its own root URL.
type Brand struct {
	ID                int            `db:"id" json:"id"`
	UUID              string         `db:"uuid" json:"uuid"`
	Name              string         `db:"name" json:"name"`
	Slug              string         `db:"slug" json:"slug"`
	RootURL           string         `db:"root_url" json:"root_url"`
	Host              string         `db:"host" json:"host"`
	LogoURL           string         `db:"logo_url" json:"logo_url"`
	FaviconURL        string         `db:"favicon_url" json:"favicon_url"`
	SiteURL           string         `db:"site_url" json:"site_url"`
	FromAddresses     pq.StringArray `db:"from_addresses" json:"from_addresses"`
	DefaultTemplateID null.Int       `db:"default_template_id" json:"default_template_id"`
	Footer            string         `db:"footer" json:"footer"`
	ListCount         int            `db:"list_count" json:"list_count"`
	CampaignCount     int            `db:"campaign_count" json:"campaign_count"`
	TemplateCount     int            `db:"template_count" json:"template_count"`
	CreatedAt         null.Time      `db:"created_at" json:"created_at"`
	UpdatedAt         null.Time      `db:"updated_at" json:"updated_at"`
}

// FieldError reports an invalid brand field. Field is the JSON field name.
type FieldError struct {
	Field  string
	Reason string
}

func (e *FieldError) Error() string {
	return fmt.Sprintf("invalid %s: %s", e.Field, e.Reason)
}

func fieldErr(field, reason string) error {
	return &FieldError{Field: field, Reason: reason}
}

// Normalize trims and validates a brand's editable fields and derives its
// slug (if empty) and host. It returns the cleaned brand or a *FieldError.
func Normalize(b Brand) (Brand, error) {
	b.Name = strings.TrimSpace(b.Name)
	if b.Name == "" || utf8.RuneCountInString(b.Name) > maxNameLen {
		return b, fieldErr("name", fmt.Sprintf("must be 1-%d characters", maxNameLen))
	}
	if models.HasTplExpr(b.Name) {
		return b, fieldErr("name", "must not contain template expressions")
	}
	if strings.IndexFunc(b.Name, unicode.IsControl) >= 0 {
		return b, fieldErr("name", "must not contain control characters")
	}

	b.Slug = strings.TrimSpace(b.Slug)
	if b.Slug == "" {
		if b.Slug = Slugify(b.Name); b.Slug == "" {
			return b, fieldErr("slug", "can't be derived from the name; enter one")
		}
	}
	if len(b.Slug) > maxSlugLen || !reSlug.MatchString(b.Slug) {
		return b, fieldErr("slug", "must be lowercase letters, numbers and hyphens")
	}

	root, host, err := NormalizeRootURL(b.RootURL)
	if err != nil {
		return b, fieldErr("root_url", err.Error())
	}
	b.RootURL, b.Host = root, host

	for _, f := range []struct {
		name string
		val  *string
	}{{"logo_url", &b.LogoURL}, {"favicon_url", &b.FaviconURL}, {"site_url", &b.SiteURL}} {
		v, err := normalizeOptionalURL(*f.val)
		if err != nil {
			return b, fieldErr(f.name, err.Error())
		}
		*f.val = v
	}

	addrs, err := NormalizeFromAddresses(b.FromAddresses)
	if err != nil {
		return b, fieldErr("from_addresses", err.Error())
	}
	b.FromAddresses = addrs

	b.Footer = strings.TrimSpace(b.Footer)
	if utf8.RuneCountInString(b.Footer) > maxFooterLen {
		return b, fieldErr("footer", fmt.Sprintf("must be at most %d characters", maxFooterLen))
	}
	if models.HasTplExpr(b.Footer) {
		return b, fieldErr("footer", "must not contain template expressions")
	}

	if b.DefaultTemplateID.Valid && b.DefaultTemplateID.Int < 1 {
		b.DefaultTemplateID = null.Int{}
	}

	return b, nil
}

// NormalizeRootURL validates an absolute http(s) root URL and returns it
// without a trailing slash, along with its hostname. The hostname is what
// requests are matched on, so it is canonicalised: lowercased, without a
// port or trailing dot, ASCII only (internationalised names must be given in
// their punycode "xn--" form), and a valid DNS name or IP address.
func NormalizeRootURL(s string) (string, string, error) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxURLLen {
		return "", "", errors.New("must be an absolute http(s) URL")
	}

	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", "", errors.New("must be an absolute http(s) URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", "", errors.New("must not contain credentials, a query, or a fragment")
	}

	host, err := normalizeHost(u.Hostname())
	if err != nil {
		return "", "", err
	}

	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return "", "", errors.New("must not contain . or .. path segments")
		}
	}

	u.Scheme = strings.ToLower(u.Scheme)
	if port := u.Port(); port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]" // IPv6 literal.
	} else {
		u.Host = host
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""

	return u.String(), host, nil
}

func normalizeHost(h string) (string, error) {
	h = strings.TrimSuffix(strings.ToLower(h), ".")

	if ip := net.ParseIP(h); ip != nil {
		return ip.String(), nil
	}
	for i := 0; i < len(h); i++ {
		if h[i] >= utf8.RuneSelf {
			return "", errors.New("host must be ASCII: use the punycode (xn--) form of internationalised domains")
		}
	}
	if len(h) > 253 || !reHostname.MatchString(h) {
		return "", errors.New("host is not a valid domain name")
	}

	return h, nil
}

func normalizeOptionalURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if len(s) > maxURLLen {
		return "", errors.New("is too long")
	}

	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("must be an absolute http(s) URL")
	}
	if u.User != nil {
		return "", errors.New("must not contain credentials")
	}

	return u.String(), nil
}

// NormalizeFromAddresses validates From addresses ("Name <addr>" or "addr"),
// drops blanks and duplicates (by address, case-insensitive), and rejects
// template expressions: a brand's addresses are concrete.
func NormalizeFromAddresses(in []string) (pq.StringArray, error) {
	out := pq.StringArray{}
	seen := map[string]struct{}{}

	for _, a := range in {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if models.HasTplExpr(a) {
			return nil, fmt.Errorf("%q must not contain template expressions", a)
		}

		p, err := mail.ParseAddress(a)
		if err != nil {
			return nil, fmt.Errorf("%q is not a valid e-mail address", a)
		}

		key := strings.ToLower(p.Address)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, a)
	}

	if len(out) > maxFromAddresses {
		return nil, fmt.Errorf("at most %d addresses are allowed", maxFromAddresses)
	}

	return out, nil
}

// Slugify turns a name into a URL-safe slug.
func Slugify(s string) string {
	s = reSlugInvalid.ReplaceAllString(strings.ToLower(s), "-")
	s = strings.Trim(s, "-")
	if len(s) > maxSlugLen {
		s = strings.TrimRight(s[:maxSlugLen], "-")
	}
	return s
}

// DefaultFromSettings builds the default brand from the install's existing
// settings, used by the migration that introduces brands. Values that fail
// validation fall back to safe defaults so the migration never blocks.
func DefaultFromSettings(siteName, rootURL, logoURL, faviconURL string, fromEmails []string) Brand {
	b := Brand{
		Name:       strings.TrimSpace(siteName),
		RootURL:    rootURL,
		LogoURL:    logoURL,
		FaviconURL: faviconURL,
	}

	if b.Name == "" || utf8.RuneCountInString(b.Name) > maxNameLen {
		b.Name = defaultBrandName
	}
	if b.Slug = Slugify(b.Name); b.Slug == "" {
		b.Slug = Slugify(defaultBrandName)
	}
	if _, _, err := NormalizeRootURL(b.RootURL); err != nil {
		b.RootURL = defaultBrandRootURL
	}
	if v, err := normalizeOptionalURL(b.LogoURL); err != nil {
		b.LogoURL = ""
	} else {
		b.LogoURL = v
	}
	if v, err := normalizeOptionalURL(b.FaviconURL); err != nil {
		b.FaviconURL = ""
	} else {
		b.FaviconURL = v
	}

	// Keep only the addresses that are valid for a brand (e.g. templated
	// From addresses are dropped), up to the limit.
	var valid []string
	for _, a := range fromEmails {
		if _, err := NormalizeFromAddresses([]string{a}); err == nil && len(valid) < maxFromAddresses {
			valid = append(valid, a)
		}
	}
	b.FromAddresses, _ = NormalizeFromAddresses(valid)

	return b
}
