# Fork progress

## Phase 0: Investigate and plan (2026-11-10)
- Investigation only, no code changes. Findings, proposed schema, file layout, upstream-edit list, work order, and open questions are in `docs/fork-plan.md`.
- Status: waiting for owner approval and answers to the open questions (§8).

## Phase 1: Foundation (2026-11-11)

Done:
- **Fork migration track** (`internal/forkmigrations`): ordered IDs recorded in `settings.fork.migrations`, one transaction per migration, an advisory lock against concurrent boots, and runs after upstream's migrations. A fresh install resets the fork tables first. Pending fork migrations block boot on final builds, like upstream's.
- **`f0001`:** creates the `brands` table, then a default brand from `app.site_name`, `root_url`, `logo_url`, `favicon_url` and `from_email`. All existing lists are assigned to it, and `lists.brand_id` becomes NOT NULL.
- **`internal/brands`:** model, validation, store, and the SMTP routing preview.
  - Validation: host canonicalisation (lowercase, no trailing dot, ASCII/punycode only, a DNS name or IP), unique host, http(s) URLs without credentials, From addresses must parse and contain no template expressions.
  - The SMTP routing preview mirrors the e-mail messenger's From routing.
- **Brands API** (`/api/brands`, `settings:get` and `settings:manage`) and the **Settings → Brands** pages: index, create/edit form, DNS panel (CNAME, or A/AAAA when the server is addressed by IP), and the SMTP routing panel.
- **List creation** requires a brand. An omitted `brand_id` is accepted only while exactly one brand exists, until the Phase 3 brand switcher.
- **Fork strings** live in `i18n/fork/en.json`, loaded on top of upstream's language files.

Decisions made in this phase:
- Brand management reuses the `settings:*` permissions.
- A brand's slug can't change after creation, because brand-specific subscriber attributes are keyed by it.
- A brand can't be deleted while it has lists, or if it is the last brand.
- `campaign_brands` moves to Phase 2. `templates.brand_id`, `user_brands` and `brand_subscriptions` move to Phase 3.

Tests:
- Unit tests for validation and SMTP routing.
- DB tests for the store and migrations against throwaway databases. They need `LISTMONK_TEST_DSN`, are skipped without it, and fail under `CI` without it.
- Playwright: `tests/specs/brands.spec.js`, to be run on the Mac.

Known gaps carried forward:
- **Phase 2:** reject a brand host that equals the admin host; footer rendering (escaped plain text).
- **Phase 3:** brand-restricted users can't yet be limited when creating lists by `brand_id`.

## Phase 2: Hosts and URLs (2026-11-11)

Done:
- **`f0002`:** `campaign_brands` pins every campaign to one brand (backfilled from its lists; campaigns whose lists are all gone take the default brand), and adds the `app.admin_url` setting. A brand with campaigns can't be deleted.
- **Host routing** (`brands.Middleware`, registered with `e.Pre`):
  - Brand hosts serve public pages (subscription form, opt-in, unsubscribe, archive, tracking, `/api/public/*`). `/admin`, `/api` and `/auth` return 404 there.
  - The admin host serves the admin, API and login. Public pages return 404 there, and `/` redirects to `/admin`.
  - Unknown hosts only answer `/health`.
  - Static assets, uploads and `/webhooks/*` are served on brand and admin hosts alike.
