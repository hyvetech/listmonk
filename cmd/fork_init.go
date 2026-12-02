package main

// Fork initialisation glue. Upstream files call into these functions with
// one-line hooks (see FORK_CHANGES.md).

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/koanf/v2"
	"github.com/knadh/listmonk/internal/automation"
	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/internal/conditions"
	"github.com/knadh/listmonk/internal/forkmigrations"
	"github.com/knadh/listmonk/internal/i18n"
	"github.com/knadh/listmonk/internal/manager"
	"github.com/knadh/listmonk/internal/media"
	"github.com/knadh/listmonk/internal/rules"
	"github.com/knadh/listmonk/internal/sequences"
	"github.com/knadh/listmonk/internal/tags"
	"github.com/knadh/stuffbin"
)

// brandsReloadInterval is how often the brand cache is reloaded to pick up
// changes made by other instances.
const brandsReloadInterval = 30 * time.Second

// collectLag is how old a click or view must be before the collector reads
// it (see internal/automation).
const collectLag = 30 * time.Second

// forkApp holds the fork's shared components. It hangs off App.fork.
type forkApp struct {
	brands   *brands.Store
	subs     *brands.Subscribers
	cache    *brands.Cache
	resolver *brands.Resolver
	hosts    brands.Hosts
	public   *brands.Public
	tags     *tags.Store
	conds    *conditions.DB
	seqs     *sequences.Store
	rules    *rules.Store

	// ruleHourCap is automation.max_rule_actions_per_hour.
	ruleHourCap int

	// automationOn is the automation.enabled setting. worker is the
	// automation worker: nil when the setting is off or it failed to start.
	automationOn bool
	worker       *automation.Worker
	sendWorker   *automation.Worker
	sender       *automation.Sender

	// optinEnabled is app.send_optin_confirmation.
	optinEnabled bool

	// importBrand is the brand of the current or last import (0: all).
	importBrand atomic.Int64
}

// initFork initialises the fork's components. The DB must be migrated.
func initFork(db *sqlx.DB, u *UrlConfig, ko *koanf.Koanf) *forkApp {
	st, err := brands.NewStore(db)
	if err != nil {
		lo.Fatalf("error initializing brands: %v", err)
	}

	subs, err := brands.NewSubscribers(db)
	if err != nil {
		lo.Fatalf("error initializing brand subscribers: %v", err)
	}

	tg, err := tags.NewStore(db)
	if err != nil {
		lo.Fatalf("error initializing tags: %v", err)
	}

	seqs, err := sequences.NewStore(db)
	if err != nil {
		lo.Fatalf("error initializing sequences: %v", err)
	}

	pub, err := brands.NewPublic(db)
	if err != nil {
		lo.Fatalf("error initializing brand public queries: %v", err)
	}

	cache, err := brands.NewCache(st)
	if err != nil {
		lo.Fatalf("error loading brands: %v", err)
	}
	go cache.Run(context.Background(), brandsReloadInterval, lo)

	def := manager.CampaignURLs{
		RootURL:      u.RootURL,
		UnsubURL:     u.UnsubURL,
		ManageURL:    u.ManageURL,
		OptinURL:     u.OptinURL,
		MessageURL:   u.MessageURL,
		ViewTrackURL: u.ViewTrackURL,
		LinkTrackURL: u.LinkTrackURL,
		ArchiveURL:   u.ArchiveURL,
	}

	return &forkApp{
		automationOn: ko.Bool("automation.enabled"),
		brands:       st,
		subs:         subs,
		cache:        cache,
		resolver:     brands.NewResolver(cache, st, def, mediaURLPrefix(ko, u.RootURL), lo),
		hosts:        initHosts(ko, u),
		public:       pub,
		tags:         tg,
		conds:        conditions.NewDB(db),
		seqs:         seqs,
		rules:        rules.NewStore(db),
		ruleHourCap:  ruleHourCap(ko),
		optinEnabled: ko.Bool("app.send_optin_confirmation"),
	}
}

// ruleHourCap is automation.max_rule_actions_per_hour (20 if unset).
func ruleHourCap(ko *koanf.Koanf) int {
	if n := ko.Int("automation.max_rule_actions_per_hour"); n > 0 {
		return n
	}
	return 20
}

// stopWorker stops the automation workers' passes (a send pass in
// progress puts back e-mails it hasn't pushed). Called before the campaign
// manager closes, so no new e-mail is pushed while it does. E-mails the
// manager sends before it stops still report their results; those still
// in its queue when it stops don't, and stay queued until the next start
// marks them failed.
func (f *forkApp) stopWorker() {
	for _, w := range []*automation.Worker{f.worker, f.sendWorker} {
		if w != nil {
			w.Close()
		}
	}
}

// close stops the fork's background work before the DB pool closes: the
// workers (if still running), then the recording of send results, after
// recording those already received.
func (f *forkApp) close() {
	f.stopWorker()
	if f.sender != nil {
		f.sender.Close()
	}
}

