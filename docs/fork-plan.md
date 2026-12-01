# Fork plan: Brands, Tags, Sequences, Funnels

Phase 0 output. Baseline: listmonk **v7.0.0-beta.1** (branch `brands-sequences`), PostgreSQL 17 in the sandbox.
`file:line` references are to the upstream tree at the time of writing.

Contents
1. Findings (investigation)
2. Cross-brand leaks found in upstream behaviour
3. Proposed design
4. Schema
5. File layout
6. Upstream edits (to be logged in `FORK_CHANGES.md`)
7. Work order
8. Open questions

---

## 1. Findings

### 1.1 Root URL: every place it is read

`app.root_url` is read once at boot (or after a settings-triggered restart) and baked into Go strings and closures. **The Host header is never read anywhere.**

| Where | What |
|---|---|
| `cmd/init.go:71-83` `UrlConfig` | `RootURL, RootPath, LogoURL, FaviconURL, LoginURL, UnsubURL, LinkTrackURL, ViewTrackURL, OptinURL, MessageURL, ArchiveURL` |
| `cmd/init.go:494-529` `initUrlConfig` | Builds Sprintf format strings with the root baked in: `UnsubURL={root}/subscription/%s/%s`, `OptinURL={root}/subscription/optin/%s?%s`, `LinkTrackURL={root}/link/%s/%s/%s`, `ViewTrackURL={root}/campaign/%s/%s/px.png`, `MessageURL={root}/campaign/%s/%s`, `ArchiveURL={root}/archive` |
| `cmd/init.go:668-674` → `manager.Config` (`internal/manager/manager.go:148-154`) | Copies of the above for the campaign manager |
| `internal/manager/manager.go:377-431` `TemplateFuncs(c)` | `TrackLink`, `TrackView`, `UnsubscribeURL`, `ManageURL`, `OptinURL`, `MessageURL`, `ArchiveURL()`, `RootURL()`. Built **once per campaign** (`pipe.go:49`) as closures that capture `c`, so a per-campaign brand lookup inside the closures works without changing template signatures. `TemplateFuncs(nil)` is called from template previews (`cmd/templates.go:197,237`) and needs a nil-safe default. |
| `internal/manager/message.go:21` | `unsubURL` is computed per message. It feeds `UnsubscribeURL`, `ManageURL`, and the `List-Unsubscribe` header (`manager.go:536-540`). |
| `models/common.go:75-97` | Shorthand rewrites (`{{ TrackLink "x" }}` → `{{ TrackLink "x" . }}`). `ArchiveURL` and `RootURL` take no message argument, which is fine because of the per-campaign closure. |
| `cmd/init.go:1253-1290` `initTplFuncs` | `RootURL()`, `LogoURL()`, `URI()` for system emails, public pages, and admin pages |
| `cmd/public.go:64-92,145-199` | `tplData` and `adminTplData` hold static `SiteName, RootURL, LogoURL, FaviconURL`, filled at `init.go:1032-1052` |
| `cmd/subscribers.go:1172-1218` `makeOptinNotifyHook` | Opt-in email `OptinURL` and `UnsubURL`, plus `List-Unsubscribe` headers (`:1203-1208`) |
| `cmd/campaigns.go:946` | Opt-in campaign body embeds `{{ OptinURL }}` |
| `cmd/archive.go:87,219-222`, `cmd/campaigns.go:181-185` | RSS link and archive URLs `JoinPath(ArchiveURL, slug|uuid)` |
| `cmd/auth.go:182,236,677` | OIDC logout redirect, the `Secure` flag on the PKCE cookie, and the password-reset link |
| `cmd/init.go:1415` | OIDC `RedirectURL = {root_url}/auth/oidc` |
| `cmd/admin.go:16,44` | `config.root_url` for admin JS: `views/forms.js:44` (embeddable form HTML), `views/settings.js:197,284` |
| `cmd/init.go:828,841` | Media providers get the raw `app.root_url` (untrimmed) |
| System emails (`static/email-templates`) | `base.html:83` LogoURL; `campaign-status.html:7` and `import-status.html:7` use `{{ RootURL }}/admin/...`; `subscriber-optin.html:17,19`; `forgot-password.html:7` |
| Public templates (`static/public/templates`) | `index.html` (title, RSS, favicon, form link, logo), `archive.html`, `home.html`, `subscription-form.html`, `login.html`, `forgot-password.html` |

**Media.** The `media` table stores only the filename and thumb. URLs are computed at read time by the provider's `GetURL` (filesystem: `{root_url}{upload_uri}/{name}`, `filesystem.go:53`; S3 with a relative `public_url` is also prefixed with the root). The admin media picker inserts **absolute URLs** into campaign and template HTML (`views/campaign.js:464-480`, `richtext-editor.js`, `visual-editor.js:120`). **Bodies therefore contain the old root URL**, so the render-time prefix rewrite in the spec is required. `data-embed` images become `cid:` attachments, and only the filename is used for them.

**CORS, cookies, redirects.** CORS comes from `security.trusted_urls`. No cookie sets a `Domain`. The session cookie is HttpOnly and SameSite=Lax. There are no CSRF tokens; protection relies on SameSite plus JSON fetches.

### 1.2 Public and subscriber flows (current behaviour)

- **Subscription form** (`cmd/public.go:549` form and `:622` JSON API; the JSON API has no captcha or honeypot):
  - The list picker comes from `get-lists` with every public active list.
  - List UUIDs are validated only by "not private" (`get-list-types`). Unknown UUIDs are silently dropped, and the subscriber can be created with no lists.
  - **New email:** `insert-subscriber`, with `unconfirmed` rows.
  - **Existing email:** `UpdateSubscriberWithLists(..., allowResubscribe=true)` (`public.go:874-887`). Name and attribs are not overwritten. `unsubscribed` rows go back to `unconfirmed`. Other lists are untouched.
  - The response is identical except for `has_optin` and the message key, which differ with subscriber state.
