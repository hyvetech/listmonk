# Fork changes to upstream files

Every edit to an upstream file, so upstream rebases stay manageable. Fork-only
files (`cmd/fork_*.go`, `internal/brands`, `internal/forkmigrations`,
`internal/forktest`, `internal/manager/fork_urls*.go`, `i18n/fork/`, new admin
views and JS) are not listed. Edits in Go are marked with a `// fork` comment
at the call site.

| File | Reason | Change |
|---|---|---|
| `cmd/upgrade.go` | Fork migrations run after upstream's and block boot when pending | `upgrade()` calls `runForkMigrations(db)` on both exit paths; `checkUpgrade()` calls `checkForkUpgrade(db)` first. |
| `cmd/install.go` | The installer's sample lists need the default brand, which a fork migration creates. A non-idempotent install wipes upstream's tables but not the fork's | `install()` calls `installForkSchema(db)` (drop fork tables, run fork migrations) right after `installSchema`, and `installPinCampaigns(db)` after the sample campaign; `installLists()` passes `installBrandID()` as the new `create-list` argument. |
| `cmd/main.go` | Fork components on the app; per-brand URLs and opt-in e-mails | `App.fork` field (`*forkApp`), created by `initFork(db, urlCfg, ko)` in `main()`; the opt-in hook is `fork.makeOptinNotifyHook(...)` instead of upstream's `makeOptinNotifyHook` (left in place, unused); `mgr.SetResolver(fork.resolver)` before `go mgr.Run()`. |
| `cmd/init.go` | Admin URL separate from brand root URLs | `UrlConfig.AdminURL` (`forkAdminURL(ko)`); `RootPath` comes from the admin URL; admin and public renderers default `RootURL` to `AdminURL`; the `RootURL` template func (admin notification e-mails) returns `AdminURL`; `initTplFuncs` adds `forkTplFuncs(u)` (`HeaderLogo`); the OIDC redirect URL is `forkOIDCRedirectURL(ko)` (upstream's `security.oidc.redirect_url` when set, else the admin URL; upstream's root-URL default counts as unset when an admin URL is set); `initUrlConfig` takes the signer's base path from the root URL, `RootPath` from the admin URL. |
| `cmd/auth.go` | Same | OIDC logout redirect, the PKCE cookie `Secure` flag and the password-reset link use `urlCfg.AdminURL`. |
| `cmd/admin.go` | Same | `serverConfig.AdminURL` (`admin_url`) for admin templates and JS. |
| `cmd/settings.go` | Same | `UpdateSettings` calls `validateAdminURL(set)` after trimming the root URL. |
| `models/settings.go` | Same | `Settings.AppAdminURL` (`app.admin_url`). |
| `static/admin/partials/settings/general.html` | Same | "Admin URL" field after the root URL. |
| `static/admin/assets/js/views/settings.js` | Same | Enabling OIDC fills the redirect URL from the admin URL (the root URL when it isn't set). |
| `cmd/users.go` | Same | The e-mail change verification link uses `urlCfg.AdminURL`. |
| `cmd/handlers.go` | Brand and admin hosts | `e.Pre(brands.Middleware(...))` first in `initHTTPHandlers`; `brands` import. |
| `cmd/public.go` | Public pages on a brand host show the brand | `pubTplRenderer.Render` builds `tplData` into a variable and calls `applyBrandBranding(c, &d)` before executing. |
| `cmd/campaigns.go` | A campaign's e-mails use its brand's URLs | `CreateCampaign` and `UpdateCampaign` call `campaignBrand(o.ListIDs)` (all lists in one brand, else 400) before saving and `pinCampaignBrand(id, brandID)` after. |
| `internal/manager/manager.go` | Same | `Manager.resolver` field; `TemplateFuncs` closures read URLs from `m.campaignURLs(...)` instead of `m.cfg`, and `TrackLink`, `TrackView`, `ManageURL`, `OptinURL`, `MessageURL`, `ArchiveURL`, `RootURL` now also return an error; signed links use the `CampaignURLs.Signer` that `campaignURLs` sets (a brand's strips the brand root's path) (an unresolvable brand fails the message instead of using the install's URLs); the resolver's functions (`BrandName`, `BrandFooter`, …) are added; `TrackLink` rewrites linked media to the brand host; `trackLink` takes the link-tracking URL format as its first argument. Upstream's `makeOptinNotifyHook` in `cmd/subscribers.go` is left in place, unused, to keep the diff small. |
| `internal/manager/message.go` | Same | `NewCampaignMessage` takes the unsubscribe URL format and signer from `m.campaignURLs(c)` and rewrites media URLs in the rendered body and alt body. |
| `internal/notifs/notifs.go` | Brand opt-in e-mails go out from the brand's address | `NotifyFrom(from, ...)`; `Notify` calls it with `""` (the default From). |
| `static/email-templates/base.html` | Brand opt-in e-mails show the brand's logo, never the install's | The header logo is `HeaderLogo .` (the data's `HeaderLogoURL()` if it has one, else the install logo); `alt` is empty instead of "listmonk". |
| `cmd/i18n.go` | Fork strings live in `i18n/fork/<lang>.json`, not in upstream language files | `getI18nLang()` calls `loadForkI18n()` after loading English and after the selected language. |
| `cmd/handlers.go` | Fork routes | `registerForkAdminRoutes(g)` at the end of the admin page group; `registerForkAPIRoutes(g)` after the roles routes in the `/api` group. |
| `cmd/lists.go` | Every list belongs to a brand | `CreateList` resolves the brand via `resolveListBrand(c, l.BrandID)` (the request's, else the selected brand) before creating. |
| `internal/core/lists.go` | Same | `CreateList` passes `l.BrandID` to `create-list`. |
| `queries/lists.sql` | Same | `create-list` inserts `brand_id` (`$8`). |
| `models/lists.go` | Same | `List.BrandID` (`brand_id`). |
| `static/admin/partials/sidebar.html` | Navigation | "Brands" link in the Settings group (`settings.brands`), hidden for brand-restricted users. |
| `internal/auth/models.go` | Brand scope: the list-permission methods are the choke point for list visibility | `User.brandScope` field; `HasListPerm` refuses lists outside the brand; `GetPermittedLists`, `FilterListsByPerm`, `GetPermittedListIDs` delegate to the scoped versions in `fork_brand.go` when a brand is selected. |
| `cmd/handlers.go` (Phase 3) | Brand selection and brand-view semantics | `a.brandScope` middleware after auth in the admin and API groups; template `:id` routes wrapped in `templateInScope`; subscriber create/delete/blocklist (by ID and by query), send-optin and activity-delete routes wrapped in `brandDispatch(upstream, fork)`; subscriber PUT/PATCH wrapped in `guardSharedSubscriberEdit`; import stop wrapped in `importInScope`. |
| `cmd/campaigns.go`, `cmd/dashboard.go`, `cmd/campaign_analytics.go` | `campaigns:*_all` must not bypass the brand | The `HasPerm(PermCampaigns*All)` + `GetPermittedLists` pairs become `user.CampaignLists(...)`; `checkCampaignPerm` skips the blanket bypass in a brand. `campaignBrand(c, o)` also checks the selected brand, the From address and the templates. Template pickers go through `scopeTemplates`. |
| `cmd/dashboard.go`, `cmd/admin.go` | Dashboard per brand | Counts and charts come from `dashboardCounts(c)` / `dashboardCharts(c)` (upstream's materialised views in "All brands"). |
| `cmd/dashboard.go`, `static/admin/views/dashboard.html`, `static/admin/assets/js/views/dashboard.js` (dashboard) | The fork's dashboard | `ViewDashboard` fills `Dash` (`forkDashboard`: range picker, headline numbers, chart, sending health, sequences and broadcasts; `cmd/fork_dashboard.go`, `internal/reports/dashboard.go`) instead of the views and clicks charts. `dashboard.html` only wraps the `dashboard-fork` partial, which also shows upstream's counts (an audience strip) and system stats (the Server card). `dashboard.js` is the fork's (chart tabs, time zone cookie). `Charts`, `Campaigns` and `/api/dashboard/charts` stay as upstream's. |
| `queries/campaigns.sql` (dashboard) | Hidden campaigns | `query-campaigns` and `delete-campaigns` (by query) skip campaigns tagged `hidden` unless the tag filter includes it or the type is `all`. `delete-campaigns` compares the type as text, so type `all` matches every type instead of failing the enum cast. |
| `cmd/templates.go`, `queries/templates.sql`, `models/templates.go` | Templates can belong to a brand | `get-templates` selects `brand_id`; `Template.BrandID`; lists go through `scopeTemplates`; a new template takes the selected brand (`setNewTemplateBrand`). |
| `cmd/subscribers.go` | Subscriber page and queries per brand | `maskRestrictedSubLists` first hides other brands' lists; activity, charts, export and bounces go through `subscriberActivity`, `subscriberCharts`, `exportSubscriberData(brandID, …)`, `queryBounces` (each also taking upstream's list permission filter); `hasSubPerm` calls `hasSubscriberLists`, whose `requireAll` covers only the brand's lists in a brand view; every `subscribers:sql_query` check is followed by `checkBrandSQLQuery` (advanced queries refused in a brand view). |
| `cmd/bounce.go` | Bounces per brand | `queryBounces(c, …)` instead of `core.QueryBounces`; `GET /api/bounces/:id` wrapped in `bounceInScope` (in `handlers.go`). |
| `cmd/tx.go` | Transactional API in a brand | `checkTxBrand(c, m)` after `validateTxMessage`. |
| `cmd/campaigns.go` (review) | Templates and From used with a campaign must be its brand's | `checkCampaignUse` in `PreviewCampaign`, `PreviewCampaignArchive`, `UpdateCampaignArchive`, `TestCampaign`; `GetRunningCampaignStats` goes through `scopeRunningStats`. |
| `cmd/import.go` | One global importer, per-brand visibility | `brandImportOpt` (brand-view blocklist → brand unsubscribe), `startedImport`, and `importStats`/`importLogs` instead of the importer's; `PermittedListIDs` is `UnscopedPermittedListIDs` (a brand import may add another brand's subscriber; the upsert keeps their name and attributes). |
| `queries/subscribers.sql` | Imports never overwrite another brand's subscriber | `upsert-subscriber` leaves name/attribs alone for subscribers in a brand other than the imported lists' and returns `kept`. |
| `internal/subimporter/importer.go` | Same | The upsert runs with `QueryRow` and logs "existing, not overwritten: <email>" when `kept`; no row (upstream's `RowsAffected() == 0`) is upstream's "outside permitted lists" skip. |
| `cmd/public.go` (Phase 3) | Switcher data on admin pages | `adminTplData.Fork` filled by `forkAdminData(c, &configJS)`, which also points `ConfigJS` From addresses and root URL at the selected brand; the public self-export calls `exportSubscriberData(0, …)` (replaced by `BrandSelfExport` on brand hosts in Phase 4). |
| `cmd/init.go`, `cmd/main.go` (Phase 3) | "Move list to brand" CLI | `--move-list` and `--to-brand` flags; `main` init runs `runMoveList` after the upgrade check. |
| `static/admin/views/base.html` | Brand switcher | `{{ template "brand-switcher" . }}` in the main bar. |
| `static/admin/partials/list-form.html`, `static/admin/assets/js/views/lists.js` | List brand on the form | `list-brand-field` partial; `brand_id` in the form and payload. |
| `static/admin/views/list.html`, `static/admin/views/user.html` | Move list, user brands | `list-move` and `user-brands` partials. |
| `static/admin/assets/js/views/subscribers.js` | "All brands" delete warning | `withBrandWarning` lists the brands a delete affects. |
| `static/admin/assets/css/style.css`, `static/admin/i18n.txt` | Switcher style; JS strings | Appended fork section; fork keys at the end. |
| `tests/helpers.js`, `tests/specs/campaigns.spec.js` | Campaign From addresses must be the brand's | `resetDB(…, { brandFrom })` adds addresses to the default brand; the campaigns spec passes its senders. |
| `cmd/handlers.go` (Phase 4) | Public pages on brand hosts | `/` is `BrandHome` (redirect to the brand's website); `/api/public/archive`, `/archive`, `/archive.xml`, `/archive/latest` use the `Brand*` archive handlers; `/archive/:id` is wrapped in `archiveInBrand`; `/campaign/…` and `/link/…` in `campaignInBrand`, the pixel and `/subscription/:campUUID/:subUUID` in `dummyCampaignOrInBrand` (the dummy campaign passes); every `:subUUID` route, including view, pixel and link, in `subInBrand`; preference POST, export and wipe use `BrandSubscriptionPrefs`, `BrandSelfExport`, `BrandWipe`, behind upstream's `hasSignedURL`/`hasManageLink`; `/archive/list/:listUUID` is `BrandListArchivePage`. |
| `cmd/public.go` (Phase 4) | Same | `processSubForm` hands over to `brandProcessSubForm`; `GetPublicLists` and `SubscriptionFormPage` filter with `publicBrandLists`; `SubscriptionPage` with `publicBrandSubscriptions`; `OptinPage` with `publicBrandOptinLists` (also the UUIDs it confirms). The upstream export/wipe/preferences handlers stay, unused on brand hosts. |
| `internal/core/subscribers.go` | A public subscription's opt-in e-mail covers only the submitted lists, not every pending list in every brand | `sendOptinConfirmation` (public path) keeps a pending list only if it's in `listIDs` when list IDs are given. Upstream's own public path passes no IDs, so its behaviour is unchanged. |
| `tests/specs/forms.spec.js` | Public "unsubscribe from all" on a brand host no longer sets the global blocklist | The "unsubscribes … and then blocklists" test expects status `enabled`. |
| `cmd/subscribers.go` (Phase 5) | Tag filter in subscriber search; bulk tag actions | `subQueryReq.TagIDs` (filter) and `TargetTagIDs`; `tagFilter(c, &query, tagIDs)` after the SQL checks in `getSubscribers`, `QuerySubscribers` (on a copy, so the response echoes the user's query), `ExportSubscribers` and the delete/blocklist/manage-lists by-query handlers. |
| `internal/core/subscribers.go` (Phase 5) | Same | `allowedSubQueryTables` adds `subscriber_tags` and `tags` (the tag filter, and tag conditions in "All brands" SQL search). |
| `internal/subimporter/importer.go` (Phase 5) | Import `tags` column | `tags` is a known CSV header (pipe-separated, parsed with `tags.ParseNames`) into `SubReq.Tags`; `SessionOpt.TagFn`, set by the fork, runs after each upsert in the import's transaction. |
| `cmd/handlers.go` (Phase 5) | Subscriber create/update take `tags` | `POST /api/subscribers`, `PUT` and `PATCH /api/subscribers/:id` wrapped in `withSubscriberTags`. |
| `static/admin/views/subscribers.html`, `static/admin/views/subscriber.html`, `static/admin/partials/sidebar.html` | Tags UI | Includes of the fork partials `subscriber-tag-filter`, `subscriber-tags-bulk-item`, `subscriber-tags-bulk-dialog` (list) and `subscriber-tags` (subscriber header); "Tags" link under Subscribers. |
| `static/admin/assets/js/views/subscribers.js` (Phase 5) | Same | `tag_id` filter kept in export and by-query bodies (`tag_ids`); bulk "Manage tags" dialog methods. |
| `cmd/subscribers.go` (Phase 6) | Condition filter in subscriber search | `subQueryReq.Cond`; the Phase 5 tag-filter calls became `searchFilterParams` / `applySearchFilter` (tags and condition). |
| `internal/core/subscribers.go` (Phase 6) | Same | `allowedSubQueryTables` adds `campaign_brands` (click and open conditions). |
| `static/admin/views/subscribers.html`, `static/admin/assets/js/views/subscribers.js` (Phase 6) | Same | Include of `subscriber-condition-filter`; `cond` kept in export and by-query bodies. |
| `cmd/main.go` (Phase 7) | Automation worker | `fork.close()` in the reload callback, before the DB pool closes, so the worker (started by `initFork` when `automation.enabled` is on) stops first. |
| `static/admin/partials/sidebar.html` (Phase 7, 8) | Automations section | New "Automations" group (`automations.*` page IDs) before Users: Overview and Sequences, shown with `automations:get`. |
| `queries/campaigns.sql` (Phase 8) | Sequence step campaigns | `next-campaigns`: `AND campaigns.type != 'sequence'` (the broadcast manager never picks up a step's campaign). `query-campaigns`: the type filter `$5` hides `sequence` campaigns when empty and shows every type for `all`. `delete-campaigns`: never deletes `sequence` campaigns. (goyesql joins a query's lines, so comments inside queries must be on their own lines, and a comment shaped like `-- word: text` is read as a tag: two in one query fail to load.) |
| `cmd/handlers.go` (Phase 8) | Same | Campaign routes wrapped: `.../status`, `.../archive` and `DELETE /api/campaigns/:id` in `notForSteps` (refused for step campaigns, after upstream's permission check). `DELETE /api/lists` and `/api/lists/:id` in `listsWithoutSequences` (a sequence's list can't be deleted). |
| `cmd/campaigns.go` (Phase 8) | Same | `UpdateCampaign` calls `stepCampaignFields` right after the request is bound: a step campaign keeps its sequence's list, stays out of the archive and is never scheduled, however the request spells those fields. |
| `internal/manager/manager.go`, `internal/manager/pipe.go` (Phase 9) | Sequence sends | `CampaignMessage.OnDone func(error)`: called by the worker with the messenger's result for messages pushed outside a campaign run (test sends ignore it). The sliding-window block in `pipe.NextSubscribers` became a call to `waitSlidingWindow` (`internal/manager/fork_sequences.go`, mutex-guarded), which sequence sends also call, so the limit covers broadcasts and sequences together. New field `slidingMut`. |
| `cmd/main.go` (Phase 9) | Automation worker | `fork.startAutomation(db, ko, core, mgr, i18n)` after `go mgr.Run()` (the worker sends through the manager), replacing the Phase 7 start inside `initFork`; in the reload callback, `fork.stopWorker()` before `mgr.Close()` (no new sequence sends while the manager closes). |
| `static/admin/views/base.html` (Phase 9) | Automation alerts | `{{ template "fork-automation-alerts" . }}` after the global notices (partial `static/admin/partials/automation-alerts.html`). |
| `static/email-templates/fork-automation-alert.html` (Phase 9, new file) | Automation alerts | Notification e-mail for a new alert, picked up by the existing `*.html` glob. |
| `permissions.json` (Phase 8) | Automations permissions | New group `automations`: `automations:get`, `automations:manage` (constants in `internal/auth/fork_perms.go`). |
| `static/admin/views/campaign.html`, `static/admin/partials/campaign-form.html` (Phase 8) | Step e-mails in the campaign editor | For `type = sequence`: a "Back to sequence" link (via `/admin/automations/sequences/by-campaign/:id`); the lists, schedule and Start controls are hidden. |
| `static/admin/views/campaigns.html`, `static/admin/partials/campaigns-table.html` (Phase 8) | Same | "Sequence steps" button (`?type=sequence`) and filter badge; a "Sequence step" badge on step campaigns. |
| `static/admin/partials/sidebar.html` (Phase 10) | Automations section | "Rules" link (`automations.rules`) after Sequences. |
| `static/admin/views/campaign.html` (Phase 10) | Link actions | With `automations:get`: a "Link actions" tab (fork partials `campaign-link-actions-tab`, `campaign-link-actions` in `static/admin/partials/automation-actions.html`) after Archive. |
| `cmd/campaigns.go` (Phase 11 fixes) | Campaign From rule | The fork's `campaignBrand` call in `UpdateCampaign` passes the campaign ID and its stored From address: a campaign staying in its brand may keep a From address that isn't one of the brand's (campaigns from before brands); a new or changed address must be the brand's. |
| `tests/helpers.js` (Phase 11 fixes) | E2E | `clearMail` deletes through MailHog's v1 API (v2 has no DELETE, so nothing was cleared) and fails loudly. |
| `tests/specs/settings.spec.js` (Phase 11 fixes) | E2E | The campaign From part adds the second sender to the default brand first and expects a custom address to be refused (fork rule). |
| `tests/specs/users.spec.js` (E2E fixes) | E2E (upstream race) | The user role, list role and user edit tests also wait for the page reload that follows saving; the next `goto` raced it and was aborted. |
| `static/admin/views/subscriber.html` (Phase 11) | Subscriber automation panel | On the view tab, with `automations:get` and a brand selected: include of the fork partial `subscriber-automations` (`static/admin/partials/subscriber-automations.html`). |
| `static/admin/partials/sidebar.html` (Phase 11) | Automations section | "Funnel report" (`automations.funnel`) and "Funnel map" (`automations.map`) links. |
| `static/admin/package.json`, `static/admin/bun.lock` (Phase 11) | Funnel map | New dependency `mermaid` (owner-approved), imported dynamically by `views/funnel-map.js` only, so it's a separate chunk. |
| `cmd/init.go`, `cmd/main.go` (consolidation) | Consolidating installs | Flags `--with-history` (for `--move-list`) and `--merge-instance <dsn>` (with `--to-brand`); `main` runs `runMergeInstance` (`cmd/fork_merge.go`) after `--move-list`. |
| `cmd/handlers.go` (consolidation) | Merged installs' links | The `/link/:linkUUID/:campUUID/:subUUID` route wraps the brand guards in `a.linkAlias` (`cmd/fork_public.go`), which swaps a merged install's link UUID for the link it aliases. |
| `cmd/campaigns.go` (finishing) | A brand's default template | `CreateCampaign` calls `a.brandDefaultTemplate(&o, brandID)` after `campaignBrand`: a new non-visual campaign without a template gets its brand's default template. |
| `static/admin/views/campaign.html`, `static/admin/assets/js/views/campaign.js` (finishing) | Same, in the editor | `window._brandTemplateID` (the selected brand's default template); `init()` prefers it over the install's default. |
| `cmd/subscribers.go` (finishing) | Tags in exports | `ExportSubscribers` adds a `tags` column (`a.exportTags`: the brand's tag names separated by `\|`, or `brand-slug:name` in "All brands"); `exportSubscriberData` marshals `a.withExportTags(...)`: the profile export gets a `tags` array (name, source, date; brand slug in "All brands") when the profile is exportable. |
| `static/admin/views/lists.html` (finishing) | Brand column | In "All brands" (with more than one brand): a Brand column after the name. |
| `static/email-templates/default.tpl`, `static/email-templates/subscriber-optin.html` (finishing) | Brand footer | `{{ with BrandFooter }}` under the footer links of the default campaign template (new installs); `{{ with EmailBrandFooter . }}` after the opt-in's unsubscribe link. |
| `README.md` (publishing) | Describe the fork | A fork section before upstream's README: what it adds, how it's built, how to build, install and upgrade it (from stock listmonk or an earlier fork build), deploying, and the Docker Hub image (`hyvetech/listmonk-brands`, published with the fork's `release-image.sh`, used by the fork's `docker-compose.brands.yml`). |
| `static/admin/views/base.html`, `static/admin/assets/css/style.css` (publishing) | Logo readable on the dark theme | The sidebar logo is the inline fork partial `admin-logo` (`static/admin/partials/admin-logo.html`, text in `currentColor`) instead of `<img src="logo.svg">`, whose black text vanished on dark; `.sidebar-branding svg` sized like the image, coloured `var(--foreground)`. If upstream changes `logo.svg`, update the partial. |
| `static/admin/views/base.html` (publishing) | Credit | `{{ template "admin-credit" . }}` inside the sidebar `<footer id="footer">`, before the render time: the fork partial `static/admin/partials/admin-credit.html`, a "Built by Hyvetech" link (hidden on narrow screens). The footer is one line: credit left, render time right. |
| `static/admin/views/base.html`, `static/admin/assets/js/main.js`, `static/admin/assets/css/style.css` (sidebar) | Collapsible sidebar | An inline script after `<div id="app">` restores the collapsed state (`data-sidebar-collapsed`, from `localStorage` `lm_sidebar`) before drawing; a collapse button beside the logo; `main.js` imports the fork module `assets/js/fork-sidebar.js` (the pin/collapse arrow). Collapsed, the sidebar is an icon strip (blue circle and arrow on top) that slides the full menu out over the page while hovered or focused; the CSS keeps the menu's full width inside and clips it. A right border on the sidebar. Desktop only; phones keep upstream's slide-in menu. |
| `tests/playwright.config.js`, `tests/specs/settings.spec.js`, `tests/specs/subscribers.spec.js`, `tests/helpers.js` (test fixes) | Tests in the Docker dev container | Test timeout 60s (`PW_TIMEOUT`) and expect() timeout 15s (`PW_EXPECT_TIMEOUT`); the sender test waits for the restart its API settings save causes before saving in the UI; creating a subscriber waits for the page's own redirect, and the bulk-action helpers for the page's reload, instead of navigating while it happens; `resetDB` logs its servers to `tests/listmonk-server.log`. |
| `static/admin/views/campaign.html`, `static/admin/partials/campaign-archive.html` (test fixes) | Template pickers show the campaign's template | The template `<option>`s get `:selected` for the current value: their `x-for` options render after `x-model` sets the `<select>`, so a campaign whose template isn't the first one (e.g. a brand's default) showed the first template. Display only; the saved value was right. |

## Schema changes to upstream tables (fork migrations)

| Migration | Table | Change |
|---|---|---|
| `f0001` | `lists` | `brand_id INTEGER NOT NULL`, FK `lists_brand_id_fkey` → `brands(id)` `ON DELETE RESTRICT`, index `idx_lists_brand_id`. |
| `f0002` | `settings` | New row `app.admin_url` (`""`). |
| `f0003` | `templates` | `brand_id INTEGER NULL` (NULL = shared), FK `templates_brand_id_fkey` `ON DELETE RESTRICT`, index. |
| `f0007` | `subscriber_lists` | Statement-level `AFTER INSERT` and `AFTER UPDATE` triggers (`fork_subscriptions_inserted`, `fork_subscriptions_updated`) writing subscription events to `subscriber_events` in the same transaction; no column changes. No exception block (it would cost an xid per importer row); their insert can't fail on valid data, so an error fails the write. |
| `f0007` | `settings` | New rows `automation.enabled` (`true`), `automation.interval` (`"30s"`), `automation.batch_size` (`1000`). |
| `f0008` | `campaign_type` (enum) | New value `sequence` (a sequence step's backing campaign). |
| `f0010` | `subscriber_events`, `fork_cursors`, `sequence_sends` (fork tables) | Index `(xid, id)` for event consumers; `fork_cursors.last_xid`; `sequence_sends.queued_at`. New table `fork_alerts`. |
| `f0011` | `settings` | New row `automation.max_rule_actions_per_hour` (`20`). |
| `f0011` | `roles` (data) | The Super Admin role (id 1) gets `automations:get` and `automations:manage`, as upstream's migrations give it new permissions (the admin's menus read the role's permissions). |
| `f0011` | `lists`, `tags`, `sequences`, `campaigns`, `sequence_steps` (referenced) | New FKs from `rules`: the trigger list, tag and sequence (`NO ACTION`: deleting one a rule uses fails), the trigger campaign and step (`ON DELETE CASCADE`: a link action goes with its e-mail). No column changes. |
| `f0012` | `subscriber_events` (fork table) | Indexes for reports: `((ref->>'sequence_id'), type, created_at)` on sequence events; `(brand_id, (ref->>'tag_id'), created_at)` on tag-added and `(brand_id, (ref->>'campaign_id'), created_at)` on link-clicked events. Exit and conversion events now carry `step_id` (the step last sent). |
| `f0013` | `settings` | New row `fork.default_brand_id`: the brand the install was migrated into. In single-host mode (no `app.admin_url`) its host also serves the admin, so changing `app.root_url` doesn't lock the admin out; no other brand's host ever does. |
| `f0014` | `campaigns`, `links` (referenced) | New fork tables `legacy_campaign_hosts` (FK → `campaigns`, `ON DELETE CASCADE`) and `link_aliases` (FK → `links`, `ON DELETE CASCADE`). No column changes. |
| `f0015` | `campaigns` | Row-level `AFTER UPDATE OF sent` trigger `fork_count_sends` (when `sent` rises) adding the increase to the new fork table `fork_send_counts` (hour, brand, broadcast or sequence). History filled in once from `sequence_sends` and campaign totals. |
| `f0016` | `subscriber_events` (fork table) | Index `(type, created_at)` for the dashboard's subscriptions and unsubscribes. New fork table `fork_event_counts` (opens, unique opens and clicks per UTC hour and brand), filled in from `campaign_views` and `link_clicks` and kept current by `reports.RollUp` from cursors `dash_views` and `dash_clicks` in `fork_cursors`; nothing changes on the upstream tables. |
| `f0017` | `fork_event_counts`, `rule_runs` (fork tables) | Recounts `unique_opens` to include opens recorded without a subscriber (one each); index `idx_rule_runs_rule_time (rule_id, created_at)` for the Automations overview. |

Fork tables and views: `brands` (`f0001`), `campaign_brands` (`f0002`), view `brand_subscriptions` (`f0004`), `user_brands` (`f0005`), `tags`, `subscriber_tags`, `subscriber_events` and the types `tag_source`, `subscriber_event_type` (`f0006`), `fork_cursors` and the trigger functions `fork_subscriptions_inserted`, `fork_subscriptions_updated` (`f0007`), `sequences`, `sequence_steps`, `sequence_enrollments`, `sequence_sends` and their enum types (`f0009`), `fork_alerts` (`f0010`), `rules`, `rule_runs` and the types `rule_origin`, `rule_run_status` (`f0011`), `legacy_campaign_hosts`, `link_aliases` (`f0014`), `fork_send_counts` and the function `fork_count_sends` (`f0015`), `fork_event_counts` (`f0016`).
| `cmd/public.go` (beta.3) | Signed links and e-mailed management links on brand hosts | `SubscriptionPage` builds its unsubscribe, manage, export and wipe links from `publicURLs(c)` (the brand's formats and signer); `sendSubManageLink` also uses it, and sends from the brand's address with its logo (`brandSender`, `subManageData`). `BrandSubscriptionPrefs` mirrors upstream's `SubscriptionPrefs`. |
| `cmd/campaigns.go` (beta.3) | Brand scope | `checkCampaignPerm` keeps `CampaignLists` with upstream's `requireAll` argument. |
| `cmd/handlers.go`, `cmd/public.go` (beta.3 review) | Bounces and management e-mails per brand | `DELETE /api/subscribers/:id/bounces` dispatches to `BrandDeleteSubscriberBounces` in a brand view (only the brand's campaigns' bounces; upstream's "every list" check now counts only the brand's lists, so it would otherwise reach another brand's bounces); `sendSubManageLink` throttles per brand (`manageThrottleKey`). |
| `tests/helpers.js` (beta.3) | Signed subscriber links in fork specs | `psqlValue` and `signedURL` (signs a link with the install's secret key, as `internal/urlsign`). |
| `cmd/campaign_analytics.go` (beta.3) | `subscribers:get_all` must not bypass the brand | Per-subscriber campaign activity checks `hasSubPerm` in a brand view, and the activity list doesn't treat `subscribers:get_all` as all lists there. |
| `docker/Dockerfile.release` (beta.3) | Upstream's Go and visual editor build | Go 1.27.3; the email builder's dependencies are installed in their own cached layer. |
| `tests/specs/lists.spec.js`, `tests/specs/campaigns.spec.js` (dashboard run) | Upstream test races in the Docker dev container | The list edit test waits for the reload that follows saving (as `users.spec.js`), or the next `goto` is aborted. The listing lifecycle test inserts 1,500 subscribers with SQL instead of 150 through the API, so the campaign can't finish sending before it's cancelled. |
| `cmd/settings.go` (beta.3 tests) | `automation.*` settings by key | `UpdateSettingsByKey` hands `automation.*` keys to `updateForkSetting` (validated in `forkSettingValue`) before upstream's check, which now refuses keys `models.Settings` doesn't have. |
| `tests/specs/campaigns.spec.js` (beta.3 tests) | Upstream's stale tests | Upstream's timestamp column (9ba00c5f) dropped the "All" option and split Updated from Ended, without updating its tests; the timestamp tests are rewritten for that column. |
| `tests/helpers.js`, `tests/specs/brand-public.spec.js`, `tests/specs/tags.spec.js`, `tests/specs/brands.spec.js` (beta.3 tests) | Public subscription API off by default; folded headers | `resetDB(…, { publicAPI: true })` turns on `app.enable_public_subscription_api` for the specs that post to it; `mailHeader` reads a header from MailHog's raw message, as MailHog drops headers smtppool v2.3.2 folds after the colon (the signed List-Unsubscribe). |

## Rebase checklist

- Upstream migrations that insert into `lists` will fail on a fork database
  (`lists.brand_id` is NOT NULL). Add the brand to such inserts.
- Upstream changes to `create-list` (`queries/lists.sql`) must keep the
  `brand_id` argument (`$8`).
- Non-final builds (beta, rc, nightly) auto-run upstream migrations on every
  boot; fork migrations run with them and are recorded, so they apply once.
  Final builds stop at boot with a pending-migration error until
  `--upgrade` is run, for both tracks.
- URL formats in `initUrlConfig` must keep starting with the root URL: brand
  URLs are the same formats with the root replaced (`brands.Resolver.BrandURLs`).
- New manager code that reads `m.cfg.*URL` must use `m.campaignURLs(c)`
  instead, or its links will point at the install's root URL.
- New upstream code that builds admin links (notifications, auth) from
  `urlCfg.RootURL` must use `urlCfg.AdminURL`.
- New public or admin routes: check `classify` in `internal/brands/hosts.go`.
  Unlisted paths are "shared" (served on brand and admin hosts alike).
- Upstream handlers that bypass list filtering with a `*_all` permission
  (`HasPerm(...All)`) must use `user.CampaignLists` or check
  `user.BrandScoped()`, or they leak other brands' data in a brand view.
- `queries/bounces.sql` `query-bounces` must keep its `WHERE ($1 = 0 OR
  bounces.id = $1)` line: `brands.ScopeBounceQuery` rewrites it (a test
  reads the upstream file and fails if it changes). The brand is the
  argument after upstream's last one (`$10` since beta.3).
- Subscriber links are signed (`internal/urlsign`). Upstream code that
  builds or signs a subscriber link from `urlCfg` (`UnsubURL`, `ManageURL`,
  `OptinURL`, `RootURL`, `urlCfg.Signer`) in a public handler must use
  `publicURLs(c)` instead, and manager code must use `campaignURLs(c)` and
  its `Signer`, or links point at the install's root URL (or fail to
  verify behind a brand root with a path).
- Upstream's list permission filters (`allLists`, `listIDs` arguments) also
  go into the fork's brand copies of the same queries
  (`internal/brands/subscribers.sql`).
- New subscriber actions that delete, blocklist or edit shared fields need a
  brand-view variant (see `cmd/fork_subscribers.go`).
- New public routes or changes to the upstream public handlers
  (`cmd/public.go`, `cmd/archive.go`): anything that takes a campaign,
  list or subscriber UUID needs `campaignInBrand`/`subInBrand` or a brand
  filter (see `cmd/fork_public.go`). Upstream changes to `processSubForm`,
  `SubscriptionPrefs`, the self-export/wipe handlers or
  `getCampaignArchives` must be mirrored in their fork versions, which
  replace them on brand hosts.
- `queries/campaigns.sql` `get-archived-campaigns` is copied into
  `internal/brands/public.sql` with a brand filter; keep them in step.
- Upstream changes to the CSV importer's header handling or its upsert
  loop (`internal/subimporter/importer.go`) must keep the `tags` column and
  the `TagFn` call after the upsert.
- Upstream subscriber search handlers that gain a new filter path must also
  call `tagFilter`, or the tag filter is silently ignored there.
- `queries/subscribers.sql` search templates must keep referring to the
  subscriber row as `subscribers` (unaliased): compiled conditions use
  `subscribers.id` / `subscribers.attribs`.
- `subscriber_lists` carries the fork's event triggers. Upstream changes to
  its key (`subscriber_id`, `list_id`), its `status` column or the
  `subscription_status` values need the trigger functions (`f0007`)
  updated. Anything that recreates the table drops the triggers; re-run the
  fork migrations (a fresh `--install` does).
- `link_clicks` and `campaign_views` are read forward by id
  (`internal/automation/collect.go`); upstream must keep them append-only
  with a growing `id`.
- `campaign_type` has the fork value `sequence`. Upstream code that switches
  on campaign types, lists campaigns, starts them, or deletes them must
  leave `sequence` campaigns alone (see the Phase 8 rows above); a test
  (`internal/sequences`, `TestManagerSkipsStepCampaigns`) runs upstream's
  `next-campaigns`, `query-campaigns` and `delete-campaigns` against them.
- Lists referenced by `sequences.list_id` can't be deleted (`ON DELETE
  RESTRICT`); new upstream list-delete paths need `listsWithoutSequences`.
- `cmd/main.go` reload callback: `fork.stopWorker()` must stay before
  `mgr.Close()`, and `fork.close()` after it.
- `internal/manager`: the worker loop must keep calling `msg.OnDone` for
  messages without a pipe, and campaign pipes must keep counting through
  `waitSlidingWindow` (not their own copy of the sliding-window logic), or
  sequence sends stop being recorded or rate-limited with broadcasts.

