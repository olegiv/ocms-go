## Build and Development Commands

```bash
# Run the local development server
OCMS_ENV=development OCMS_SESSION_SECRET=test-secret-key-32-bytes-long!!! make dev

# Run without rebuilding assets
OCMS_ENV=development OCMS_SESSION_SECRET=test-secret-key-32-bytes-long!!! make run

# Build production binary
make build

# Run tests (requires session secret)
OCMS_SESSION_SECRET=test-secret-key-32-bytes-long!!! go test ./...

# Run single package tests
OCMS_SESSION_SECRET=test-secret-key-32-bytes-long!!! go test -v ./internal/store/...

# Check for vulnerabilities
govulncheck ./...

# Build assets (install npm deps, compile SCSS)
make assets

# Update JS dependencies
npm update                # Update htmx, alpine.js in package.json
make assets               # Reinstall and copy to static/dist/js

# Codex-compatible workflow commands
make commit-prepare       # Test the staged tree, then draft from its diff
make commit-do            # Approve the prepared commit in a terminal
make code-quality         # Proxy to Claude /code-quality
make security-audit       # Run a report-only Claude audit
make commit-prepare-local # Test gate, then draft a commit message locally
make commit-do-local      # Commit staged files after the test gate
make code-quality-local   # Run local quality checks shell script
make security-audit-local # Run local security audit shell script
# Codex note: /code-quality, /security-audit, /commit-prepare, and /commit-do
# are not registered UI slash commands and may show "No commands". Use make
# targets or ask in chat: "run code-quality", "run security-audit", etc.
# Run the guarded workflow launchers from a terminal:
./scripts/codex/proxy-claude-command.sh /commit-prepare
./scripts/codex/proxy-claude-command.sh /commit-do
./scripts/codex/proxy-claude-command.sh /code-quality
./scripts/codex/proxy-claude-command.sh /security-audit

# Database migrations
make migrate-up          # Apply migrations
make migrate-down        # Rollback
make migrate-create      # Create new migration

# Remove an account's second factor (lost authenticator, no other admin; stop the server first)
go run ./cmd/ocms mfa-reset [-db ./data/ocms.db] admin@example.com

# Deployment with ocmsctl (cmd/ocmsctl; guide: docs/deploy-ubuntu-plesk.md)
make build-ctl                                   # bin/ocmsctl + bin/ocmsctl-linux-amd64
make server-setup HOST=root@server               # Install/update ocmsctl on a server
make deploy HOST=root@server SITES="site1 site2" RELEASE=vX.Y.Z # Build, upload, install, restart, health-check (RELEASE=local: the working tree; none: refused, except DEPLOY_OPTS=--themes-only)
make deploy HOST=root@server SITES=--shared-sites RELEASE=vX.Y.Z MODULES_FROM=../site  # Shared file, exact tag
make server-migrate HOST=root@server LAYOUT=shared PIN=site1   # Shell-script server onto ocmsctl, then a layout
make server-layout HOST=root@server LAYOUT=separate|shared     # Move every site: own tracks or one shared file
make pull HOST=root@server SITE=site1            # Scrubbed production snapshot into this checkout
```

## Development MFA for Coding Agents

Codex and Claude Code use the same local `bin/ocms-dev-auth` helper. Build with
`make build-dev-authenticator` and follow `docs/dev-authenticator.md`. The seed
is stored in the macOS login Keychain; codes are handed privately to the browser
controller through temporary files and removed after use. Check `status` first;
missing enrollment means setup is pending, not a reason to ask repeatedly for
manual codes. Never print seeds/codes or extract the owner's existing MFA seed.

The dedicated staging account `ocms-agent@example.test` (Editor, user ID 2) is
enrolled and its generated-code browser login passed. Its password and recovery
codes are retained in the same login Keychain; the shared document describes the
service names and record binding. Use it for resumed acceptance. Keep required
MFA, normal scope consent and the owner's current authenticator intact.

## Go Toolchain Requirements

**CRITICAL**: If you see this error during build or test:
```
compile: version "go1.X.Y" does not match go tool version "go1.X.Z"
```

**STOP IMMEDIATELY** and fix it before proceeding. This indicates a corrupted or mismatched Go installation.

**Diagnosis**:
```bash
go version                    # Reports go binary version
go env GOTOOLDIR              # Shows toolchain location
$(go env GOTOOLDIR)/compile -V  # Shows actual compiler version
```

**Fix**: The local Go installation must match the version in `go.mod`. Upgrade Go:
```bash
# Download from https://go.dev/dl/
# Use linux-amd64 or darwin-arm64 depending on platform
curl -LO https://go.dev/dl/go<VERSION>.linux-amd64.tar.gz
sudo rm -rf /usr/local/go
sudo tar -C /usr/local -xzf go<VERSION>.linux-amd64.tar.gz
rm go<VERSION>.linux-amd64.tar.gz
go version  # Verify the new version
```

**If `go mod tidy` fails with toolchain download timeout** (e.g., `dial tcp ... i/o timeout`):
The automatic toolchain download via `proxy.golang.org` may be blocked in restricted environments.
Fix by manually installing Go from `go.dev/dl/` as shown above — direct downloads use a different CDN that is typically not blocked. After installing, run `GOTOOLCHAIN=local go mod tidy`.

**CRITICAL RULES**:
- **NEVER** downgrade the Go version in `go.mod` to work around toolchain issues
- **NEVER** set `GOTOOLCHAIN=local` as a workaround when the local version is older than `go.mod` requires — install the correct version instead

## Code Generation

After modifying SQL queries or migrations, regenerate code:

```bash
sqlc generate            # Regenerate store/*.sql.go from queries/*.sql
templ generate           # Regenerate template Go code (if using templ)
```

## Git Pre-Commit Hook

The shared git guard installs a pre-commit hook that blocks commits made in non-interactive mode and asks for a typed "YES" in a terminal. Its only job is to make sure a human approved the commit; it does not inspect the tree.

**When the user has explicitly approved the commit in the conversation** (e.g., after `/commit-prepare` presented the message, or "commit these changes"), that approval replaces the hook's prompt, and `--no-verify` may be passed **for that one commit only**. It must never be used for a push, and never to skip a hook that checks the tree (the test gate or an index-integrity guard): a refused push or a tree mismatch is reported to the user, not bypassed.

```bash
# Commit the user approved in the conversation: the approval hook may be skipped
git commit --no-verify -m "message"

# Manual commits in a terminal: the hook prompts for "YES"
git commit -m "message"
```

The hook source is in `.claude/shared/global/hooks/`.

## Architecture Overview

**Request Flow**: HTTP Request → chi router → middleware chain → handler → store (sqlc) → SQLite

### Key Architectural Patterns