- **Admin URL** (`app.admin_url`, Settings → General). Until it's set (single-host mode), the admin is served on the root URL host and on every host that isn't a brand host, so an upgrade can't lock anyone out; the Brands page shows a notice. Once set, its host can't be a brand's host (checked both ways). Password-reset links, OIDC redirect and logout, the PKCE cookie's `Secure` flag, admin notification links, and the admin asset path use it.
- **E-mail URLs per brand.** The campaign manager asks a resolver for each campaign's URLs: tracking links, view pixel, unsubscribe, manage, opt-in, view in browser, archive, `RootURL`, and the `List-Unsubscribe` header all use the brand's root URL. Media uploads (stored as absolute URLs on the install's root) are rewritten to the brand host in rendered bodies and in tracked links.
- **Brand template functions** for campaign templates: `BrandName`, `BrandLogoURL`, `BrandSiteURL`, `BrandFooter` (escaped as plain text).
- **Opt-in e-mails per brand.** One e-mail per brand, listing only that brand's lists, from the brand's first From address, with its logo (or none) and its URLs.
- **Public pages** on a brand host show the brand's name, logo, favicon and root URL.
- **Campaigns** must have all their lists in one brand (API, 400 otherwise).

Decisions made in this phase:
- Single-host mode serves the admin on any non-brand host (lockout-safe), rather than 404ing unknown hosts before an admin URL exists.
- `/webhooks/*` stays reachable on brand hosts, so bounce webhook URLs configured at the old root URL keep working.
- The "admin URL not set" notice is on the Brands page rather than a global banner, to avoid editing the admin layout.
- Host routing and opt-in grouping live in `internal/brands`, because package `cmd` can't run tests (its `init()` loads config and exits).

Tests:
- Unit: host policy and request-host parsing, URL rebasing (including `%` in root paths and media outside the root), list grouping, and the manager's render path with a fake resolver (all brand URLs, media rewrite, escaped footer, fallback without a brand or resolver).
- DB: `f0002` backfill and `PinCampaigns`, campaign brand lookup and pinning, cache and resolver, the middleware through echo in both host modes.
- Playwright (`tests/specs/brands.spec.js`, run on the Mac): single-host notice, admin URL field, mixed-brand campaign rejected, two opt-in e-mails for a subscriber added to two brands' lists.
- Manual in the sandbox: upgrade from Phase 1, fresh install and reinstall, host matrix in both modes, campaign preview URLs, opt-in mail captured by an SMTP sink, admin URL validation.

Review findings fixed:
- **Fail closed** (Go and security reviews): a campaign whose brand can't be resolved (DB error with nothing cached, or a brand missing from the cache) no longer falls back to the install's URLs; the message fails. A cached brand is kept through a DB outage. Opt-in e-mails for a brand that isn't loaded aren't sent.
- Malformed Host headers (`a.com..`, `a.com:1:1`) match no host, so they don't get the admin in single-host mode.
- The authenticated `/webhooks/bounce` is admin-host only; provider webhooks (`/webhooks/service/*`) stay on brand hosts.
- Brand names reject control characters (they can reach subject headers via `BrandName`).
- Brand cache reloads are serialised; brand URL sets are memoised; the campaign cache is bounded.
- The `/` redirect on the admin host keeps the root path.
- Playwright: the admin URL test waits for the form to load; quoted-printable decoding is complete.

Not changed (accepted or later):
- Single-host mode: a host that stops being a brand host (brand deleted or moved) serves the admin until `app.admin_url` is set. The Brands page notice says to set it.
- Install-wide public custom CSS/JS, the "Powered by listmonk" footer, and the upstream landing page show on brand hosts (Phase 4).
- Uploads are reachable on every brand host (shared media library, Q9).
- Once `app.admin_url` is set, links in already-sent e-mails that use an old root host which isn't a brand host return 404.
- `BrandName`/`BrandFooter` are read when a campaign is compiled, so a brand edit reaches a running campaign on its next compile (resume or restart).
- No test drives the stale-cache path after the 1-minute TTL (the TTL isn't injectable); the fresh-cache path is tested.

Known gaps carried forward:
- **Phase 3:** the campaign From address isn't yet checked against the brand's addresses; the admin's embeddable-form snippet still uses the install root URL until the brand switcher exists.
- **Phase 4:** public handlers on a brand host still accept another brand's campaign, list and subscriber UUIDs; the archive and RSS aren't brand-filtered and their links still use the install root URL; the unsubscribe link in opt-in e-mails still acts on every brand.
- Playwright tests assume `LISTMONK_URL` uses the root URL's host (`localhost:9000` by default). With another host, public pages return 404 in single-host mode.

## Phase 3: Admin brand scoping (2026-11-11)

Done:
- **Brand switcher** in the admin header (`lm_brand` cookie); API clients use `X-Listmonk-Brand` or `?brand_id=`. No brand means "All brands".
- **Choke point:** the list-permission methods on `auth.User` intersect with the selected brand's lists, so every upstream list filter (lists, subscribers, campaigns, analytics, list pickers, campaign list validation) is brand-scoped. `campaigns:*_all` no longer bypasses the brand (`user.CampaignLists`).
- **Lists** are created in the selected brand; "All brands" with several brands asks for one on the form. **Campaigns** need all lists in the selected brand, a From address of the brand, and shared or own templates. The campaign form offers the brand's From addresses.
- **Templates** (`f0003`): created in a brand belong to it; created in "All brands" are shared. Other brands' templates are hidden and 404.
- **Subscribers in a brand view** (`brand_subscriptions` view, `f0004`, read through one helper): delete removes the brand's subscriptions and deletes the record only if no other brand has it; blocklist unsubscribes from the brand's lists (never the global blocklist); create with an existing e-mail adds subscriptions without touching name or attributes; name, e-mail, attributes and status of a subscriber shared with another brand can only be changed in "All brands". The subscriber page shows only the brand's lists, activity, charts, export and bounces. "All brands" deletes list the brands affected.
- **Dashboard** counts and charts per brand; **bounces** filtered in the query (and by ID); running-campaign stats per brand; **advanced (SQL) search** only in "All brands".
- **Templates and From addresses used with a campaign** (preview, test send, archive settings) must be the campaign brand's, in any view. Shared templates are read-only in a brand view. **Transactional API** in a brand view: the brand's or shared template, the brand's From (the install default becomes the brand's first address), and subscribers of the brand.
- **Importer:** never overwrites name/attributes of a subscriber in another brand (logged "existing, not overwritten"), in any view; blocklist mode in a brand view unsubscribes from the brand's lists; status and logs are only visible to the brand that started the import (and "All brands").
- **Brand-restricted users** (`f0005` `user_brands`, user edit page): they always work in one of their brands, never see "All brands", and can't use install-wide areas at all (users, roles, settings including brands, logs, events, maintenance, reload, the authenticated bounce webhook), whatever their role. A brand with restricted users can't be deleted.
- **Move list to brand** (list edit page, `POST /api/lists/:id/move`, `--move-list N --to-brand M`): dry-run plan first; blocked by campaigns that also use other lists, running campaigns, or unsent campaigns whose From address or template the target brand doesn't allow. Unsent campaigns move with the list; finished ones stay with the old brand and are detached from the moved list (name kept), so they show only in "All brands". The list and its campaigns are locked during the move.

Decisions made in this phase:
- Advanced (SQL) search is off in brand views. Upstream inlines the expression next to the list filter, so it can close its parenthesis and escape the brand, or call functions that read any table; a table check can't make that safe (the security review showed both, and that my first EXPLAIN probe even allowed stacked statements).
- Restricted users are refused install-wide changes whatever their role; otherwise `users:manage` would let them create an unrestricted user.
- `user_brands` → `brands` is `ON DELETE RESTRICT`: cascading would silently make a restricted user unrestricted.
- Upstream Playwright campaign tests used arbitrary senders; `resetDB` gained a `brandFrom` option instead of relaxing the From rule.

Tests:
- Unit: scoped permission methods (super admin, per-list, `*_all`, empty brand), `CampaignLists`, From matching, install-wide change detection, bounce query scoping against upstream's SQL file.
- DB: subscriber membership, remove/unsubscribe, brand activity, charts, export, activity delete; template brands; user brands; list move plan and execution; migrations `f0003`–`f0005`.
- Playwright (`tests/specs/brand-scope.spec.js`, Mac): switcher, list brand, campaign rules, templates, subscriber semantics, SQL restriction, restricted user, list move.
- Manual in the sandbox against the running server: every rule above via the API and the admin pages, importer runs, CLI move with and without `--yes`.

Review findings fixed:
- Security: the SQL search escape and stacked-statement probe (search now off in brand views); the shared-field guard bypassed with `"Name"`-style keys or a form body (now typed decoding, JSON only); bounce by ID, running stats, transactional API, campaign preview/test/archive templates and From not checked against the brand; restricted users could read settings, logs, events, users and maintenance exports; brand views could edit shared templates.
- Go: brand-view create on a globally blocklisted subscriber now adds unsubscribed rows and sends no opt-in; a template whose brand can't be set is deleted instead of becoming shared; the move locks campaigns and detaches finished ones; the user-brands Save waits for the current value.
- JS: "All brands" delete-by-query now warns too; the brand lookup failing doesn't block the confirmation; the move check uses `to_brand_id`.

Accepted, documented:
- Brand restrictions changed on another instance apply within 30 s (the brand cache reload); on the same instance at once.
- A brand-view blocklist import creates records for unknown addresses (unsubscribed from the brand's lists), as upstream's blocklist import creates blocklisted ones.
- Brand dashboard counts are computed live, not from materialised views; may be slow on large installs (cache later if needed).
- A second import while another brand's import runs says "already running".

Known gaps carried forward:
- Phase 4: public pages (brand host) still accept other brands' UUIDs; public self-export isn't brand-scoped. (Done in Phase 4.)
- Bounce actions (delete, blocklist from the bounces page) stay install-wide, as planned.
- The lists index in "All brands" doesn't show a brand column yet.

## Phase 4: Public pages on brand hosts (2026-11-12)

Done:
- **Landing page** (`/`): redirects to the brand's `site_url`. Without one (or one on the brand's own host) it shows upstream's home page if the host also serves the admin (single-host mode), else 404.
- **Lists and subscription form/API:** only the brand's public, active lists. Unknown and other brands' list UUIDs are dropped alike (no lists left → the usual "no lists" error). An existing e-mail gets the subscriptions added without its name or attributes being written; a blocklisted one is left as it is; `has_optin` and the message depend only on the lists, so the response is the same for new, existing and blocklisted addresses. An opt-in e-mail that fails after the subscriptions are saved is logged, not reported. The opt-in e-mail covers only the submitted lists (one-line change in `core.sendOptinConfirmation`).
- **Opt-in page/confirm:** shows and confirms only the brand's lists, with or without `l`.
- **Preferences and unsubscribe:** only the brand's lists are shown and changed. "Unsubscribe from all" unsubscribes every list in the brand and never sets the global blocklist. Unsubscribe via a campaign is limited to the campaign's lists in the brand; via the dummy campaign (opt-in e-mail link and its one-click header), to the brand's unconfirmed subscriptions. The name stays editable and shared (owner decision).
- **Export and wipe:** export holds the shared profile and only the brand's subscriptions, views and clicks, e-mailed from the brand's address with its logo. Wipe removes the subscriber from the brand and deletes the record only when no other brand has them.
- **Guards:** campaign view, link redirect, pixel, preferences and archive pages 404 for another brand's campaign (UUID or slug), and every subscriber URL 404s for a subscriber outside the brand, with the same page as an unknown UUID. The dummy campaign is accepted only on the preference/unsubscribe page and the pixel. No view or click is recorded for a subscriber outside the brand.
- **Archive** (page, `/archive/latest`, RSS, `/api/public/archive`): only the brand's campaigns, with links on the brand's root URL; the feed carries the brand's name and URL.

Decisions made in this phase:
- Small hooks in the upstream public handlers where only the lists differ (`GetPublicLists`, form page, preferences page, opt-in page, `processSubForm`), and fork handlers with route swaps where the behaviour differs (preference POST, export, wipe, archive listings, `/`). This keeps the upstream diff smaller than duplicating every handler.
- The subscriber check on view, link and pixel means "view in browser" stops working for someone wiped or removed from the brand; unsubscribed subscribers still belong to the brand, so it keeps working for them.
- `forms.spec.js` now expects "unsubscribe from all" to leave the subscriber `enabled`.

Tests:
- Unit: `SubscribableLists` (own, other brand, unknown, private, inactive); `core.sendOptinConfirmation` with and without list IDs.
- DB: campaign brand by UUID and slug (pinned, by list, none, missing); brand archive; brand-limited unconfirmed and campaign unsubscribes, including a campaign spanning two brands.
- Playwright (`tests/specs/brand-public.spec.js`, Mac): lists per host, landing redirect, subscription semantics and opt-in e-mails per brand, opt-in confirm, guards (including the dummy campaign and identical 404 pages), preferences and unsubscribe-all, the opt-in unsubscribe link, archive and RSS, wipe. It uses `127.0.0.1` with the same port as the second brand's host.
- Manual in the sandbox: every rule above via curl with `Host` headers for two brands, with mail checked in the SMTP sink.

Review findings fixed:
- Go: the dummy campaign passed the guard on link and view routes; an opt-in send failure answered 500 only for new or pending addresses (an existence signal); unsubscribing via a campaign whose lists span two brands reached the other brand's lists; a `site_url` on the brand's own host looped.
- Security: no subscriber check on view, link and pixel (other brands' subscribers rendered and their clicks recorded); the 404 page for another brand's subscriber differed from an unknown UUID's.
- Spec: the second host's URL when `LISTMONK_URL` has no port; the default brand's root URL read from the API; setup requests checked; exact opt-in mail count.

Accepted, documented:
- Timing may differ between new and existing addresses on the subscription form.
- Adding subscriptions for an existing address writes its own name and attributes back (as upstream), so a concurrent admin edit in that instant can be lost.
- A link UUID isn't tied to a campaign (upstream), so a known link UUID redirects through any of the brand's campaigns.
- Install-wide custom CSS/JS, uploads and the "Powered by listmonk" footer are served on every brand host (Q9; they don't expose other brands).
- A campaign with no brand at all (no pin, no lists) has no public pages.
- The `cmd` handlers have no Go tests (the package's `init()` loads config); they're covered by the Playwright spec and the sandbox checks.

Known gaps carried forward:
- Bounce actions stay install-wide; the lists index in "All brands" has no brand column (from Phase 3).

## Phase 5: Subscriber tags (2026-11-12)

Done:
- **Data** (`f0006`): `tags` (per brand, unique slug), `subscriber_tags` (with source), `subscriber_events` (complete table; only tag events are written for now), `pending_form_tags`. New package `internal/tags`.
- **Tags page** (Subscribers → Tags): create in the selected brand, edit (name, colour, description, "public forms can assign"), merge within a brand, delete. "All brands" lists every tag with its brand and can't create.
- **Subscriber page:** tag chips with add and remove. **Subscribers list:** bulk "Manage tags" (selection or everything matching the search) and a tag filter (kept in export and every "select all" action).
- **API:** `GET/POST /api/tags`, `PUT/DELETE /api/tags/:id`, `POST /api/tags/:id/merge`, `GET /api/subscribers/:id/tags`, `PUT /api/subscribers/tags` and `/api/subscribers/query/tags` (`{changed, skipped}`), and `tag_id` / `tag_ids` filters on subscriber search. Subscriber create/update accept `tags` (names, created if missing; on update the brand's tags become exactly these).
- **Import:** a `tags` column (pipe-separated) tags subscribers in the imported lists' brand, creating missing tags, in the import's transaction.
- **Public form:** a hidden `tags` field (form or JSON) applies only the brand's tags marked public; others are ignored and nothing is created. With a single opt-in list among the lists, they apply at once; with double opt-in lists only, they're held until the subscriber confirms one of those lists on the opt-in page.
- **Events:** every add and remove writes `tag_added` / `tag_removed` with the tag's brand and source (manual, api, import, form). Merge and delete write none (owner decision).
- **Brand rules:** a brand view only sees and uses its own tags (another brand's tag is "not found"); a subscriber gets a brand's tag only while they belong to the brand (others are counted as skipped). Removing a subscriber from a brand (brand-view delete, public wipe) removes the brand's tags, held form tags and events.
- **Permissions** reuse the subscriber ones (owner decision): `subscribers:get(_all)` to see tags, `subscribers:manage` to change them. In "All brands", users limited to some lists must select a brand to use tags.

Decisions made in this phase:
- Subscriber search allows the `tags` and `subscriber_tags` tables (one-line upstream change), so the tag filter works and "All brands" SQL search can use tags; brand views still refuse SQL search.
- API tags on create/update are checked before the subscriber is saved and applied after it succeeds; a database error at that point is logged (the response is already sent).
- An import into lists of several brands ignores the `tags` column.
- Public form tags for double opt-in lists wait for confirmation (security review): otherwise anyone could tag an existing subscriber by submitting their address, and later automations would act on it.

Tests:
- Unit: slugs, name cleaning (NUL, invalid UTF-8, caps), `FilterSQL`.
- DB: create/update/validate, brand checks, add/remove only for members with events, `Set`, merge and delete without events, resolve (public only, no create), importer in a transaction (commit and rollback), pending form tags, brand removal clearing tags and events, the events index.
- Playwright (`tests/specs/tags.spec.js`, Mac): Tags page, subscriber page chips, bulk and filter, brand isolation, API names, import column, public form, rename/merge/delete.
- Manual in the sandbox: every rule above via the API, the admin pages (server-rendered parts), imports and public form posts (single and double opt-in, with confirmation).

Review findings fixed:
- Security: consent-free tagging through the public form (now held until confirmation); list-restricted users managing every brand's tags in "All brands"; merge revealing other brands' tag IDs; uncapped tag lists.
- Go: missing `subscriber_events(subscriber_id)` index (slow subscriber deletes); concurrent creation of the same tag leaving one request untagged; NUL / invalid UTF-8 names aborting an import; statements re-prepared per import row; `Set` reading outside its transaction; tags created by an API request that then failed.
- Fix review: subscriber create with `tags` replaced the existing tags of an address that already existed (now adds; update still sets); a held form tag could apply when the subscriber confirmed a different list (no hold is made for a list they've already confirmed, and the public flag is re-checked on apply); concurrent creation of new tags could deadlock (slugs are created in sorted order).
- JS/spec: the spec's row matcher on the Tags page; the merge select showing a tag it hadn't selected; a skipped tag on the subscriber page failing silently; tag pickers in "All brands" now name each tag's brand.

Accepted, documented:
- A subscriber who leaves a brand through upstream paths (removing a list subscription, deleting a list) keeps that brand's tags; they're hidden in the brand (the subscriber isn't in its views) and return if the subscriber rejoins. Tag counts on the Tags page include them.
- Held form tags apply when the subscriber confirms on the brand's opt-in page; a confirmation made by an admin doesn't apply them. Someone already confirmed on a double opt-in list gets no form tags for it (there's nothing to confirm).
- In a brand view, anyone with `subscribers:manage` manages all of the brand's tags, even if their role covers only some of its lists (tags are brand-level).
- Users who may run SQL search in "All brands" can query every brand's tags (as with other tables there).

Known gaps carried forward:
- The subscriber export (admin and public) doesn't include tags yet.

## Phase 6: Conditions (2026-11-12)

Done:
- **`internal/conditions`**: one condition format for entry, exit and send conditions, goals, rule conditions and search filters. A boolean tree of `all` / `any` / `not` over `has_tag`, `lacks_tag`, `on_list`, `not_on_list`, `attribute` (dot path; `eq`, `neq`, `contains`, `not_contains`, `starts_with`, `gt`, `gte`, `lt`, `lte`, `exists`, `not_exists`), `clicked` / `not_clicked` (campaign, link or URL, within N days), `opened` / `not_opened`, `subscribed_for` (more/less than N days, optionally on one list). `in_sequence`, `completed_sequence` and `converted_in_sequence` are in the format and refused until Phase 8.
- **Parsing** is strict (unknown or differently-cased fields, null groups, trailing data and deep nesting are refused before decoding); size limits: 8 levels, 50 conditions, 16 KB.
- **Validation** against one brand: every tag, list and campaign must be the brand's; another brand's is reported exactly like a missing one.
- **Compiler**: a parameterised SQL condition over the `subscribers` row, every part limited to the brand's tags, lists and campaigns (`campaign_brands`). `Inline` writes the parameters in as escaped literals for upstream's search, which takes no parameters.
- **Evaluation**: `Matches` (one subscriber) and `Preview` (count and first matches) consider only the brand's subscribers; preview runs read-only with a time limit and is limited to the lists the user may see.
- **API**: `POST /api/conditions/preview`. Subscriber search, export and every "select all" action take a `cond` filter (brand views only).
- **Builder UI**: one partial and one JS module, used for now as a "Condition" filter on the Subscribers page: two levels (conditions and groups, each all/any/none), JSON editor for anything deeper, count preview, the "opens are unreliable" note, and a warning when individual tracking is off.

Decisions made in this phase:
- Clicks and opens are read from upstream's `link_clicks` and `campaign_views` (on the brand's campaigns), not from the Phase 7 event log, so they work now.
- "On a list" and "subscribed for" count the subscriptions campaigns reach: confirmed, or unconfirmed on a single opt-in list. "Subscribed for" uses the subscription's creation time (a resubscribed row keeps its first time).
- A number value compares numerically and only matches stored JSON numbers; a string compares as text (so `"30"` also matches 30). `eq` is case-sensitive; `contains` and `starts_with` aren't. `neq`, `not_contains` and the `not_` types match a missing value.
- Empty groups are valid (`all` of nothing is true); the forms that use conditions as exit conditions or goals (Phase 8) must refuse them.
- One more table in upstream's search allow-list (`campaign_brands`).

Tests:
- Unit: parsing and validation (accepts and rejects, including cross-brand references looking like missing ones), compile output for every type, inlining hostile strings, the depth pre-scan.
- DB: every condition type evaluated against two brands, cross-brand isolation even for unvalidated conditions, opt-in semantics, preview limited to lists, inlined SQL giving the same result as the parameterised one.
- JS: `node --test static/admin/assets/js/conditions-json.test.mjs` (editor ↔ JSON round trips, conditions the editor can't show, value types).
- Playwright (`tests/specs/conditions.spec.js`, Mac): preview API, search and bulk with a condition, the builder filtering the Subscribers page.
- Manual in the sandbox: preview, search, bulk by condition, oversized and malformed conditions, `%` and `%order%` in values.

Review findings fixed:
- Security: deeply nested conditions costing seconds of CPU to parse (depth checked before decoding, smaller size cap); the preview ignored list-level roles (now limited to the user's lists); `%order%`/`%query%` inside a value could be rewritten by upstream's template substitution (`%` is now escaped in literals); no time limit on the preview.
- Go: IDs beyond the integer range giving a 500; trailing `}` accepted; case-variant keys (`"ANY"`) slipping past the group check; `null` groups; unconfirmed double opt-in subscriptions counting as "on the list".
- JS: conditions the editor can't show (sequence types, link IDs) were silently dropped from a URL filter (they now open as JSON); the list picker could show a list it hadn't selected; invalid JSON failed silently; switching between sibling types cleared the choice; an empty number counted as 0.

Accepted, documented:
- With individual tracking off, clicks and opens aren't recorded per subscriber: `clicked`/`opened` match nobody and the `not_` forms match everyone. The builder warns; the forms that save conditions (Phase 8, 10) should warn too.
- A `link_id` is checked to exist, not to belong to the brand (links are shared); another brand's link matches nothing.
- Attributes are shared across brands, so a condition can test any attribute key, including one named for another brand (only for the brand's own subscribers, whose attributes the brand's subscriber page shows anyway).
- Upstream's subscriber search has no time limit; a heavy condition there runs as long as upstream's own queries can.

## Phase 7: Event collector (2026-11-12)

Done:
- **Subscription events** (`f0007`): statement-level triggers on `subscriber_lists` write `subscribed`, `confirmed` and `unsubscribed` events to `subscriber_events`, in the brand of the list, in the same transaction as the change. Every path is covered (public forms, admin, API, imports, bounces, blocklisting) with no upstream code changes. `ref` has `list_id`, `status` and, for changes, `from`. The `confirmed` event's `created_at` (the statement's time) is the reliable "confirmed at" that `on_confirm` sequences need.
- **Collector** (`internal/automation/collect.go`): reads `link_clicks` and `campaign_views` forward from cursors in `fork_cursors` into `link_clicked` (`campaign_id`, `link_id`, `url`) and `email_opened` (`campaign_id`) events in the campaign's brand. Batches of `automation.batch_size`, up to 20 per pass.
- **Worker** (`internal/automation/worker.go`): runs its passes every `automation.interval` (30s) when `automation.enabled` is on (default on; `PUT /api/settings/automation.enabled`, which restarts the app). Stops before the DB pool closes on reload. Phases 9 and 10 add the enroller, sender and rule passes.
- **Automations** sidebar section with an overview page: when collection last ran, and warnings when individual tracking is off, automation is off, the worker failed to start, or collection has stalled (no finished pass in 3 intervals).

Decisions made in this phase:
- The triggers write events directly (owner's choice) rather than through an outbox table. The events' `xid` column (`f0006`) lets the Phase 10 rule engine read gap-free by `(xid, id)` with `xid < pg_snapshot_xmin(...)`; it will need an index on `(xid, id)`.
- No exception block in the triggers: a subtransaction per statement would use an xid per row in the importer's one-row-per-statement transactions (measured: 2,002 xids for 2,000 rows with it, 2 without). The insert can't fail on valid data, so an error is a bug and fails the write rather than dropping events silently.
- Events are not written for rows inserted as `unsubscribed` or for deleted subscriptions (no event type for removal); the Phase 9 sender re-checks the subscription before each send.
- New cursors start at the tables' current ends, so turning automation on doesn't replay history; after a pause, collection catches up.
- The collector skips rows younger than 30s and stops at the first one, so an in-flight insert isn't passed over; clicks and views without a subscriber (individual tracking off) or a campaign brand are skipped for good. Subscribers are locked `FOR KEY SHARE SKIP LOCKED`, so the collector never waits on or deadlocks with upstream's bulk deletes.

Tests:
- DB: every subscription change (insert, confirm, unsubscribe, resubscribe, same-status updates, upserts with and without changes, `ON CONFLICT DO NOTHING`, delete, another brand's list); a 10,000-row import in one transaction; rollback; statement times. Collector: history not replayed, brand and ref, skipped rows, re-reading, the lag, NULL `created_at`, a subscriber being deleted, the per-pass cap, two collectors at once. Worker: pass order and errors, start/close (twice, close before start), cancellation. Migration: triggers and settings restored after a reinstall.
- Playwright (`tests/specs/automations.spec.js`, Mac): sidebar and page, the tracking-off and automation-off warnings across restarts.
- Manual in the sandbox: subscribing through the API wrote both events in the right brand; a click was collected within one interval; toggling `automation.enabled` across reloads; xid use of a 2,000-row import transaction.

Review findings fixed:
- DB: the exception block's per-statement subtransactions (xid per importer row); the collector rescanning the whole backlog per batch to find the first young row (now O(batch)); a NULL `created_at` would have stopped collection; foreign-key locks could deadlock with bulk subscriber deletes; mass updates expanded unchanged rows; events took the transaction's start time instead of the statement's.
- Go: `Worker.Start` twice leaked a goroutine `Close` couldn't stop; an invalid interval was replaced silently (now logged).
- UI: the page said "automation is off" when it was on but failed to start; "last ran" gave no hint when collection was failing.

Accepted, documented:
- A click or view insert held open longer than 30s (not something upstream's autocommit inserts do) could be passed over by the collector.
- A click from a subscriber whose deletion is in progress is dropped, even if the delete then rolls back.
- `confirmed` can repeat for a list (confirmed → unconfirmed → confirmed); the enroller should use the first per enrollment.
- Triggers don't fire under `session_replication_role = replica` (pg_restore, logical replication), so restored data has no events.
- Very large blocklists copy their rows into the triggers' transition tables: linear cost, not a correctness issue.
- The Automations overview uses the subscriber read permissions and shows only install-wide status; sequences and rules (Phases 8 to 10) bring brand filtering and their own permissions.

## Phase 8: Sequences, data and UI (2026-11-12)

Done:
- **Schema** (`f0008`, `f0009`): campaign type `sequence`; `sequences`, `sequence_steps`, `sequence_enrollments`, `sequence_sends` as specified, plus `sequences.paused_at`, and `sequence_sends.error_code` / `next_attempt_at` for the approved retries. A sequence's list can't be deleted; a step's campaign can't be deleted while the step exists; subscriber deletes cascade.
- **`internal/sequences`**: create, edit, delete, status (draft → active ⇄ paused → archived, restore), steps (insert anywhere, edit, pause, reorder, delete), activation checks, stats.
  - Each step has one backing campaign: a draft of type `sequence`, on the sequence's list, pinned to its brand, with the brand's default template. Moving a sequence to another list moves its step campaigns.
  - Validation for the brand: list, trigger (`on_confirm` only on double opt-in lists; `tag_added` needs the brand's tag), conditions (exit conditions and goals refuse empty groups), send window and time zone (`time/tzdata` embedded), step delays, send conditions and actions.
  - Activation checks: at least one active step; every step that can send has a subject, content and one of the brand's From addresses; every condition and action still refers only to the brand's objects. Failures come back as a list of problems, shown in the builder.
  - Every change to a sequence or its steps locks the sequence row first.
- **`internal/actions`**: the action format shared with rules (`add_tag`, `remove_tag`, `enroll_in_sequence`, `stop_sequence`, `add_to_list`, `remove_from_list`), strictly parsed and validated against the brand. Running them comes with the worker.
- **Conditions**: `in_sequence`, `completed_sequence` and `converted_in_sequence` are available (the brand's sequences only), in the builder too (for users with `automations:get`).
- **Permissions**: `automations:get` and `automations:manage`, on top of the list permissions. The Automations section uses them.
- **Guards on step campaigns** (upstream edits): the broadcast manager never picks them up; their status, archive and deletion are refused through the campaign API; saving one keeps its sequence's list and keeps it out of the archive; the Campaigns index hides them unless asked; bulk delete never deletes them; a list used by a sequence can't be deleted or moved to another brand.
- **UI**: Automations → Sequences (index with status filter, counts and rates; new-sequence dialog) and the sequence builder (settings, entry/exit conditions and goal with the shared condition builder, send window, step timeline with insert, reorder, pause, conditions, actions, edit e-mail, preview, delete). The campaign editor shows "Back to sequence" on step e-mails and hides lists, scheduling and Start.

Decisions made in this phase:
- Owner: new `automations:*` permissions; step e-mails are never in the public archive; a sequence can only be deleted if it never had enrollments (otherwise archive).
- Reordering, inserting or deleting steps keeps current enrollments on the step they last received (`last_position_sent` is remapped), so an enrollment past an inserted step doesn't receive it.
- Steps with sends are archived instead of deleted; archived steps keep their position and stats and can't be edited.
- An archived sequence is restored as paused (or draft if it was never active). Archiving stops current enrollments (`sequence_archived`).
- Resuming a paused sequence runs the activation checks again; what happens to overdue e-mails on resume (send now or shift) comes with the worker in Phase 9.
- Index rates: opens and clicks per e-mail sent (total views and clicks, as on upstream's campaign list), conversions per enrollment.
- Step e-mails can't be deleted or changed through bulk campaign paths either; a list used by a sequence, or a tag that triggers one, can't be deleted (clear message instead of a database error).
- An active sequence must keep an active step: pausing or deleting the last one is refused (pause the sequence first).

Tests:
- DB: validation of every sequence field (including other brands' lists, tags and conditions), step campaigns (type, list, brand, template), insert/reorder/delete keeping enrollments in place, archive-instead-of-delete, status transitions and activation problems, delete and list rules, the last active step, sequence conditions against two brands, list moves blocked by sequences, and upstream's own `next-campaigns`, `query-campaigns` and `delete-campaigns` run against a step campaign (it also catches SQL comments breaking those queries).
- Unit: actions parsing and validation; sequence conditions in validation and compile; rates.
- JS: `node --test static/admin/assets/js/conditions-json.test.mjs` (sequence conditions round-trip).
- Playwright (`tests/specs/sequences.spec.js`, Mac): create from the index, add and reorder steps, activation problems, the campaign editor round trip and its guards, activate and pause, the Campaigns filter, list delete refused, conditions and send window saved.
- Manual in the sandbox: the API, every campaign guard (also from another brand: same answer as a missing campaign), the editor round trip including folded and duplicate JSON keys, page rendering.

Review findings fixed:
- Security: a campaign update could change a step e-mail's lists (and, in "All brands", its brand) with a Unicode case-folded key (`liſts`) that slipped past a JSON rewrite. The fixed fields are now set on the bound request inside `UpdateCampaign`. The step and list guards answered before upstream's permission checks, revealing other brands' step campaigns and sequence names; they now check permissions first. A JSON `null` body panicked. Conditions and actions could refer to the brand's lists the user may not see or manage.
- Go: new sequences defaulted to not stopping on the goal; a partial step update reset its other fields; a list could move to another brand between a sequence's validation and save (the list is now share-locked); deleting or pausing the last active step of an active sequence, and deleting steps of archived sequences, were allowed.
- DB: missing indexes for enrollments by sequence and sends by campaign; a partial index for the sender's due enrollments; deleting a tag that triggers a sequence failed with a database error.
- UI: "Last send" was always blank; "Edit e-mail" didn't open the content tab; the Create button showed its key; reordering and the first-step wording counted archived steps; a saved sequence condition could display as another type; lists and tags were loaded twice; Playwright waits.

Accepted, documented:
- Index rates count every open and click (as upstream's campaign list does), so they're labelled per e-mail, not unique; the sequence report (Phase 11) has unique counts. The index computes them on each load.
- A bulk list delete by query (not by IDs) that includes a sequence's list fails as a whole with the database's error.
- Upstream's install-wide dashboard ("All brands") counts step e-mails as draft campaigns; brand dashboards don't.
- Restoring an archived sequence returns it paused (or draft), whatever status was asked for.

## Phase 9: The worker (2026-11-13)

Done:
- **Enroller** (`internal/automation/enroll.go`): reads subscriber events in commit order (by transaction ID, so a long import's events are never skipped; `fork_cursors.last_xid`) and enrolls subscribers in active and paused sequences their event triggers: subscribing (`on_subscribe`; on a double opt-in list, at confirmation), confirming (`on_confirm`), a tag (`tag_added`), only for events at or after activation. Entry conditions (one query per sequence and batch), re-entry and the resubscribe setting apply; blocklisted subscribers and those not receiving the list are never enrolled. Unsubscribing stops enrollments; goals and exit conditions are re-checked as events arrive.
- **Sender** (`internal/automation/sender.go`): claims due enrollments of active sequences (`FOR UPDATE SKIP LOCKED`), re-checks them (blocklisted, removed or unsubscribed, no longer receiving, exit conditions, goal, paused step skipped, send conditions), records each send and advances its enrollment in one transaction, then sends through upstream's campaign manager like a test send: same rendering, messengers, SMTP routing, per-second and sliding-window limits (now shared by broadcasts and sequences), headers, tracking and per-brand URLs. Results come back through `CampaignMessage.OnDone`: sent (counted on the step campaign, `step_sent` event, step actions run) or failed and retried after 5 minutes, 30 minutes and 2 hours (owner-approved), then failed for good. A busy queue or a stop puts sends back without using an attempt; permanent errors (a template that doesn't compile, an unknown messenger) aren't retried; retries wait for the send window and skip paused or archived steps. Sends left queued by a crash are failed at startup, never re-sent. Sending runs in its own worker, so a sliding-window wait never holds up events.
- **Send windows** (`window.go`): wall-clock windows in the sequence's time zone, crossing midnight, weekends skipped; DST tested in London, New York and Sydney.
- **Actions** (`actions.go`): add and remove tags (source `sequence`), enroll, stop a sequence (`moved`), add to a list (a new subscription, unconfirmed, no opt-in e-mail; an unsubscribed subscriber stays so), remove from a list (the subscription is deleted, as in the admin). Every object is re-checked against the brand when the action runs.
- **Lifecycle**: resuming a paused sequence sends overdue e-mails now or shifts every waiting send (and retry) by the pause; activating can enroll the list's current subscribers (in the background, in short batches; repeatable), their first e-mails spread over a chosen period; the API lists enrollments (with subscriber read permission), enrolls subscribers and stops, restarts or moves enrollments (`/api/sequences/:id/enrollments`). The sender waits for the send window whatever made a send due outside it.
- **Alerts** (`alerts.go`, table `fork_alerts`): SMTP authentication failures, throttling or quota, billing or suspension, more than 20% failures among at least 50 results in 10 minutes, a sequence whose conditions can't be used, and automation falling behind (an event unread for 10 minutes). One open alert per kind (repeats counted), e-mailed to the admin addresses when it opens, shown as a banner on every admin page (users not limited to brands, with `automations:get`) until dismissed.
- **Isolation**: each sequence is processed in a savepoint; a sequence with a broken condition is skipped (alerted) instead of failing every sequence; transient database errors (deadlock, timeout) roll the batch back for a retry.

Decisions made in this phase:
- Owner: a paused step is skipped (logged `step_paused`), not held; "remove from list" deletes the subscription.
- An `on_subscribe` sequence on a double opt-in list starts at confirmation (unconfirmed subscribers don't receive the list's e-mail).
- Paused sequences still enroll; their subscribers wait for the resume.
- Retries: one attempt plus three retries (5m, 30m, 2h); a push that never happened doesn't count.
- Lock order everywhere: lists, then sequences, then enrollments, then campaigns; the sender skips subscribers being deleted rather than wait for them.
- After a database restore into a new cluster, the event cursor is repaired at startup (restored events marked read); events between the restore and the start are missed.

Tests:
- DB: every trigger, re-entry and resubscribe rule, unsubscribe stops, exit and goal on events, the sender's checks and skips, sent counts, events and step actions, retries and their schedule, busy and permanent errors, retries waiting for the window, crash recovery, a stop right after a push, two senders at once (no duplicates), paused sequences, broken sequences isolated, cursor repair after a restore, resume shift, enrolling existing subscribers, stop/restart/move, alerts (classification, one per kind, e-mailed once, failure rate, dismiss) and the lag alert.
- Unit: send windows and DST; the manager's callback, shared sliding window (two senders, cancellation) and push-timeout detection.
- Playwright (`tests/specs/sequences.spec.js`, Mac): activation with enroll-existing, pause and resume with shift, the enrollments API, the alert banner.
- Manual in the sandbox: a new subscriber's step e-mail delivered to the SMTP sink with the brand's From, links and List-Unsubscribe; reloads; resume with shift; restart; enroll; another brand refused; alert banner and dismiss.

Review findings fixed:
- Concurrency: the shared sliding window let a second sender through while the first slept; a full queue used up retry attempts and could block a pass (and shutdown) for long; the window wait couldn't be cancelled; a stop just after a push could put the pushed e-mail back (a duplicate); shutdown order lost results.
- Database: deadlocks with subscriber deletes, list moves and in the enroller's lock order; one broken sequence or a single error blocked every sequence; transient errors lost events; the event cursor would stall after a restore; a missing index made the sender's due check scan whole sequences; lock waits stalled the sender and a second instance.
- Other: paused sequences dropped enrollment events; attachments piled up on the shared step campaign (a data race); a missing messenger could crash a manager worker; permanent errors were retried; retries ignored paused steps and send windows.
- Batch B: the enrollment list showed subscribers' e-mails without subscriber permissions; enrolling existing subscribers ran after the activation had committed (a failure left it half done) in one long transaction; the resume dialog's choice was sent as a string, so "send now" could shift; a restart could stop an enrollment without starting a new one; alerts were raised (and e-mailed) while the worker held its locks; a shifted send could go out outside its window; recipients' addresses, ports and per-recipient bounces ("mailbox suspended") could raise false alerts, later failures overwrote an alert's message, a dismissed alert came straight back, and alert text could be cut mid-character; moving to an already-sent step silently skipped it.

Accepted, documented:
- A transaction left open anywhere in the database cluster delays automation (the lag alert reports it).
- A send result dropped at shutdown (or when the recorder falls 10s behind) leaves the send queued until the next start fails it.
- A sequence skipped for a broken condition misses the events that arrive meanwhile.
- The restore repair rewrites the event table once; each send result is its own transaction (a few hundred results a second).
- A step with no delay goes out on the send worker's next tick (up to about two intervals after enrollment).
- Moving an enrollment doesn't cancel a retry already scheduled for its previous step.
- Alert messages are the mail server's text (addresses removed), visible to unrestricted users with `automations:get` and e-mailed to the admin addresses.
- A dismissed alert kind stays closed for an hour, so a new failure of that kind within the hour isn't shown (it's still logged and retried).
- Enrolling existing subscribers runs in the background: its result is in the server log, runs aren't limited in number, and a restart mid-run leaves it partly done (running it again finishes it).
- The enrollment list includes subscribers who have since left the list (for users with subscriber read permission).


## Phase 10: Rules (2026-11-13)

What was built:
- **Rules** (`internal/rules`, migration `f0011`: tables `rules`, `rule_runs`): a rule belongs to one brand and fires on that brand's subscriber events of one type (subscribed, confirmed, unsubscribed, tag added or removed, link clicked, e-mail opened, step sent, sequence entered, completed, converted or stopped), optionally narrowed to one list, tag, sequence, step, campaign or exact link URL. It checks its conditions (the shared condition format) and runs its actions (the shared action format: tags, enroll, stop a sequence, add to or remove from a list). Every referenced object must be the brand's; another brand's is "unknown", like a missing one.
- **Engine** (`internal/automation/rules.go`): a worker pass between collection and enrollment, reading events in commit order with its own cursor (started at the end of the log; a rule only fires on events since it was last enabled). In the batch's transaction it claims a run (`rule_runs` is unique per rule and event, so a rule runs once per event) and runs the actions, each in a savepoint: a failed action is rolled back alone and recorded on the run. Actions whose object is gone, a subscriber no longer in the brand, or an enrollment that doesn't happen fail visibly instead of doing nothing. Events the actions write are read on a later batch, so rules chain.
- **Loop protection**: `max_runs_per_subscriber` (default 1, 0 = no limit; failed runs don't count); at most `automation.max_rule_actions_per_hour` (default 20) rule actions per subscriber and brand per hour (a run that would exceed it is recorded once as held back and raises an alert); cycle detection on save and on enabling over the graph of rules, sequences (triggers, enrollments, step actions) and tags, lists and sequence events: an enabled rule closing a loop needs confirmation (API: 409 with the cycle, then `confirm_cycle`).
- **Link actions**: a "Link actions" tab in the campaign (and step) editor lists the saved e-mail's tracked links; "clicking adds tag X" or "clicking enrolls in sequence Y" creates a link rule (`origin = link`) on clicks of that URL in that e-mail, once per subscriber. Matched by URL, since upstream only records a link at first send; links with template tags are left out. A link rule stays on its link and is deleted with its e-mail.
- **Test against a subscriber** (`internal/rules/explain.go`): for an e-mail in the brand, whether the rule would fire now and why: enabled, the latest matching event (and whether it ran or came before the rule was enabled), runs against the limit, this hour's actions against the cap, and every part of the conditions with its result. Read-only.
- **UI**: Automations → Rules (index with trigger and actions described, runs, last run, an enabled switch), the rule form (trigger and filters, the shared condition builder, the actions editor now shared with sequence steps, run limit, test tool, recent runs).
- **Guards**: a tag, list or sequence a rule's trigger uses can't be deleted (named for users who may see automations; the database refuses it too); a list a rule depends on can't move to another brand (the move dialog now also shows blocking sequences and rules).
- **API**: `/api/rules` (CRUD, `/enabled`, `/runs`, `/test`, `/cycle`), `/api/campaigns/:id/link-actions`. Automations permissions plus list permissions on every list a rule depends on (including those of the sequences and campaigns it names); runs and tests also need a subscriber read permission and only show subscribers on the user's lists.

Decisions made in this phase:
- Owner: deleting a tag, list or sequence a rule's trigger uses is refused, naming the rules; objects only in conditions or actions don't block (the action fails and shows on the rule's runs).
- Owner: the hourly cap is per subscriber and brand, default 20.
- A rule fires only on events from after it was (last) enabled; disabled periods are never replayed.
- A rule can't have more actions than the hourly cap (it could never run).
- The Super Admin role gets the automations permissions in `f0011` (they were missing since Phase 8, so Super Admins didn't see Automations in the menu).

Tests:
- Unit: validation of every trigger filter and brand reference, trigger matching, list and object references, tracked-URL extraction, the cycle graph (self loops, chains, step actions, completions, subscriptions, clicks).
- DB: a rule firing (tags, enrollment, source and run recorded) and never twice; brand isolation; run limit; hourly cap (per subscriber, one held-back record); conditions; failed and no-op actions; retry after a failure; chains across batches; enabling and disabling; the explainer (brand and list scoping); the store (references, cycles, trigger FKs, link rule cascade); nested savepoints; a list move blocked by a rule.
- JS: trigger fields per event type.
- Playwright (`tests/specs/rules.spec.js`, Mac): the form, the index switch, loop confirmation, the test tool, the worker firing a rule, link actions, guards, another brand.
- Manual in the sandbox: API create, validation, cycle 409, scoping, a chain of two rules fired by the worker, link actions, delete guards; every page rendered for a Super Admin session.

Review findings fixed:
- Correctness: nested savepoints weren't released after a rollback, so a later rollback could keep a half-applied run (also in the sequence code); an empty link URL matched every click; actions that did nothing counted as done and used up the run limit; the hourly cap could be zero in the test tool while the engine used 20.
- Security (within a brand, for users limited to some lists): runs and the test tool showed subscribers outside the user's lists; sequences and campaigns a rule names skipped list permissions; the cycle message named hidden rules and sequences; delete guards named rules to users without automations access; link actions could be duplicated; a link rule's trigger could be changed; enabling didn't re-validate.
- UI: enabling a rule from "All brands" failed at the cycle check; the Link actions tab loaded (and could error) on every campaign page in "All brands" (now shown only with a brand selected); a link URL left over after clearing the campaign was saved.
- A subscriber already in a sequence made an "enroll" run fail, so it didn't count towards the run limit and the rule's other actions repeated: now noted on a done run (and not logged as an error for step actions).
- Database: run counts scanned every run (now a partial index); run pages counted the whole table per page; a redundant brand FK on `rule_runs`; dangling link rules after their e-mail was deleted (now cascade); a capped row per event in a loop; saving a rule waited behind engine batches.

Accepted, documented:
- Rule run counts on the index are computed per page view (an index scan per rule).
- A rule's runs keep failing while an object only its actions use is gone; they show on the rule and don't use up its run limit.
- Click and open rules need individual tracking (warned on the form and the tab).
- The cap setting is read at startup.

## Phase 11: Reporting (2026-11-13)

What was built:
- **Sequence report** (Automations → Sequences → Report; `GET /api/sequences/:id/report`): date range and interval as in upstream's analytics; per step: sent, skipped, failed (for good), opens and clicks (unique with individual tracking, totals otherwise) with rates, unsubscribes and conversions after that step; exits by reason; top five links per step; a chart of e-mails sent and conversions; the enrollment table filtered by status and last step sent, linking to subscribers (with subscriber read permission).
- **Credit to steps**: exit and conversion events now record the step last sent (the latest send that went out, so moving an enrollment or skipping a step doesn't change it). Events from before this phase show under "before the first step".
- **Subscriber panel** (subscriber view, brand selected): the subscriber's sequences with status and dates, each step sent with opened and clicked flags, and their rule runs; stop, restart, move to a step, enroll in a sequence (`GET /api/subscribers/:id/automations`). Only sequences and rules on lists the user may see.
- **Funnel report** (Automations → Funnel report; `GET /api/funnel?stages=type:id,...`): 2 to 6 stages (subscribed to a list; entered, completed or reached the goal of a sequence; tag added; clicked in an e-mail), each counted at or after the stage before, the first in the date range; counts, conversion from the previous and first stage, median time between stages. The path is in the URL. Every object must be the brand's and on the user's lists.
- **Funnel map** (Automations → Funnel map; `GET /api/funnel-map`): the brand's lists, tags, rules and sequences (and e-mails with link rules) drawn with Mermaid, with live counts; loops (rules and sequences that can trigger each other, and the tags and lists between them) highlighted; clicking a node opens it. Hidden: what's on lists the user can't see.
- The Automations overview links to sequences, rules, the funnel report and the map.

Decisions made in this phase:
- Owner: Mermaid for the map (a new frontend dependency, loaded only on the map page, in strict security mode; names are escaped and click handlers are ours).
- Owner: funnel stages count in order; the first stage in the range, later ones up to now; the list stage uses the subscription date (history before the event log), the rest the event log.
- Owner: the subscriber panel is a section on the view tab (one include line in upstream's page).
- Owner: funnels live in the URL; no saved funnels.
- Report ranges are half-open; a date-only `to` includes that day.

Tests:
- DB: the per-step report (sends, opens and clicks unique and total, conversions and unsubscribes per step, exits, top links, series), the subscriber history and brand isolation, funnels (order, range, brand isolation, rejecting unknown stage types), last step on exit events (after a move).
- Unit: stage parsing, the map (nodes, edges, loops through tags), loop grouping, Mermaid text escaping, funnel paths, date presets.
- Playwright (`tests/specs/reports.spec.js`, Mac): the report from the builder with filters and interval, the subscriber panel's stop and enroll, building and reloading a funnel, the map with a loop and click-through.
- Manual in the sandbox: every page rendered for a Super Admin session; report, panel, funnel and map APIs; names with markup escaped in the page data.

Review findings fixed:
- Security: a name containing `%%{` could inject a Mermaid directive into the map (an unclosed one blanked it for the whole brand; a closed one could inject CSS); `%` is now escaped. Funnel tag stages and the map's tag counts counted subscribers outside a list-restricted user's lists. A huge stage ID gave a 500.
- Correctness: the funnel's stage pickers never filled (data loaded outside Alpine's reactivity); a date-only `to` dropped its last day; "last step" credit could name a step never sent (after a move or skip); a refused restart was reported as done; disabled rules were marked as loops on the map, unlike the save check; the panel stayed half-empty after an error; dark mode was detected wrongly; a map too large to draw failed silently.
- Performance: the sends query read every send of the sequence; the map counted every list and tag (now only those drawn, grouped); tag and click funnel stages had no index (now partial expression indexes).

Accepted, documented:
- Rates can exceed 100% when a range cuts sends and opens differently (sends count by send time, opens by open time).
- Report times are in the server's time zone; the date presets use the browser's (as upstream's analytics).
- The map counts are read on each view (a query per list, tag and sequence).

## Consolidation tooling (2026-11-23)

What was built, for moving two 6.2.0 installs into one (the operator runbook isn't published):
- **`--move-list N --to-brand M --with-history`**: finished and cancelled campaigns move with the list, keeping their stats and staying attached to it, instead of staying behind detached. The host their e-mails were sent with (the old brand's) is recorded in `legacy_campaign_hosts` (`f0014`). A finished campaign whose template belongs to another brand blocks the move. The API and the list page keep the plain move.
- **Legacy campaign hosts** (`internal/brands/legacy.go`, in the host middleware): on a recorded host, a recorded campaign's public URLs are served as its current brand, even on the admin host or another brand's host. GET pages (unsubscribe/preferences, view in browser) redirect to the brand's host, so their relative form actions work. One-click unsubscribe POSTs, clicks and the pixel are answered in place, because mail providers may not follow a redirect. Nothing else of the brand is served there, and encoded paths never match.
- **`--merge-instance <dsn> --to-brand N`** (`internal/merge`): copies another install, after it has been upgraded with the same build, into a brand in one transaction. That covers templates, lists, subscribers, subscriptions, campaigns with their lists, views, clicks, bounces and media records, and links. UUIDs used in sent e-mails are kept. It prints a dry run first; the dry run executes the merge and then rolls it back.
  - Rows are copied as JSON (`row_to_json` → `json_populate_record`), so every column is copied and only IDs are remapped.
  - A link URL already tracked here keeps its link, and the source's UUID becomes an alias for it (`link_aliases`, resolved by `linkAlias` on the link route).
  - An address that already exists keeps its record and gets the subscriptions.
  - Clashing archive slugs get a suffix, and the source's default template becomes the brand's.
  - For finished campaigns, the source's old host is recorded as a legacy host when it differs from the brand's.
  - The subscription events the triggers write during the copy are deleted, so automations don't treat the copied subscriptions as new.
  - The merge refuses: running or paused source campaigns, source tags/sequences/rules/user brands, UUID clashes (the same install merged twice), media filenames that already exist here, and a source with different fork migrations.

Decisions made:
- Owner: keep old links working by keeping UUIDs (merge), not by running the old installs in parallel. The admin moves to A's old host. Website forms are repointed by hand, not served on the admin host.
- New brands get proper slugs, and A's default brand is deleted rather than renamed (slugs are permanent).
- Campaigns whose lists were all deleted are moved by tag with SQL by hand, rather than with a CLI built for a one-off.

Tests:
- DB: the move with history (history, template blocker, legacy hosts, campaigns kept on the list); the legacy middleware (redirects with the query string, in-place POST, pixel and links, uppercase host with a port, other campaigns and paths still 404, another brand's host, encoded paths); `LinkAlias`; the merge (dry run writes nothing, UUIDs, statuses and timestamps kept, IDs remapped, NULL list kept, existing address not overwritten, bounce remapped, alias, legacy host for sent campaigns only, no subscription events, merging twice refused); merge problems (busy campaign, source tags, media clash, unknown brand, source not upgraded).
- Rehearsal in the sandbox: two real 6.2.0 installs, 9 e-mails sent to an SMTP sink. All 41 URLs worked on the consolidated instance with the e-mails' hosts, with the source binary and with the packed amd64 binary.
- Playwright: none. The legacy behaviour depends on request hosts that a browser test can't set; the Go middleware test and the rehearsal cover it.

Review findings fixed:
- **Go review, high:** the event collector would have turned the merged clicks and views (new IDs past its cursors) into new events, and rules would have fired on the source's history. The rehearsal showed it happening. The merge now moves the collector's cursors past the copied rows; listmonk must be stopped during the merge.
- **Overdue scheduled campaigns:** a merge refuses them (they would be sent at once), and also scheduled campaigns whose From address isn't the brand's.
- **Events on moved history:** the move with history now also moves those campaigns' collected click and open events to the new brand.
- **Schema check:** the merge also compares the last upstream migration, not only the fork's.
- **Multi-brand source:** a source with several brands, legacy hosts or link aliases is refused instead of being flattened.

Accepted (low): an address that exists on both sides keeps its own status (a source blocklisting isn't carried over); archive pages aren't served on legacy hosts; the dashboard's materialised counts catch up at their next refresh.

Known gaps:
- Opt-in confirmation links (`/subscription/optin/:sub`) carry no campaign, so pending opt-ins from a moved host must be re-sent after the move.
- The archive pages on the old host (`/archive…`) aren't served there.

## Finishing (2026-11-30)

Closes the remaining gaps from the earlier phases, plus two additions.

- **Brand default template:** a new campaign in a brand (editor or API, without a template) starts on the brand's default template; other campaigns keep the install's default.
- **Brand footer:** `{{ BrandFooter }}` keeps the footer's line breaks (escaped text, `<br>` per line). It's in the default campaign template (new installs) and in the opt-in e-mail. Existing templates are left alone: add `{{ BrandFooter }}` by hand (the brand form says so).
- **Lists:** a Brand column in "All brands".
- **Exports:** the subscriber CSV export has a `tags` column (the brand's tag names separated by `|`, the import format; `brand-slug:name` in "All brands"), and the data export (admin, and the subscriber's own on a brand host) a `tags` array with each tag's source and date, with the profile.
- **Event history:** the subscriber's Automations panel lists the brand's events, newest first, 50 at a time (`GET /api/subscribers/:id/events?before=&per_page=`), with the tag, list, campaign, sequence and step named (when still the brand's).
- **Step test:** a "Send test" button on each step card with content (for users who may manage campaigns) sends the saved e-mail through the campaign test endpoint, to an existing subscriber.
- **Brand logo and favicon from the media library:** "Choose or upload" on the brand form opens the media picker. A media URL under the install's root is shown on the brand's own host (`Resolver.MediaURL`) on public pages, in campaign templates (`BrandLogoURL`), the opt-in and the data-export e-mail.

Tests:
- DB: `ExportTags` (brand, all brands, by UUID), `SubscriberEvents` (order, brand isolation, names, paging). Unit: `FooterHTML`, `MediaURL`.
- Playwright: export tags, event history, step test, Lists brand column, brand default template and footer, logo picker.

Review fixes:
- Tag names can't contain `|` (the import and export separator), and an exported `tags` cell starting with `=`, `+`, `-` or `@` gets a leading `'` so spreadsheets don't run it as a formula (the slug, and so the import, ignores it).
- An event whose ref holds a malformed ID shows without a name instead of failing the whole history.

Accepted:
- The event history is per brand only (the panel needs a selected brand).
- The upstream self-export on the admin host (single-host mode) includes every brand's tags with their slugs, as it already includes every brand's subscriptions. Brand hosts use the brand-scoped export.
- `{{ BrandFooter }}` is for HTML bodies; in a plain-text alt body it prints `<br>`.
- The "All brands" CSV `tags` column (`brand-slug:name`) is for reading; re-importing it into a brand creates tags with those names.
- A media logo is served from every brand host (shared uploads, as before); only its URL is rewritten.

## Upstream v7.0.0-beta.3 merge (2026-12-01)

Merged upstream `v7.0.0-beta.3` (from beta.1). 18 files conflicted; each is resolved against the rebase checklist in `FORK_CHANGES.md`.

- **Signed subscriber links (upstream):** unsubscribe, preferences, opt-in and view-in-browser links are HMAC-signed and can expire. On a brand they're signed on the brand's root URL (`CampaignURLs.Signer`, `urlsign.WithBasePath`), in campaigns, opt-in e-mails and the public pages (`publicURLs`). New installs have signing on. Upgrades get it off, so links in e-mails already sent keep working; turn it on in Settings → Security when you're ready.
- **E-mailed management links (upstream):** preferences, "unsubscribe from all", export and wipe now need a short-lived link the subscriber requests by e-mail. On a brand host that e-mail comes from the brand's address and logo, with a link on the brand's host. `BrandSubscriptionPrefs` follows upstream's flow; the opt-in e-mail's unsubscribe link now unsubscribes only the lists it names (within the brand).
- **List permission fixes (upstream):** they go through the fork's brand-scoped permission methods. Where a fork query replaces upstream's (brand charts, export, bounces), the same list filter is added. Upstream's "access to every list" check for edits counts only the brand's lists in a brand view, so a shared subscriber stays editable there; their shared fields are still protected as before. A brand import may still add another brand's subscriber to its lists (`UnscopedPermittedListIDs`).
- **OIDC redirect URL (upstream setting):** used when set. Otherwise it's the admin URL. Upstream's root-URL default counts as unset when an admin URL is set.
- **Per-list archive (upstream):** `/archive/list/:listUUID` on brand hosts lists only the brand's campaigns.
- Also: subscriber activity in campaign analytics is brand-scoped for `subscribers:get_all`; the e-mail-change verification link uses the admin URL; Go 1.27.3 and the visual email builder build in `docker/Dockerfile.release`; echo v5.4.2 (upstream) replaces the fork's v5.4.1 bump.

Tests:
- Go: `TestWithBasePath`, `TestCampaignURLsSignedOnBrand`, `TestForkOIDCRedirectURL`, `TestSubscriberHasBrandLists`, `TestSubscriberBrandActivityListPerms`; existing tests updated for the new signatures.
- Go: `TestSubscriberDeleteBrandBounces`.
- Playwright: fork specs open subscriber links through `signedURL` (new helper). New: links need a valid signature on brand hosts; e-mailed links are on the brand host, and the management link e-mail comes from the brand; the opt-in unsubscribe link ignores other brands' lists.

Review fixes:
- Deleting a subscriber's bounces in a brand view deletes only those on the brand's campaigns (with the relaxed "every list" check it could reach another brand's).
- The management-link e-mail is throttled per brand, so a request on one brand doesn't silently hold back another's.

Fixes from the first Playwright run on the Mac:
- `PUT /api/settings/automation.enabled` (and the other `automation.*` keys) works again: upstream's single-key update now refuses keys outside `models.Settings`, so the fork validates and saves its own first.
- The opt-in e-mail's unsubscribe link on a brand host failed with a 500 (the subscriptions lookup was given an empty UUID).
- Sequence and funnel report date ranges follow upstream's analytics change: absolute timestamps in hidden inputs, local date inputs bound to `fromLocal`/`toLocal`. Without them the date inputs were empty and required, so the form never submitted.
- `TestConcurrentSenders` waits up to 30s for send results (2s was too short on Docker for Mac).
- Test-only: upstream's campaign timestamp tests were stale (beta.3 dropped the "All" option); specs posting to `/api/public/subscription` turn it on (off by default since beta.3); the List-Unsubscribe check reads MailHog's raw message, as the signed URL is now folded onto the next line.

**Deploy note:** beta.3 adds `app.enable_public_subscription_api`, off on new installs and on upgrade. `POST /api/public/subscription` returns 400 until it's turned on (Settings → General). The HTML form (`/subscription/form`) isn't affected.

Not fixed here (pre-existing, before this merge): `DELETE /api/bounces`, `DELETE /api/bounces/:id` and `PUT /api/bounces/blocklist` in a brand view filter by the subscriber's lists, not by the bounce's campaign, so a brand can delete bounce rows from another brand's campaigns for a shared subscriber. The blocklist query skips shared subscribers.

## Dashboard: e-mails sent and sending health (2026-12-02)

- **Counting sends:** fork migration `f0015` adds `fork_send_counts` (sent per UTC hour, brand and kind: broadcast or sequence) and a trigger on `campaigns` that adds every rise of `campaigns.sent` to the current hour. The broadcast manager and the sequence sender both raise it, so neither changed. History is filled in once: sequence e-mails at the hour each was sent, broadcasts at the hour their campaign started (upstream never recorded when each went). The counts outlive deleted campaigns.
- **Hidden campaigns:** campaigns tagged `hidden` are left out of the campaign list, the dashboard and "delete all matching", unless filtered by the `hidden` tag or type "All". For the drip.py leftovers: `UPDATE campaigns SET tags = ARRAY_APPEND(tags, 'hidden') WHERE (name LIKE 'send:%' OR name LIKE 'drip:%') AND NOT 'hidden' = ANY(COALESCE(tags, '{}'));`
- The first version (a periods table, a line chart and a health panel) was deployed, then redesigned below before publishing.

## Dashboard redesign (2026-12-02)

Modelled on the Amazon SES console and Kit, Mailchimp and Klaviyo dashboards: one range picker for the page, a few headline numbers compared with the previous period, one chart with tabs, performance tables and health.

- **Range picker:** today, 7, 30 and 90 days, 12 months, all time (from the first send), and custom dates. Kept in the URL and remembered in a cookie (`lm_dash_range`). The browser's time zone comes in a cookie (`lm_tz`, set by `dashboard.js`, which reloads once when it changes); days, weeks and months are bucketed in it. Buckets: hours (a day or less), days (up to 92), weeks (up to 400), months.
- **Headline numbers** (`dashTiles`), each with the change against the previous period of the same length: sent (broadcasts and sequence e-mails), delivered ≈ (sent less bounces; SES delivery notifications aren't collected), bounce rate with complaints (amber from 2% / 0.05%, red at SES's review levels, 5% / 0.1%), open rate ≈ (unique opens with individual tracking, else all opens; labelled approximate), net growth (new subscribers less unsubscribes, each subscriber once per bucket).
- **Chart:** bars with tabs: sent (stacked), opens (unique and all), bounces and complaints, subscribers (new and unsubscribed), clicks.
- **Sending health:** a status line (all OK, or what needs attention), automation worker, last e-mail, overdue, failed and retrying sequence e-mails, running and paused campaigns, the server (busy from 85% memory or 80% load, under strain from 95% or a full load), open alerts.
- **Tables:** sequences (in sequence now, entered, sent, open rate and conversions in the range, last send) and broadcasts started in the range (sent, open and bounce rates; hidden ones left out).
- **Moved:** upstream's count cards are an audience strip at the bottom; system stats are the collapsible Server card (open when the server is busy), linked from the health panel.
- **Opens and clicks:** `f0016` adds `fork_event_counts` (opens, unique opens, clicks per UTC hour and brand), filled in from history; `reports.RollUp` adds new rows from cursors when the dashboard is viewed (rows younger than a minute wait, as in the collector), under an advisory lock. Bounces, complaints and subscriptions are counted live (indexed by time).
- **Tests:** Go `TestParseDashRange`, `TestBucketKeysOddZones` (DST days, Santiago, India), `TestTotalsRates`, `TestDashboardData` (per brand, all brands, previous period, roll-up idempotence), `TestRollUpLag`, `TestDashboardHalfHourZone`, `TestF0016EventCounts`, `TestF0015SendCounts`, `TestDashTiles`; Playwright `dashboard.spec.js`.
- Time zones: hourly counts are placed by their hour's middle, so in half-hour zones (India) each UTC hour falls wholly in the local day holding most of it. Chart buckets are named by local calendar dates and hours, matching Postgres on DST days (a fall-back day's repeated hour is one bucket; a midnight skipped by DST is still "00:00"). A time zone Postgres doesn't know falls back to UTC.
- Review notes, accepted: new subscribers and unsubscribes count each subscriber once per bucket, so someone who joins on two days counts twice in the range. A dashboard load rolls up at most 200,000 new opens and clicks per table; the rest wait for the next load.
- `internal/merge` inserts campaigns with their `sent`, which the f0015 trigger doesn't see; a future merge would need its own `fork_send_counts` rows. Fork migrations need `--upgrade`; `deploy.sh` runs it with the app stopped.

## Dashboard fixes, collapsible sidebar, Automations overview (2026-12-03)

- **Tiles:** five columns on wide screens (three, then two, on narrower ones), compact, with the change against the previous period beside the label.
- **Open rate:** unique opens now include opens recorded without a subscriber (individual tracking off), one each; they were left out, so installs that had tracked anonymously showed an open rate near zero. `f0017` recounts `fork_event_counts`' unique opens; `RollUp`, the tables' open rates and the overview count the same way.
- **Tall bars:** a bar more than 10 times the next tallest caps the chart's axis (at 1.5 times the next) and is labelled with its total, so the other days stay readable.
- **Permissions:** the dashboard's and overview's tables show only sequences on the user's lists and broadcasts the Campaigns page would show; the headline numbers stay brand-wide.
- **Sidebar:** a button beside the logo collapses it to an icon strip (remembered in `localStorage`, restored before the page is drawn). Names show on hover; a section's icon pops its pages out beside it, closed by Escape or a click elsewhere. Phones keep the slide-in menu.
- **Automations overview** (`internal/reports/automations.go`, `views/automations.html`), modelled on Kit, ActiveCampaign, Klaviyo and Mailchimp: the range picker (its own cookie, `lm_auto_range`); the worker's status, last run, individual tracking and alerts; tiles (in sequences now with e-mails due in 24 hours, entered with completed, sequence e-mails sent with early exits, conversions with the rate, rule runs with failures); e-mails due in the next hour, day and week, per sequence; each sequence (trigger, list, in it now, entered, completed and converted with rates, sent, open rate, a bar per step of its e-mails in the range, next e-mail); the rules (trigger, runs, failures, last run); the 20 latest sequence events and rule runs. Scoped like the Sequences and Rules pages.
- **Shared:** the range picker and tiles are partials (`partials/dash-widgets.html`); the time zone cookie is `assets/js/tz-cookie.js`.
- **Tests:** Go `TestAutomationsData`, `TestDashboardData` (anonymous opens, list-limited tables), `TestF0016EventCounts` (f0017); Playwright `sidebar.spec.js`, and the overview in `automations.spec.js`.
- **Review fixes:** collapsing applies only from 770px wide (a desktop's choice doesn't change the phone menu), and re-expanding reopens the current page's section; rule numbers use a new `(rule_id, created_at)` index on `rule_runs` (in `f0017`); recent activity looks back 30 days. Accepted: the headline numbers are brand-wide for list-limited users (the tables are limited); completion and conversion rates compare events in the range with entries in it, capped at 100%; opens by a later-deleted subscriber count as anonymous opens.
- **Sidebar, second pass:** a right border; the arrow sits beside the logo (and beside the blue circle when collapsed); collapsed, the icons are centred in a 4.5rem strip, and hovering or focusing the strip slides the full menu out over the page (after 0.15s, eased) without pinning it; the arrow pins it. Right after collapsing, it stays shut until the pointer leaves. The pop-outs are gone: the slid-out menu shows the sections in place.
- **Sidebar, third pass:** the strip keeps the page's background (`--body`); the arrow is absolutely placed at the strip's right edge, beside a centred circle, and follows the slid-out menu's edge; icons no longer shrink to nothing in the strip (they were flex items shrinking, so only clipped labels showed); the strip's sections start closed so the slid-out menu doesn't jump, and items widen with the menu on one easing (0.26s, after 0.12s) while labels fade in after it.
- **Sidebar, fourth pass:** the arrow no longer chases the sliding edge: it stays beside the circle. The menu slides out only when the pointer reaches the menu items (after 0.12s), not the logo row, and stays out while the pointer is anywhere on the sidebar (`data-peek`, set by `fork-sidebar.js`); keyboard focus in the items slides it out too.

