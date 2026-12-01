package brands

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"
)

// Cache is an in-memory snapshot of all brands, keyed by host and by ID,
// used to resolve the brand of every request and every outgoing message.
// It is reloaded after each change on this instance and periodically to
// pick up changes made by other instances.
type Cache struct {
	store *Store

	// reloadMu serialises reloads, so an older snapshot never replaces a
	// newer one.
	reloadMu sync.Mutex

	mu         sync.RWMutex
	byHost     map[string]Brand
	byID       map[int]Brand
	userBrands map[int][]int
	legacy     legacyCampaigns
}

// NewCache loads all brands from the store.
func NewCache(s *Store) (*Cache, error) {
	c := &Cache{store: s}
	if err := c.Reload(); err != nil {
		return nil, err
	}
	return c, nil
}

// Reload replaces the snapshot with the brands in the store.
func (c *Cache) Reload() error {
	c.reloadMu.Lock()
	defer c.reloadMu.Unlock()

	all, err := c.store.All()
	if err != nil {
		return err
	}
	users, err := c.store.AllUserBrands()
	if err != nil {
		return err
	}
	legacy, err := c.store.legacyCampaigns()
	if err != nil {
		return err
	}

	byHost := make(map[string]Brand, len(all))
	byID := make(map[int]Brand, len(all))
	for _, b := range all {
		byHost[b.Host] = b
		byID[b.ID] = b
	}

	c.mu.Lock()
	c.byHost, c.byID, c.userBrands, c.legacy = byHost, byID, users, legacy
	c.mu.Unlock()

	return nil
}

// Run reloads the cache every interval until ctx is done.
func (c *Cache) Run(ctx context.Context, interval time.Duration, lo *log.Logger) {
	t := time.NewTicker(interval)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := c.Reload(); err != nil {
				lo.Printf("error reloading brands: %v", err)
			}
		}
	}
}

// ByHost returns the brand served on a request host. The host may carry a
// port and any case; it is matched the way brand hosts are stored.
func (c *Cache) ByHost(host string) (Brand, bool) {
	h := RequestHost(host)

	c.mu.RLock()
	b, ok := c.byHost[h]
	c.mu.RUnlock()
	return b, ok
}

// ByID returns a brand by ID.
func (c *Cache) ByID(id int) (Brand, bool) {
	c.mu.RLock()
	b, ok := c.byID[id]
	c.mu.RUnlock()
	return b, ok
}

// UserBrands returns the brands a user is restricted to, or nil if the user
// may work in every brand.
func (c *Cache) UserBrands(userID int) []int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]int(nil), c.userBrands[userID]...)
}

// RequestHost reduces a Host header value ("Example.com:8080", "[::1]:9000",
// "example.com.") to the form brand hosts are stored in. A malformed host
// ("a.com..", "a.com:1:1") returns "", which matches no brand and no admin
// host.
func RequestHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))

	switch {
	case strings.HasPrefix(h, "["):
		// [IPv6] or [IPv6]:port.
		if i := strings.IndexByte(h, ']'); i > 0 {
			h = h[1:i]
		}
	case strings.Count(h, ":") == 1:
		h = h[:strings.IndexByte(h, ':')]
	}

	out, err := normalizeHost(h)
	if err != nil {
		return ""
	}
	return out
}
