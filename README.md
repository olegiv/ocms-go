# ocms-go

> A single-binary Go CMS with HTMX/Alpine.js admin, REST API, themes & modules. SQLite by default — drop onto a server, run the rest.

[![Live demo](https://img.shields.io/badge/demo-ocms--demo.fly.dev-success?logo=fly.io)](https://ocms-demo.fly.dev/)
[![Go](https://github.com/olegiv/ocms-go/actions/workflows/go.yml/badge.svg)](https://github.com/olegiv/ocms-go/actions/workflows/go.yml)
[![CodeQL](https://github.com/olegiv/ocms-go/actions/workflows/github-code-scanning/codeql/badge.svg)](https://github.com/olegiv/ocms-go/actions/workflows/github-code-scanning/codeql)
[![Latest release](https://img.shields.io/github/v/release/olegiv/ocms-go)](https://github.com/olegiv/ocms-go/releases)
[![Go version](https://img.shields.io/github/go-mod/go-version/olegiv/ocms-go?logo=go)](go.mod)
[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](https://www.gnu.org/licenses/gpl-3.0)

## Try it

**Live demo:** [ocms-demo.fly.dev](https://ocms-demo.fly.dev/) · **Admin:** [/admin](https://ocms-demo.fly.dev/admin)

Use **Fill demo credentials** to sign in. Open the sample article from the dashboard or create a draft and choose an image from the media library. Other visitors share the demo, so use sample content. Drafts are cleared at the daily 01:00 UTC reset or on the next wake if the reset was missed.

Hosted on [Fly.io](https://fly.io) — see the [demo example](fly.toml.example) and [setup guide](docs/demo-deployment.md). Keep live profiles in a private directory outside core.

## Why ocms-go?

Most modern CMSs are PHP monoliths (WordPress, Drupal), Node-heavy with build steps (Strapi, Ghost), or fully headless and force you to build a frontend (Directus, Sanity). `ocms-go` is what falls out when you take Go's deployment model seriously and write the CMS as a single binary with an opinionated HTMX admin baked in:

- **One binary.** `scp` it to a server, run it. No PHP-FPM, no Node toolchain, no Docker required.
- **Admin UI included.** HTMX + Alpine.js, server-rendered. No SPA, no build pipeline, no JS framework lock-in.
- **REST API for headless use.** Bearer-token auth, per-key permissions, rate limiting, source-CIDR allowlists.
- **Predictable blog pagination.** Even when posts share a timestamp, each post has a stable place in an unchanged listing. [Go tests check SQLite against a formally verified Rattle reference](#blog-pagination-and-rattle).
- **Security defaults that aren't opt-in.** Argon2id, two-factor authentication required in production, CSP with nonces, CSRF, hCaptcha on forms, signed embed-proxy tokens, HMAC-signed webhooks.
- **Production-tested.** Powers [ocms.tech](https://ocms.tech), [it-digest.info](https://it-digest.info) and [opossum.su](https://opossum.su).

## Quickstart (90 seconds)

```bash
git clone https://github.com/olegiv/ocms-go.git && cd ocms-go
make install-hooks && make assets
OCMS_ENV=development OCMS_SESSION_SECRET=$(openssl rand -hex 32) OCMS_DO_SEED=true make dev
# → http://localhost:8080/admin   admin@example.com / changeme1234
```

Or with Docker:

```bash
OCMS_ENV=development OCMS_SESSION_SECRET=$(openssl rand -base64 32) \
  OCMS_DO_SEED=true docker compose up -d
```

Source-build prerequisites — see [Prerequisites](#prerequisites) below.

## How it compares

| Project | Lang | Single binary | Built-in admin | License | Active |
|---|---|---|---|---|---|
| **ocms-go** | Go | ✅ | ✅ HTMX | GPL-3.0 | ✅ |
| [ponzu](https://github.com/ponzu-cms/ponzu) | Go | ✅ | ✅ | BSD-3 | last release 2020 |
| [emarifer/goCMS](https://github.com/emarifer/goCMS) | Go | ✅ | basic | MIT | ✅ |
| [gouniverse/cms](https://github.com/gouniverse/cms) | Go | (library) | partial | AGPL-3 | ✅ |
| [Strapi](https://github.com/strapi/strapi) | Node | ❌ | ✅ | MIT | ✅ |
| [Ghost](https://github.com/TryGhost/Ghost) | Node | ❌ | ✅ | MIT | ✅ |
| [WordPress](https://wordpress.org) | PHP | ❌ | ✅ | GPL-2.0 | ✅ |

`ocms-go` targets the gap in the Go CMS ecosystem: actively developed, production-grade, single-binary, with a real admin UI.

## Production users

- **[ocms.tech](https://ocms.tech)** — ocms-go official site
- **[it-digest.info](https://it-digest.info)** — IT/dev news aggregation
- **[opossum.su](https://opossum.su)** — feature testbed
- **[tunisie.ru](https://tunisie.ru)** — Tunisia travel portal, migrated from PHP-Nuke
- **[ocms-demo.fly.dev](https://ocms-demo.fly.dev/)** — public demo, deployed on Fly.io with daily auto-reset

Running `ocms-go` in production? [Tell us about it.](https://github.com/olegiv/ocms-go/issues)

## Roadmap

Development priorities and progress are tracked in [oCMS Development](https://github.com/users/olegiv/projects/5), with Board and Roadmap views.
The [v0.33.0 milestone](https://github.com/olegiv/ocms-go/milestone/1) covers inline media uploads, deployment reliability and the coordinated templ/parser upgrade.
The [v1.0 milestone](https://github.com/olegiv/ocms-go/milestone/2) collects longer-term work; its final scope remains open. Neither milestone has a due date. Headlines:

- ✅ RSS / Atom feeds for published posts, categories and tags, with language-prefixed URLs
- ✅ JSON-LD structured data: Article, homepage WebSite and visible/structured breadcrumbs
- [PostgreSQL adapter alongside SQLite](https://github.com/olegiv/ocms-go/issues/212)
- ✅ Public demo — live at [ocms-demo.fly.dev](https://ocms-demo.fly.dev/), 24h auto-reset

Contributions welcome — see [CONTRIBUTING.md](CONTRIBUTING.md) and the [Good first issues](https://github.com/olegiv/ocms-go/issues) list.

---

## Features

### Content Management
- **Page Management**: Create, edit, publish, and version pages with a rich content editor
- **Video Embedding**: Embed YouTube videos in pages with responsive rendering (more providers planned)
- **Scheduled Publishing**: Schedule pages to publish at a future date/time
- **Media Library**: Upload and manage images, documents, and videos with automatic image processing
  - Automatic thumbnail and variant generation
  - Folder organization
  - Featured image support for pages
  - Upload images from the Featured, Open Graph, editor and theme pickers without leaving the form
- **Menu Builder**: Create navigation menus with drag-and-drop ordering
  - Hierarchical menu structures
  - Link to pages or external URLs
  - Multiple menu locations
- **Full-Text Search**: Built-in SQLite FTS5 search for fast content discovery
- **RSS / Atom Feeds**: Subscribe to published posts site-wide or by category/tag in each active language; summaries, stable entry IDs and HTTP revalidation. See [Feeds](docs/feeds.md).

### Taxonomy
- **Categories**: Organize content with hierarchical categories
- **Tags**: Add flat taxonomy tags to pages

### Forms
- **Form Builder**: Create contact forms, surveys, and data collection forms
  - Multiple field types (text, email, textarea, select, checkbox, radio)
  - Form submissions management
  - Read/unread status tracking
  - Email notifications

### Theme System
- **Multiple Themes**: Switch between different frontend themes
- **Theme Settings**: Configurable theme options (colors, layout, etc.)
- **Template Override**: Themes can customize page templates
- **Static Assets**: Theme-specific CSS, JavaScript, and images
- **Theme Import and Deletion**: Admin upload of validated `.tar.gz` HTML themes and removal of inactive custom themes without a restart; core themes are protected. See [Custom Themes](docs/custom-themes.md).
- **Sample Theme Archive**: Upload [Tiny Sample](examples/themes/tiny-sample.tar.gz) to try theme import and activation with a minimal HTML theme; the import card links to it, and [examples/README.md](examples/README.md) describes it.

### Module System
- **[Header and Footer Scripts](docs/snippets-module.md)** lets administrators add trusted HTML, JavaScript and styles site-wide or per translation of a Page or Post. The optional `snippets` module includes a separate preview for saved drafts.
- **Extensible Architecture**: Add custom functionality via modules
- **Module Lifecycle**: Init, routes, admin routes, and shutdown hooks
- **Module Migrations**: Modules can have their own database migrations
- **Template Functions**: Built-in modules can add custom template functions (custom modules must not — see below)
- **Active Status Toggle**: Enable/disable modules from admin UI without restart
- **Module Translations**: Modules can embed their own i18n locale files

### REST API
- **Full CRUD API**: Complete REST API for pages, media, tags, and categories
- **API Key Authentication**: Secure API access with bearer token authentication
- **Permission-Based Access**: Fine-grained permissions (read/write per resource); writes also need the key's owner to still be an editor or admin
- **Rate Limiting**: Per-key and global rate limiting
- **API Documentation**: Built-in API documentation page

### MCP Server (AI Agents)
- **Model Context Protocol endpoint**: AI agents (Claude Code, Cursor, VS Code, Codex) read site content over Streamable HTTP at `/api/mcp`
- **Official Go SDK**: Built on `modelcontextprotocol/go-sdk`, protocol versions 2024-11-05 through 2026-07-28
- **Context and draft tools**: Read published context, editorial guidance and existing media; opt-in draft authoring saves owned AI-editable drafts with revisions, retries and linked translations
- **Opt-in and key-gated**: Inactive until enabled; API keys need the `mcp:access` permission and every API key policy applies
- **Optional OAuth**: Fresh browser sign-in, MFA, scoped consent and revocation for MCP apps; off by default
- **Draft access is explicit**: General draft reads need the admin policy and `pages:read`; private authoring needs `mcp:drafts`, the authoring toggle and owned AI-editable unscheduled drafts
- **Discoverable**: Advertised in `/.well-known/mcp/server-card.json` while active

### SEO
- **Meta Tags**: Custom title, description, and keywords per page
- **Open Graph**: Full Open Graph and Twitter Card support
- **Sitemap**: Auto-generated sitemap.xml
- **Robots.txt**: Configurable robots.txt generation
- **Canonical URLs**: Set canonical URLs to avoid duplicate content
- **NoIndex/NoFollow**: Control search engine indexing per page
- **Structured Data**: Article JSON-LD, homepage WebSite markup, and accessible breadcrumbs with matching BreadcrumbList data in shipped themes

### Administration
- **User Management**: Role-based access control (admin/editor)
- **Authentication**: Secure session-based authentication with argon2id password hashing
- **Two-Factor Authentication**: Authenticator apps (TOTP) with single-use recovery codes, required for every account in production; admin reset and `ocms mfa-reset` for lost devices. See [docs/login-security.md](docs/login-security.md)
- **Account Security Page**: Every account (admin, editor or public) sets up or replaces its authenticator app, issues new recovery codes and, where a second factor is not required, turns it off at `/account/security`
- **Confirmation for Sensitive Changes**: Changes that could hand an account over (a new password or email for any user, giving or taking away the admin role, resetting another user's second factor), theme imports and switching on DB Manager or Header and Footer Scripts ask for the acting administrator's current password; wrong attempts count toward the login lockout
- **Event Logging**: Comprehensive audit trail for all actions
- **Admin Dashboard**: Modern responsive UI with HTMX and Alpine.js
  - Statistics overview
  - Recent submissions widget
  - Quick actions
  - Collapsible sidebar with persistent state
- **Cache Management**: View cache stats and clear cache
- **API Key Management**: Create and manage API keys
- **Bulk List Actions**: Multi-select and bulk delete/revoke on paged admin lists (pages, tags, users, API keys, media, and form submissions)
- **Per-Page Selector**: Choose items per page on delete-capable admin lists (URL query `per_page`, current-page state in URL only)
- **List Sorting**: Sort delete-capable admin lists by safe whitelisted columns with clear active sort highlighting (URL queries `sort` + `dir`)
- **SQLite Database**: Zero-configuration embedded database with migrations

### Multi-Language Support
- **Content Translation**: Translate pages, categories, and tags into multiple languages
- **Language Management**: Configure 2–10 character codes using lowercase ASCII letters, digits, and hyphens
- **Translation Linking**: Link content across languages for seamless switching
- **Language Switcher**: Built-in frontend component for language navigation
- **URL Prefixes**: Language-prefixed URLs (e.g., `/ru/about-us`)
- **RTL Support**: Right-to-left language support
- **Admin UI Localization**: Translatable admin interface (English + Russian included)

### Webhooks
- **Event System**: Trigger webhooks on content events (create, update, delete, publish)
- **Delivery Tracking**: Monitor delivery status and response codes
- **Retry Logic**: Exponential backoff retry for failed deliveries
- **HMAC Signatures**: Secure payloads with HMAC-SHA256 signatures
- **Custom Headers**: Add custom headers to webhook requests
- **Dead Letter Queue**: Track permanently failed deliveries
- **Event Debouncing**: Coalesce rapid-fire events to reduce webhook noise

### Import/Export
- **JSON Export**: Export site content to portable JSON format
- **ZIP Export**: Include media files in export archives
- **Selective Export**: Choose which content types to include
- **JSON Import**: Import content from JSON files
- **ZIP Import**: Restore media files from archives
- **Conflict Resolution**: Skip, overwrite, or rename on conflicts
- **Dry Run Mode**: Preview import changes before applying

### Performance
- **Caching**: In-memory caching of site config, menus, languages, sitemaps and pages
- **Redis Connection**: Optional (`OCMS_REDIS_URL`); shown in the cache admin and cleared with it, but the caches above stay per process, so instances do not share them
- **Response Compression**: Gzip compression for HTML and JSON responses
- **Graceful Shutdown**: Clean shutdown with request draining
- **Health Check**: `/health` endpoint for monitoring

## Prerequisites

Prebuilt release binaries have no external runtime dependencies beyond the operating system. Set `OCMS_SESSION_SECRET` before starting the server; see [Environment Variables](#environment-variables).

Building from source requires:

- Go 1.27.5 or later
- [Node.js 24](https://nodejs.org/) with npm for frontend dependencies
- [sqlc](https://sqlc.dev/) for SQL code generation
- [templ](https://templ.guide/) for type-safe HTML templates
- [goose](https://github.com/pressly/goose) for database migrations

## Installation

### Prebuilt binary (recommended)

Download the latest release archive for your OS and architecture, verify it
with the [GitHub CLI](https://cli.github.com/) (`gh`), then extract it; each
step runs only when the one before it worked:

```bash
v=$(gh release view --repo olegiv/ocms-go --json tagName --jq .tagName) &&
  curl -fLO "https://github.com/olegiv/ocms-go/releases/download/$v/ocms-linux-amd64.tar.gz" &&
  gh attestation verify ocms-linux-amd64.tar.gz --repo olegiv/ocms-go \
    --source-ref "refs/tags/$v" --signer-workflow olegiv/ocms-go/.github/workflows/release.yml &&
  tar -xzf ocms-linux-amd64.tar.gz &&
  ./ocms -version
```

First run — scaffold a site and start it:

```bash
./ocms init my-site
cd my-site
../ocms serve        # or put ocms on your PATH and run: ocms serve
```

`ocms init` creates `my-site/` with a `.env` (including a freshly generated
`OCMS_SESSION_SECRET` and `OCMS_MFA_KEY`) plus `data/`, `uploads/`, and
`custom/` directories.
The development scaffold seeds a default password, so `init -host` accepts
only loopback addresses or `localhost`.
On a local development site, the terminal shows both the website and admin
URLs once the server is listening. Use `../ocms serve --open` to open both
in your default browser. The URLs use the actual port, including an override
such as `OCMS_SERVER_PORT=8081` in `my-site/.env`. If no desktop browser is
available, the server keeps running. Press Ctrl+C to stop it.

`ocms serve` starts the server, reading `./.env` from the current directory.
Running `ocms` with no command is equivalent to `ocms serve`. When
`OCMS_ENV` is unset or empty after loading the environment file, the server
uses production mode and requires its production configuration.

The server applies pending database migrations when it starts. To run the
core ones without starting it, use `ocms migrate [-db <path>]
up|down|status|version`, which reads `./.env` (or the file `OCMS_ENV_FILE`
names) like `serve`; module migrations still run when the server starts.
It refuses while a server uses the database: stop the site or dev server first.
`make migrate-up`, `migrate-down` and `migrate-status` run it (add
`DB_PATH=<path>` for another database). `make migrate-create` still uses the
goose CLI, which does not know the Go migration and cannot roll it back.

Open `http://localhost:8080/admin/` and log in with
`admin@example.com` / `changeme1234`. Change the admin email and password
immediately, then stop the foreground process with `Ctrl+C`. Set
`OCMS_DO_SEED=false` in `my-site/.env`. Before serving public traffic,
set `OCMS_ENV=production` and complete the
[production configuration checklist](#upgrading-sites-with-no-ocms_env)
before restarting.

Keep `OCMS_SESSION_SECRET` stable; regenerating it invalidates active sessions.
Keep `OCMS_MFA_KEY` stable too, and back it up with the database: it seals the
authenticator-app secrets of two-factor authentication, and without it enrolled
users can sign in only with recovery codes. Someone who lost both their
authenticator and recovery codes is reset by an administrator on the user page,
or with `ocms mfa-reset [-db <path>] <email>`, which reads `./.env` like
`ocms migrate` and likewise needs the server stopped.
The generated `.env` explicitly sets `OCMS_ENV=development` for the seeded
bootstrap. An older scaffold without this setting needs it for a local
bootstrap. Production startup rejects default seeded credentials.

Available release archives:

- `ocms-linux-amd64.tar.gz`
- `ocms-linux-arm64.tar.gz`
- `ocms-darwin-arm64.tar.gz`

Every archive published after v0.28.0 carries a signed build-provenance
attestation that ties it to the release workflow run, commit and tag, which
`gh attestation verify` checks: here against the latest release's tag, so an
older genuine archive does not pass. Each release also ships
`checksums.txt`, attested the same way from v0.34.0.

From v0.34.0 every archive also contains `ocmsctl`, the deployment tool for
Ubuntu servers with Plesk that run sites under systemd. It runs on your
workstation, installs itself on the server and deploys the server's `ocms`,
so a setup takes the archive for your workstation and the one for the
server, from the same release (one archive, on a Linux workstation with the
server's architecture):
[From a release download](https://github.com/olegiv/ocms-go/blob/master/docs/deploy-ubuntu-plesk.md#from-a-release-download)
shows how to verify them and set up a server.

`go install` is not supported for the CMS binary because Go does not run the frontend asset pipeline before evaluating `//go:embed`.

### Build from source

1. Clone the repository:
   ```bash
   git clone https://github.com/olegiv/ocms-go.git
   cd ocms-go
   ```

2. Install dependencies:
   ```bash
   go mod download
   ```

3. Install required tools:
   ```bash
   go install github.com/sqlc-dev/sqlc/cmd/sqlc@latest
   go install github.com/a-h/templ/cmd/templ@v0.3.1118
   go install github.com/pressly/goose/v3/cmd/goose@latest
   ```

4. Generate code:
   ```bash
   sqlc generate
   templ generate
   ```

5. Build assets (installs npm dependencies and compiles SCSS):
   ```bash
   make assets
   ```

6. Build the production binary:
   ```bash
   make build-prod
   ```

## Upgrading sites with no `OCMS_ENV`

Set `OCMS_ENV` explicitly before upgrading (I-10). Unset or empty selects
production. Only `development`, `staging` and `production` are accepted.
Other values fail startup. Use `development` for local-only sites. The
checks below apply to staging and production.

- **Page HTML:** The production startup audit rejects suspicious markup in
  any stored page, including drafts. Remove or replace flagged markup such
  as legacy iframes or inline SVG before switching modes. The frontend
  sanitizes legacy bodies at render time. An editor save can persist the
  sanitized body even when the title is the only field you changed. Review
  the result and back up the database before saving.
- **Public forms:** Configure an active CAPTCHA verifier even if the database
  has no public forms. Each active public form needs a CAPTCHA field.
  With the production requirement enabled, missing verification or fields
  cause startup to refuse.
- **API keys:** Replace keys with no expiry or a lifetime above the
  production default of 90 days, measured from creation to expiry. Such
  keys are rejected at authentication. Every key also needs at least one
  per-key source CIDR. Check all active keys and the global API allowlist.
- **Sign-in and MFA.** Existing sessions end on upgrade because session
  tokens are now hashed in storage. Staging and production use a Secure
  `__Host-session` cookie and HSTS. Set up HTTPS before switching. By default,
  accounts must pass MFA at sign-in and enroll if needed.
- **Outbound integrations:** Startup refuses non-HTTPS URLs for active
  webhooks, scheduled HTTP tasks and embed providers. Set
  `OCMS_WEBHOOK_FORM_DATA_MODE` to `redacted` or `none`. The production
  defaults refuse `full` at startup.
- **Production prerequisites:** Supply a strong session secret and MFA key.
  Configure `OCMS_TRUSTED_PROXIES`, `OCMS_API_ALLOWED_CIDRS` and the allowlists
  required by enabled integrations such as webhooks, embeds and migration.
  Keep seeding disabled and rotate any default admin credentials.
- **Custom themes (L-7):** Production and staging CSP omit `'unsafe-eval'`.
  Use the shipped Alpine CSP build, convert unsupported expressions and
  update any integrity hash pinned to the previous Alpine asset. See
  [custom theme scripting](docs/custom-themes.md).

## Upgrading Event Log retention

Older releases kept Event Log records indefinitely. After upgrade, recognized
diagnostics older than 90 days are eligible for deletion on the first cleanup
run. Security and audit records and unclassified events are kept by default.
Take a database backup before upgrading if you need the old diagnostics.
Set `OCMS_EVENT_CLEANUP_ENABLED=false` before restarting to keep all events,
or set either window to `0` to keep that class. Recovering deleted events
requires a backup. SQLite reuses the freed pages inside the existing database
file. See [Event Log retention](docs/scheduler.md#event-log-retention) for
the policy and how to reclaim disk space.

## Environment Variables

The R1.7 OAuth retention job has a fixed, bounded
[maintenance policy](docs/connected-apps.md#retention-policy), with no new
environment setting. It runs independently of `OCMS_OAUTH_ENABLED`; that flag
controls the issuer, not cleanup of previously stored evidence.

| Variable | Description | Default | Required |
|----------|-------------|---------|----------|
| `OCMS_SESSION_SECRET` | Required server secret, validated at startup; nothing is keyed with it today: sessions are stored server-side and CSRF protection checks Fetch metadata headers (min 32 bytes; placeholder values from example files are refused, and the public test-suite secret is refused in production) | - | Yes |
| `OCMS_MFA_KEY` | Seals the TOTP secrets of two-factor authentication at rest (min 32 bytes, distinct from `OCMS_SESSION_SECRET`; same placeholder and entropy checks). Unset: nobody can enroll an authenticator app, and enrolled users can sign in only with recovery codes. Back it up with the database | - | In production, unless `OCMS_REQUIRE_MFA=false` |
| `OCMS_REQUIRE_MFA` | Every account (admin, editor and public) must pass a second factor at login; accounts without one set it up at their next sign-in, and sessions that started without one are signed out. Needs `OCMS_MFA_KEY`; ignored in demo mode (see `docs/login-security.md`) | `false` (`true` in production when unset) | No |
| `OCMS_DB_PATH` | Path to SQLite database file | `./data/ocms.db` | No |
| `OCMS_ENV_FILE` | Env file to read instead of `./.env` (site instance mode; `site.mk` sets it to the site's `.env`). The server and `ocms migrate` refuse to start if it is missing, unreadable or does not parse; a `./.env` that does not parse is refused too, a missing one ignored. Variables already in the environment win over the file | `./.env` | No |
| `OCMS_SERVER_HOST` | Server host address | `localhost` | No |
| `OCMS_SERVER_PORT` | Server port number | `8080` | No |
| `OCMS_ENV` | Environment mode (`development`, `staging` or `production`). Unset or empty uses production. An unrecognized value fails startup. `staging` and `production` apply the secure defaults, startup refusals and secret checks | `production` | No |
| `OCMS_LOG_LEVEL` | Log level (`debug`/`info`/`warn`/`error`) | `info` | No |
| `OCMS_ERROR_LOG_PATH` | Path for a separate error log file (5xx/ERROR+ also go to stdout) | - | No |
| `OCMS_EVENT_CLEANUP_ENABLED` | Register automatic and manual Event Log cleanup | `true` | No |
| `OCMS_EVENT_DIAGNOSTIC_RETENTION_DAYS` | Retain recognized diagnostics for 0–36500 days (0 keeps them indefinitely) | `90` | No |
| `OCMS_EVENT_AUDIT_RETENTION_DAYS` | Retain classified security and audit records for 0–36500 days (0 keeps them indefinitely) | `0` | No |
| `OCMS_CUSTOM_DIR` | Directory for custom themes (custom modules are compiled in) | `./custom` | No |
| `OCMS_ACTIVE_THEME` | Active theme (overrides DB/admin setting) | `default` | No |
| `OCMS_SITE_URL` | Full site URL written into site config on startup (overrides DB/admin setting). Required for RSS/Atom feeds, the sitemap and agent-discovery documents, which answer 503 while it is unset. Must be scheme and host only, e.g. `https://example.com` — a path, query, fragment, credentials or an out-of-range port fails startup, because routes are served from the root | - | No |
| `OCMS_OAUTH_ENABLED` | Enable the MCP OAuth server; requires canonical OCMS_SITE_URL (HTTPS outside development loopback) | `false` | No |
| `OCMS_OAUTH_CIMD_ALLOWED_HOSTS` | Exact HTTPS client metadata host allowlist: bare lowercase hostnames, comma or space separated; unset uses the default, set empty allows no live discovery (pre-registered clients and DCR only) | `claude.ai,chatgpt.com` | No |
| `OCMS_OAUTH_PRE_REGISTERED_CLIENTS` | JSON array of owner-reviewed public client metadata; at most 20 documents / 64 KiB | Empty | No |
| `OCMS_OAUTH_ALLOW_DCR` | Allow bounded public-client dynamic registration | `false` | No |
| `OCMS_OAUTH_DCR_INITIAL_ACCESS_TOKEN` | Require a separate bearer credential for new dynamic client registrations. Generate with `openssl rand -hex 32`. An invalid value fails startup even with OAuth off. | Empty | No |
| `OCMS_OAUTH_ACCESS_TTL` | OAuth access lifetime in seconds (60–86400) | `3600` | No |
| `OCMS_OAUTH_REFRESH_TTL_DAYS` | Absolute rotating refresh-family lifetime (1–90 days) | `30` | No |
| `OCMS_PREVIEW_LINK_TTL_HOURS` | Preview share-link lifetime in hours. Values outside 1–24 fail startup. Issuer credential expiry can shorten the lifetime. | `24` | No |
| `OCMS_AI_DISABLED` | Disable draft authoring while retaining normal content reads | `false` | No |
| `OCMS_DO_SEED` | Seed database with default admin and config | `false` | No |
| `OCMS_SEED_ADMIN_PASSWORD` | Password for the admin `OCMS_DO_SEED` creates instead of the documented default (min 12 characters) | - | No |
| `OCMS_REQUIRE_SEED_ADMIN_PASSWORD` | Refuse to seed without `OCMS_SEED_ADMIN_PASSWORD` (the Fly staging bootstrap sets it) | `false` | No |
| `OCMS_CACHE_TTL` | TTL in seconds for the Redis (or fallback) cache, which the caches do not use yet; the in-memory caches have fixed TTLs | `3600` | No |
| `OCMS_REDIS_URL` | Redis URL; the connection shows in the cache admin, but the caches stay in memory per process | - | No |
| `OCMS_CACHE_PREFIX` | Redis key prefix | `ocms:` | No |
| `OCMS_CACHE_MAX_SIZE` | Max entries for the fallback memory cache, which the caches do not use yet | `10000` | No |
| `OCMS_HCAPTCHA_SITE_KEY` | hCaptcha site key for login protection | - | No |
| `OCMS_HCAPTCHA_SECRET_KEY` | hCaptcha secret key for login protection | - | No |
| `OCMS_HCAPTCHA_DISABLED` | Force-disable hCaptcha regardless of database settings | `false` | No |
| `OCMS_GEOIP_DB_PATH` | Path to GeoLite2-Country.mmdb for country detection | - | No |
| `OCMS_UPLOADS_DIR` | Directory for uploaded media files | `./uploads` | No |
| `OCMS_TRUSTED_PROXIES` | Trusted reverse-proxy CIDRs/IPs; forwarding headers are ignored unless peer is trusted | - | No |
| `OCMS_REQUIRE_TRUSTED_PROXIES` | Fail startup in production if trusted proxy CIDRs/IPs are not configured | `false` (`true` in production when unset) | No |
| `OCMS_API_ALLOWED_CIDRS` | Global source CIDRs/IPs allowed to use API keys | - | No |
| `OCMS_REQUIRE_API_ALLOWED_CIDRS` | Fail startup in production, and API key auth elsewhere, when global API source CIDRs are not configured | `false` (`true` in production when unset) | No |
| `OCMS_REQUIRE_API_KEY_EXPIRY` | Require API keys to have expiration timestamps | `false` (`true` in production when unset) | No |
| `OCMS_REQUIRE_API_KEY_SOURCE_CIDRS` | Require API keys to have per-key source CIDR restrictions | `false` (`true` in production when unset) | No |
| `OCMS_REVOKE_API_KEY_ON_SOURCE_IP_CHANGE` | Deactivate API keys when source IP changes and the key has no per-key CIDRs | `false` (`true` in production when unset) | No |
| `OCMS_API_KEY_MAX_TTL_DAYS` | Maximum API key lifetime in days (`0` disables, max `365`) | `0` (`90` in production when unset) | No |
| `OCMS_EMBED_ALLOWED_ORIGINS` | Allowed browser origins for public embed proxy routes; required for working browser embed requests in production | - | No |
| `OCMS_EMBED_ALLOWED_UPSTREAM_HOSTS` | Allowed upstream hosts for embed provider API endpoints | - | No |
| `OCMS_REQUIRE_EMBED_ALLOWED_ORIGINS` | Fail startup in production if embed proxy is active without origin allowlist | `false` (`true` in production when unset) | No |
| `OCMS_REQUIRE_EMBED_ALLOWED_UPSTREAM_HOSTS` | Fail startup in production if embed proxy is active without upstream host allowlist | `false` (`true` in production when unset) | No |
| `OCMS_EMBED_PROXY_TOKEN` | Secret used to mint short-lived signed embed proxy tokens; required for active embed proxy in production | - | No |
| `OCMS_REQUIRE_EMBED_PROXY_TOKEN` | Enforce embed proxy token requirement in non-production too | `false` | No |
| `OCMS_REQUIRE_HTTPS_OUTBOUND` | Require HTTPS for outbound integration URLs | `false` (`true` in production when unset) | No |
| `OCMS_REQUIRE_FORM_CAPTCHA` | Require captcha on all public form submissions | `false` (`true` in production when unset) | No |
| `OCMS_WEBHOOK_FORM_DATA_MODE` | `form.submitted` payload data mode (`redacted`/`none`/`full`) | `redacted` | No |
| `OCMS_REQUIRE_WEBHOOK_FORM_DATA_MINIMIZATION` | Fail startup in production when form webhook payload mode is `full` | `false` (`true` in production when unset) | No |
| `OCMS_WEBHOOK_ALLOWED_HOSTS` | Allowed destination hosts for active webhook deliveries (exact hostname match) | - | No |
| `OCMS_REQUIRE_WEBHOOK_ALLOWED_HOSTS` | Fail startup in production when active webhooks exist without destination host allowlist | `false` (`true` in production when unset) | No |
| `OCMS_MIGRATOR_ALLOWED_DB_HOSTS` | Allowed source-database hosts for the Migrator module (bare hostnames or IPs, no port). Empty = no restriction; migrator routes are admin-only regardless (see `docs/migrator-module.md`) | - | No |
| `OCMS_REQUIRE_MIGRATOR_ALLOWED_DB_HOSTS` | Fail startup in production when the Migrator module is active without a source-database host allowlist | `false` (`true` in production when unset) | No |
| `OCMS_MIGRATOR_ALLOWED_FILE_ROOTS` | Comma-separated absolute roots from which the Migrator may read local media. `DRUPAL_FILES`, `ELEFANT_FILES` and `PHPNUKE_FILES` are also trusted roots; media import fails closed when none are configured | - | No |
| `OCMS_SANITIZE_PAGE_HTML` | Sanitize page HTML on save and before rendering to visitors; keeps the editor's value-checked inline formatting | `false` (`true` in production when unset) | No |
| `OCMS_REQUIRE_SANITIZE_PAGE_HTML` | Fail startup in production if page HTML sanitization is disabled | `false` (`true` in production when unset) | No |
| `OCMS_BLOCK_SUSPICIOUS_PAGE_HTML` | Reject page writes containing suspicious HTML patterns | `false` (`true` in production when unset) | No |
| `OCMS_REQUIRE_BLOCK_SUSPICIOUS_PAGE_HTML` | Fail startup in production when suspicious page markup blocking is disabled or existing pages contain suspicious markers | `false` (`true` in production when unset) | No |
| `OCMS_HSTS_PRELOAD` | Append `; preload` to the HSTS header in production; only enable after submitting to the HSTS preload list (see `docs/reverse-proxy.md`) | `false` | No |
| `OCMS_DEMO_MODE` | Enable demo content seeding (users, pages, media) | `false` | No |

## Development

### Quick Start

```bash
# Opt into development for local runs
export OCMS_ENV=development
export OCMS_SESSION_SECRET="$(openssl rand -base64 32)"

# Install repository-managed git hooks (run once per clone)
make install-hooks

# Run with asset compilation
make dev

# Or run without rebuilding assets
make run
```

### Available Make Commands

| Command | Description |
|---------|-------------|
| `make dev` | Build assets and run development server |
| `make run` | Run development server (no asset build) |
| `make stop` | Stop development server on port 8080 |
| `make restart` | Stop and restart development server |
| `make build` | Build binary to `bin/ocms` |
| `make build-prod` | Build optimized binary (stripped, trimmed) |
| `make build-linux-amd64` | Cross-compile no-cgo Linux AMD64 binary |
| `make build-linux-arm64` | Cross-compile no-cgo Linux ARM64 binary |
| `make build-darwin-arm64` | Cross-compile no-cgo macOS ARM64 binary |
| `make build-all-platforms` | Build no-cgo Linux AMD64/ARM64 and macOS ARM64 binaries |
| `make test` | Run the project Go suite, excluding the top-level `output/` artifact directory |
| `make clean` | Remove build artifacts |
| `make clean-db` | Remove database files |
| `make migrate-up` | Apply pending migrations (`ocms migrate up`) |
| `make migrate-down` | Rollback last migration (`ocms migrate down`) |
| `make migrate-status` | Show migration status (`ocms migrate status`) |
| `make migrate-create` | Create new migration file |
| `make assets` | Install npm deps and compile SCSS |
| `make sqlc` | Regenerate sqlc code from SQL queries |
| `make templ` | Regenerate templ Go code from `.templ` files |
| `make build-ctl` | Build `ocmsctl`, the deployment tool, for this machine and the server |
| `make server-setup HOST=...` | Install or update `ocmsctl` on a server and prepare it |
| `make deploy HOST=... SITES="..." RELEASE=vX.Y.Z\|local` | Build, upload, install and restart sites behind a health check; `RELEASE=local` deploys the working tree as it is ([guide](docs/deploy-ubuntu-plesk.md)) |
| `make server-migrate HOST=... [LAYOUT=...]` | Move a shell-script server onto `ocmsctl`, optionally into a layout |
| `make server-layout HOST=... LAYOUT=separate\|shared` | Give every site its own track, or put sites on one shared file ([layouts](docs/deploy-ubuntu-plesk.md#layouts)) |
| `make pull HOST=... SITE=...` | Copy a scrubbed production snapshot into this checkout |
| `make commit-prepare` | Test the staged tree and draft a message from its diff |
| `make commit-do` | Recheck the prepared tree and approve the commit in a terminal |
| `make code-quality` | Proxy to Claude slash command `/code-quality` |
| `make security-audit` | Run a report-only Claude audit and save it under `.audit/` |
| `make commit-prepare-local` | Run the test gate, then draft a commit message locally |
| `make commit-do-local` | Commit the staged files with the drafted message after the test gate |
| `make code-quality-local` | Run local code quality shell script (`golangci-lint`, `nilaway`, `go test`) |
| `make security-audit-local` | Run local security audit shell script (writes to `.audit/`) |
| `make install-hooks` | Configure git to use repository-managed hooks from `.githooks` |
| `make check-no-absolute-paths` | Fail if tracked files contain local absolute paths (`/Users/...`, `/home/...`, `C:\Users\...`) |

### Default Admin Credentials

On first run with `OCMS_DO_SEED=true`, the application seeds a default admin user:
- **Email**: admin@example.com
- **Password**: changeme1234

Set `OCMS_SEED_ADMIN_PASSWORD` to seed that account with your own password
instead, for example on a first boot reachable from other hosts.

Change these credentials immediately after first login. Where a second factor
is required (`OCMS_REQUIRE_MFA`, on by default in production), every account,
the seeded admin included, sets up an authenticator app at its first sign-in
and is shown ten single-use recovery codes to keep. Seeding never
recreates `admin@example.com` while any administrator account exists, so a
renamed or replaced admin is not brought back by a restart with
`OCMS_DO_SEED=true`.

### Demo Mode

With `OCMS_DEMO_MODE=true` (requires `OCMS_DO_SEED=true`), additional demo content is seeded including sample pages, categories, tags, media, and menu items. Two demo users are created:

- **Admin** (`demo@example.com`). Follow the back-office link in the demo banner and choose **Fill demo credentials** on the sign-in page. The password changes on every startup. Demo mode also replaces the default admin password if it is still `changeme1234`.
- **Editor**: editor@example.com / demo1234demo

See [docs/demo-deployment.md](docs/demo-deployment.md) for Fly.io deployment and demo configuration details.

## Docker

### Quick Start with Docker

```bash
# Clone the repository
git clone https://github.com/olegiv/ocms-go.git
cd ocms-go

# Start with Docker Compose (generates session secret automatically)
OCMS_ENV=development OCMS_SESSION_SECRET=$(openssl rand -base64 32) OCMS_DO_SEED=true docker compose up -d

# View logs
docker compose logs -f ocms
```

Access the admin panel at http://localhost:8080/admin with:
- **Email**: admin@example.com
- **Password**: changeme1234

The image defaults to `OCMS_ENV=production`, which refuses `OCMS_DO_SEED=true`
and fails to start without `OCMS_TRUSTED_PROXIES` and `OCMS_API_ALLOWED_CIDRS`,
so this first, seeded run sets `OCMS_ENV=development`. Change the admin
credentials before starting in production: production startup refuses to run
while the default seeded credentials are active. A production container also
needs, in a `.env` file beside `docker-compose.yml`: `OCMS_TRUSTED_PROXIES`,
`OCMS_API_ALLOWED_CIDRS`, `OCMS_MFA_KEY` (or `OCMS_REQUIRE_MFA=false`),
`OCMS_EMBED_PROXY_TOKEN` while the Embed module is
active (it is on a fresh install), and the hCaptcha keys or
`OCMS_REQUIRE_FORM_CAPTCHA=false`. Compose passes the container every variable
the app reads except the listen address, the port and the `/app` paths, which
it fixes.

The port is published on `127.0.0.1` only. Set `OCMS_PUBLISH_ADDRESS=0.0.0.0`
when a reverse proxy on another host, or a container that uses the host's
address, has to reach it. The container runs with `no-new-privileges` and only
the `CHOWN`, `DAC_READ_SEARCH`, `SETUID` and `SETGID` capabilities its
entrypoint needs to fix volume ownership and drop to the `ocms` user; the
switch to `ocms` clears them. The image filesystem is read-only: the app
writes only to its volumes, temporary files go to `TMPDIR=/app/data/tmp` on
the data volume, and `/tmp` is a small tmpfs.

### Docker Commands

| Command | Description |
|---------|-------------|
| `docker compose up -d` | Start oCMS |
| `docker compose --profile redis up -d` | Start with a Redis container |
| `docker compose down` | Stop services |
| `docker compose logs -f ocms` | View logs |
| `docker compose build --pull ocms && docker compose up -d` | Rebuild local image and restart |

### Volume Mounts

| Volume | Container Path | Purpose |
|--------|----------------|---------|
| `ocms_data` | `/app/data` | SQLite database |
| `ocms_uploads` | `/app/uploads` | Media uploads |
| `./custom` | `/app/custom` | Custom themes and modules |

### Building the Docker Image

Docker builds use the repository source and generate `web/static/dist` inside the
builder stage. GitHub release archives are for binary installs and are not used
by Docker Compose.

```bash
# Build with version info
docker build \
  --build-arg VERSION=$(git describe --tags --always) \
  --build-arg GIT_COMMIT=$(git rev-parse --short HEAD) \
  --build-arg BUILD_TIME=$(date -u +%Y-%m-%dT%H:%M:%SZ) \
  -t ocms:latest .
```

### Production Configuration

Create a `.env` file for production:

```bash
OCMS_SESSION_SECRET=your-secure-secret-key-at-least-32-bytes
# Seals two-factor secrets; production requires a second factor for every account
OCMS_MFA_KEY=your-secure-mfa-key-at-least-32-bytes
OCMS_ENV=production
OCMS_DO_SEED=false
OCMS_ACTIVE_THEME=default
OCMS_TRUSTED_PROXIES=127.0.0.1/32,10.0.0.0/8
OCMS_API_ALLOWED_CIDRS=203.0.113.0/24

# Hardened embed proxy baseline (when embed module/provider is enabled)
# Origin matching is exact (scheme + host). Include all real hostnames.
OCMS_EMBED_ALLOWED_ORIGINS=https://example.com,https://www.example.com
OCMS_EMBED_ALLOWED_UPSTREAM_HOSTS=api.dify.ai
OCMS_REQUIRE_EMBED_ALLOWED_ORIGINS=true
OCMS_REQUIRE_EMBED_ALLOWED_UPSTREAM_HOSTS=true
OCMS_EMBED_PROXY_TOKEN=replace-with-embed-proxy-token
OCMS_WEBHOOK_ALLOWED_HOSTS=hooks.example.com,events.example.com

# Required when OCMS_REQUIRE_FORM_CAPTCHA is enabled (enabled by default in production)
OCMS_HCAPTCHA_SITE_KEY=your-site-key
OCMS_HCAPTCHA_SECRET_KEY=your-secret-key

# Optional: Redis connection (the caches stay in memory per process)
OCMS_REDIS_URL=redis://redis:6379/0
```

Then start with:
```bash
docker compose --profile redis up -d
```

## Project Structure

```
ocms-go/
├── cmd/ocms/             # Application entry point
├── docs/                 # Documentation
│   ├── multi-language.md # Multi-language guide
│   ├── webhooks.md       # Webhooks configuration
│   ├── import-export.md  # Import/export guide
│   └── reverse-proxy.md  # Nginx/Apache/NPM setup
├── internal/
│   ├── auth/             # Password hashing utilities
│   ├── cache/            # Caching layer (memory + Redis)
│   ├── config/           # Configuration loading
│   ├── handler/          # HTTP handlers
│   │   └── api/          # REST API handlers
│   ├── i18n/             # Internationalization (admin UI)
│   ├── imaging/          # Image processing (thumbnails, variants)
│   ├── middleware/       # HTTP middleware (auth, API, rate limiting)
│   ├── model/            # Domain models
│   ├── module/           # Module system (registry, hooks)
│   ├── render/           # Template rendering
│   ├── scheduler/        # Cron-based task scheduler
│   ├── seo/              # SEO utilities (sitemap, robots.txt, meta)
│   ├── service/          # Business logic (media, menus, forms)
│   ├── session/          # Session management
│   ├── store/            # Database layer (sqlc generated)
│   │   ├── migrations/   # Goose SQL migrations
│   │   └── queries/      # sqlc query definitions
│   ├── theme/            # Theme loading and management
│   ├── themes/           # Embedded core themes (default, developer)
│   ├── transfer/         # Import/export functionality
│   ├── util/             # Utility functions (slug generation)
│   └── webhook/          # Webhook system
├── modules/              # Custom modules directory
│   └── example/          # Example module implementation
├── custom/               # User content (mostly gitignored — see custom/README.md)
│   ├── themes/           # Custom themes (override or extend core)
│   └── modules/          # Custom modules (see Custom Modules below)
├── web/
│   ├── static/           # Static assets (CSS, JS)
│   │   └── scss/         # SCSS source files
│   └── templates/        # HTML templates
│       ├── admin/        # Admin panel templates
│       ├── api/          # API documentation templates
│       ├── auth/         # Login/logout templates
│       ├── errors/       # Error pages (404, 403, 500)
│       ├── layouts/      # Base layouts
│       └── partials/     # Reusable components
├── uploads/              # Media uploads directory
├── scripts/              # Build scripts
├── Makefile              # Development commands
├── site.mk               # Shared make targets for site instances (see below)
├── package.json          # npm dependencies (htmx, alpine.js)
└── sqlc.yaml             # sqlc configuration
```

## REST API

The CMS provides a RESTful API for programmatic access to content.

### Authentication

API requests require a Bearer token in the Authorization header:

```bash
curl -H "Authorization: Bearer your-api-key" http://localhost:8080/api/v2/pages
```

Create API keys in the admin panel under **Settings > API Keys**.

The REST surface is `/api/v2`. The OpenAPI 3.1 spec is generated from Go types via [huma](https://huma.rocks/) and served live at `/api/v2/openapi.json` (or `.yaml`). Swagger UI is available at `/api/v2/docs`.

### Endpoints

| Method | Endpoint | Description | Auth |
|--------|----------|-------------|------|
| GET | `/api/v2/status` | API status | Public |
| GET | `/api/v2/auth` | Inspect the calling API key | Required |
| GET | `/api/v2/pages` | List pages | Optional |
| GET | `/api/v2/pages/{id}` | Get page by ID | Optional |
| GET | `/api/v2/pages/slug/{slug}` | Get page by slug | Optional |
| POST | `/api/v2/pages` | Create page | Required |
| PUT | `/api/v2/pages/{id}` | Update page | Required |
| DELETE | `/api/v2/pages/{id}` | Delete page | Required |
| GET | `/api/v2/media` | List media | Optional |
| GET | `/api/v2/media/{id}` | Get media by ID | Optional |
| POST | `/api/v2/media` | Upload a single file | Required |
| POST | `/api/v2/media/batch` | Upload multiple files | Required |
| PUT | `/api/v2/media/{id}` | Update media metadata | Required |
| DELETE | `/api/v2/media/{id}` | Delete media | Required |
| GET | `/api/v2/tags` | List tags | Public |
| POST | `/api/v2/tags` | Create tag | Required |
| PUT | `/api/v2/tags/{id}` | Update tag | Required |
| DELETE | `/api/v2/tags/{id}` | Delete tag | Required |
| GET | `/api/v2/categories` | List categories (tree or flat) | Public |
| POST | `/api/v2/categories` | Create category | Required |
| PUT | `/api/v2/categories/{id}` | Update category | Required |
| DELETE | `/api/v2/categories/{id}` | Delete category | Required |
| GET | `/api/v2/openapi.json` | OpenAPI 3.1 spec (JSON) | Public |
| GET | `/api/v2/openapi.yaml` | OpenAPI 3.1 spec (YAML) | Public |
| GET | `/api/v2/docs` | Swagger UI | Public |
| GET | `/health` | Health check | Public |

### Response Format

```json
{
  "data": { ... },
  "meta": {
    "total": 100,
    "page": 1,
    "per_page": 20
  }
}
```

### Error Format

```json
{
  "error": {
    "code": "validation_error",
    "message": "Validation failed",
    "details": { "title": "Title is required" }
  }
}
```

## MCP Server

The opt-in **MCP Server** module provides content reads and gated draft
authoring over the [Model Context Protocol](https://modelcontextprotocol.io).
Enable it in **Admin > Modules** and connect with an API key holding
`mcp:access` or an OAuth grant with that scope when OAuth is enabled.
The admin page at `/admin/mcp` shows the endpoint, client snippets, the
tool catalog, and the draft access, authoring, link policy and instructions
settings. The command below uses an API key.

```bash
claude mcp add --transport http ocms https://example.com/api/mcp \
  --header "Authorization: Bearer <YOUR_API_KEY>"
```

| Tool | Purpose |
|------|---------|
| `get_site_info` | Site name, URL, languages, and what the key may access |
| `search_pages` | Full-text search with excerpts |
| `list_pages` / `get_page` | Browse pages; read one by id or slug as HTML or Markdown |
| `list_media` / `get_media` | Media library items; `get_media` adds image variants, folder, and translations |
| `list_tags` / `get_tag` | Tags with usage counts |
| `list_categories` / `get_category` | Category tree or flat list |

Draft authoring is off by default. Enable it in Admin → MCP Server and grant
`mcp:access` plus `mcp:drafts` to create/update owned AI-editable drafts or
linked translations. Writes use stable UUID request IDs, revisions and existing
taxonomy/media; agents cannot publish or delete. Saves return editor-session
revision-pinned preview URLs. Explicit expiring share links and review panels
are available in R1.6; see [editorial review](docs/editorial-review.md) and
[draft authoring](docs/draft-authoring.md) for contracts and safeguards.
Set `OCMS_OAUTH_ENABLED=true` and a canonical HTTPS `OCMS_SITE_URL` for browser
authorization alongside API keys. Manage and revoke connections from
`/account/connected-apps` or, as an administrator, from `/admin/mcp`.
The global `OCMS_API_ALLOWED_CIDRS` allowlist and per-key source CIDRs
apply to API keys. OAuth bearers use separate account and scope checks.
R1.7 adds [connected-app management and bounded OAuth retention](docs/connected-apps.md),
plus an [oCMS author workflow](docs/skills/ocms-author/SKILL.md).
The [staging acceptance record](docs/launch/r17-acceptance.md) identifies the
latest verified build and the builds used for native Desktop reconnect,
translation review, demo publication and recording. See the
[release decisions](docs/launch/release-decisions.md) for sign-off.
See [docs/mcp-module.md](docs/mcp-module.md) for visibility rules, limits and logging.

## Theme Development

Core themes (`default`, `developer`) are embedded in the binary. To create a custom theme, add a directory in `custom/themes/`:

```
custom/themes/my-theme/
├── theme.json          # Theme configuration
├── templates/
│   ├── layouts/
│   │   └── base.html   # Base layout
│   ├── pages/
│   │   ├── home.html   # Homepage template
│   │   ├── page.html   # Single page template
│   │   └── 404.html    # Not found page
│   └── partials/
│       ├── header.html
│       └── footer.html
└── static/
    ├── css/
    └── js/
```

To override an embedded theme, create a custom theme with the same name:
```
custom/themes/default/    # Overrides the embedded 'default' theme
```

Custom themes with the same name as core themes take priority.

### theme.json

```json
{
  "name": "My Theme",
  "version": "1.0.0",
  "author": "Your Name",
  "description": "A custom theme",
  "settings": [
    {
      "key": "primary_color",
      "label": "Primary Color",
      "type": "color",
      "default": "#3b82f6"
    }
  ]
}
```

## Module Development

Create custom modules to extend functionality:

```go
package mymodule

import (
    "database/sql"
    "embed"

    "github.com/olegiv/ocms-go/internal/module"
    "github.com/go-chi/chi/v5"
)

//go:embed locales
var localesFS embed.FS

type MyModule struct {
    module.BaseModule
}

func New() *MyModule {
    return &MyModule{
        BaseModule: module.NewBaseModule("mymodule", "1.0.0", "My custom module"),
    }
}

func (m *MyModule) RegisterRoutes(r chi.Router) {
    r.Get("/my-endpoint", m.handleEndpoint)
}

func (m *MyModule) Migrations() []module.Migration {
    return []module.Migration{
        {
            Version:     1,
            Description: "Create my_table",
            Up: func(db *sql.DB) error {
                _, err := db.Exec("CREATE TABLE my_table (...)")
                return err
            },
        },
    }
}

// TranslationsFS returns embedded locale files for i18n support
func (m *MyModule) TranslationsFS() embed.FS {
    return localesFS
}
```

Add self-registration in `register.go`:

```go
package mymodule

import "github.com/olegiv/ocms-go/internal/module"

func init() {
    module.RegisterCustomModule(New())
}
```

Then add a registration file — one per module, never a shared list:

```go
// custom/modules/imports_mymodule.go
package modules

import _ "github.com/olegiv/ocms-go/custom/modules/mymodule"
```

**Do not add template functions.** `AllTemplateFuncs()` returns funcs from
*active* modules only, while `html/template` resolves names at *parse* time — so
a theme calling one fails to parse on the next restart after the module is
deactivated, and an unparseable theme is silently dropped rather than erroring.
Avoiding that needs a no-op placeholder in `internal/render/render.go`, which is
a core edit. Expose data over a route instead; `custom/modules/bookmarks/` shows
the shape with `GET /bookmarks?favorites=1`.

See `docs/custom-modules.md` for the full guide and `custom/modules/bookmarks/` for a working example.

### Module Translations

Modules can embed their own translation files:

```
mymodule/
├── module.go
├── handlers.go
└── locales/
    ├── en/
    │   └── messages.json
    └── ru/
        └── messages.json
```

Translation keys should be prefixed with the module name (e.g., `mymodule.title`).

### Module Active Status

Modules can be enabled/disabled from the admin UI at **Admin > Modules**. When a module is disabled:
- Public routes return 404
- Admin routes redirect to the modules list
- Template functions are not registered
- The module remains initialized but inactive

### Site instances

Several sites can share one checkout of oCMS, each a small repository holding
only its own `custom/themes/`, `custom/modules/`, environment and target settings,
with `core` symlinked here. Their entire build is shared — the site Makefile is
usually one line:

```make
include core/site.mk
```

That provides `dev`, `run`, `build`, `build-prod`, the three cross-builds,
`test`, `migrate-*`, `sync-modules` and `clean-modules`. Run `make help` in the
site repo for the full list, and override variables *before* the include.

`sync-modules` copies the site's Go modules into this tree so the compiler can
see them. Things worth knowing about it:

- **It adds to the working tree.** A shared binary must carry the modules for all
  sites that use it. `make clean-modules` removes a site's own copies.
- **Ownership is tracked** in `custom/modules/.owners`, so a module you delete
  from your site repo is removed here on your next sync, and two sites picking
  the same module name is an error rather than a silent overwrite.
- **`.templ` files are generated in the site repo** before copying, so `make dev`
  and `make build` cannot disagree about the generated output.
- **Targets that touch this tree hold a lock** (`.site-build.lock`), so two sites
  cannot build into it at once.
- **Tagged site builds use an isolated checkout.** `make deploy RELEASE=TAG`
  uses core's controller to build the site artifact with the site's committed
  modules and deploy it to its release track. For a shared binary built from a
  fresh checkout, sync modules from the sites that will use it, or build an
  exact tag from core with `MODULES_FROM=../site`.

Set `OCMS_DB_PATH` in each site's `.env`; it and `OCMS_CUSTOM_DIR` /
`OCMS_UPLOADS_DIR` are resolved against the site directory, because `dev` and
`run` execute from this checkout. The targets that run, stop or migrate the
site's server (`dev`, `run`, `stop`, `restart`, `migrate-*`) stop when the site
`.env` is missing rather than fall back to `data/ocms.db` and port 8080.

See [docs/custom-modules.md](docs/custom-modules.md#modules-in-a-multi-site-deployment)
for the full rationale.

## Testing

Run all project tests. The package selector skips the top-level `output/`
directory so local verification artifacts do not enter the test suite.

```bash
OCMS_SESSION_SECRET='test-secret-key-32-bytes-long!!!' ./scripts/with-go-packages.sh go test -count=1
```

Add `-v` for verbose output.

```bash
OCMS_SESSION_SECRET='test-secret-key-32-bytes-long!!!' ./scripts/with-go-packages.sh go test -count=1 -v
```

Run tests for a specific package:
```bash
OCMS_SESSION_SECRET='test-secret-key-32-bytes-long!!!' go test -count=1 -v ./internal/store/...
```

The Go CI workflow runs the Chrome regressions as part of the test gate.
To run the same gate locally, install Google Chrome, then run:

```bash
make assets
OCMS_TEST_BROWSER=1 ./scripts/test-gate.sh
```

To test a candidate Git tree, run
`OCMS_TEST_BROWSER=1 ./scripts/codex/test-snapshot.sh <tree>`. The snapshot
builds its own assets and uses the CLI bundled with its locked Playwright
release. The local gate runs browser tests when browser mode is enabled.

Check for vulnerabilities:
```bash
govulncheck ./...
```

### Blog pagination and Rattle

If three posts share a publication time, which two belong on the first
page? oCMS puts the higher IDs first. The [Rattle reference](internal/store/testdata/rattle/README.md)
proves which eligible ID belongs in each position. Go and SQLite serve
the blog. Running oCMS and its ordinary tests requires no Rattle installation.

The [Go regression test](internal/store/blog_rattle_test.go) checks SQLite
against 302 recorded answers and checks Recent Posts where the first page
covers the sidebar. Separate tests check publication times, language and
the rendered pages. Run both sets from the repository root.

```bash
go test -count=1 -run '^(TestBlog|TestSidebar)' ./internal/store ./internal/handler
```

See [Formal Verification with Rattle](https://github.com/olegiv/ocms-go/wiki/Formal-Verification-with-Rattle)
for a worked example, the proof's scope and the integration measurements.

## Wiki

Project documentation is published at the [GitHub Wiki](https://github.com/olegiv/ocms-go/wiki) and managed as a git submodule at `wiki/`.

### Editing Wiki Pages

```bash
# Edit a page
vim wiki/Getting-Started.md

# Publish changes
/update-wiki

# Or manually:
cd wiki
git add -A && git commit -m "Update page" && git push
cd ..
git add wiki
git commit -m "Update wiki submodule"
```

### Cloning with Wiki

```bash
git clone --recurse-submodules https://github.com/olegiv/ocms-go.git
```

## Claude Code Support Tools

This project uses a shared submodule at `.claude/shared` containing reusable Claude Code extensions:

- **Agents**: security-auditor, project-architect, code-quality-auditor
- **Commands**: commit-prepare, commit-do, security-audit, setup-project-tools
- **Global config**: CLAUDE.md rules and settings.json templates

### Updating the Submodule

To update the shared Claude Code tools to the latest version:

```bash
# Using the slash command (recommended)
/update-submodule

# Or manually
git submodule update --remote --merge
```

If you are using Codex, Claude slash commands are not registered in the
Codex UI and may show `No commands`. Use shell/make commands directly,
or ask Codex in chat to run them.

You can run slash-command equivalents through Claude CLI:

```bash
./scripts/codex/proxy-claude-command.sh /commit-prepare
./scripts/codex/proxy-claude-command.sh /commit-do
./scripts/codex/proxy-claude-command.sh /code-quality
./scripts/codex/proxy-claude-command.sh /security-audit
```

Commit preparation tests a fresh snapshot before handing the tested diff to
a tool-free draft session. Commit execution runs in a terminal and checks
the staged tree and effective Git hooks before asking for approval.

Quality and audit sessions use `--permission-mode dontAsk` and an explicit
tool allowlist. Shell rules for project and package checks are exact, such
as `go vet ./...` and `npm audit`. Git read commands accept arguments, so
`git diff --output=<file>` can write a file. This is a best-effort fence.
The audit launcher owns the report destination and saves the session's
Markdown under `.audit/`.

Codex wrapper commands (Claude proxy by default):

```bash
./scripts/codex-commands code-quality
./scripts/codex-commands security-audit
./scripts/codex-commands commit-prepare
./scripts/codex-commands commit-do

# Explicit local fallback scripts
./scripts/codex-commands code-quality-local
./scripts/codex-commands security-audit-local
./scripts/codex-commands commit-prepare-local
./scripts/codex-commands commit-do-local
```

After updating, stage and commit the submodule change if you want to keep it:
```bash
git add .claude/shared
git commit -m "Update Claude Code shared submodule"
```

## Technology Stack

- **Backend**: Go 1.27.5+
- **Database**: SQLite with [goose](https://github.com/pressly/goose) migrations
- **SQL**: Type-safe queries with [sqlc](https://sqlc.dev/)
- **Templates**: [templ](https://templ.guide/) for type-safe HTML
- **Frontend**: HTMX + Alpine.js
- **Rich Text Editor**: [TinyMCE](https://www.tiny.cloud/) for content editing
- **Styling**: Custom SCSS framework
- **Authentication**: Secure sessions with argon2id password hashing and TOTP two-factor authentication ([pquerna/otp](https://github.com/pquerna/otp))
- **Containerization**: Docker with multi-stage builds

## License

Copyright (C) 2025-2026 Oleg Ivanchenko

GNU General Public License v3.0 - see [LICENSE](LICENSE) file for details.