- **Double opt-in** (`makeOptinNotifyHook`):
  - **Public path:** the email lists *every* pending double opt-in list the subscriber has, not just the submitted ones.
  - **Admin "send opt-in" path:** also covers all lists.
  - **Confirmation handler** (`public.go:436,481`): with no `l` parameter it confirms all unconfirmed lists. It sets `confirmed` and optionally `meta.optin_ip`.
- **Unsubscribe** (`public.go:285,341`, query `unsubscribe-by-campaign` `subscribers.sql:252`):
  - Unsubscribes the rows for that campaign's lists. Any campaign UUID is accepted.
  - With `blocklist`, it sets the global `blocklisted` status and unsubscribes every row.
  - With the **dummy campaign UUID** (the opt-in email's unsubscribe link and its one-click header), it unsubscribes every `unconfirmed` row in all lists.
  - One-click POST takes the plain-unsubscribe path.
- **Preferences** (`public.go:370-430`):
  - Shows the lists the subscriber has rows on, minus private ones.
  - Updates the **global name**.
  - Unsubscribes every non-private list not in the form, so a brand-B page would unsubscribe brand-A lists.
  - It cannot add lists.
- **Export / wipe** (`public.go:704,760`): authorised only by the subscriber UUID. Export includes all subscriptions, views, and clicks. **Wipe deletes the global subscriber.**
- **Importer** (`cmd/import.go`, `internal/subimporter`):
  - **Subscribe mode:** `upsert-subscriber` (`subscribers.sql:115`). With `overwrite_userinfo`, name and attribs are overwritten globally. With `overwrite_subscription_status`, existing rows can be re-statused (`unsubscribed` → `confirmed`).
  - **Blocklist mode:** `upsert-blocklist-subscriber` ignores lists and sets global `blocklisted` plus unsubscribes every row.
  - There is **one global importer**: one import at a time, and the logs (which contain emails) and status are visible to anyone with `subscribers:import`.
  - CSV columns are fixed (`email, name, attributes`; `importer.go:135`), so a `tags` column needs an importer change.
- **Admin delete / blocklist** (`cmd/subscribers.go:721-915`):
  - Global. `hasSubPerm` passes if the user can see *one* of the subscriber's lists.
  - By-query actions with `all=true` and the all-lists permission act on every subscriber.
  - Create returns 409 for an email that exists anywhere.
- **SQL query search** (`%query%` in `query-subscribers` etc.): tables are allowlisted via EXPLAIN (`core/subscribers.go:28-38`). The allowlist includes `lists`, `subscriber_lists`, `campaigns`, `campaign_views`, `link_clicks`, and `bounces`, unscoped. Results stay limited to permitted lists, but the condition can probe other brands' data.
- **Public campaign view, pixel, link redirect, archive:** none of them checks that the campaign, subscriber, and list belong together. The archive lists all archived regular campaigns, and `archive_slug` is globally UNIQUE.

### 1.3 Campaign manager, and where a single-recipient send plugs in

- `scanCampaigns` → `next-campaigns` (`queries/campaigns.sql:175`) picks campaigns where `status='running' OR (status='scheduled' AND send_at<=now())`. There is no `type` filter. It also flushes sent counts and checkpoints.
- `newPipe` (`pipe.go:36`) does `LoadInlineImages` → `CompileTemplate(TemplateFuncs(c))` → `attachMedia`. `NextSubscribers` pages through `next-campaign-subscribers` and pushes `CampaignMessage`s onto the shared `campMsgQ`.
- `worker()` (`manager.go:497`):
  - Per-worker `MessageRate` limit. The queue is shared, so sequence messages pushed onto it share the per-second rate limit.
  - Builds headers (`List-Unsubscribe`, `X-Listmonk-*`, custom), then calls `messengers[c.Messenger].Push()`.
  - When `msg.pipe == nil` (test sends), errors are only logged. **There is no callback, so a caller cannot learn whether the send succeeded.**
- The **sliding window** limit is enforced only inside `pipe.NextSubscribers` (`pipe.go:139-166`) on unsynchronised manager fields, so sends that bypass a pipe also bypass it.
- **Single-recipient send** already exists: `sendTestMessage` (`cmd/campaigns.go:814`) runs `LoadInlineImages` → `CompileTemplate` → `NewCampaignMessage(camp, sub)` → `PushCampaignMessage(msg)`. The sequence sender uses the same path, compiling each backing campaign once and caching it by `(campaign_id, updated_at)`. It needs two small manager additions: a completion callback, and a shared sliding-window gate (§3.6).
- `campaign_type` enum is `('regular','optin')`. `create` validates it (`cmd/campaigns.go:465`), `update-campaign` doesn't change it, the archive is restricted to `regular`, and `query-campaigns` already has a `$5` type filter.

### 1.4 How `campaign_views`, `link_clicks`, and `subscriber_lists` are written

| Table | Key | Writes | Mutations after insert |
|---|---|---|---|
| `campaign_views` | `id BIGSERIAL` | One autocommit INSERT per pixel hit (`register-campaign-view`). The subscriber is resolved by UUID, and NULL when unknown or when individual tracking is off. | `subscriber_id` SET NULL on subscriber delete. Rows are deleted by the maintenance GC (`created_at < x`), by the per-subscriber activity delete, and by campaign-delete cascade. |
| `link_clicks` | `id BIGSERIAL` | One autocommit INSERT per redirect (`register-link-click`). `campaign_id` can be NULL. | Same as `campaign_views`, plus link-delete cascade. |
| `subscriber_lists` | `(subscriber_id, list_id)`, **no id** | Many paths. The importer writes in transactions of 10,000 rows. | Status changes **without** an `updated_at` bump: `update-subscriber-with-lists` (public resubscribe, admin edit), `add-subscribers-to-lists` ON CONFLICT, and the `record-bounce` unsubscribe action. Rows are deleted by admin remove, the opt-in GC, and cascades. |

There are no triggers in the schema. There is no buffered writer: views and clicks are synchronous, single-statement inserts.

Consequences:
- An id cursor on views and clicks is workable with a short safety lag. Ids are allocated before commit, but each insert is a single statement, so the reorder window is milliseconds.
- **`subscriber_lists` cannot be tailed with a cursor**: it has no id, and `updated_at` is unreliable and not bumped on several status changes.

**Individual tracking off** (`privacy.individual_tracking=false`, the default): `TrackLink` and `TrackView` embed a dummy UUID, and the handlers force `subscriber_id=NULL`. Rows keep `campaign_id` and `link_id`, but **no behavioural events are possible**. Enabling the setting does not backfill. `record_optin_ip` only adds `meta.optin_ip` on confirm.

### 1.5 Tags

Confirmed: **subscribers have no native tags in v7.** Only `lists.tags` and `campaigns.tags` (`VARCHAR(100)[]`) exist. The new tables do not duplicate anything.

### 1.6 Migrations

- `cmd/upgrade.go` keeps an ordered `migList` of semver Go functions (`internal/migrations/vX.Y.Z.go`).
- The last applied version is stored as an array in `settings.key='migrations'`.
- `--install` executes `schema.sql`, then records the latest version.
- Non-final builds (`-beta`, `-rc`, nightly) **auto-run upgrades on every boot without recording** them (`main.go:147-187`). Upstream migrations are therefore re-run and must be idempotent.
- Queries are goyesql files in `queries/*.sql`, scanned into `models.Queries` via struct tags. Assets are packed by stuffbin (`Makefile` STATIC and `init.go:222`).

### 1.7 `subscriber_lists` statuses and "confirmed at"

- Statuses are `unconfirmed | confirmed | unsubscribed`. Single opt-in lists normally stay `unconfirmed`. Campaigns send to anything except `unsubscribed`, while double opt-in lists require `confirmed`.
- **There is no reliable confirmed-at time.** `updated_at` is "last write, sometimes". Preconfirmed inserts only have `created_at`. `meta` only stores `optin_ip`.
- Resubscribe updates in place, so `created_at` is the *first* subscribe time.

### 1.8 Roles and permissions

- One `roles` table. A user role is `type='user'` with `permissions[]`. A list role is a parent row plus children `(list_id, permissions[])`. Users have `user_role_id` and `list_role_id`.
- All checks go through methods on `auth.User` (`internal/auth/models.go:161-336`): `HasPerm`, `HasListPerm`, `GetPermittedLists`, `FilterListsByPerm`, `GetPermittedListIDs`. Handlers pass the resulting `(all bool, ids []int)` into SQL.
- Super admin is `UserRoleID==1`, which short-circuits every check.
- There is no central "query scope" helper, but **these five methods are the single choke point** for list visibility.
- `*_all` permissions (`lists:get_all`, `subscribers:get_all`, `campaigns:get_all`) bypass list filtering.
- Session users are loaded from the DB on every request. API users are cached in memory (`cmd/users.go:543`).

### 1.9 Admin UI structure

- **Routing:** echo v5. Groups are separated by middleware, not by path prefix: admin HTML (`handlers.go:50`), `/api` (`:124`), public (`:276`). Handlers have the signature `func (a *App) ViewX(c *echo.Context) error`, and are wrapped in `a.adminPage(pm(...))`.
- **Views and templates:**
  - Each page has a view struct embedding `adminView` (`cmd/views.go:12`) and renders `c.Render(200, "admin-x", data)`.
  - Templates are `{{ define }}` blocks in `static/admin/views/*.html` and `partials/**`. They are globbed automatically, so new files need no registration.
  - Template funcs live in `initTplFuncs`.
- **Layout and navigation:**
  - The `admin-header` main bar (`base.html:57-84`, next to the user dropdown) is where the brand switcher goes.
  - The sidebar is hand-written HTML with inline `Can` checks and `section.item` page IDs.
- **JS and CSS:**
  - Alpine.js 3, `@knadh/oat` web components, and Chart.js 4. One ES module per view in `assets/js/views/`, picked up automatically by `build.mjs`.
  - Forms submit via `api()` (`main.js:175`) to JSON endpoints, and show toasts via `u.toast`, `u.redirect`, and `u.reload`.
  - Oat CSS plus `style.css`.
  - Icons come from `icons.txt` → the committed sprite (regenerated on the Mac).
- **Analytics:** `cmd/campaign_analytics.go` `viewAnalytics`, the `analytics-date-range` partial, `views/analytics.js`, and `charts.js` `lineChart`. The SQL buckets with `DATE_TRUNC($interval, created_at)` over `id = ANY($1) AND created_at BETWEEN`.
- **i18n:** templates use `.L.T "key"` with keys in `i18n/en.json`. JS-visible keys must also be listed in `static/admin/i18n.txt`.

### 1.10 From-address SMTP routing

`smtp[].from_addresses` holds full addresses or bare domains. `Emailer.New` builds `pools[addr]`, and `Push` matches the exact address first, then the domain, else picks from the default pool at random (`internal/messenger/email/email.go:113-142,247`). Servers with `exclude_from_default` are only reachable as a named messenger (`email-<name>`).

For the brand settings page, "which SMTP server each From address routes to" is computable by the same lookup over the settings (§3.2).

### 1.11 Media URLs in campaign bodies

They are stored as **absolute** URLs using `app.root_url` at insert time (§1.1).

---

## 2. Cross-brand leaks found in upstream behaviour

These go beyond what the spec lists. The fix is part of Feature 1 unless marked as a question.

1. Public export and wipe act on every brand: export returns every brand's data, and wipe deletes the shared record (question Q7).
2. The opt-in email's unsubscribe link and one-click header (dummy campaign) unsubscribe unconfirmed rows in every brand.
3. The opt-in email lists pending lists from every brand. Admin "send opt-in" does the same.
4. The opt-in confirm handler with no `l` parameter confirms every brand's unconfirmed lists.
5. The preferences page edits the shared name and unsubscribes other brands' lists.
6. The public subscribe response (`has_optin` and the message) reveals subscriber state. In brand scope, it will be computed from list properties only.
7. Admin create returns 409 for an email that exists in another brand. In brand view, this becomes "add the existing record to the brand's lists, don't touch name or attribs", and the response is identical.
8. The importer log and status are global, and the logs contain emails. Blocklist-mode import needs no list and blocklists globally.
9. SQL query search can reference other brands' rows.
10. Subscriber activity, charts, and the admin export show every brand's campaign views and clicks.
11. The campaign view page, pixel, and link redirect accept any campaign UUID on any host.
12. The archive and RSS cover every brand, and slugs are globally unique.
13. The dashboard materialised views are global.
14. The media library is shared, so uploads by one brand are visible to the others in the admin (question Q9).

---

## 3. Proposed design

### 3.1 "Subscriber in brand": one place

A SQL view, `brand_subscriptions`:

```sql
CREATE VIEW brand_subscriptions AS
  SELECT sl.subscriber_id, l.brand_id, sl.list_id, sl.status, sl.created_at, sl.updated_at
  FROM subscriber_lists sl JOIN lists l ON l.id = sl.list_id;
```

- The Go helper `brands.SubscriberInBrand(ctx, subID, brandID)` and every fork SQL query read membership only through this view.
- A later move to brand-scoped subscriber records changes the view and the helper, not the callers.
- The `subscribers` table is not changed.

### 3.2 Brands, brand resolution, and hosts

- **Brand cache.** `internal/brands` holds an in-memory cache keyed by normalised host, refreshed on change. It is the source of the request brand.
- **Host middleware.** A middleware registered with `e.Pre` (§6):
  - Strips the port and lowercases the `Host`.
  - **Brand host:** sets `c.Set("brand", b)`, and returns 404 for `/admin*`, `/api/*` (except `/api/public/*`), and `/auth/*`.
  - **Admin host** (`app.admin_url`): no request brand. Admin and API are served. Public pages return 404, except static assets.
  - **Any other host:** 404, except `/health` (Q4).
- **Admin URL setting.** `app.admin_url` is a new settings row. The following move from `root_url` to `admin_url`:
  - the OIDC redirect URL,
  - the password-reset link,
  - system-notification links (`campaign-status`, `import-status`),
  - the `Secure` cookie flag,
  - `config.root_url` in admin JS. That last one becomes the **selected brand's** root URL, so the "embeddable form" snippet points at the brand host.
- **Brand settings page.** Shows each From address's routed SMTP server, computed with the same exact-address-then-domain rule as `getPool`. The lookup is extracted as a pure function in the fork package, with a test asserting parity with `email.go`.

### 3.3 Per-message URLs: minimal manager edit

The manager gains an optional resolver:

```go
type URLResolver interface {
    // URLs for a campaign's brand; ok=false → fall back to cfg (upstream behaviour).
    CampaignURLs(c *models.Campaign) (URLSet, bool)
}
```

`URLSet` holds the same format strings as `manager.Config` plus `RootURL`, `ArchiveURL`, and `MediaPrefix`.

**Upstream edits:**
- `TemplateFuncs(c)`: closures read from `m.urls(c)` instead of `m.cfg`.
- `NewCampaignMessage`: `unsubURL` comes from `m.urls(c)`. That one change covers the body links and the `List-Unsubscribe` header.
- `trackLink`: takes the format string as an argument.
- `newPipe` and `sendTestMessage`: call `resolver.PrepareCampaign(c)` before compiling. This rewrites `src`/`href` values that start with the default media prefix (`{default root_url}{upload_uri}` or the S3 relative public URL) to the brand's root, in `Body`, `TemplateBody`, and `AltBody`.

**Resolving the brand:**
- A campaign's brand comes from `campaign_brands` (§4), which survives list deletion.
- `TemplateFuncs(nil)` (template preview) falls back to the default config.
- Preview in the admin uses the selected brand.

**Outside the manager:**
- **Opt-in email** (`makeOptinNotifyHook`) takes the brand of the lists. It uses the brand's URLs, its first From address, and its name and logo, and lists only that brand's lists.
- **Public templates:** `pubTplRenderer.Render` overrides `SiteName`, `RootURL`, `LogoURL`, and `FaviconURL` from the request brand (a three-line edit).
- **Archive and RSS:** use the brand root and are filtered to the brand's campaigns.

### 3.4 Admin brand scoping

**Selected brand.** Stored in an `lm_brand` cookie on the admin host, validated on every request against the user's allowed brands. API clients pass `brand_id` as a query parameter or an `X-Listmonk-Brand` header. With no brand, the request means "All brands".

**Central choke point.** This is a small upstream edit to `internal/auth/models.go`:
- Add `BrandListIDs []int` to `auth.User`. `nil` means no brand scope; empty means the brand has no lists.
- When it is set:
  - `HasListPerm`, `hasListPerm`, `GetPermittedLists`, `FilterListsByPerm`, and `GetPermittedListIDs` intersect with it.
  - `HasPerm` returns false for the list-bypassing `*_all` permissions (`lists:*_all`, `subscribers:get_all`, `campaigns:*_all`) so they can't bypass the brand. The super-admin short-circuit is applied after the intersection.
- A fork middleware sets the field after `auth.Middleware`.

**Result.** Every upstream handler that already filters by permitted lists becomes brand-scoped **without editing the handler**: lists, campaigns, subscribers query/export, analytics, list pickers, the importer's list choice, and campaign list validation.

**Not covered by the choke point** (each needs an explicit fork change):

| Area | Change |
|---|---|
| Templates | `get-templates` filter on `brand_id IS NULL OR brand_id = $brand`. Creating a template in a brand view sets `brand_id`. |
| Delete / blocklist subscriber (by id and by query) | In brand view, the route dispatches to fork handlers with the spec's semantics: delete = remove the brand's subscriptions, tags, enrollments, and events, and delete the record if no subscriptions remain; blocklist = unsubscribe from the brand's lists. Global versions are only available in All-brands view, with an affected-brands warning. Implemented as a small `brandDispatch(upstream, fork)` wrapper in `handlers.go`. |
| Subscriber create / update | In brand view: no 409 for an existing email. The subscriptions are added, and name and attribs are left untouched if the subscriber belongs to another brand. |
| Subscriber page | Activity, charts, export, and bounces are filtered to the brand's campaigns. Lists of other brands are hidden (today they are only masked as "*Unknown"). |
| SQL query search | For brand-scoped requests, the table allowlist is reduced to `subscribers` and `subscriber_lists` (the latter already joined to brand lists). Optionally, brand-filtered views come later. |
| Importer | Record the brand on the session. Status and logs are only visible to the same brand and to All-brands admins. Require lists in blocklist mode, and make it brand-unsubscribe instead of global blocklist. Respect the "never overwrite other brands' subscribers" rule in `upsert-subscriber` (`$7 AND NOT EXISTS (other-brand row)`), and log those subscribers as "existing, not overwritten". |
| Dashboard | Brand-view counts come from fork queries; the global materialised views are kept for All-brands view. |
| Campaign create / update | All lists must be in one brand, which must equal the selected brand. `from_email` must be in `brand.from_addresses` (templated From values are rejected in brand view). Writes `campaign_brands`. |
| Create list | Requires a selected brand and sets `lists.brand_id`. `create-list` gets a brand parameter (needed anyway, because the column is NOT NULL). |
| Bounces page | Filtered by campaign brand. Bounce *actions* remain global (accepted limitation). |

**Brand-restricted users.** A fork table `user_brands(user_id, brand_id)`. No rows means all brands.
- A restricted user's effective list permissions are their list role ∩ their brands' lists, applied through the same `BrandListIDs` choke point.
- Restricted users always have a brand selected and never see All-brands.
- The API-user cache is refreshed when `user_brands` changes.
- Brand management uses the existing `settings:get` and `settings:manage` permissions (decided in Phase 1), so `permissions.json` is unchanged for now.

### 3.5 Public flows on brand hosts

I recommend **fork handlers** for these (`cmd/fork_public.go`), reusing upstream `core` functions and templates, rather than patching the upstream handlers in many places. The semantics differ too much for minimal edits, and a route swap in `handlers.go` keeps the rebase diff small. The handlers:
- Subscription form and JSON API
- Opt-in page and confirm
- Unsubscribe and one-click
- Preferences
- Export and wipe
- Archive
- Campaign view
- `GetPublicLists`

Brand-specific behaviour:
- Lists accepted: only the request brand's lists that are public and active. Unknown or foreign UUIDs are rejected uniformly, with the same error as "no lists".
- `has_optin` and the message are derived from the lists' opt-in type only. The response is byte-identical for new and existing emails.
- An existing email gets the subscriptions added. Name and attribs are never touched.
- "Unsubscribe from all": unsubscribes every list in the brand and never sets the global blocklist. The dummy-campaign (opt-in email) unsubscribe is limited to the brand's unconfirmed rows.
- Preferences: shows only the brand's lists. Name editing: see Q7.
- The campaign view, pixel, and link redirect return 404 when the campaign's brand is not the host brand. They stay upstream handlers with a brand guard in front, so there is no handler edit.
- Opt-in confirm with no `l` confirms only the brand's lists.

### 3.6 Sequences and backing campaigns

- Add `'sequence'` to the `campaign_type` enum (`ALTER TYPE ... ADD VALUE`, which must run outside the transaction that uses it).
- A backing campaign is created with `status='draft'`, its `campaign_lists` set to the sequence's list, and `campaign_brands` set. Upstream edits:
  - `next-campaigns` gets `AND type != 'sequence'` (a one-line guard).
  - The campaign status API refuses to change the status of `sequence` campaigns.
  - The Campaigns index defaults to `type != sequence`, using the existing `$5` filter plus a "show sequence steps" toggle.
  - The campaign editor shows a back-link when `type='sequence'`.
- **Sender path:** load and compile the backing campaign once (cached on `id, updated_at`), then `NewCampaignMessage` → `PushCampaignMessage`. It needs two small manager edits:
  1. `CampaignMessage.OnDone func(error)`, an exported optional callback. The worker calls it when `pipe == nil`, so the sender can mark the send `sent` or `failed`.
  2. A mutex-guarded `m.WaitSlidingWindow()`, extracted from `pipe.NextSubscribers` and called by both the pipe and the sequence sender. This makes the sliding-window limit truly combined. The per-second `MessageRate` is already shared through `campMsgQ`.
- `campaigns.sent` is incremented by the sender in batches (`UPDATE campaigns SET sent = sent + n`), and `to_send` is kept equal to `sent`, so upstream analytics stay correct.
- Retries are **pending Q1**.

### 3.7 Events and the collector

- **Views and clicks:**
  - Cursors in `fork_cursors(name, last_id)`. Each pass reads `id > cursor AND created_at < now() - 30s` (a safety lag for in-flight inserts).
  - Brand comes from `campaign_brands`; step and sequence from `sequence_steps.campaign_id`.
  - Rows with a NULL subscriber are skipped.
  - Inserts into `subscriber_events` use `ON CONFLICT (source_key) DO NOTHING`, with `source_key` like `lc:<id>` or `cv:<id>`, so a re-scan is harmless.
- **`subscriber_lists`:** a cursor is not possible (§1.4). I recommend an **AFTER INSERT / UPDATE OF status / DELETE trigger** writing to a fork outbox table `fork_subscription_changes`. The collector consumes it as a queue (`DELETE … RETURNING` in id order with `SKIP LOCKED`), so rows committed late by long import transactions are never missed. This:
  - captures every path (public, admin, import, bounces, cascades),
  - needs no upstream Go edits,
  - gives a **reliable confirmed-at** (the time of the transition to `confirmed`), which `on_confirm` needs.

  It deviates from "use cursors for `subscriber_lists`" and adds a trigger on an upstream table. See Q3.
- **`subscriber_events` written by fork code:** these are read by the rule engine with a cursor. To avoid the commit-order gap, add `xid xid8 DEFAULT pg_current_xact_id()`. The engine only consumes rows whose `xid < pg_snapshot_xmin(pg_current_snapshot())`, the standard gap-free outbox technique (PG 13+; the sandbox has 17, and upstream's minimum must be confirmed).
- **Warning:** when `privacy.individual_tracking` is off, Automations shows a warning, and behavioural conditions (`clicked`, `opened`) are flagged in the builder.

### 3.8 Conditions

`internal/conditions` is a pure package:
- JSON → AST → validation (types, operators, and brand ownership through an injected lookup interface) → SQL compiler.
- The compiler produces a parameterised `WHERE` fragment over `subscribers s`, scoped by `$brand`. It works for "does subscriber X match" and for "which subscribers match", with no string interpolation of values.
- `attribute` keys are passed as parameters (`s.attribs #>> $n`). Operators are a closed set.
- Every node type gets table-driven tests for compile output. DB integration tests run the compiled SQL against fixtures, including cross-brand isolation cases.
- Rules, entry, exit, and send conditions, goals, and search quick-filters all use the same package. The condition builder UI is one partial plus one JS module.

### 3.9 Worker

`internal/automation` is started from `main.go` when enabled (settings `automation.enabled`, `automation.interval` default `30s`, `automation.batch_size`, `automation.max_rule_actions_per_hour`). Each tick:
1. **Collect:** views, clicks, subscription changes.
2. **Rules:** consume `subscriber_events`.
3. **Enrol.**
4. **Send.**

A Postgres advisory lock per pass makes multiple instances safe. The sender also uses `SKIP LOCKED`.

Supporting details:
- On startup, `queued` sends older than 10 minutes are marked `failed`.
- Send-window maths is a pure function using `time.LoadLocation`. DST is tested; `time/tzdata` is embedded so containers without zoneinfo work.
- Pausing records `sequences.paused_at`, so "shift by pause duration" on resume is computable.

### 3.10 Reporting

- Per-step stats come from upstream `campaign_views` and `link_clicks` on each step's backing campaign, plus `sequence_sends`. Unique counts need individual tracking.
- Conversions are attributed to `last_position_sent` at `converted_at`.
- Charts reuse the `analytics-date-range` partial and `charts.js`.

---

## 4. Schema (fork migrations)

These are new tables unless marked otherwise.

```sql
brands (id serial PK, uuid uuid UNIQUE, name text, slug text UNIQUE,
        root_url text UNIQUE NOT NULL, logo_url text, favicon_url text, site_url text,
        from_addresses text[] NOT NULL DEFAULT '{}',
        default_template_id int NULL REFERENCES templates ON DELETE SET NULL,
        footer text NOT NULL DEFAULT '', created_at, updated_at)

ALTER TABLE lists     ADD brand_id int REFERENCES brands ON DELETE RESTRICT;  -- backfilled, then SET NOT NULL
ALTER TABLE templates ADD brand_id int NULL REFERENCES brands ON DELETE CASCADE;
ALTER TYPE campaign_type ADD VALUE 'sequence';
-- settings rows: app.admin_url, automation.*

campaign_brands (campaign_id int PK REFERENCES campaigns ON DELETE CASCADE, brand_id int NOT NULL REFERENCES brands)
user_brands     (user_id int REFERENCES users ON DELETE CASCADE, brand_id int REFERENCES brands ON DELETE CASCADE, PK(user_id, brand_id))
VIEW brand_subscriptions  (§3.1)

tags (id serial PK, brand_id int NOT NULL REFERENCES brands ON DELETE CASCADE, name, slug, color, description,
      public_assignable bool NOT NULL DEFAULT false, created_at, UNIQUE(brand_id, slug))
subscriber_tags (subscriber_id → subscribers ON DELETE CASCADE, tag_id → tags ON DELETE CASCADE,
                 source enum(manual|import|api|form|rule|link|sequence), source_ref text NULL, created_at,
                 PK(subscriber_id, tag_id))   + index (tag_id)

sequences, sequence_steps, sequence_enrollments, sequence_sends   -- exactly as the spec, plus:
   sequences.paused_at timestamptz NULL
   sequence_steps.campaign_id → campaigns ON DELETE RESTRICT (steps with sends are archived, never deleted)
   sequence_sends.error_code text, next_attempt_at timestamptz NULL (only if Q1 = retries)
   all subscriber FKs ON DELETE CASCADE

subscriber_events (id bigserial PK, brand_id NOT NULL, subscriber_id → subscribers ON DELETE CASCADE,
                   type enum(...12 types), ref jsonb, source_key text UNIQUE NULL,
                   xid xid8 NOT NULL DEFAULT pg_current_xact_id(), created_at)
   index (brand_id, subscriber_id, created_at)

rules     (as spec; trigger = {event_type, filter jsonb})
rule_runs (rule_id → rules CASCADE, event_id → subscriber_events CASCADE, subscriber_id, status, error, created_at,
           UNIQUE(rule_id, event_id))   + index (subscriber_id, created_at) for the hourly cap

fork_cursors (name text PK, last_id bigint NOT NULL, updated_at)
fork_subscription_changes (id bigserial PK, subscriber_id, list_id, old_status, new_status, op char(1), changed_at)  -- if Q3 approved
+ trigger fork_subscriber_lists_changes ON subscriber_lists
```

**Upstream GC interaction.** The orphan-subscriber GC deletes subscribers with no `subscriber_lists` row. That is consistent with the model, because brand membership *is* `subscriber_lists`. The analytics GC deleting old views and clicks doesn't affect the collector, which only reads forward.

**Migration mechanism.** A separate fork track:
- `internal/forkmigrations` holds an ordered list `f0001`, `f0002`, …, each an idempotent Go function, recorded in `settings.key='fork.migrations'`.
- Called once from `main.go` after upstream install and upgrade (both `--install` and `--upgrade`, and on boot for non-final builds), and checked in `checkUpgrade`.
- Fresh installs run `schema.sql` then all fork migrations, so there is one code path.
- Upstream adds future migrations to its own list. Collisions are limited to the tables we alter (`lists`, `templates`, `campaign_type`), which is checked at each rebase.

**Default brand migration:**
- Create the default brand from `app.root_url`, `app.site_name`, `app.logo_url`, `app.favicon_url`, and `app.from_email[]`.
- Assign every list to it, then `SET NOT NULL`.
- Templates stay shared (NULL).
- Fill `campaign_brands` for existing campaigns from their lists. Campaigns whose lists were all deleted get the default brand.
- Set `app.admin_url` (Q4).

---

## 5. File layout

```
internal/forkmigrations/        f0001_brands.go, f0002_tags_events.go, f0003_sequences.go, f0004_rules.go, run.go
internal/brands/                model, cache (host → brand), SubscriberInBrand, URL set, media rewrite, SMTP route preview
internal/tags/                  CRUD, apply/remove (+ event write), merge
internal/conditions/            AST, validate, compile-to-SQL   (pure, heavily tested)
internal/automation/            collector.go, rules.go, enroller.go, sender.go, window.go (pure), worker.go
internal/forkdb/                embedded fork SQL (go:embed queries/*.sql, goyesql) and a ForkQueries struct
cmd/fork_*.go                   handlers: brands, tags, sequences, rules, funnel, reports, fork_public.go, fork_middleware.go
static/admin/views/             brands.html, brand.html, tags.html, sequences.html, sequence.html, sequence-report.html,
                                rules.html, rule.html, funnel-map.html, funnel-report.html
static/admin/partials/          brand-switcher.html, condition-builder.html, subscriber-automation.html
static/admin/assets/js/views/   brands.js, tags.js, sequences.js, sequence.js, rules.js, funnel.js, condition-builder.js
i18n/en.json, static/admin/i18n.txt   new keys (fork.* prefix)
tests/specs/                    brands.spec.js, tags.spec.js, sequences.spec.js, rules.spec.js (Playwright; run on the Mac)
FORK_CHANGES.md, docs/fork-progress.md
```

- Fork SQL stays out of `queries/` and `models.Queries`. It is embedded with `go:embed`, so neither stuffbin nor the Makefile needs changes.
- `cmd/` must stay `package main`, so fork handlers live there as new `fork_*.go` files.
- The funnel map is server-rendered SVG with a simple layered layout computed in Go, so no new JS dependency is needed.

**Tests:**
- Pure packages get plain unit tests.
- DB tests use a `listmonk_test` database on the local Postgres and are skipped unless `LISTMONK_TEST_DSN` is set, so `make test` stays green elsewhere.
- I'll run them here with the variable set.

---

## 6. Upstream edits (logged in `FORK_CHANGES.md`)

| File | Edit |
|---|---|
| `cmd/main.go` | Run fork migrations after install and upgrade. Start the automation worker. |
| `cmd/upgrade.go` | `checkUpgrade` also checks pending fork migrations. |
| `cmd/init.go` | Register host middleware. Pass the URL resolver to the manager. `admin_url` for OIDC and admin JS config. Notification `RootURL` becomes the admin URL. |
| `cmd/handlers.go` | Route swaps to fork public handlers. `brandDispatch` on subscriber delete, blocklist, create, and update. Fork route registration call. |
| `cmd/public.go` | `pubTplRenderer.Render` takes per-request brand branding. |
| `cmd/subscribers.go` | `makeOptinNotifyHook` takes a brand (lists, URLs, From). |
| `cmd/campaigns.go` | Single-brand list and From validation. Write `campaign_brands`. Block status changes for `sequence`. Default type filter. |
| `cmd/lists.go`, `queries/lists.sql` | `create-list` and `update-list` take `brand_id`. |
| `cmd/templates.go`, `queries/templates.sql` | Brand filter and `brand_id` on create. |
| `cmd/import.go`, `internal/subimporter/importer.go`, `queries/subscribers.sql` (`upsert-subscriber`) | Brand session, the no-overwrite-of-other-brands rule, the `tags` column, brand-unsubscribe blocklist mode. |
| `cmd/auth.go` | Reset link, OIDC logout, and the `Secure` flag use `admin_url`. |
| `internal/auth/models.go` | `BrandListIDs` intersection in the five permission methods plus `HasPerm`. |
| `internal/core/subscribers.go` | Brand-scoped allowlist for SQL query tables. |
| `internal/manager/manager.go`, `message.go`, `pipe.go` | URL resolver and `PrepareCampaign` hook, the `OnDone` callback, the shared sliding-window gate. |
| `queries/campaigns.sql` | `next-campaigns`: `AND type != 'sequence'`. |
| `static/admin/views/base.html`, `partials/sidebar.html`, list, campaign and template forms | Brand switcher, the Automations section, the brand field, From and list restriction. |
| `permissions.json` | `brands:manage`, `tags:*`, `automations:*`. |

---

## 7. Work order

Each phase ends with `make test` green, a review, an entry in `docs/fork-progress.md`, and an update to `FORK_CHANGES.md`.

1. **Foundation:**
   - Fork migration track.
   - `brands`, `lists.brand_id`, and the default-brand migration.
   - *Adjusted during Phase 1:* `campaign_brands` moves to Phase 2 (its first user is the URL resolver). `templates.brand_id`, `user_brands`, and the `brand_subscriptions` view move to Phase 3, where they are first used.
   - `internal/brands` and the Brands API plus Settings → Brands UI (with the DNS checklist and SMTP route preview).
2. **Hosts and URLs:**
   - Host middleware and `app.admin_url`.
   - Manager URL resolver and media rewrite.
   - Per-brand public branding, opt-in email, notification and OIDC URLs.
   - *Adjusted during Phase 2:* `campaign_brands` and the single-brand list check on campaigns land here (the resolver needs a campaign's brand). Single-host mode serves the admin on every non-brand host, not only the root URL host. The "admin URL not set" notice is on the Brands page instead of a global banner.
3. **Admin scoping:**
   - Brand switcher and `BrandListIDs` choke point.
   - List, campaign, and template brand rules; campaign From and list validation.
   - Subscriber brand semantics (delete, blocklist, create, page filtering); `brand_id` in the API.
   - Dashboard, SQL-query restriction, importer scoping.
   - Brand-restricted users.
   - "Move list to brand" (admin plus CLI, with a dry-run report).
4. **Public flows on brand hosts:** the fork public handlers (§3.5) and guards on view, pixel, link, and archive.
5. **Tags:** tables, `subscriber_events` (tag events only for now), API, subscriber page chips, bulk action, search filter, import column, public form hidden field, Tags page (rename, merge, delete).
6. **Conditions:** evaluator and compiler with an exhaustive test suite, and the condition-builder partial.
7. **Event collector:** cursors, subscription outbox, and the individual-tracking warning.
8. **Sequences: data and UI.** Backing campaigns, sequences index and builder, activation validation, step editing via the upstream editor.
9. **Worker:** enroller, sender, and manager hooks; send windows and DST; lifecycle (pause and resume, enroll existing, archive step, unsubscribe stop).
10. **Rules:** engine, loop protection (per-subscriber runs, hourly cap, cycle detection on save), link actions, Rules UI, "test against a subscriber".
11. **Reporting:** sequence report, subscriber automation panel, funnel report, funnel map.

---

## 8. Open questions (need answers before Phase 1 or the named phase)

- **Q1. Retries on sequence sends** (Phase 9):
  - The spec asks for 3 attempts with backoff (5m, 30m, 2h). Your global rule forbids retrying billable third-party calls, and SMTP through an ESP is usually metered.
  - Upstream SMTP also retries inside smtppool (`smtp[].max_msg_retries`, default 2). It applies to broadcasts and isn't code I'd touch.
  - Options: (a) follow the spec; (b) one attempt, then mark `failed` with the error. I'd also suggest setting `max_msg_retries` to 0 on metered servers yourself.
  - Which should apply to sequence sends?
- **Q2. Alert channel:** listmonk has no Slack integration. The existing channel is admin notification emails (`app.notify_emails`, `notifs.NotifySystem`). Should those be used for 401/403/429/billing and high-failure-rate alerts from the worker?
- **Q3. `subscriber_lists` trigger and outbox** (§3.7): this replaces the cursor for subscription events and gives a reliable confirmed-at time. It adds a trigger on an upstream table (no column changes), with a small write cost per subscription change during big imports. Approve, or do you prefer the spec's cursor approach with its known gaps?
- **Q4. Admin host:**
  - `/admin` on brand hosts must 404, so `app.admin_url` must differ from every brand `root_url`. After migration the default brand takes the current `root_url`.
  - Options: (a) a new admin hostname (admin bookmarks and the OIDC redirect URI change, which is a change to a public URL); (b) a temporary "single-host mode" when `admin_url` is empty, where the default brand host also serves the admin, with a banner until it's configured. I recommend (b).
  - Should `/health` answer on every host?
  - Is listmonk behind a reverse proxy that preserves `Host`? I don't plan to trust `X-Forwarded-Host`.
- **Q5. Public handlers** (§3.5): fork replacements, with route swaps in `handlers.go` (recommended), or patch the upstream handlers in place?
- **Q6. Templates in All-brands view:** allow creating shared templates there (`brand_id NULL`) as the one exception to "creating requires a brand"?
- **Q7. Public privacy actions on brand hosts** (the spec doesn't cover them):
  - Proposal: **export** returns the shared profile plus only this brand's subscriptions and activity. **Wipe** removes the brand's subscriptions, tags, enrollments, and events, and deletes the record only if nothing remains.
  - The **preferences page name field** edits the shared name. Should it be hidden on brand hosts, or kept?
- **Q8. Sliding window:** OK to make the small manager change in §3.6 so the sliding-window limit really covers broadcasts and sequences combined?
- **Q9. Media library:** leave it shared across brands (no `media.brand_id`)? Brand-restricted users would see other brands' uploads.
- **Q10. Archive slugs:** they stay globally unique, so two brands can't use the same slug. Is that acceptable?
- **Q11. Spec gaps:** the funnel report's description is cut off, and "Future work" is referenced but missing. Is there more spec to add?
- **Q12. Upstream Postgres minimum:** the `xid8` outbox technique (§3.7) needs PG 13+. Is the production Postgres 13 or newer?

### Owner decisions (2026-11-11)

- **Q1.** Sequence sends retry: 3 attempts with backoff of 5m, 30m and 2h, then `failed`. The owner explicitly approved this exception to the "no retries on metered calls" rule.
- **Q2.** Alerts go out as admin notification emails (`app.notify_emails`) plus a persistent admin banner that stays until dismissed. The banner covers the case where SMTP itself is failing. Alerts fire only for: auth rejected (530/535, or 401/403), throttling or quota (421/450/452 with rate-limit text), billing or account suspension, and a high failure rate in one run (more than 20% of at least 50 sends). Ordinary per-recipient failures are only marked on the send.
- **Q3.** Approved. A trigger plus outbox on `subscriber_lists` replaces patching each upstream status-changing query.
- **Q4.** Single-host mode until `app.admin_url` is set. `/health` answers on every host. `X-Forwarded-Host` is not trusted; the proxy must preserve `Host`.
- **Q5.** Approved: fork public handlers plus route swaps.
- **Q6/Q7.** The name stays editable on the preferences page, because the name is still used to personalise emails in every brand. Edits apply across brands (an accepted limitation). Export and wipe are brand-scoped as proposed.
- **Q11.** The spec is complete. The funnel report shows counts and stage-to-stage conversion.
- **Q12.** Production runs Postgres 13 or newer, so the `xid8` cursor is fine.
- **Q8, Q9, Q10, Q6 (shared templates in All brands):** the owner deferred to the recommendations: the shared sliding-window gate, a shared media library, globally unique archive slugs, and shared templates created in All-brands view.