// mediaURLPrefix returns the URL prefix that media uploads are served
// under when they're served by this server (the filesystem provider, or S3
// with a relative public URL), mirroring the providers' GetURL. Otherwise "".
func mediaURLPrefix(ko *koanf.Koanf, root string) string {
	switch ko.String("upload.provider") {
	case media.ProviderFilesystem:
		if uri := ko.String("upload.filesystem.upload_uri"); uri != "" {
			return root + filepath.Clean(uri) + "/"
		}
	case media.ProviderS3:
		if p := ko.String("upload.s3.public_url"); strings.HasPrefix(p, "/") {
			return root + strings.TrimRight(p, "/") + "/"
		}
	}
	return ""
}

// forkAdminURL returns the URL the admin is served on: app.admin_url, or
// app.root_url when it isn't set (single-host mode).
func forkAdminURL(ko *koanf.Koanf) string {
	if u, ok := adminURLSetting(ko); ok {
		return u
	}
	return strings.TrimRight(ko.String("app.root_url"), "/")
}

// forkOIDCRedirectURL is the OIDC redirect URL: upstream's
// security.oidc.redirect_url setting, defaulting to the admin URL, where
// /auth/oidc is served. Upstream's default ({root URL}/auth/oidc, which the
// v7.0.0 migration fills in) counts as unset when an admin URL is set, as
// the root URL is then a brand host that doesn't serve /auth.
func forkOIDCRedirectURL(ko *koanf.Koanf) string {
	const p = "/auth/oidc"
	set := strings.TrimSpace(ko.String("security.oidc.redirect_url"))
	admin, ok := adminURLSetting(ko)
	if set != "" && !(ok && set == strings.TrimRight(ko.String("app.root_url"), "/")+p) {
		return set
	}
	if !ok {
		admin = strings.TrimRight(ko.String("app.root_url"), "/")
	}
	return admin + p
}

// adminURLSetting returns the normalised app.admin_url and whether it is
// set. An invalid value (only possible by editing the DB or config by
// hand) counts as not set.
func adminURLSetting(ko *koanf.Koanf) (string, bool) {
	s := ko.String("app.admin_url")
	if s == "" {
		return "", false
	}
	u, _, err := brands.NormalizeRootURL(s)
	if err != nil {
		lo.Printf("ignoring invalid app.admin_url %q: %v", s, err)
		return "", false
	}
	return u, true
}

// initHosts builds the request host policy from the URL config.
func initHosts(ko *koanf.Koanf, u *UrlConfig) brands.Hosts {
	_, admin, _ := brands.NormalizeRootURL(u.AdminURL)
	_, root, _ := brands.NormalizeRootURL(u.RootURL)

	_, set := adminURLSetting(ko)
	h := brands.Hosts{AdminHost: admin, RootHost: root, SingleHost: !set, DefaultBrandID: ko.Int("fork.default_brand_id")}
	if h.SingleHost {
		lo.Printf("app.admin_url is not set: the admin is served on every host that isn't a brand host")
	}
	return h
}

// runForkMigrations applies pending fork migrations. It runs after
// upstream's migrations (and right after schema.sql on install).
func runForkMigrations(db *sqlx.DB) {
	if err := forkmigrations.Run(db, lo); err != nil {
		lo.Fatalf("%v", err)
	}
}

// installForkSchema resets the fork's tables after schema.sql has wiped
// upstream's, then runs every fork migration.
func installForkSchema(db *sqlx.DB) {
	if err := forkmigrations.Reset(db); err != nil {
		lo.Fatalf("%v", err)
	}
	runForkMigrations(db)
}

// checkForkUpgrade exits if fork migrations are pending. Final builds only
// apply migrations on an explicit --upgrade, like upstream.
func checkForkUpgrade(db *sqlx.DB) {
	pending, err := forkmigrations.Pending(db)
	if err != nil {
		lo.Fatalf("error checking fork migrations: %v", err)
	}
	if len(pending) > 0 {
		lo.Fatalf(`there are %d pending fork database upgrade(s): %v. Backup the database and run listmonk --upgrade`,
			len(pending), pending)
	}
}

// installPinCampaigns pins the installer's sample campaign to its brand.
func installPinCampaigns(db *sqlx.DB) {
	if err := forkmigrations.PinCampaigns(db); err != nil {
		lo.Fatalf("error setting campaign brands: %v", err)
	}
}

// installBrandID returns the default brand created by the fork migrations
// during --install, for the installer's sample lists.
func installBrandID() int {
	var id int
	if err := db.Get(&id, `SELECT MIN(id) FROM brands`); err != nil {
		lo.Fatalf("error reading default brand: %v", err)
	}
	return id
}

// loadForkI18n loads the fork's strings for lang (i18n/fork/<lang>.json) on
// top of upstream's, so fork keys never touch upstream language files. A
// missing fork file is not an error: English is loaded first as the fallback.
func loadForkI18n(i *i18n.I18n, lang string, fs stuffbin.FileSystem) {
	b, err := fs.Read(fmt.Sprintf("/i18n/fork/%s.json", lang))
	if err != nil {
		return
	}
	if err := i.Load(b); err != nil {
		lo.Printf("error loading fork i18n file for %s: %v", lang, err)
	}
}
