# listmonk with brands, tags, sequences and funnels

A fork of [listmonk](https://github.com/knadh/listmonk) (v7.0.0-beta.1) for running e-mail for several unrelated businesses from one install. Each business is a **brand** with its own domain, branding, lists, tags, automations and reports, and nothing of one brand shows on another brand's domain, in its e-mails or in its admin views. It adds the automation listmonk doesn't have: subscriber tags, drip sequences, and rules that move subscribers between them.

<a href="https://www.hyvetech.com"><img src="docs/assets/hyvetech-mark.svg" width="20" height="20" alt="" align="absmiddle" /></a> Built by [Hyvetech](https://www.hyvetech.com). The upstream README follows below.

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/sequence-builder.png"><img src="docs/screenshots/sequence-builder.png" alt="Sequence builder"></picture>

## What it adds

- **Brands.** Each brand has its own root URL, logo, favicon, From addresses, footer and default template. Requests are routed by host: a brand's host serves only its public pages (subscription form, opt-in, unsubscribe, preferences, archive), and every link in its e-mails uses its host. The admin and API live on a separate admin host. A brand switcher scopes every admin view, admin users can be restricted to brands, and lists can be moved between brands with a dry-run check.
- **Subscriber tags**, per brand: added by hand, in bulk, by CSV import, through the API, by a hidden field on the signup form (only tags marked public), or by rules, link clicks and sequence steps. They're included in subscriber exports.
- **Sequences** (autoresponders). Triggered on subscribe, on confirmation, by a tag or by hand, with entry and exit conditions, a goal, send windows with time zones, and per-step delays, conditions and actions. Each step's e-mail is an ordinary campaign, so it's edited in the campaign editor and its opens and clicks add up in the usual analytics. A worker inside listmonk enrolls and sends through the normal pipeline (rendering, SMTP routing, rate limits, tracking), with crash-safe, at-most-once sending.
- **Rules and conditions.** Rules fire on subscriber events (subscribed, tag added, link clicked, sequence completed, ...) and add or remove tags, enroll in or stop sequences, and add to or remove from lists. One condition language (tags, lists, attributes, clicks, opens, sequences, subscription age) is used everywhere, compiled to SQL. Loops are detected when a rule is saved, and there's a "test against a subscriber" tool.
- **Reports.** A per-step sequence funnel (sent, opens, clicks, unsubscribes, conversions), exits by reason, top links, funnel reports across lists, sequences and tags, a funnel map of how everything connects, and each subscriber's event history.

<table>
  <tr>
    <td><picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/sequences.png"><img src="docs/screenshots/sequences.png" alt="Sequences"></picture></td>
    <td><picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/sequence-report.png"><img src="docs/screenshots/sequence-report.png" alt="Sequence report"></picture></td>
  </tr>
  <tr>
    <td><picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/rule.png"><img src="docs/screenshots/rule.png" alt="Rule"></picture></td>
    <td><picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/funnel-map.png"><img src="docs/screenshots/funnel-map.png" alt="Funnel map"></picture></td>
  </tr>
  <tr>
    <td><picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/subscriber.png"><img src="docs/screenshots/subscriber.png" alt="Subscriber"></picture></td>
    <td><picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dark/brand.png"><img src="docs/screenshots/brand.png" alt="Brand settings"></picture></td>
  </tr>
</table>

## How it's built

- Go, PostgreSQL and the v7 server-rendered admin (html/template and Alpine.js), following upstream's patterns. No new frontend framework.
- Additive: new packages (`internal/brands`, `internal/tags`, `internal/sequences`, `internal/automation`, `internal/rules`, `internal/conditions`, `internal/reports`, ...), new tables in separate fork migrations, and small, logged edits to upstream files ([FORK_CHANGES.md](FORK_CHANGES.md)) so upstream releases can still be merged.
- Clicks, opens and subscription changes are collected by tailing upstream's tables with cursors, without changing upstream's handlers.
- Tested with Go unit and database tests and Playwright end-to-end specs.
- Design and progress notes: [docs/fork-plan.md](docs/fork-plan.md), [docs/fork-progress.md](docs/fork-progress.md).

Known limitations: subscribers are still one record per e-mail address, shared by the brands they've joined (name and attributes are shared); the media library is shared; bounces and complaints apply to every brand.

## Install and upgrade

The installation instructions further down are upstream's: their release downloads and Docker images (`listmonk/listmonk`) are stock listmonk, without these features. Build this fork from source instead.

### Build it

Docker image (needs only Docker):

```shell
git clone https://github.com/hyvetech/listmonk.git && cd listmonk
docker build -f docker/Dockerfile.release \
  --build-arg LISTMONK_VERSION=v7.0.0-beta.1 --build-arg LAST_COMMIT=$(git rev-parse --short HEAD) \
  -t listmonk-brands .
```

Or a single binary (needs Go and [Bun](https://bun.sh)): `touch static/admin/assets/static/icons.svg && make dist` builds `./listmonk` with the admin assets packed in. (The `touch` stops make from regenerating the committed icon sprite, which needs network access.)

### New install

Use the image in upstream's [docker-compose.yml](docker-compose.yml) by changing `image: listmonk/listmonk:latest` to `image: listmonk-brands`, then `docker compose up -d`. Its start command installs the database on first start and runs any upgrades on later ones. With the binary: `./listmonk --new-config`, edit `config.toml`, `./listmonk --install`, then `./listmonk`.

A default brand is created from the site's root URL, logo and From address.

### Upgrading an existing listmonk install

Upgrading from stock listmonk (v7, or an older version: upstream's own migrations run first) keeps everything: subscribers, lists, campaigns, templates, tracking data and users. It creates the default brand from your current settings, assigns every list to it and makes every template shared.

**The upgrade is one-way.** After it there's no supported way back to stock listmonk, so back up first.

1. Back up the database: `pg_dump -Fc -U listmonk listmonk > listmonk-before-brands.dump`
2. Stop listmonk.
3. Run the upgrade with the fork:
   - Docker: change the app's `image:` to `listmonk-brands`, then `docker compose run --rm app ./listmonk --upgrade --yes --config ''`
   - Binary: `./listmonk --upgrade --yes`
4. Start it again: `docker compose up -d`, or `./listmonk`.

You can run `--upgrade` more than once; it skips migrations that already ran. This version is a v7 beta, and like upstream's beta builds it also runs any pending migrations each time it starts.

To restore the backup into an empty database: `pg_restore -d listmonk listmonk-before-brands.dump`, then go back to the old version.

### After installing or upgrading

- **Admin URL** (Settings → General): the host the admin and API are served on. It must differ from every brand's host. Until it's set, the admin stays on the install's current address, so upgrading never locks you out.
- **Brands** (Settings → Brands): each brand's name, host (root URL), From addresses, logo, footer and default template. The page shows the DNS record each brand host needs. Brand hosts serve only that brand's public pages; unknown hosts get a 404.
- **Individual tracking** (Settings → Privacy): needed for click- and open-based conditions, goals and rules.
- Point your reverse proxy at listmonk for the admin host and every brand host, and keep the `Host` header.

### Upgrading the fork later

Pull and rebuild, then repeat the upgrade steps above (back up, `--upgrade`, start). `deploy.sh` does all of this for a Docker Swarm service.

### Deploying with `deploy.sh`

`deploy.sh` builds the image from source (`docker/Dockerfile.release`), scans it with trivy, uploads it over ssh and deploys it to a Docker Swarm service: it backs up the database, runs the upgrade, switches the service to the new image and checks its health. **It needs your server's details first:** copy `deploy.env.example` to `deploy.env` (not committed) and set the host, paths, service and database names, and the health URL. [docs/deploy/stack.example.yml](docs/deploy/stack.example.yml) is a matching Swarm stack for Traefik; change its hosts, network and names to yours.

## License

AGPLv3, like listmonk. If you run a modified version as a service, its users are entitled to its source.

---

<a href="https://zerodha.tech"><img src="https://zerodha.tech/static/images/github-badge.svg" align="right" /></a>

[![listmonk-logo](https://user-images.githubusercontent.com/547147/231084896-835dba66-2dfe-497c-ba0f-787564c0819e.png)](https://listmonk.app)

listmonk is a standalone, self-hosted, newsletter and mailing list manager. It is fast, feature-rich, and packed into a single binary. It uses a PostgreSQL database as its data store.

[![listmonk-dashboard](https://github.com/user-attachments/assets/689b5fbb-dd25-4956-a36f-e3226a65f9c4)](https://listmonk.app)

Visit [listmonk.app](https://listmonk.app) for more info. Check out the [**live demo**](https://demo.listmonk.app).

## Installation

### Docker

The latest image is available on DockerHub at [`listmonk/listmonk:latest`](https://hub.docker.com/r/listmonk/listmonk/tags?page=1&ordering=last_updated&name=latest).
Download and use the sample [docker-compose.yml](https://github.com/knadh/listmonk/blob/master/docker-compose.yml).


```shell
# Download the compose file to the current directory.
curl -LO https://github.com/knadh/listmonk/raw/master/docker-compose.yml

# Run the services in the background.
docker compose up -d
```
Visit `http://localhost:9000`

See [installation docs](https://listmonk.app/docs/installation)

__________________

### Binary
- Download the [latest release](https://github.com/knadh/listmonk/releases) and extract the listmonk binary.
- `./listmonk --new-config` to generate config.toml. Edit it.
- `./listmonk --install` to setup the Postgres DB (or `--upgrade` to upgrade an existing DB. Upgrades are idempotent and running them multiple times have no side effects).
- Run `./listmonk` and visit `http://localhost:9000`

See [installation docs](https://listmonk.app/docs/installation)
__________________


## Developers
listmonk is free and open source software licensed under AGPLv3. If you are interested in contributing, refer to the [developer setup](https://listmonk.app/docs/developer-setup). The backend is written in Go and the frontend is Vue with Buefy for UI. 


## License
listmonk is licensed under the AGPL v3 license.
