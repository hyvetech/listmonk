package brands

import (
	"errors"
	"fmt"
	"html/template"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/knadh/listmonk/internal/manager"
	"github.com/knadh/listmonk/models"
)

// campaignTTL is how long a campaign's brand is cached. A campaign's brand
// only changes when a draft's lists change, which calls Forget.
const campaignTTL = time.Minute

// Resolver gives each campaign the URLs of its brand. It implements
// manager.Resolver.
type Resolver struct {
	cache *Cache
	store *Store
	lo    *log.Logger

	// def holds the install-wide URL formats, all rooted at defRoot.
	def     manager.CampaignURLs
	defRoot string

	// mediaPath is the path of media uploads under the root URL (with a
	// trailing slash), or "" when media isn't served from the root URL.
	mediaPath string

	mu    sync.RWMutex
	camps map[int]campBrand

	// URLs per brand, memoised: the manager asks for them for every link
	// of every message. Keyed by brand ID and root URL, so a changed root
	// URL builds new ones.
	urlsMu sync.RWMutex
	urls   map[urlKey]manager.CampaignURLs
}

type urlKey struct {
	id   int
	root string
}

// maxCampaigns bounds the campaign cache; expired entries are swept when
// it's exceeded.
const maxCampaigns = 10000

type campBrand struct {
	brandID int
	expires time.Time
}

// NewResolver returns a resolver. def holds the install-wide URL formats,
// rooted at def.RootURL. mediaPrefix is the URL prefix of media uploads
// (e.g. "https://example.com/uploads/"); media is only rewritten when it
// is under def.RootURL.
func NewResolver(c *Cache, s *Store, def manager.CampaignURLs, mediaPrefix string, lo *log.Logger) *Resolver {
	r := &Resolver{
		cache:   c,
		store:   s,
		lo:      lo,
		def:     def,
		defRoot: def.RootURL,
		camps:   map[int]campBrand{},
		urls:    map[urlKey]manager.CampaignURLs{},
	}

	if rest, ok := strings.CutPrefix(mediaPrefix, def.RootURL+"/"); ok && def.RootURL != "" {
		r.mediaPath = "/" + rest
	}

	return r
}

// ErrUnresolved is returned when a campaign has a brand that isn't loaded
// (e.g. right after a failed reload) or its brand can't be read. Its
// messages fail rather than going out with the install's URLs.
var ErrUnresolved = errors.New("campaign brand can't be resolved")

// CampaignURLs returns the URLs of c's brand. ok is false when c has no
// brand (a preview, or a campaign without lists or a pinned brand), and the
// manager then uses the install-wide URLs.
func (r *Resolver) CampaignURLs(c *models.Campaign) (manager.CampaignURLs, bool, error) {
	b, ok, err := r.CampaignBrand(c)
	if err != nil || !ok {
		return manager.CampaignURLs{}, false, err
	}
	k := urlKey{b.ID, b.RootURL}
	r.urlsMu.RLock()
	u, ok := r.urls[k]
	r.urlsMu.RUnlock()
	if !ok {
		u = r.BrandURLs(b)
		r.urlsMu.Lock()
		r.urls[k] = u
		r.urlsMu.Unlock()
	}
	return u, true, nil
}

// CampaignBrand returns c's brand. ok is false when c has no brand. The
// error is ErrUnresolved (wrapped) when c has a brand that can't be
// resolved.
func (r *Resolver) CampaignBrand(c *models.Campaign) (Brand, bool, error) {
	if c == nil || c.ID == 0 {
		return Brand{}, false, nil
	}

	now := time.Now()
	r.mu.RLock()
	e, ok := r.camps[c.ID]
	r.mu.RUnlock()

	if !ok || now.After(e.expires) {
		id, err := r.store.CampaignBrand(c.ID)
		switch {
		case err != nil && ok:
			// Keep using the last known brand while the DB is unavailable.
			r.lo.Printf("error refreshing brand of campaign %d, using the cached one: %v", c.ID, err)
		case err != nil:
			r.lo.Printf("error resolving brand of campaign %d: %v", c.ID, err)
			return Brand{}, false, fmt.Errorf("%w: campaign %d: %v", ErrUnresolved, c.ID, err)
		default:
			e = campBrand{brandID: id, expires: now.Add(campaignTTL)}
			r.mu.Lock()
			if len(r.camps) >= maxCampaigns {
				for k, v := range r.camps {
					if now.After(v.expires) {
						delete(r.camps, k)
					}
				}
			}
			r.camps[c.ID] = e
			r.mu.Unlock()
		}
	}

	if e.brandID == 0 {
		return Brand{}, false, nil
	}
	b, ok := r.cache.ByID(e.brandID)
	if !ok {
		return Brand{}, false, fmt.Errorf("%w: campaign %d: brand %d not loaded", ErrUnresolved, c.ID, e.brandID)
	}
	return b, true, nil
}

