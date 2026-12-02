package manager

// Fork: per-campaign URLs. A campaign's e-mails use the root URL of the
// brand it belongs to, so the manager asks a resolver for each campaign's
// URL formats instead of using the install-wide ones in Config.

import (
	"bytes"
	"html/template"
	"net/url"

	"github.com/knadh/listmonk/internal/urlsign"
	"github.com/knadh/listmonk/models"
)

// CampaignURLs holds the URL formats for a campaign's messages. The
// formats take the same arguments as their Config counterparts.
type CampaignURLs struct {
	RootURL      string
	UnsubURL     string
	ManageURL    string
	OptinURL     string
	MessageURL   string
	ViewTrackURL string
	LinkTrackURL string
	ArchiveURL   string

	// Media uploads are stored in bodies as absolute URLs on the install's
	// root URL. Rendered messages have MediaFrom replaced with MediaTo.
	// Both empty means no rewrite.
	MediaFrom string
	MediaTo   string

	// Signer signs the subscriber links. campaignURLs sets it: the
	// install's signer, or for a brand one that strips the brand root's
	// path instead of the install root's.
	Signer *urlsign.Signer
}

// Resolver supplies per-campaign URLs and extra template functions.
type Resolver interface {
	// CampaignURLs returns the URLs for c. ok=false falls back to Config.
	// An error means c has a brand that can't be resolved right now: the
	// message fails rather than going out with another brand's URLs.
	CampaignURLs(c *models.Campaign) (u CampaignURLs, ok bool, err error)

	// TemplateFuncs returns extra functions for c's templates. c is nil
	// when compiling a template outside a campaign (template previews).
	TemplateFuncs(c *models.Campaign) template.FuncMap
}

// SetResolver sets the resolver. Call it before Run.
func (m *Manager) SetResolver(r Resolver) {
	m.resolver = r
}

// campaignURLs returns the URLs for c, falling back to the install-wide
// URLs in Config.
func (m *Manager) campaignURLs(c *models.Campaign) (CampaignURLs, error) {
	if m.resolver != nil && c != nil {
		u, ok, err := m.resolver.CampaignURLs(c)
		if err != nil {
			return CampaignURLs{}, err
		}
		if ok {
			u.Signer = m.urlSigner.WithBasePath(urlPath(u.RootURL))
			return u, nil
		}
	}

	return CampaignURLs{
		Signer:       m.urlSigner,
		RootURL:      m.cfg.RootURL,
		UnsubURL:     m.cfg.UnsubURL,
		ManageURL:    m.cfg.ManageURL,
		OptinURL:     m.cfg.OptinURL,
		MessageURL:   m.cfg.MessageURL,
		ViewTrackURL: m.cfg.ViewTrackURL,
		LinkTrackURL: m.cfg.LinkTrackURL,
		ArchiveURL:   m.cfg.ArchiveURL,
	}, nil
}

// urlPath returns the path of a root URL ("" if it has none).
func urlPath(root string) string {
	u, err := url.Parse(root)
	if err != nil {
		return ""
	}
	return u.Path
}

// forkTemplateFuncs returns the resolver's extra template functions.
func (m *Manager) forkTemplateFuncs(c *models.Campaign) template.FuncMap {
	if m.resolver == nil {
		return nil
	}
	return m.resolver.TemplateFuncs(c)
}

// RewriteMedia replaces the install's media URL prefix with the brand's.
func (u CampaignURLs) RewriteMedia(b []byte) []byte {
	if u.MediaFrom == "" || u.MediaFrom == u.MediaTo || len(b) == 0 {
		return b
	}
	return bytes.ReplaceAll(b, []byte(u.MediaFrom), []byte(u.MediaTo))
}

// RewriteMediaString is RewriteMedia for strings.
func (u CampaignURLs) RewriteMediaString(s string) string {
	if u.MediaFrom == "" || u.MediaFrom == u.MediaTo {
		return s
	}
	return string(u.RewriteMedia([]byte(s)))
}
