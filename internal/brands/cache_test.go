package brands_test

import (
	"errors"
	"html/template"
	"io"
	"log"
	"sync"
	"testing"

	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/internal/manager"
	"github.com/knadh/listmonk/models"
)

func TestCacheAndResolver(t *testing.T) {
	s, exec := newStore(t)
	c, err := brands.NewCache(s)
	if err != nil {
		t.Fatal(err)
	}

	b, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://Mail.Beta.test:8443", Footer: "1 Beta Way"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.ByHost("mail.beta.test"); ok {
		t.Error("cache saw a brand before Reload")
	}
	if err := c.Reload(); err != nil {
		t.Fatal(err)
	}
	if got, ok := c.ByHost("MAIL.beta.test.:443"); !ok || got.ID != b.ID {
		t.Errorf("ByHost = %+v, %v", got, ok)
	}
	if got, ok := c.ByID(b.ID); !ok || got.Host != "mail.beta.test" {
		t.Errorf("ByID = %+v, %v", got, ok)
	}

	exec(`INSERT INTO lists (id, uuid, name, type, brand_id) VALUES (101, GEN_RANDOM_UUID(), 'B1', 'public', $1)`, b.ID)
	exec(`INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger)
			VALUES (301, GEN_RANDOM_UUID(), 'C', 's', 'a@b.test', 'x', 'email');
		INSERT INTO campaign_lists (campaign_id, list_id, list_name) VALUES (301, 101, 'B1');`)

	def := manager.CampaignURLs{RootURL: "http://localhost:9000", UnsubURL: "http://localhost:9000/subscription/%s/%s"}
	r := brands.NewResolver(c, s, def, "", log.New(io.Discard, "", 0))

	camp := &models.Campaign{Base: models.Base{ID: 301}}
	u, ok, err := r.CampaignURLs(camp)
	if err != nil || !ok || u.UnsubURL != "https://mail.beta.test:8443/subscription/%s/%s" {
		t.Errorf("CampaignURLs = %+v, %v, %v", u, ok, err)
	}
	if got, err := r.TemplateFuncs(camp)["BrandFooter"].(func() (template.HTML, error))(); err != nil || got != "1 Beta Way" {
		t.Errorf("BrandFooter = %q, %v", got, err)
	}

	// No brand (no lists, not pinned) and no campaign: fallback, no error.
	exec(`INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger)
		VALUES (302, GEN_RANDOM_UUID(), 'D', 's', 'a@b.test', 'x', 'email')`)
	if _, ok, err := r.CampaignURLs(&models.Campaign{Base: models.Base{ID: 302}}); ok || err != nil {
		t.Errorf("campaign without a brand: ok %v, err %v; want fallback", ok, err)
	}
	if _, ok, err := r.CampaignURLs(nil); ok || err != nil {
		t.Errorf("nil campaign: ok %v, err %v; want fallback", ok, err)
	}
}

// A campaign whose brand can't be resolved fails instead of falling back to
// the install's URLs, except that a cached brand outlives a DB outage.
func TestResolverFailsClosed(t *testing.T) {
	s, exec := newStore(t)
	b, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO lists (id, uuid, name, type, brand_id) VALUES (101, GEN_RANDOM_UUID(), 'B1', 'public', $1)`, b.ID)
	exec(`INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger)
			VALUES (301, GEN_RANDOM_UUID(), 'C', 's', 'a@b.test', 'x', 'email'),
			       (302, GEN_RANDOM_UUID(), 'D', 's', 'a@b.test', 'x', 'email');
		INSERT INTO campaign_lists (campaign_id, list_id, list_name) VALUES (301, 101, 'B1'), (302, 101, 'B1');`)

	// A cache loaded before the brand existed: the brand isn't loaded.
	stale, err := brands.NewCache(s)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO brands (uuid, name, slug, root_url, host) VALUES (GEN_RANDOM_UUID(), 'G', 'g', 'https://g.test', 'g.test')`)
	exec(`UPDATE lists SET brand_id = (SELECT id FROM brands WHERE slug = 'g') WHERE id = 101`)

	lo := log.New(io.Discard, "", 0)
	r := brands.NewResolver(stale, s, manager.CampaignURLs{RootURL: "http://localhost:9000"}, "", lo)
	if _, ok, err := r.CampaignURLs(&models.Campaign{Base: models.Base{ID: 301}}); ok || !errors.Is(err, brands.ErrUnresolved) {
		t.Errorf("brand not loaded: ok %v, err %v; want ErrUnresolved", ok, err)
	}
	if _, err := r.TemplateFuncs(&models.Campaign{Base: models.Base{ID: 301}})["BrandName"].(func() (string, error))(); err == nil {
		t.Error("BrandName: want an error for an unresolved brand")
	}

	// DB unavailable: a never-resolved campaign fails; once cached, a
	// campaign keeps its brand.
	cache, err := brands.NewCache(s)
	if err != nil {
		t.Fatal(err)
	}
	r = brands.NewResolver(cache, s, manager.CampaignURLs{RootURL: "http://localhost:9000"}, "", lo)
	if _, ok, err := r.CampaignURLs(&models.Campaign{Base: models.Base{ID: 301}}); !ok || err != nil {
		t.Fatalf("resolving 301: ok %v, err %v", ok, err)
	}
	exec(`ALTER TABLE campaign_brands RENAME TO campaign_brands_off`)
	defer exec(`ALTER TABLE campaign_brands_off RENAME TO campaign_brands`)

	if _, ok, err := r.CampaignURLs(&models.Campaign{Base: models.Base{ID: 302}}); ok || !errors.Is(err, brands.ErrUnresolved) {
		t.Errorf("DB error, uncached: ok %v, err %v; want ErrUnresolved", ok, err)
	}
	if _, ok, err := r.CampaignURLs(&models.Campaign{Base: models.Base{ID: 301}}); !ok || err != nil {
		t.Errorf("DB error, cached: ok %v, err %v; want the cached brand", ok, err)
	}
}

// Workers resolve campaign URLs while the admin edits brands and campaigns.
// Run with -race.
func TestResolverConcurrent(t *testing.T) {
	s, exec := newStore(t)
	b, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO lists (id, uuid, name, type, brand_id) VALUES (101, GEN_RANDOM_UUID(), 'B1', 'public', $1)`, b.ID)
	exec(`INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger)
			VALUES (301, GEN_RANDOM_UUID(), 'C', 's', 'a@b.test', 'x', 'email');
		INSERT INTO campaign_lists (campaign_id, list_id, list_name) VALUES (301, 101, 'B1');`)

	cache, err := brands.NewCache(s)
	if err != nil {
		t.Fatal(err)
	}
	r := brands.NewResolver(cache, s, manager.CampaignURLs{RootURL: "http://localhost:9000"}, "", log.New(io.Discard, "", 0))

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if _, ok, err := r.CampaignURLs(&models.Campaign{Base: models.Base{ID: 301}}); !ok || err != nil {
					t.Errorf("CampaignURLs: ok %v, err %v", ok, err)
					return
				}
			}
		}()
	}
	for j := 0; j < 20; j++ {
		r.Forget(301)
		if err := cache.Reload(); err != nil {
			t.Error(err)
		}
	}
	wg.Wait()
}