1. **Database Layer (sqlc)**: All database access uses sqlc-generated code. To add/modify queries:
   - Write SQL in `internal/store/queries/*.sql` with sqlc annotations
   - Run `sqlc generate` to create type-safe Go code
   - Migrations live in `internal/store/migrations/` (goose format)
   - Site search reads `page_search`, an FTS5 index of each page's readable text (`security.PageHTMLText`), never its HTML. Plain-SQL triggers only queue changed page IDs in `page_search_queue`; `SearchService` indexes the queue in Go in batches of 100 (a search does at most two, a background drain the rest). Keep schema triggers plain SQL (no Go functions), so any program and older oCMS versions can still write pages. `pages_fts` (raw HTML) stays for older versions. A migration that rebuilds the `pages` table must recreate both the `pages_fts_*` and the `page_search_queue_*` triggers

2. **Embedded Assets**: Templates and static files are embedded using `//go:embed` in `web/embed.go`. JS dependencies (htmx, Alpine.js) are managed via `package.json` and copied to `web/static/dist/js/` during build. Run `make assets` to compile SCSS and install JS deps. After modifying JS dependencies, use `go build -a` to force re-embedding.

   **Frontend JS Policy**: Always prefer official Alpine.js plugins (`@alpinejs/*`) over third-party libraries. For example, use `@alpinejs/sort` instead of Sortable.js, `@alpinejs/mask` instead of input mask libraries. This reduces external dependencies and ensures consistent integration with Alpine's reactivity system.

   **Admin Dashboard UX Policy**: Always check [templUI](https://templui.io/docs/components) ([repo](https://github.com/templui/templui)) for an existing component before creating custom ones. If no suitable templUI component exists, explain why and ask the user for confirmation before building from scratch.

3. **Handler Pattern**: Each handler struct (in `internal/handler/`) receives `*sql.DB`, `*render.Renderer`, and `*scs.SessionManager`. Handlers call `store.New(db)` to get sqlc queries. Admin UI views use [templ](https://templ.guide/) components (`internal/views/admin/`) with type-safe Go code. Handler conversion functions in `internal/handler/templ.go` bridge store types to view types.

4. **Middleware Chain**: Protected routes use middleware in order:
   - `middleware.SecurityHeaders` - adds CSP, HSTS, X-Frame-Options, etc.
   - `middleware.CSRF` - validates CSRF token on POST/PUT/DELETE requests
   - `middleware.Auth` - validates session
   - `middleware.LoadUser` - loads user into context
   - `middleware.LoadSiteConfig` - loads site config into context

5. **Session Management**: Uses SCS with SQLite store. Session data accessed via context key `middleware.UserContextKey`.

6. **API Middleware**: REST API routes use different middleware:
   - `middleware.APIKeyAuth` - validates Bearer token
   - `middleware.RequirePermission` - checks API key permissions
   - `middleware.APIRateLimit` - per-key rate limiting

7. **Theme System** (`internal/theme/`): Core themes (default, developer) are embedded in the binary (`internal/themes/`). Custom themes can be placed in `custom/themes/` to override or extend core themes. Each theme has templates, static assets, and optional locale overrides. Use `TTheme` in theme templates for translations with theme→global fallback.

8. **Module System** (`internal/module/`): Extensible plugin architecture with lifecycle management, migrations, active status toggle, and embedded i18n translations. Custom modules live in `custom/modules/` and self-register via `init()` + a per-module `custom/modules/imports_<name>.go` (never a shared list — see `custom/modules/doc.go`). They must NOT implement `TemplateFuncs()`: that is the sole extension point needing a core edit, because every module template func requires a matching no-op placeholder in `internal/render/render.go` or `TestEveryModuleTemplateFuncHasRendererPlaceholder` fails. See `custom/modules/bookmarks/` for reference implementation.

9. **Caching** (`internal/cache/`): In-memory caches of site config, menus, languages, sitemaps and pages, per process. `OCMS_REDIS_URL` opens a Redis connection the cache admin shows and clears, but no cache layer reads or writes it yet, so instances do not share caches.

10. **Scheduler** (`internal/scheduler/`): Cron-based task scheduler for scheduled publishing.

### Package Dependencies

```
cmd/ocms/main.go
    ├── internal/api/v2      (huma-generated REST API surface; owns pages/media/taxonomy services)
    ├── internal/cache       (in-memory + Redis caching)
    ├── internal/config      (env var loading)
    ├── internal/handler     (HTTP handlers for admin UI)
    │   ├── internal/render  (template rendering + helper methods)
    │   ├── internal/store   (sqlc database access)
    │   └── internal/service (business logic)
    ├── internal/views/admin (templ admin UI components)
    ├── internal/middleware  (auth, API auth, rate limiting)
    ├── internal/mfa         (two-factor: TOTP sealing/verification, recovery codes)
    ├── internal/module      (module system, hooks)
    ├── internal/scheduler   (cron scheduler + admin registry)
    ├── internal/seo         (sitemap, robots.txt, meta)
    ├── internal/session     (SCS session manager)
    ├── internal/theme       (theme loading/rendering)
    ├── internal/themes      (embedded core themes)
    ├── modules/             (built-in modules)
    ├── custom/              (user content: themes, modules)
    ├── wiki/                (GitHub Wiki submodule)
    └── web                  (embedded admin templates/static)
```

`cmd/ocmsctl` is a separate binary: the deployment tool. Its logic lives in
`internal/sitectl`, which must not import any other package of this module
(`TestSitectlIsApplicationAgnostic`) and runs every external command through
`App.Exec`. Initial bootstrap sends one fixed installer line over SSH; all
other deployment decisions run in Go. `cmd/ocmsctl/main.go` holds the oCMS
specifics (paths, health endpoints); its templates directory owns the systemd
unit, site templates and database scrub policy. Deployment uses Go ocmsctl
only. Build, CI and Fly scripts are separate workflows and remain supported.

## Environment Variables

See `README.md` for the full table with every flag annotated for production use.
Summary (grouped by concern; source of truth: `internal/config/config.go`):

### Core

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `OCMS_SESSION_SECRET` | Yes | - | Min 32 bytes; required and validated, but nothing is keyed with it today (sessions are stored server-side; CSRF checks Fetch metadata headers) |
| `OCMS_DB_PATH` | No | `./data/ocms.db` | SQLite database path |
| `OCMS_ENV_FILE` | No | `./.env` | Env file to read instead of `./.env` (site instance mode); missing, unreadable or unparsable fails startup and `ocms migrate` (a missing `./.env` is ignored). Read in `cmd/ocms` (`loadEnvFile`), not `config.go` |
| `OCMS_SERVER_HOST` | No | `localhost` | Server bind host |
| `OCMS_SERVER_PORT` | No | `8080` | Server port |
| `OCMS_ENV` | No | `production` | Unset or empty uses production. Set `development` explicitly for local runs. Staging and production apply the secure defaults marked "in prod" below (`Config.IsProductionLike`). Unknown values fail startup |
| `OCMS_LOG_LEVEL` | No | `info` | Log level: `debug`, `info`, `warn`, `error` |
| `OCMS_ERROR_LOG_PATH` | No | - | Path for separate error log file (errors also go to stdout) |
| `OCMS_EVENT_CLEANUP_ENABLED` | No | `true` | Register automatic and manual Event Log cleanup |
| `OCMS_EVENT_DIAGNOSTIC_RETENTION_DAYS` | No | `90` | Retain recognized diagnostics for 0–36500 days (0 keeps them indefinitely) |
| `OCMS_EVENT_AUDIT_RETENTION_DAYS` | No | `0` | Retain classified security and audit records for 0–36500 days (0 keeps them indefinitely) |
| `OCMS_CUSTOM_DIR` | No | `./custom` | Directory for custom themes (custom modules are compiled in) |
| `OCMS_UPLOADS_DIR` | No | `./uploads` | Directory for uploaded media files |
| `OCMS_ACTIVE_THEME` | No | `default` | Active theme (overrides DB/admin setting) |
| `OCMS_SITE_URL` | No | - | Full site URL written into site config on startup (overrides DB/admin setting); sitemap and agent-discovery docs 503 until set. Scheme and host only (`https://example.com`) — a path, query, fragment, credentials or an out-of-range port fails startup |
| `OCMS_OAUTH_ENABLED` | No | `false` | Enable the MCP OAuth server; requires canonical OCMS_SITE_URL (HTTPS outside development loopback) |
| `OCMS_OAUTH_CIMD_ALLOWED_HOSTS` | No | `claude.ai,chatgpt.com` | Exact HTTPS client metadata host allowlist (bare lowercase hostnames; unset uses the default, set empty allows no live discovery: pre-registered clients and DCR only) |
| `OCMS_OAUTH_PRE_REGISTERED_CLIENTS` | No | Empty | JSON array of owner-reviewed public client metadata; at most 20 documents / 64 KiB |
| `OCMS_OAUTH_ALLOW_DCR` | No | `false` | Allow bounded public-client dynamic registration |
| `OCMS_OAUTH_DCR_INITIAL_ACCESS_TOKEN` | No | Empty | Require a separate Bearer credential for new dynamic client registrations. Generate with `openssl rand -hex 32` |
| `OCMS_OAUTH_ACCESS_TTL` | No | `3600` | OAuth access lifetime in seconds (60–86400) |
| `OCMS_OAUTH_REFRESH_TTL_DAYS` | No | `30` | Absolute rotating refresh-family lifetime (1–90 days) |
| `OCMS_PREVIEW_LINK_TTL_HOURS` | No | `24` | Preview share-link lifetime in hours (1–24), capped by the issuing credential's expiry |
| `OCMS_AI_DISABLED` | No | `false` | Disable draft authoring while retaining normal reads |
| `OCMS_DO_SEED` | No | `false` | Enable database seeding (admin user, config, menus) |
| `OCMS_SEED_ADMIN_PASSWORD` | No | - | Password for the seeded admin instead of the documented default (min 12 characters) |
| `OCMS_REQUIRE_SEED_ADMIN_PASSWORD` | No | `false` | Refuse to seed without `OCMS_SEED_ADMIN_PASSWORD` (Fly staging bootstrap) |
| `OCMS_DEMO_MODE` | No | `false` | Enable demo content seeding (demo users, pages, media) |

### Cache

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `OCMS_REDIS_URL` | No | - | Redis URL (e.g., `redis://localhost:6379/0`); connected and shown in the cache admin, not used by the caches yet |
| `OCMS_CACHE_PREFIX` | No | `ocms:` | Key prefix for Redis cache entries |
| `OCMS_CACHE_TTL` | No | `3600` | TTL in seconds for the Redis (or fallback) cache, not used by the caches yet |
| `OCMS_CACHE_MAX_SIZE` | No | `10000` | Max entries for that fallback memory cache, not used by the caches yet |

### Auth / anti-abuse

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `OCMS_HCAPTCHA_SITE_KEY` | No | - | hCaptcha site key (overrides database setting) |
| `OCMS_HCAPTCHA_SECRET_KEY` | No | - | hCaptcha secret key (overrides database setting) |
| `OCMS_HCAPTCHA_DISABLED` | No | `false` | Force-disable hCaptcha regardless of database settings |
| `OCMS_GEOIP_DB_PATH` | No | - | Path to GeoLite2-Country.mmdb for country detection |
| `OCMS_HSTS_PRELOAD` | No | `false` | Add `; preload` to HSTS header in production (see `docs/reverse-proxy.md` for submission process) |
| `OCMS_MFA_KEY` | In prod, unless `OCMS_REQUIRE_MFA=false` | - | Min 32 bytes, distinct from the session secret; seals TOTP secrets (AES-256-GCM, HKDF-derived, bound to user ID). Unset: no authenticator enrollment; recovery codes still verify |
| `OCMS_REQUIRE_MFA` | No | `false` (effective `true` in prod) | Every account (admin, editor, public) must pass a second factor; sessions without one are stale. Needs `OCMS_MFA_KEY`; forced off in demo mode |

### Reverse-proxy trust

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `OCMS_TRUSTED_PROXIES` | No | - | Comma-separated CIDRs/IPs of trusted reverse proxies; forwarding headers ignored unless peer is trusted |
| `OCMS_REQUIRE_TRUSTED_PROXIES` | No | `false` (effective `true` in prod) | Fail startup in production if trusted proxy CIDRs/IPs are not configured |

### API key hardening

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `OCMS_API_ALLOWED_CIDRS` | No | - | Global CIDRs/IPs allowed to use API keys |
| `OCMS_REQUIRE_API_ALLOWED_CIDRS` | No | `false` (effective `true` in prod) | Fail startup in production, and API key auth elsewhere, if the global allowlist is unset |
| `OCMS_REQUIRE_API_KEY_EXPIRY` | No | `false` (effective `true` in prod) | Reject API keys without an expiration timestamp |
| `OCMS_REQUIRE_API_KEY_SOURCE_CIDRS` | No | `false` (effective `true` in prod) | Reject API keys without per-key source CIDR restrictions |
| `OCMS_REVOKE_API_KEY_ON_SOURCE_IP_CHANGE` | No | `false` (effective `true` in prod) | Deactivate API keys when source IP changes and no per-key CIDRs are set |
| `OCMS_API_KEY_MAX_TTL_DAYS` | No | `0` (effective `90` in prod) | Maximum API key lifetime in days (`0` disables, max `365`) |

### Embed proxy

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `OCMS_EMBED_ALLOWED_ORIGINS` | No | - | Allowed browser origins for public embed proxy routes |
| `OCMS_EMBED_ALLOWED_UPSTREAM_HOSTS` | No | - | Allowed upstream hosts for embed provider API endpoints |
| `OCMS_REQUIRE_EMBED_ALLOWED_ORIGINS` | No | `false` (effective `true` in prod) | Fail startup in production if embed proxy is active without origin allowlist |
| `OCMS_REQUIRE_EMBED_ALLOWED_UPSTREAM_HOSTS` | No | `false` (effective `true` in prod) | Fail startup in production if embed proxy is active without upstream host allowlist |
| `OCMS_EMBED_PROXY_TOKEN` | No | - | Shared secret used to mint short-lived signed embed proxy tokens |
| `OCMS_REQUIRE_EMBED_PROXY_TOKEN` | No | `false` | Enforce embed proxy token requirement in non-production too |
| `OCMS_REQUIRE_HTTPS_OUTBOUND` | No | `false` (effective `true` in prod) | Require HTTPS for outbound integration URLs (webhooks, scheduler, embeds) |

### Webhooks

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `OCMS_MIGRATOR_ALLOWED_DB_HOSTS` | No | - | Allowed source-database hosts for the Migrator module (bare hostnames/IPs, no port); empty = no restriction |
| `OCMS_REQUIRE_MIGRATOR_ALLOWED_DB_HOSTS` | No | `false` (effective `true` in prod) | Fail startup in production when the Migrator module is active without a source-database host allowlist |
| `OCMS_WEBHOOK_ALLOWED_HOSTS` | No | - | Allowed destination hosts for active webhook deliveries (exact hostname match) |
| `OCMS_REQUIRE_WEBHOOK_ALLOWED_HOSTS` | No | `false` (effective `true` in prod) | Fail startup in production when active webhooks exist without destination host allowlist |
| `OCMS_WEBHOOK_FORM_DATA_MODE` | No | `redacted` | `form.submitted` payload mode: `redacted`, `none`, or `full` |
| `OCMS_REQUIRE_WEBHOOK_FORM_DATA_MINIMIZATION` | No | `false` (effective `true` in prod) | Fail startup in production when form webhook mode is `full` |

### Form & page-HTML hardening

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `OCMS_REQUIRE_FORM_CAPTCHA` | No | `false` (effective `true` in prod) | Require captcha on all public form submissions |
| `OCMS_SANITIZE_PAGE_HTML` | No | `false` (effective `true` in prod) | Sanitize page HTML on save and before rendering to visitors; keeps the editor's value-checked inline formatting (`security.PageEditorValidStyles`, handed to TinyMCE as `valid_styles` while it is on) |
| `OCMS_REQUIRE_SANITIZE_PAGE_HTML` | No | `false` (effective `true` in prod) | Fail startup in production if page HTML sanitization is disabled |
| `OCMS_BLOCK_SUSPICIOUS_PAGE_HTML` | No | `false` (effective `true` in prod) | Reject page writes containing suspicious HTML patterns |
| `OCMS_REQUIRE_BLOCK_SUSPICIOUS_PAGE_HTML` | No | `false` (effective `true` in prod) | Fail startup in production if suspicious page HTML blocking is disabled |

## Default Credentials

Local bootstrap requires explicit `OCMS_ENV=development`. With `OCMS_DO_SEED=true`, it seeds `admin@example.com` / `changeme1234` unless a seed password is configured. Outside development, seeding requires explicit demo mode.

When `OCMS_DEMO_MODE=true`, startup also seeds the demo admin (`demo@example.com`) and editor (`editor@example.com` / `demo1234demo`). The public demo banner links to the back office. On the sign-in page, **Fill demo credentials** fills in the current admin account details. The demo admin password rotates on every startup. The default admin's password also rotates if it is still `changeme1234`.

Seeding is opt-in to prevent automatic recreation of deleted data on restart.

## Key Endpoints

### Admin Routes

**Sign-in and account routes (any role):**
- `/login/mfa` - Second-factor code (TOTP or recovery code) after the password
- `/login/mfa/setup` - Authenticator enrollment during sign-in when `OCMS_REQUIRE_MFA` is on
- `/account` - Account overview
- `/account/security` - Two-factor status; `/totp` (set up/replace), `/recovery-codes`, `/disable`

Only `AuthHandler.grantSession` may put `SessionKeyUserID` into a session (`TestOnlyGrantSessionSignsIn`): a pending sign-in holds `mfa_pending_*` keys and no user, so every route behind `middleware.Auth` treats it as anonymous.

**Editor Routes (editor + admin access):**
- `/admin/` - Dashboard
- `/admin/events` - Event log
- `/admin/pages` - Page management (list, new, edit)
- `/admin/tags` - Tag management (list, new, edit)
- `/admin/categories` - Category management (list, new, edit)
- `/admin/media` - Media library (list, upload, edit)
- `/admin/menus` - Menu management (list, new, edit)
- `/admin/forms` - Form builder (list, new, edit, submissions)
- `/admin/widgets` - Widget management
- `/admin/themes/settings` - Theme settings (for active theme)

**Admin-Only Routes:**
- `/admin/users` - User management (list, new, edit; `POST /admin/users/{id}/mfa/reset` resets another user's second factor)
- `/admin/languages` - Language management (list, new, edit)
- `/admin/config` - Site configuration
- `/admin/themes` - Theme list and activation
- `/admin/modules` - Module list and toggle
- `/admin/api-keys` - API key management (list, new, edit)
- `/admin/webhooks` - Webhook management (list, new, edit, deliveries)
- `/admin/cache` - Cache statistics and clear
- `/admin/scheduler` - Scheduled jobs management (view, edit, trigger, reset)
- `/admin/export` - Content export
- `/admin/import` - Content import
- `/admin/docs` - Site documentation

### REST API (v2, huma-generated)
- `GET /api/v2/status` - API status (public)
- `GET /api/v2/auth` - Inspect the calling API key
- `GET /api/v2/pages` - List pages (public: published only)
- `POST /api/v2/pages` - Create page (requires `pages:write`)
- `GET /api/v2/media` - List media
- `POST /api/v2/media` - Upload a single file (requires `media:write`)
- `POST /api/v2/media/batch` - Upload multiple files (requires `media:write`)
- `GET /api/v2/tags` - List tags
- `GET /api/v2/categories` - List categories (tree or `?flat=true`)
- `GET /api/v2/openapi.json` - OpenAPI 3.1 spec (generated live from Go types)
- `GET /api/v2/docs` - Swagger UI (self-hosted, no CDN)

The spec is derived from Go types via [huma v2](https://huma.rocks/); domain services live under `internal/api/v2/{pages,media,taxonomy}` and MUST NOT import anything from the legacy v1 package (which no longer exists).

### MCP Server (opt-in module `mcp`, `modules/mcpserver`)
- `POST /api/mcp` uses stateless Streamable HTTP with JSON responses.
  API keys and optional OAuth access tokens need `mcp:access`. Enabling draft
  authoring adds owned draft creation, updates, translation and explicit
  share-link tools for credentials with `mcp:drafts`.
- `/admin/mcp` - Endpoint, client snippets, drafts policy, agent instructions, tool catalog (admin only)

Tools are thin adapters over the v2 domain services; their input/output schemas come from the same huma struct tags. `modules/mcpserver/catalog.go` is the single source of truth: every REST v2 operation needs a tool or an entry in `restOperationsNotExposed` (`TestEveryRESTOperationHasMCPDecision`). The catalog classifies read/create/update/share operations (`TestEveryRegisteredToolHasTheExpectedMutationClass`). R1.5 adds gated owned draft tools over `internal/ai/authoring`, retained idempotency, CAS and translation fingerprints; no tool publishes or deletes. `internal/oauth` owns the opt-in code/refresh server, hashed SQLite storage, bounded CIMD, fresh-login consent and grant revocation. Claude Desktop, claude.ai and ChatGPT web passed full GUI OAuth flows on `f66bd7b4d5fa` (2026-10-31) and fresh reads on `c885da9071eb` (2026-11-01). Both CLI OAuth lifecycles and bearer modes passed on `c885da9071eb`; test keys were deactivated afterward. External public IPv6/TLS and forwarding-spoof resistance also passed from an independent probe on 2026-11-01, closing R1.1. See `docs/oauth.md` for the OAuth contract and `docs/desktop-authoring.md` for client acceptance. R1.2 adds the local shared page-write boundary, complete revisions/provenance, editor CAS/AI consent and retained idempotency. See `docs/page-writes.md` for the contract and writer inventory. R1.3 adds `internal/ai/draft` for strict presence/null schemas, validation issues, Markdown/media conversion and link policy; see `docs/draft-contract.md`. R1.4 adds shared `internal/contentpath` routing, `internal/ai/grounding`/`prompts`, core editorial guidance and MCP context/resource/prompt parity; see `docs/authoring-context.md`. R1.5 exposes the draft operations and removes the retired compatibility probe; see `docs/draft-authoring.md`. R1.6 adds editorial review, claim acknowledgments, revision comparisons, isolated recorded previews and explicit expiring share links; see `docs/editorial-review.md`. R1.6 is deployed on staging: tested Claude/ChatGPT web draft/review flows passed on `ff4de3b1368c`, and fresh fragment/POST sharing checks passed on `31c55f8c9f67` (2026-11-02), including anonymous pinned rendering, revocation/expiry and Fly proxy-log inspection. Proxy error URL fields were empty; browser traces provide the direct proof that share bearers stay out of request targets. See `docs/editorial-review.md` for the preview workflow and transport checks. R1.7 client acceptance and remaining release gates are recorded below.

See [R1.7 release acceptance](docs/launch/r17-acceptance.md) for the latest
verified MCP staging rollout and the build-specific client results.
Native-initiated Desktop reconnect passed on `ba044434`. The owner reviewed
and published the staging demo with both translations Current. The final
walkthrough is complete.
`internal/connectedapps` provides safe, paginated
OAuth/MCP-key metadata and transaction-checked owner/admin revocation through
`/account/connected-apps` and `/admin/mcp`. `internal/oauth/retention.go` and
`core:oauth_cleanup` drain retired families in bounded atomic batches, retaining
every token/spent-refresh hash of active families. API-key permission parsing
rejects malformed/non-string arrays. See `docs/connected-apps.md` and the
bundled `docs/skills/ocms-author/SKILL.md`. Release 1 shipped as v0.32.0 on
2026-11-10. Git writes, deployments and production publication require their
own approvals.

### Health Check Routes

- `GET /health` - Overall health status (200 OK / 503 Service Unavailable)
- `GET /health/live` - Liveness probe (always returns `{"status":"alive"}`)
- `GET /health/ready` - Readiness probe (checks database connectivity)

**Public (unauthenticated):** Returns only `{"status":"healthy"}` or `{"status":"degraded"}` — no internal details exposed.

**Authenticated (editor session, or an API key the REST API accepts, its key policies and source CIDR rules included):** Adds timestamp, uptime and version. Sessions are judged by `middleware.SessionUser`, which applies `LoadUser`'s staleness checks; code outside `internal/middleware` must not read `SessionKeyUserID` itself (`TestSessionUserReadsGoThroughMiddleware`).

**Admin session:** Full details: database and disk checks and a security summary. Add `?verbose=true` for Go runtime info (goroutines, memory, CPU count).

```bash
# Public — minimal status only
curl http://localhost:8080/health

# API key — status, timestamp, uptime, version
curl -H "Authorization: Bearer YOUR_API_KEY" http://localhost:8080/health
```

### SEO Routes
- `/sitemap.xml` - Auto-generated sitemap
- `/robots.txt` - Robots configuration

## Testing Requirements

**CRITICAL**: After ANY code change (no exceptions - includes refactoring, renaming, style fixes, test changes, etc.), you MUST:

1. **Rebuild assets**: Run `make assets` to install JS deps and compile SCSS
2. **Run the server**: Use `OCMS_ENV=development make dev` for local testing
3. **Test the application with HTTP requests**:
   - Verify homepage loads: `curl -s -o /dev/null -w "%{http_code}" http://localhost:8080/`
   - Verify admin dashboard loads: `curl -s -o /dev/null -w "%{http_code}" http://localhost:8080/admin/`
   - Test health endpoint: `curl -s http://localhost:8080/health`
   - Test any affected endpoints with actual HTTP requests
4. **Keep the server running**: Do not stop the server after testing

**NO EXCEPTIONS**: Even "simple" changes like type renames, import changes, or test fixes can break the UI. Always verify with HTTP requests.

Example testing workflow:
```bash
# Start server in background
OCMS_ENV=development OCMS_SESSION_SECRET=test-secret-key-32-bytes-long!!! go run ./cmd/ocms &

# Wait for server to start
sleep 3

# Test health endpoint
curl -s http://localhost:8080/health

# Test API endpoints
curl -s http://localhost:8080/api/v2/pages
curl -s http://localhost:8080/api/v2/tags
curl -s http://localhost:8080/sitemap.xml

# Test with API key authentication
curl -H "Authorization: Bearer YOUR_API_KEY" http://localhost:8080/api/v2/pages

# Kill server when done
pkill -f "go run ./cmd/ocms" || true
```

Never tell the user to "restart the server and test" - always run the tests yourself first.

### Test Gate

**Test-gate command:** `scripts/test-gate.sh`. It runs the full suite uncached (`go test -count=1 ./...`) and supplies the test session secret when `OCMS_SESSION_SECRET` is unset.

It runs at these points, and a failing test blocks each:

1. **`/commit-prepare`** (and `scripts/codex/commit-prepare.sh`), on the exact candidate tree in a fresh snapshot before a commit message is drafted. The launcher uses the staged tree or the individual files named after `--`.
2. **`scripts/codex/commit-do.sh`** (`make commit-do` and `make commit-do-local`), in a fresh snapshot of the prepared staged tree. The terminal prompt requires an explicit `YES` for that message and tree before Git runs the commit hooks.
3. **`git push`**, through the `pre-push` hook (`.githooks/pre-push`), on exactly the commit being pushed. The hook refuses to push a ref that is not `HEAD`, or a tree with uncommitted or untracked files, because it tests the working tree.

The local snapshot helper rebuilds assets with `CI=true` and checks out the
recorded `.claude/shared` revision. It requires the build tools and versioned
Go dependencies. Use a trusted checkout for these commands.

Install the hook once per clone:

```bash
make install-test-gate
```

This links it into `.git/hooks`, where the global `~/.git-hooks/pre-push` wrapper chains to it after the pr-fix push gate. Do not use `make install-hooks` for this: a local `core.hooksPath` bypasses the global wrapper.

## Fixes Need Drift Tests

**CRITICAL**: When you resolve an audit finding or review comment that targets a pattern (missing declaration, error wrapping, forbidden import, required format tag, auth/spec mismatch), you MUST add a Go test that mechanically enforces the invariant. Fixing the offending site alone is half the work — the other half is preventing the same class of bug from returning via a different code path.

Before declaring an audit finding or Codex comment resolved, ask:

1. **What is the invariant this fix establishes?** (e.g., "every op whose handler rejects unauthenticated callers declares Security in its OpenAPI metadata")
2. **Where else in the codebase could that invariant be violated?** If the answer is "anywhere that matches pattern X", express pattern X as a test that walks the AST or live registration state.

The test must fail on the bug state (verify by reverting your fix, running the test, seeing it fail, then restoring the fix).

**Existing examples** in `internal/api/v2/drift_test.go`:
- `TestOpenAPISurface` — fails when a domain operation is dropped or renamed
- `TestV2DoesNotImportV1` — fails on any import of the deleted v1 package
- `TestOpenAPISecurityMatchesRuntime` — fails when a handler gates on auth but the Operation metadata omits `Security`
- `TestResolveLanguageCodeCallersPropagate` — fails when a caller wraps the helper's validation error as `ErrInternal`

The two Security/Propagate tests both catch real Codex findings against PR #127 that I missed in my own audit-fix pass. The lesson: Codex's review on the far side of PR creation is a backstop, not a replacement for making fix invariants mechanical.

## Code Quality Requirements

**CRITICAL**: All code MUST be free of the following warnings and issues:

- **Duplicate code**: Avoid copy-paste code blocks. Extract common logic into reusable functions. **NEVER add `//nolint:dupl` comments** - always fix the duplication by refactoring.
- **Unhandled errors**: All errors MUST be checked and handled appropriately. Never ignore returned errors.
- **Condition is always 'false'/'true'**: Remove dead code and unreachable branches. Ensure all conditions can evaluate to both outcomes.
- **Unused variables/imports**: Remove any unused declarations.
- **Shadowed variables**: Avoid shadowing variables from outer scopes.
- **Resource leaks**: Always defer `Close()` for `sql.Rows` in the caller, even if a helper also closes.

Before submitting code, verify with:
```bash
go vet ./...              # Check for common issues
staticcheck ./...         # Extended static analysis
errcheck -ignoregenerated ./...  # Detect unhandled errors (skips sqlc/templ output)
```

Install errcheck if needed: `go install github.com/kisielk/errcheck@latest`

**Detecting "Condition is always false/true":** Standard tools don't catch constant comparisons. Perform semantic analysis manually:
1. Find constant definitions: `grep -rn "^const\|^\tconst" --include="*.go" .`
2. Find comparisons to those constants in test files
3. Evaluate if comparisons like `if CONST != literal` are always false (when CONST equals that literal)
4. Remove useless tests that compare constants to their own values

**Detecting "Empty slice declaration using literal":** Use `var x []Type` instead of `x := []Type{}`.
```bash
grep -rn ":= \[\][a-zA-Z.]*{}" --include="*.go" .
```
- `x := []Type{}` creates non-nil empty slice (usually unnecessary)
- `var x []Type` creates nil slice (idiomatic Go)
- Exception: Use literal when nil vs empty matters (e.g., JSON marshaling)

**Detecting "Variable collides with imported package name":** Never use variable names that match imported package names.

Common packages to check: `bytes`, `context`, `crypto`, `encoding`, `errors`, `fmt`, `hash`, `html`, `http`, `io`, `json`, `log`, `math`, `net`, `os`, `path`, `reflect`, `regexp`, `runtime`, `sort`, `sql`, `strconv`, `strings`, `sync`, `template`, `testing`, `time`, `unicode`, `url`, `xml`

Detection method:
1. Find files importing a package: `grep -l '"net/url"' --include="*_test.go" -r .`
2. Check if those files use the package name as a variable: `grep -n 'url :=' <file>`
3. Rename colliding variables to `got`, `result`, `gotURL`, etc.

Example fix:
```go
// BAD: 'url' shadows imported "net/url" package
url := p.PageURL(2)

// GOOD: Use descriptive name that doesn't collide
got := p.PageURL(2)
```

**Detecting "Potential resource leak":** Always defer `Close()` in the caller when using `sql.Rows`.

When `QueryContext` returns `rows`, always add `defer rows.Close()` in the same function, even if a helper function also closes it.

Detection method:
```bash
grep -rn "QueryContext\|Query(" --include="*.go" . | grep -v "_test.go"
```

Check if `rows` is passed to a helper without a local defer.

Example fix:
```go
// BAD: rows passed to helper without local defer - if helper panics, leak occurs
rows, err := db.QueryContext(ctx, query)
if err != nil {
    return nil
}
return scanRows(rows)

// GOOD: always defer close in caller
rows, err := db.QueryContext(ctx, query)
if err != nil {
    return nil
}
defer func() { _ = rows.Close() }()
return scanRows(rows)
```

Note: `rows.Close()` is idempotent - calling it twice is safe.

## Code Style

### License Headers

All `.go` source files must include the SPDX short form header:
```go
// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package <name>
```

### Error Handling

**Wrapping errors:**
```go
// Use fmt.Errorf with %w for wrapped errors
if err != nil {
    return fmt.Errorf("failed to create page: %w", err)
}
```

**Web handlers:** Use flash messages and redirects for user-facing errors
```go
if errors.Is(err, sql.ErrNoRows) {
    flashError(w, r, h.renderer, redirectURL, "Page not found")
} else {
    slog.Error("failed to get page", "error", err, "page_id", id)
    flashError(w, r, h.renderer, redirectURL, "Error loading page")
}
```

**API handlers:** Use typed JSON error responses
```go
slog.Error("failed to fetch data", "error", err)
api.WriteInternalError(w, "Error loading data")
```

### Constants

Use constants for magic values:
```go
const (
    PagesPerPage    = 20
    VersionsPerPage = 10
    DefaultTimeout  = 30 * time.Second
)
```

Use typed context keys to prevent collisions:
```go
type ContextKey string

const (
    ContextKeyUser     ContextKey = "user"
    ContextKeySiteName ContextKey = "siteName"
)
```

### Cleanup

Use defer for cleanup immediately after acquiring resources:
```go
db, err := sql.Open("sqlite", path)
if err != nil {
    return err
}
defer db.Close()
```

### Logging (slog)

Use structured logging with consistent field names:
```go
// Errors: always include "error" field and relevant IDs
slog.Error("failed to create page", "error", err, "user_id", userID)

// Info: log actions with entity IDs for audit trails
slog.Info("page created", "page_id", page.ID, "slug", page.Slug, "created_by", userID)
slog.Info("page deleted", "page_id", id, "deleted_by", userID)
```

### Naming Conventions

| Type | Convention | Example |
|------|------------|---------|
| Constants | PascalCase with prefix | `SessionKeyUserID`, `ContextKeyUser` |
| Handler methods | HTTP verb pattern | `List`, `Create`, `Update`, `Delete` |
| Validation funcs | `validate` + Field | `validatePageTitle`, `ValidateSlugForUpdate` |
| Helper funcs | action + Entity | `buildPageTree`, `parseFormInput` |
| Test funcs | `Test` + FuncName | `TestNewPagesHandler`, `TestParsePageForm` |

### Validation Functions

Return empty string for success, error message for failure:
```go
func validateSlug(slug string) string {
    if slug == "" {
        return "Slug is required"
    }
    if !util.IsValidSlug(slug) {
        return "Invalid slug format"
    }
    return "" // Valid
}
```

### Function Documentation

Comments start with the function/type name:
```go
// NewPagesHandler creates a new PagesHandler with the given dependencies.
func NewPagesHandler(db *sql.DB, renderer *render.Renderer) *PagesHandler { ... }

// List handles GET /admin/pages - displays a paginated list of pages.
func (h *PagesHandler) List(w http.ResponseWriter, r *http.Request) { ... }
```

## Testing Specific Components

```bash
# Test cache layer
OCMS_SESSION_SECRET=test-secret-key-32-bytes-long!!! go test -v ./internal/cache/...

# Test theme system
OCMS_SESSION_SECRET=test-secret-key-32-bytes-long!!! go test -v ./internal/theme/...

# Test module system
OCMS_SESSION_SECRET=test-secret-key-32-bytes-long!!! go test -v ./internal/module/...

# Test API middleware
OCMS_SESSION_SECRET=test-secret-key-32-bytes-long!!! go test -v ./internal/middleware/...

# Test API handlers (v2)
OCMS_SESSION_SECRET=test-secret-key-32-bytes-long!!! go test -v ./internal/api/v2/...
```

### Blog pagination and Recent Posts

Run `go test -count=1 -run '^(TestBlog|TestSidebar)' ./internal/store ./internal/handler`
when changing blog selection, ordering or the sidebar. Production and
ordinary tests need only Go and SQLite for this feature.

- **Wrong order or missing ID.** Compare `ReadBlogPage` and `ListRecentBlogPosts`
  with `TestBlogRattleReference`. The 302 recorded requests cover 52 sets of
  eligible articles. Order dated posts newest first, put undated posts last
  and break ties by descending ID.
- **A post appears early.** Check the language and visibility filters and
  the inclusive publication cutoff in `TestBlogEligibility`,
  `TestBlogPublicationAndPagination` and `TestSidebarPublication`.
  Rattle sees only eligible articles. Go tests also check the read snapshot.
- **A reference mismatch.** Preserve `internal/store/testdata/blog_rattle.json`
  while diagnosing the failure. Never copy SQLite results into the fixture.
  The [reference instructions](internal/store/testdata/rattle/README.md)
  describe the pinned source, proofs and optional live check. Set
  `OCMS_RATTLE_FEED` only to a trusted compiled reference for that test.
  If the ordering rule changes, review the specification and proofs before
  recording new answers from the verified reference.

## Documentation

Additional documentation is available in the `docs/` directory:

- `docs/media.md` - Media library, image variants, and storage structure
- `docs/multi-language.md` - Multi-language content setup and translation workflow
- `docs/webhooks.md` - Webhook configuration and event handling
- `docs/import-export.md` - Content backup, export, and import guide
- `docs/reverse-proxy.md` - Nginx, Apache, and Nginx Proxy Manager configuration
- `docs/login-security.md` - Login protection, rate limiting, account lockout, and two-factor authentication (TOTP, recovery codes, resets)
- `docs/developer-module.md` - Developer module for test data generation and i18n
- `docs/dbmanager-module.md` - DB Manager module for direct SQL query execution
- `docs/forms.md` - Form builder, public forms, submissions, webhooks, captcha, multi-language
- `docs/sentinel-module.md` - Sentinel module: IP banning, auto-ban paths, honeypot auto-ban, whitelist
- `docs/analytics-ext-module.md` - External Analytics module: GA4, GTM, Matomo injection
- `docs/analytics-int-module.md` - Internal Analytics module: first-party views/reads, aggregation, privacy
- `docs/embed-module.md` - Embed module: Dify AI widget, proxy token, origin/upstream allowlists
- `docs/migrator-module.md` - Migrator module: content import from other CMSes (Elefant)
- `docs/privacy-module.md` - Privacy module: Klaro consent banner, Google Consent Mode v2
- `docs/snippets-module.md` - Header and Footer Scripts module for trusted site and page HTML, stylesheet policy, and saved previews
- `docs/hcaptcha.md` - hCaptcha integration for bot protection on login
- `docs/i18n.md` - Internationalization, translation file format, theme translations, and `TTheme` usage
- `docs/csrf.md` - CSRF protection configuration, TrustedOrigins format, and troubleshooting
- `docs/caching.md` - Cache types, context-aware page caching, admin bypass, and Redis configuration
- `docs/scheduler.md` - Scheduler admin UI, cron job management, schedule overrides, and manual triggers
- `docs/demo-deployment.md` - Demo mode, Fly.io deployment, and demo content seeding
- `docs/custom-modules.md` - Custom module creation, self-registration pattern, and module interface
- `docs/custom-themes.md` - Custom theme creation, template structure, settings, translations, and testing
- `docs/agent-ready.md` - Agent-Ready discovery (Link header, Markdown-for-Agents, `/.well-known/*` surfaces)
- `docs/mcp-module.md` - MCP Server module: `/api/mcp` context and gated draft tools, scope/policy, limits
- `docs/deploy-ubuntu-plesk.md` - Deployment with `ocmsctl`: server setup, sites, deploys, rollback, backups, monitoring, production-to-dev copy

Security audit documents are available in the `.audit/` directory (gitignored).

### Wiki Sync Requirement

**CRITICAL**: The GitHub Wiki is a git submodule at `wiki/` (published at https://github.com/olegiv/ocms-go/wiki). When updating any documentation file, you **MUST** also update the corresponding wiki page(s):

| Source File | Wiki Page |
|-------------|-----------|
| `SECURITY.md` | `wiki/Security.md` |
| `CONTRIBUTING.md` | `wiki/Contributing.md` |
| `README.md` (features, API, config) | Corresponding `wiki/*.md` pages |
| `docs/*.md` | Corresponding `wiki/*.md` pages |

After editing wiki files, use `/update-wiki` to publish changes.

### Wiki-first Knowledge Lookup

**CRITICAL**: A compiled LLM wiki for this project lives at `../llm-wiki-go/wiki/`.
When answering any architecture, module-inventory, configuration-precedence,
design-history, or feature-scope question, you MUST follow this lookup procedure
**before** reading `docs/`, `wiki/`, or any source file:

1. Read `../llm-wiki-go/wiki/index.md` to see all entity and topic pages.
2. For entity questions (Page, Media, Form, Webhook, APIKey, etc.) read
   `../llm-wiki-go/wiki/entities/<name>.md`.
3. For topic questions (caching, security, deployment, modules, i18n, etc.) read
   `../llm-wiki-go/wiki/topics/<name>.md`.
4. If the page has a `## Contradictions` section, quote it — it flags real drift
   between `docs/` and the project `wiki/`. Do not silently pick a winner.
5. Cite the `## Sources` entries so the user can trace back to the raw file.
6. Only fall back to `docs/` or `internal/` if the wiki has no page for the
   question (check `wiki/index.md` first to confirm).

Treat `../llm-wiki-go/wiki/` as read-only. Scope limit: "where is X in the
code?" questions read `internal/` directly — the wiki is for aggregated
knowledge, not line-level implementation.

## Claude Code Agents

Specialized AI agents are available in `.claude/agents/` for focused development tasks:

### test-runner
Expert Go test runner for the oCMS project. Handles running tests, debugging failures, and adding test coverage.

**Usage examples:**
- "Run all tests with coverage"
- "Test the cache package"
- "Debug failing API tests"
- "Add tests for the webhook feature"

**Invoke:** `@test-runner` or use the `/test` command

### db-manager
Database migration and query management specialist. Works with goose migrations and SQLC code generation.

**Usage examples:**
- "Create a migration for a comments table"
- "Regenerate SQLC code"
- "Add a query to fetch pages by tag"
- "Check migration status"

**Invoke:** `@db-manager` or use `/migrate` or `/sqlc-generate` commands

### api-developer
REST API development expert. Helps develop, test, and debug API endpoints with authentication and validation.

**Usage examples:**
- "Add a new API endpoint for comments"
- "Test the pages API endpoint"
- "Debug API authentication issues"
- "Add pagination to the media API"

**Invoke:** `@api-developer` or use the `/api-test` command

### module-developer
Module system specialist. Creates and manages modules with lifecycle hooks and i18n support.

**Usage examples:**
- "Create a new analytics module"
- "Add a hook to track page views"
- "Create translations for a module"
- "Debug module registration issues"

**Invoke:** `@module-developer`

### security-auditor
Read-only security reviewer. Analyzes source, configuration and existing scan reports, then returns findings and proposed remediation.

**Usage examples:**
- "Review these vulnerability scan results"
- "Assess the dependency findings in this report"
- "Review CSRF protection"
- "Audit API authentication"

**Invoke:** `@security-auditor` for a review of source and existing evidence.
The caller saves any separate section reports. Use `make security-audit-local`
in a terminal for fresh dependency scan logs.

### code-quality-auditor
Code quality scanner for Go applications. Detects duplicate code, unhandled errors, constant comparisons, empty slice literals, package name collisions, and high-risk DOM-XSS sink flows (`innerHTML`, redirect sinks).

**Usage examples:**
- "Run a quick code quality scan"
- "Check for unhandled errors"
- "Find duplicate code in tests"
- "Check for package name collisions"

**Invoke:** `@code-quality-auditor` or use the `/code-quality` command

### frontend-developer
Admin Dashboard UX developer. Creates and modifies admin UI components using templ and templUI. Manages templUI CLI workflow (init, add, update, list) and handles embedded asset integration.

**Usage examples:**
- "Add a data table to the pages list"
- "Create a modal dialog for confirmation"
- "Add a dropdown menu to the toolbar"
- "Build a stats card for the dashboard"
- "Install templUI button and card components"

**Invoke:** `@frontend-developer` or use `/templui-add` and `/templui-list` commands

## Claude Code Slash Commands

Quick commands for common development tasks:

### /test
Run all Go tests uncached with verbose output, coverage reporting and a development session secret.

### /build
Build the production binary. Compiles SCSS assets and creates the `bin/ocms` binary.

### /migrate
Manage database migrations using goose. Checks status and applies pending migrations.

### /sqlc-generate
Regenerate SQLC Go code from SQL queries in `internal/store/queries/`.

### /dev-server
Start the development server with asset compilation. Runs `make dev` and reports server status.

### /api-test
Test REST API endpoints with actual HTTP requests. Starts server, runs curl tests, and reports results.

### /security-audit
Hand off to `make security-audit` in a terminal. The launcher saves the
combined Markdown report under `.audit/run-*/report.md`.

### /code-quality
Scan the project for code quality issues including unhandled errors, duplicate code, constant comparisons, empty slice literals, package name collisions, CSP template safety, and high-risk DOM-XSS sink flows (`innerHTML`, redirect sinks).

### /commit-prepare
Test the exact candidate tree before preparing a draft. Use `quality` or `q` to include quality checks. `/commit-do` hands off approval of the tested tree and message to the terminal helper.

### /templui-add
Add templUI components to the project. Handles CLI installation, `.templui.json` initialization, component download, Tailwind CSS source scanning, and post-install steps (`templ generate`, `go mod tidy`, `make assets`).

### /templui-list
List available templUI components or fetch documentation for a specific component. Shows installed vs available status.

### /update-wiki
Publish local wiki changes to GitHub. The wiki is a git submodule at `wiki/` pointing to `github.com/olegiv/ocms-go.wiki.git`. Stages, commits, and pushes wiki changes, then updates the submodule pointer in the main repo.

### /clean
Clean build artifacts, compiled binaries, and development databases.

### /fly-deploy
Use the [demo script](.fly/scripts/deploy.sh) with the private profile under `OCMS_FLY_CONFIG_DIR` or the sibling `ocms-deploy-private` directory. Use `--check` for validation and `--status` for read-only health checks. Deploy only with explicit authorization. See the [demo guide](docs/demo-deployment.md).

## How to Use Claude Code Extensions

**Agents** - For complex, multi-step tasks requiring specialized knowledge:
```
@agent-name Your question or task here
```

**Commands** - For quick, predefined workflows:
```
/command-name
```

**Examples:**
```
@test-runner Run all tests and report coverage

/test

@db-manager Create a migration to add a comments table

/migrate

@api-developer Add a new endpoint for fetching user statistics

/api-test

@security-auditor Review the authentication code and return your findings

/security-audit

@frontend-developer Build a confirmation dialog for page deletion using templUI

/templui-list

/templui-add button card dialog
```