// Forget drops a campaign's cached brand, after its brand changes.
func (r *Resolver) Forget(campID int) {
	r.mu.Lock()
	delete(r.camps, campID)
	r.mu.Unlock()
}

// BrandURLs returns the install-wide URL formats rebased onto b's root URL.
func (r *Resolver) BrandURLs(b Brand) manager.CampaignURLs {
	var (
		root = b.RootURL
		// The formats go through fmt.Sprintf, so a literal % in the root
		// (a percent-encoded path) must be escaped.
		fmtRoot = strings.ReplaceAll(root, "%", "%%")
	)

	out := manager.CampaignURLs{
		RootURL:      root,
		UnsubURL:     rebase(r.def.UnsubURL, r.defRoot, fmtRoot),
		ManageURL:    rebase(r.def.ManageURL, r.defRoot, fmtRoot),
		OptinURL:     rebase(r.def.OptinURL, r.defRoot, fmtRoot),
		MessageURL:   rebase(r.def.MessageURL, r.defRoot, fmtRoot),
		ViewTrackURL: rebase(r.def.ViewTrackURL, r.defRoot, fmtRoot),
		LinkTrackURL: rebase(r.def.LinkTrackURL, r.defRoot, fmtRoot),
		ArchiveURL:   rebase(r.def.ArchiveURL, r.defRoot, root),
	}
	if r.mediaPath != "" {
		out.MediaFrom = r.defRoot + r.mediaPath
		out.MediaTo = root + r.mediaPath
	}

	return out
}

// TemplateFuncs returns the brand's template functions for c's templates:
// BrandName, BrandLogoURL, BrandSiteURL and BrandFooter. They return ""
// outside a campaign (template previews). html/template escapes them;
// BrandFooter is escaped by FooterHTML, which keeps its line breaks.
//
// The brand is read when the campaign is compiled (as upstream compiles a
// running campaign's template once), so an edit to the brand's name, logo
// or footer reaches a running campaign when it's next compiled: on resume
// or restart. URLs are resolved per message. If the brand can't be
// resolved at compile time, the functions fail rendering rather than print
// nothing.
func (r *Resolver) TemplateFuncs(c *models.Campaign) template.FuncMap {
	b, _, err := r.CampaignBrand(c)
	field := func(v string) func() (string, error) {
		return func() (string, error) { return v, err }
	}

	return template.FuncMap{
		"BrandName":    field(b.Name),
		"BrandLogoURL": field(r.MediaURL(b, b.LogoURL)),
		"BrandSiteURL": field(b.SiteURL),
		"BrandFooter": func() (template.HTML, error) {
			return FooterHTML(b.Footer), err
		},
	}
}

// FooterHTML is a brand footer for an HTML e-mail: the plain text,
// escaped, with its line breaks kept (a postal address over several
// lines). The footer can't hold HTML.
func FooterHTML(footer string) template.HTML {
	s := template.HTMLEscapeString(strings.ReplaceAll(footer, "\r\n", "\n"))
	return template.HTML(strings.ReplaceAll(s, "\n", "<br>\n"))
}

// MediaURL returns u, a URL a brand uses (its logo or favicon), on the
// brand's own host when it's a media upload under the install's root URL
// (picked from the media library), so the brand's pages and e-mails don't
// show the install's host. Other URLs are returned as they are.
func (r *Resolver) MediaURL(b Brand, u string) string {
	if r.mediaPath == "" || b.RootURL == "" {
		return u
	}
	return rebase(u, r.defRoot+r.mediaPath, b.RootURL+r.mediaPath)
}

// rebase replaces the root at the start of a URL (format) with root.
func rebase(s, from, to string) string {
	if rest, ok := strings.CutPrefix(s, from); ok {
		return to + rest
	}
	return s
}
