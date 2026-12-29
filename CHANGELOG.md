# Changelog

All notable changes to oCMS will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.40.0] - 2026-12-29 - Reliable analytics and improved diagnostics

### Upgrade notes

- Upgrading from v0.39.0 requires no new database migrations or environment
  variables.
- If you parse access logs, use `request_id` to match a public form submission
  to its outcome. Honeypot rejections now use the same format as other
  rejections, with `reason=honeypot`.

### Fixed

- **Analytics under load.** Daily aggregation, startup catch-up and manual
  backfills use the existing path index to calculate bounce counts. This
  shortens the time SQLite holds the write lock when its statistics are
  stale. [#273](https://github.com/olegiv/ocms-go/issues/273)
- **Page views during writes.** Analytics retries a page view when SQLite
  reports a temporary lock, preserving the original timestamp and visitor
  identity. Attempts share a six-second limit. Sustained contention can
  still cause dropped views. [#274](https://github.com/olegiv/ocms-go/issues/274)
- **Scheduled publishing.** The scheduler skips the cleanup write when
  no expired page write responses need to be cleared.
- **Page requests.** Canceled lookups no longer generate spurious server
  errors. A failed language lookup returns a server error instead of
  reporting the page as missing.
- **Embed startup.** Production HTTPS checks retry temporary DNS failures
  after four seconds and then eight seconds. Invalid endpoints and missing
  hostnames still stop startup. [#282](https://github.com/olegiv/ocms-go/pull/282)
- **Configuration warnings.** Anonymous public API reads skip API key
  network checks. Startup no longer warns about empty mandatory host
  lists when the corresponding embed or webhook feature is inactive.
  [#278](https://github.com/olegiv/ocms-go/pull/278),
  [#279](https://github.com/olegiv/ocms-go/pull/279)

### Added

- **Public form diagnostics.** Operators can distinguish saved submissions,
  validation failures and storage errors even when each returns HTTP 200.
  The outcome log includes the request ID and omits submitted values.
  [#277](https://github.com/olegiv/ocms-go/pull/277)
- **Content Security Policy reports.** Violation logs retain the directive
  name and record whether its source list contained a nonce in
  `directive_had_nonce`. They omit the source list and nonce value.
  [#278](https://github.com/olegiv/ocms-go/pull/278),
  [#280](https://github.com/olegiv/ocms-go/pull/280)

### Dependencies

- Updated the MaxMind DB reader to v2.10.1 for GeoIP lookups and the
  SQLite dependencies `modernc.org/libc` to v1.83.6 and `go-strftime` to
  v1.3.0. The SQLite driver remains at v1.64.0.
- Updated the stylesheet build tools to Sass 2.3.0 and `magic-string` 1.5.4.

### Documentation

- Corrected the Fly.io demo database commands and the Rattle wiki link.

## [0.39.0] - 2026-12-21 - Reliable translations and SQLite snapshot diagnostics

### Upgrade notes

- Upgrading from v0.38.0 requires no new database migrations or environment
  variables.
- Update both `ocms` and `ocmsctl` to benefit from the translation fixes
  and new database snapshot diagnostics.
- Existing database inconsistencies are reported during snapshot verification.
  No historical records are automatically modified or removed.

### Fixed

- **Translation cleanup.** Deleting a form, tag or category now removes its
  incoming and outgoing translation links in the same database transaction.
  Surviving objects and unrelated translations remain intact. Deleted
  translations no longer leave stale links that prevent retranslation or
  removal of an otherwise unused language.
  [#268](https://github.com/olegiv/ocms-go/issues/268),
  [#271](https://github.com/olegiv/ocms-go/pull/271)
- **Atomic translation creation.** Creating a translated form, tag or category
  now saves the new object, copied form fields and translation link together.
  If any required operation fails, the entire transaction rolls back and the
  administrator receives an error. Existing translations are detected before
  creating another copy.
  [#269](https://github.com/olegiv/ocms-go/issues/269),
  [#271](https://github.com/olegiv/ocms-go/pull/271)
- **Translation cache consistency.** Translation caches are refreshed after
  successful changes, including taxonomy deletion through the REST API,
  content imports, rollbacks and removal of generated development content.
  [#271](https://github.com/olegiv/ocms-go/pull/271)

### Added

- **SQLite snapshot diagnostics.** `ocmsctl` now checks completed database
  copies during backups, pulls and pre-release snapshots. The new diagnostics
  report foreign key violations grouped by relationship, the number of
  distinct affected rows and translation links with missing page, form, tag
  or category endpoints.
  [#270](https://github.com/olegiv/ocms-go/issues/270),
  [#271](https://github.com/olegiv/ocms-go/pull/271)

Diagnostics are written to standard error, keeping compressed database
streams intact. Logical inconsistencies produce warnings while preserving
usable recovery copies. Structural integrity failures continue to fail the
operation.

The checks run against read-only snapshots and report aggregate results
without exposing individual database records.

### Documentation

- **Formal verification with Rattle.** The README and
  [GitHub Wiki](https://github.com/olegiv/ocms-go/wiki/Formal-Verification-with-Rattle)
  now explain how oCMS verifies blog pagination against a formally verified
  Rattle reference. The documentation covers the proof boundaries, regression
  testing workflow and synthetic origin of the 302 recorded reference cases.
  Running oCMS and its standard test suite requires no Rattle installation.
  [#265](https://github.com/olegiv/ocms-go/issues/265),
  [#266](https://github.com/olegiv/ocms-go/pull/266)
- **Deployment and recovery.** Updated the
  [deployment guide](https://github.com/olegiv/ocms-go/blob/614c87105313338e5c2fc76e9726b98df1554c4e/docs/deploy-ubuntu-plesk.md#backups)
  to explain snapshot diagnostics, warning interpretation and recovery-copy
  retention.

## [0.38.0] - 2026-12-20 - Reliable blog pagination and database copies

### Upgrade notes

- Upgrading from v0.37.0 applies one reversible SQLite migration
  automatically at startup. It adds the `idx_pages_blog` index to improve
  blog listing queries. Back up your database before upgrading.
- **Upgrade `ocmsctl` before `ocms`** on installations where the absolute
  database-copy socket path exceeds 103 bytes. Both processes must be able
  to create private temporary directories and symbolic links under `/tmp`.
  Short paths require no changes.
  [#258](https://github.com/olegiv/ocms-go/pull/258)
- No new environment variables are required.

### Fixed

- **Blog pagination and publication timing.** Future-dated articles no
  longer appear prematurely in blog listings, inflate page counts or
  displace visible articles. Posts with identical publication times are
  ordered consistently by descending article ID. Undated posts appear
  last. Extremely large page numbers correctly return an empty result.
  [#261](https://github.com/olegiv/ocms-go/pull/261)
- **Recent Posts across the website.** Homepage listings and Recent Posts
  sidebars now respect publication times, including multilingual pages,
  category and tag archives, search pages and themes displaying article
  sidebars. HTML and Markdown homepage listings use the same eligible
  articles. [#263](https://github.com/olegiv/ocms-go/pull/263)
- **Database copies with long paths.** Live SQLite copies now work on Linux
  and macOS when the database-copy socket path exceeds the operating
  system's address limit. The socket and working copies remain beside the
  database. [#258](https://github.com/olegiv/ocms-go/pull/258)
- **Error reporting.** The snippets editor preserves localized validation
  messages for wrapped errors. Site readiness checks retain the underlying
  error for diagnostics. [#262](https://github.com/olegiv/ocms-go/pull/262)

### Changed

- **Consistent blog queries.** Blog listings, article counts and Recent
  Posts use a single publication cutoff and a consistent SQLite snapshot.
  Indexed queries select article IDs before loading full article content,
  improving pagination on large archives.
  [#261](https://github.com/olegiv/ocms-go/pull/261)
- **Rattle-based verification.** An evaluation of the Rattle programming
  language uncovered pagination and publication-timing defects in oCMS.
  The production implementation uses optimized SQLite queries, with
  automated regression tests comparing their ordering against 302 recorded
  results from a formally verified Rattle reference implementation. No
  Rattle runtime is required.
  [#261](https://github.com/olegiv/ocms-go/pull/261),
  [#263](https://github.com/olegiv/ocms-go/pull/263)
- **Code quality.** Simplified server routing and management command
  dispatch. Resolved all 13 existing lint findings while preserving the
  existing lint rules and complexity threshold.
  [#262](https://github.com/olegiv/ocms-go/pull/262)

## [0.37.0] - 2026-12-19 - Local startup URLs and browser launch

### Upgrade notes

- Upgrading from v0.36.0 requires no new database migrations or environment
  variables.
- For **custom themes**, update any integrity hashes pinned to the previous
  versions of bundled JavaScript libraries, particularly Alpine.js. Use the
  updated starter theme as a reference.
  [#254](https://github.com/olegiv/ocms-go/pull/254)

### Added

- **Local startup URLs.** Once the development server starts listening,
  `ocms serve` displays the website and admin URLs in the terminal, together
  with the Ctrl+C shortcut to stop the server. Both URLs use the actual
  listening port, including overrides such as `OCMS_SERVER_PORT=8081`.
  [#251](https://github.com/olegiv/ocms-go/pull/251)
- **Open your site automatically.** Run `ocms serve --open` to request both
  pages in your default browser. Your browser determines whether they open
  in separate tabs or windows. Plain `ocms serve` continues to start without
  launching a browser.

```bash
./ocms init my-site
cd my-site
../ocms serve --open
```

The startup banner and automatic browser launch are limited to development
servers listening on loopback addresses. If a browser cannot be launched,
including on headless Linux, the server keeps running.

### Fixed

- **Chromium console warnings.** Removed the obsolete `interest-cohort` and
  `browsing-topics` directives from the default Permissions-Policy header in
  development and production. All eight remaining restrictions are preserved.
  Custom policies remain unchanged.
  [#253](https://github.com/olegiv/ocms-go/pull/253)

### Changed

- **OAuth compatibility.** Preserved transactional refresh-token rotation
  with go-oauth2 4.6.1, including replay detection and retry handling after
  storage failures. [#254](https://github.com/olegiv/ocms-go/pull/254)
- **Frontend dependencies.** Updated HTMX to 4.0.2, Alpine.js and its plugins
  to 3.17.6, TinyMCE to 8.12.0 and Swagger UI to 5.36.0. Refreshed script
  integrity hashes across the admin interface, bundled themes and API
  documentation.
- **Go dependencies and build tooling.** Updated 17 Go modules, including
  html-to-markdown 2.5.3 and Goldmark 1.8.8, alongside Sass 2.2.0 and
  Playwright 1.66.1. [#252](https://github.com/olegiv/ocms-go/issues/252),
  [#254](https://github.com/olegiv/ocms-go/pull/254)

## [0.36.0] - 2026-12-16 - Header and Footer Scripts, plus safer HTML caching

### Upgrade notes

- If a proxy or CDN caches HTML, configure it to honor `Cache-Control: no-store`.
  After upgrading all instances, [purge cached HTML once](https://github.com/olegiv/ocms-go/blob/v0.36.0/docs/reverse-proxy.md#html-and-cdn-caching)
  at every layer, including language and query variants. Keep static asset caching enabled.

### Added

- **[Header and Footer Scripts](https://github.com/olegiv/ocms-go/blob/v0.36.0/docs/snippets-module.md)**
  lets administrators add trusted HTML, JavaScript and CSS site-wide or to one
  translation of a Page or Post. The module is off by default. Enabling it
  requires your current administrator password. Once enabled, any signed-in
  administrator can edit the code. [#207](https://github.com/olegiv/ocms-go/issues/207)
- **Preview with snippets** runs saved code on a draft. Ordinary previews omit
  snippets. Custom layouts can opt in with `{{.EnableSnippets}}`. The
  [examples](https://github.com/olegiv/ocms-go/tree/v0.36.0/docs/examples/snippets)
  cover syntax highlighting and an article table of contents.

### Security

- Public theme HTML, including error pages, and the API reference at
  `/api/v2/docs` now send `Cache-Control: no-store` to prevent stale pages
  and CSP nonce reuse. Internal caches remain in use. Regression tests
  check the headers and nonce freshness. [#247](https://github.com/olegiv/ocms-go/issues/247)
- The Event Log records snippet changes and denied edits without storing
  the code. `ocmsctl` removes site and page snippets from production database
  copies pulled into development. [#248](https://github.com/olegiv/ocms-go/pull/248)

### Development

- Both Fly.io staging profiles now run without hCaptcha keys. Production
  defaults are unchanged. [#248](https://github.com/olegiv/ocms-go/pull/248)
- Resolved 41 NilAway diagnostics in Go code and tests while keeping the
  same analysis coverage. [#249](https://github.com/olegiv/ocms-go/issues/249)

### Thanks

Thanks to [@c-nv-s](https://github.com/c-nv-s) for proposing site-wide and
per-page scripts in [#207](https://github.com/olegiv/ocms-go/issues/207)
and [pointing us to HTMX’s `hx-csp` extension](https://github.com/olegiv/ocms-go/issues/207#issuecomment-6785681637).

## [0.35.0] - 2026-12-14 - Refreshed Fly.io demo and admin walkthrough

### Fly.io demo

- **Explore a realistic sample site.** The demo homepage and articles use
  editorial photos with responsive variants. The homepage links to the back
  office, the getting-started article, and the repository.
  [#227](https://github.com/olegiv/ocms-go/issues/227),
  [#231](https://github.com/olegiv/ocms-go/issues/231)
- **Follow the admin walkthrough.** Fill the current demo credentials from
  the sign-in page, then open the sample article from the dashboard and
  follow it to the published view. The editor marks the sample read-only.
  [#225](https://github.com/olegiv/ocms-go/issues/225),
  [#226](https://github.com/olegiv/ocms-go/issues/226)
- **Save and reopen shared drafts.** Start a new draft or inspect a seeded
  editorial example. Published and scheduled pages stay read-only. The
  daily Fly.io reset at 01:00 UTC clears shared drafts.
  [#229](https://github.com/olegiv/ocms-go/issues/229),
  [#230](https://github.com/olegiv/ocms-go/issues/230)
- **Inspect a sample Contact form.** The example includes field types,
  required fields, and validation rules. Its public preview has disabled
  controls and rejects submissions.
  [#232](https://github.com/olegiv/ocms-go/issues/232)
- **Keep your session across a Fly Machine restart.** Restarting the app
  rotates the shared demo password while preserving existing sessions.
  The daily database reset still ends those sessions.
  [#228](https://github.com/olegiv/ocms-go/issues/228)

### Back office

- The API reference opens inside the admin layout. The standalone API
  documentation remains available. The import, export, and image-picker
  controls have contextual help in English and Russian.
  [#223](https://github.com/olegiv/ocms-go/issues/223),
  [#224](https://github.com/olegiv/ocms-go/issues/224)
- Import and export explain the JSON and ZIP workflows. Demo visitors can
  inspect the screens in read-only mode.
  [#222](https://github.com/olegiv/ocms-go/issues/222)

### Security

- Demo draft forms have a 64 KiB request limit, per-IP throttling, and a
  shared budget of 256 successful saves per reset. Draft saves also skip
  outbound page webhooks in demo mode.
  [#246](https://github.com/olegiv/ocms-go/pull/246)
- The reserved demo Contact route blocks submissions even when an existing
  form or redirect uses that path. Public navigation shows page-backed links
  only while their targets are published.
  [#246](https://github.com/olegiv/ocms-go/pull/246)

## [0.34.0] - 2026-12-09 - Safer deployments with ocmsctl and Sentinel fixes

### Upgrade notes

- **Stop the site before `ocms migrate` or `ocms mfa-reset`.** Both now refuse while any process has the database open. [#242](https://github.com/olegiv/ocms-go/pull/242)
- **`make deploy` needs `RELEASE`.** Pass `RELEASE=vX.Y.Z` or `RELEASE=local`; a shared deploy names the whole group with `SITES=--shared-sites`. [#242](https://github.com/olegiv/ocms-go/pull/242)
- **Site logs move to `/var/log/ocms/<site>/ocms.log`** from each site's next start. Point log readers at the new path. [#242](https://github.com/olegiv/ocms-go/pull/242)
- **Regenerate custom module views with templ 0.3.1118** before rebuilding. Source builds require Go 1.27.5. [#243](https://github.com/olegiv/ocms-go/pull/243), [#244](https://github.com/olegiv/ocms-go/pull/244)

### Deployment with ocmsctl

- **Deploy from a release download.** Every release archive now carries `ocmsctl` next to `ocms`, so a server can be set up and updated without a checkout. Before contacting the server, `bootstrap`, `migrate` and `layout` check that the file is a Linux build of ocmsctl for the server's architecture (`--arch`) and no older than the installed tool (`--allow-downgrade` overrides this). The server test-runs the upload before it replaces its tool, and `ocmsctl version` prints the build's version. [Release download guide](https://github.com/olegiv/ocms-go/blob/v0.34.0/docs/deploy-ubuntu-plesk.md#from-a-release-download), [#244](https://github.com/olegiv/ocms-go/pull/244)
- **Move a shell-script server onto ocmsctl.** `make server-migrate` adopts the running sites without restarting them and retires the scripts' cron jobs; `/etc/cron.d/ocms` then runs `ocmsctl backup` and `ocmsctl check`. [#242](https://github.com/olegiv/ocms-go/pull/242)
- **Give a site its own release track.** `ocmsctl site pin` and `deploy --release` with `--modules-from` let one site run a build with its own modules. `ocmsctl layout` moves a server between separate tracks and one shared file with a module policy. [#242](https://github.com/olegiv/ocms-go/pull/242)
- **Back up without writing to a live database.** Backups, `pull` and the snapshot before every deploy and rollback ask the running site for its own copy over a private socket, and an older release is copied read-only. Snapshots are integrity-checked. [#242](https://github.com/olegiv/ocms-go/pull/242)
- **Refuse what can damage a database.** ocmsctl will not stop, restart or copy a site whose process maps a deleted `-shm`, and the five-minute check alerts instead of restarting it. The deployment guide describes the rescue. [#242](https://github.com/olegiv/ocms-go/pull/242)

### Security

- systemd no longer reads a site's `.env` or writes its log inside the site's tree as root: oCMS reads `.env` itself, and unit output goes to a root-owned directory. Deploys refuse a unit that has not been converted. [#242](https://github.com/olegiv/ocms-go/pull/242)
- A separate job attests the release archives and `checksums.txt`, and the release workflow checks each binary's recorded version and platform before publishing. [#244](https://github.com/olegiv/ocms-go/pull/244)
- Findings from the security audits of these changes are fixed, each with a drift test. [#242](https://github.com/olegiv/ocms-go/pull/242), [#244](https://github.com/olegiv/ocms-go/pull/244)

### Sentinel

- **No more lockouts from shared addresses.** Automatic bans skip loopback, private, CGNAT and trusted-proxy addresses (the request is still refused), and start-up removes such bans, recording each one. Every trap hit is banned, whatever headers it carries. [#241](https://github.com/olegiv/ocms-go/pull/241)
- Start-up refuses an `OCMS_TRUSTED_PROXIES` entry that is an IPv4-mapped CIDR shorter than /96, and oCMS warns when an untrusted private proxy sends forwarding headers. In demo mode, Sentinel is read-only and visitor IP addresses are masked. [#241](https://github.com/olegiv/ocms-go/pull/241)

### Other changes

- Go 1.27.5 and updated modules, among them modernc.org/sqlite 1.64.0, huma 2.41.0, the MCP Go SDK 1.9.1 and goose 3.30.2. [#243](https://github.com/olegiv/ocms-go/pull/243), [#244](https://github.com/olegiv/ocms-go/pull/244)
- The generated logrotate configuration names who rotates each log, so Ubuntu's group-writable `/var/log` no longer stops the backup log from rotating. [#244](https://github.com/olegiv/ocms-go/pull/244)

## [0.33.0] - 2026-11-22 - Go deployment and media tools

### Go deployment

- **Deploy with `ocmsctl`.** The Go tool replaces the shell deployment scripts. It verifies uploaded binaries, restarts sites, and checks their health. Successful deployments retain the latest three releases for rollback, and failed health checks show recent site logs. [#221](https://github.com/olegiv/ocms-go/pull/221)
- **Back up, monitor, and copy sites.** Backup and monitoring failures reach cron mail or an alert hook. `ocmsctl pull` copies a scrubbed snapshot for development while the production site keeps serving.
- **Upgrade existing deployments.** Move shell-based deployments to Go `ocmsctl` and systemd. The existing site registry and directories are compatible. [Deployment migration guide](https://github.com/olegiv/ocms-go/blob/0489c49f05a264305b25d43481460393263f44cf/docs/deploy-ubuntu-plesk.md#moving-from-the-shell-scripts)

### Media tools

- **Upload directly from the picker.** Add and select an image from Featured Image, Open Graph, TinyMCE, or theme settings while keeping unsaved edits. [#217](https://github.com/olegiv/ocms-go/pull/217)
- **Pick and insert images in TinyMCE.** The picker opens above TinyMCE dialogs and keeps **Insert** visible on short screens. **Small** and **Medium** use their matching variants when available and fall back to the original image. [#238](https://github.com/olegiv/ocms-go/pull/238)
- **Use generated variants in REST v2 and MCP.** Clients must treat `thumbnail`, `medium`, and `large` URLs as optional. `POST /api/v2/media` returns `422 validation_error` for corrupt images and images that exceed decoding limits. [#217](https://github.com/olegiv/ocms-go/pull/217), [#238](https://github.com/olegiv/ocms-go/pull/238)

### Other changes

- Source builds require Go 1.27.4, which includes security fixes for `net/http` and the build toolchain. Unsafe menu URL schemes are blocked during import and rendering. [#215](https://github.com/olegiv/ocms-go/pull/215), [#218](https://github.com/olegiv/ocms-go/pull/218)
- Site settings validate `site_logo` on save and import and require `site_url` to be an HTTP(S) origin. Regenerate custom module views with templ 0.3.1100 before rebuilding. [#218](https://github.com/olegiv/ocms-go/pull/218)
- Added GitHub issue and pull request templates, a Code of Conduct, and an accessibility statement. [#239](https://github.com/olegiv/ocms-go/pull/239)

### Thanks

Thanks to [@c-nv-s](https://github.com/c-nv-s) for requesting in-picker uploads and reporting that the media picker opened behind TinyMCE dialogs. [#211](https://github.com/olegiv/ocms-go/issues/211), [#233](https://github.com/olegiv/ocms-go/issues/233)

## [0.32.0] - 2026-11-10 - MCP authoring and editorial review

Connect an MCP client to create, edit and translate drafts in oCMS. Editors
can review revisions and their sources, preview changes, and share
revocable previews before publication.

### Changed

- Back up the database before upgrading. To return to 0.31.x, restore
  that backup.
- **Event Log retention on upgrade.** Earlier releases kept events indefinitely.
  Existing recognized diagnostics older than 90 days become eligible for
  deletion on the first run. Security and audit records (including sign-in,
  MFA, API-key, account and configuration changes, and share-link actions)
  are kept by default, and unclassified events are always kept. Configure the
  two windows with
  `OCMS_EVENT_DIAGNOSTIC_RETENTION_DAYS` and `OCMS_EVENT_AUDIT_RETENTION_DAYS`
  (`0` keeps the class). Set `OCMS_EVENT_CLEANUP_ENABLED=false` before
  restarting to disable cleanup. Deletion can only be reversed from a backup.
  SQLite keeps freed pages for reuse. See [Event Log retention](https://github.com/olegiv/ocms-go/blob/v0.32.0/docs/scheduler.md#event-log-retention)
  for monitoring and reclaiming disk space.
- **Everyone signs in again after upgrading.** Session tokens are now
  hashed in storage, so existing sessions end in every environment.
- **Production is the default (I-10).** Set `OCMS_ENV` explicitly before
  upgrading. Unset or empty selects production. Only `development`,
  `staging` and `production` are accepted. Other values fail startup.
  Staging and production apply the same hardening. Earlier releases
  applied these defaults only to `production`, so sites with
  `OCMS_ENV=staging` need the same checks. Startup can fail on flagged
  page HTML, including drafts, or missing CAPTCHA verification even with
  no public forms. It also fails while the seeded default admin password
  is still active. Rendering sanitizes legacy HTML, and even a title-only
  editor save can persist the sanitized body. API keys without expiry,
  with a lifetime over 90 days, or without a per-key source CIDR fail
  authentication. Staging and production require MFA at sign-in by default.
  When existing sessions end, users without MFA will need to enroll.
  Both modes use a Secure `__Host-session` cookie and HSTS. Startup
  refuses non-HTTPS URLs for active webhooks, scheduled HTTP tasks and embed
  providers, and refuses `OCMS_WEBHOOK_FORM_DATA_MODE=full` under the
  production defaults.
  Check the MFA key, trusted proxies and required allowlists before switching.
  See the [upgrade checklist](https://github.com/olegiv/ocms-go/blob/v0.32.0/README.md#upgrading-sites-with-no-ocms_env).
- **Stricter script CSP (L-7).** Production and staging omit `'unsafe-eval'`.
  The bundled `alpine.min.js` is now the Alpine CSP build in every
  environment, including development. Custom themes need CSP-compatible
  Alpine expressions and the asset's new integrity hash. See
  [custom theme scripting](https://github.com/olegiv/ocms-go/blob/v0.32.0/docs/custom-themes.md#javascript-best-practices).
- CSRF failures are logged at WARN instead of ERROR, so they no longer
  reach the `OCMS_ERROR_LOG_PATH` file, and the Event Log keeps at most
  one per 30 seconds. Repeated sign-ins to unknown or locked accounts and
  rejected public form and embed proxy requests are recorded once per
  source every 30 seconds. Wrong passwords and lockouts are always
  recorded.
- JSON and ZIP page imports apply the same HTML sanitization and
  suspicious-markup blocking as editor saves, so an import that earlier
  releases accepted can be refused under the production defaults.
- Update the Go dependencies and browser assets, including HTMX 4.0.1,
  TinyMCE 8.10.1, Swagger UI 5.34.1 and Tailwind CSS 4.3.5.
  `golang.org/x/crypto` moves to an untagged revision without the unused
  OpenPGP package. Chi stays at 5.5.0. CVE-2026-122132 affects its
  `RedirectSlashes` middleware, which oCMS does not use. Chi will be
  updated once the [upstream fix](https://github.com/go-chi/chi/pull/1238)
  is released.

### Added
- **New configuration options.** MCP OAuth stays off until
  `OCMS_OAUTH_ENABLED=true`. It needs `OCMS_SITE_URL` (HTTPS outside
  development loopback) and the active MCP module, and startup refuses it
  in demo mode. Once enabled, client metadata is fetched only from
  `claude.ai` and `chatgpt.com` unless `OCMS_OAUTH_CIMD_ALLOWED_HOSTS` is
  set (empty allows none). `OCMS_OAUTH_PRE_REGISTERED_CLIENTS` lists
  reviewed clients. Dynamic registration (`OCMS_OAUTH_ALLOW_DCR`) is off
  by default, and `OCMS_OAUTH_DCR_INITIAL_ACCESS_TOKEN` limits it to
  holders of the token. Generate the token with `openssl rand -hex 32`.
  An invalid value fails startup even when OAuth is off. Access tokens
  last `OCMS_OAUTH_ACCESS_TTL` seconds (default 3600) and refresh families
  `OCMS_OAUTH_REFRESH_TTL_DAYS` days (default 30). Draft authoring stays
  off until enabled in **Admin → MCP Server**, and `OCMS_AI_DISABLED=true`
  blocks draft tools. `OCMS_PREVIEW_LINK_TTL_HOURS` accepts 1–24 (default
  24). `OCMS_SEED_ADMIN_PASSWORD` accepts a password of at least 12
  characters. Set `OCMS_REQUIRE_SEED_ADMIN_PASSWORD=true` to require it
  when seeding.
- **Connected apps and OAuth retention (R1.7).** Account-owned OAuth
  and MCP API-key metadata/revocation, administrator oversight, and bounded
  transactional cleanup that preserves active-family refresh-replay evidence.
  See [Connected apps](https://github.com/olegiv/ocms-go/blob/v0.32.0/docs/connected-apps.md).
- **Editorial review and previews (R1.6).** Review recorded provenance,
  validation and claims by revision. Open session previews or create
  expiring, revocable share links for a selected revision. Share tokens
  travel in the URL fragment and are redeemed in a POST body.
- Review an existing translation against the current source revision
  from the editor and record its updated source basis and reviewer.
- **Draft authoring (R1.5).** Opt-in owned draft creation, updates, linked
  translations and private reads over MCP, with original-input retries, revision
  checks, rolling user quotas and separate provenance. Returns session
  preview URLs. See
  [Draft authoring](https://github.com/olegiv/ocms-go/blob/v0.32.0/docs/draft-authoring.md).
- **Authoring context (R1.4).** Database-only reference grounding with shared
  frontend routing, recorded revisions, bounded existing taxonomy/media and
  duplicate/overlap feedback. Adds editorial style guides/presets, three MCP
  prompts, resource and tool parity, and language filters. Draft writes use
  this context. See [Authoring context](https://github.com/olegiv/ocms-go/blob/v0.32.0/docs/authoring-context.md).
- **Draft validation engine (R1.3).** Strict create/update inputs, localized
  issues, safe Markdown with existing media references, explicit link policy,
  loss-aware Markdown reads and metadata updates that preserve rich HTML.
  Shared sanitization preserves explicit link relations through saves and
  rendering. See [Draft contract](https://github.com/olegiv/ocms-go/blob/v0.32.0/docs/draft-contract.md).
- **Atomic page-write foundations (R1.2).** Complete page revisions and
  provenance, editor conflict handling, owner/admin AI-edit consent, retained
  idempotency and revision tracking across API, scheduler, imports and cleanup.
  REST updates to AI-editable pages require `base_revision`. See
  [Page writes](https://github.com/olegiv/ocms-go/blob/v0.32.0/docs/page-writes.md).
- **Opt-in MCP OAuth (R1.1).** Authorization code with S256 PKCE, scoped
  browser consent after fresh password/MFA sign-in, issuer/resource discovery,
  bounded client metadata and optional public-client registration. SQLite
  stores only opaque credential hashes; atomic code redemption, refresh
  rotation/reuse revocation and current account checks protect access.
  Connections can be revoked from Account → Connected apps.
  See [OAuth configuration](https://github.com/olegiv/ocms-go/blob/v0.32.0/docs/oauth.md).
- Check staged Starter layouts against the bundled Alpine and Alpine Collapse
  files before upload. The preflight command rejects stale integrity hashes.

### Fixed
- Preserve punctuation and localized text in inline-image alt attributes
  through sanitization, draft reads and Markdown resaves.
- Preserve unchanged page HTML on status and metadata saves so publication
  does not falsely mark translations stale.
- Preserve existing images and aliases during page edits and restores. Keep
  submitted editor input available when a save is refused or interrupted.
- Reject malformed API-key permission arrays instead of retaining partial
  permissions after JSON decoding fails or encounters a non-string entry.
- Restore admin controls under the stricter CSP and allow the GA4 hosts needed
  by the Analytics module's optional advertising features.

### Security
- Limit OAuth refresh issuance per grant and account. When the budget is
  exhausted, return `Retry-After` without consuming the client's refresh
  token. Bind remote client-metadata requests to configured hosts.
- Limit API-key share links to the issuing key's expiration, including links
  that were already stored.
- Verify deployment binaries before installation, restrict access to backups
  and bootstrap data, and scrub credentials from production-to-development
  database copies.
- Tighten custom CSS rendering, ZIP imports, redirect handling, API-key
  policy transactions and site-owner execution of backup and process helpers.

## [0.31.0] - 2026-11-04 - Editor formatting and page-text search

### Added
- **Status page link.** The new **Status Page URL** setting in
  `/admin/config` (for example, an UptimeRobot public status page) adds a
  "Status" link (`rel="nofollow noopener noreferrer"`) to the footer of the
  default, developer and starter themes, and a status icon next to "View
  site" in the admin header. Custom themes can render it from
  `.StatusPageURL`. Only absolute `http`/`https` URLs are
  accepted; an empty value hides the link.
- **A save that loses markup says so.** With `OCMS_SANITIZE_PAGE_HTML` on
  (the production default), creating or updating a page in the admin
  editor, or restoring a version, silently dropped any element, attribute
  or inline style the site does not allow. The editor now reopens with a
  warning naming what was removed (up to five items), and the Event Log
  records it for the page.

### Changed
- **Site search matches the text visitors read, not the stored HTML.**
  Public search and the MCP `search_pages` tool matched words found only
  in markup (tag and attribute names, classes, inline styles, link URLs),
  and result excerpts quoted raw HTML. Pages are now indexed by their
  readable text in a new `page_search` full-text index, and excerpts are
  plain text with the matched words highlighted. A migration creates the
  index and queues every existing page; oCMS indexes the queue in batches
  of 100 during searches and in the background, so on a large site the
  first searches after the upgrade can miss pages not indexed yet. Nothing
  has to be run by hand, and the old `pages_fts` index is kept, so an
  earlier oCMS binary still runs on the upgraded database. Resolves
  [#203](https://github.com/olegiv/ocms-go/issues/203), reported by @StratoNET.
- The Privacy module's Klaro consent banner now ships from the unmodified
  Klaro 0.7.22 browser files, vendored with their BSD-3-Clause license in
  `web/static/vendor/klaro`, instead of the npm `klaro` package, which
  pulled 138 unused build packages (an ESLint/minimatch chain) into
  `make assets`. Consent behavior, asset URLs and integrity hashes are
  unchanged.
- GitHub releases are titled `vX.Y.Z - <title>` from the version's
  CHANGELOG heading (`## [X.Y.Z] - YYYY-MM-DD - <title>`) instead of the
  bare tag; the release workflow stops before building when the heading
  has no title.

### Fixed
- **Editor formatting survives page sanitization.** With
  `OCMS_SANITIZE_PAGE_HTML` on (the production default), saving a page
  removed every inline style, so alignment, text and background colours,
  underline and strikethrough, font family and size, line height, indent,
  and image and table layout vanished from the editor and the public page.
  The sanitizer now keeps the styles the TinyMCE editor writes, each
  limited to the elements that use it and value-checked (no positioning,
  URLs, negative margins or out-of-range sizes), plus the table `border`
  attribute. While sanitizing is on, the editor gets the same list as
  TinyMCE's `valid_styles`, so it no longer shows formatting a save would
  remove; a test keeps the two in step. Formatting already removed by an
  earlier save cannot be recovered: format those pages again. Pages saved
  with sanitizing off get their formatting back, because rendering no
  longer strips it. Resolves
  [#202](https://github.com/olegiv/ocms-go/issues/202), reported by @StratoNET.
- Links lost `target="_blank"` under page sanitization, although the
  editor sets it on new links by default. It is kept now, always with
  `rel="noopener"`.
- Public search labelled every result a page. Posts (the default page
  type) now keep their `post` type, so themes label them correctly.
- Since 0.23.0, draft titles in `/admin/pages` were plain text and a
  draft's editor had no **Preview** button. Both open the draft at its
  URL again; only admins and editors can see it there, while public
  users and visitors still get 404.
- Release notes on GitHub broke sentences mid-line: the release workflow
  published `CHANGELOG.md`'s wrapped lines as they are, and GitHub renders
  each newline of a release description as a line break. The new
  `scripts/release-notes.sh` joins each paragraph and list item onto one line.

### Security
- Update `golang.org/x/net` 0.61.0 → 0.62.0 for GO-2026-6860
  (CVE-2026-78661, quadratic time when the HTML parser coalesces text
  nodes) and GO-2026-6866 (CVE-2026-97045, raw text rendered without
  checking every ancestor's namespace), both reachable from Markdown
  conversion.

## [0.30.0] - 2026-10-24

### Breaking Changes
- **Production requires two-factor authentication for every account.**
  `OCMS_REQUIRE_MFA` defaults to `true` in production, and startup fails
  until `OCMS_MFA_KEY` is set (32+ bytes, distinct from
  `OCMS_SESSION_SECRET`; `openssl rand -base64 32`) or `OCMS_REQUIRE_MFA=false`
  is set explicitly. After the upgrade, each user sets up an authenticator app
  at their next sign-in, and sessions that started without a second factor are
  signed out. Back `OCMS_MFA_KEY` up with the database. `ocms init` and
  `scripts/deploy/setup-site.sh` now write one; demo mode and the Fly demo
  leave two-factor authentication off, authenticators enrolled before the
  switch included.

### Added
- **Two-factor authentication** with authenticator apps (TOTP, RFC 6238) and
  ten single-use recovery codes, for admin, editor and public accounts. After
  the password, `/login/mfa` asks for the code; the session holds no user until
  it passes, codes cannot be replayed, and wrong codes count toward the account
  lockout. Accounts that must use a second factor and have none set it up at
  `/login/mfa/setup`. `/account/security` sets up, replaces or turns off the
  authenticator and issues new recovery codes; the first setup asks for the
  password and every later change for a current code. TOTP secrets are
  sealed with AES-256-GCM under a key derived from `OCMS_MFA_KEY`.
- Administrators reset another user's second factor on the user edit page;
  `ocms mfa-reset <email>` does it from the command line for an administrator
  with nobody to reset them. Changing or resetting a second factor signs the
  account out of its other sessions.
- User changes that could hand an account to whoever holds an administrator's
  session now ask for that administrator's current password: a new password
  or email for any user, giving or taking away the admin role, and
  resetting another user's second factor. Wrong attempts count toward the
  login lockout, and a correct confirmation no longer clears earlier
  failures (theme import used to): only a full sign-in does. A content
  import no longer grants or removes the admin role when it overwrites a
  user, and lists the users it kept a role for. An import that brings in
  users rejects unknown roles and reads the old `viewer` role as `public`.
  A stolen session can no longer set a password of its own, reset an
  account's lockout by changing its email, create an administrator it
  controls to take the others over, or demote the real ones.
- Activating the DB Manager module asks for the administrator's current
  password in a dialog (wrong attempts count toward the lockout), so a
  stolen session cannot switch on its raw SQL to read sessions or rewrite
  users. Once active, its queries need no password: switch it off when done.
  Modules declare this with the new `module.PasswordGatedActivation`
  interface; they are registered inactive, `Registry.SetActive` refuses to
  activate them, and only `Registry.ActivateConfirmed`, behind the password
  check, does. The unused `SetModuleActive` store query is removed.

### Changed
- **Go 1.27.3** is now required for source builds; the Docker builder uses
  `golang:1.27.3-alpine`. It fixes GO-2026-6809 (compromised intermediate
  certificates trusted by `crypto/x509`), which `govulncheck` reports for
  Go 1.27.2. Prebuilt binaries must be rebuilt to pick it up.
- Update goose 3.28.0 → 3.29.0, modernc.org/sqlite 1.60.1 → 1.61.0 (SQLite
  3.54.1) with its pinned modernc libc 1.79.0, and boombuler/barcode to
  1.1.0, which renders the two-factor QR code byte for byte the same.
- Update Alpine.js and its collapse and sort plugins 3.17.4 → 3.17.5 and
  swagger-ui-dist 5.33.3 → 5.34.0, with refreshed integrity hashes.

### Fixed
- `/health` decided "signed in" from the session's user ID alone, so a
  session invalidated by a password change still got the authenticated, and
  for an administrator the full, health details until it expired. It now uses
  `middleware.SessionUser`, which applies the same staleness checks as every
  protected route, including the two-factor requirement. Sentinel's honeypot
  check uses it too. (Sentinel's middleware runs before sessions are loaded,
  so its admin and editor exemption from auto-ban paths has never applied
  there; that is unchanged.)
- **`deploy-binary.sh` and `deploy.sh` fail when an instance does not come
  up.** They printed `ocmsctl status` and reported "Deployment complete!"
  while every instance crash-looped on a missing `OCMS_MFA_KEY`. They now
  wait for each restarted instance to report healthy (`HEALTH_RETRIES`,
  default 15, `HEALTH_INTERVAL`, default 2 seconds), check it once more after
  the status, and exit 1 naming the instances that failed. `deploy-binary.sh`
  also goes on with the other instances when one does not stop or start,
  instead of leaving them stopped.
- Google Analytics 4 hits sent to `www.google.com/g/collect` were blocked by
  the Content-Security-Policy, so those events were lost. While the External
  Analytics module is active, `connect-src` now allows `https://*.google.com`,
  as Google's CSP guide lists for GA4.
- The notices on the two-factor page (`/account/security`) and the form
  builder's captcha notice wrapped one word per line.
- The collapsed admin sidebar gave no hint that it could be expanded: its
  toggle kept the "Collapse sidebar" title and its chevron never flipped. It
  now reads "Expand sidebar", exposes `aria-expanded`, and the chevron points
  the right way.
- **`sync-prod-to-dev.sh` no longer leaves the production site down.** It
  stops the production instance while it copies the data, and a failed or
  interrupted step ended the script with the instance stopped. It now starts
  the instance again whenever it exits while the instance is stopped, waits
  for it to report healthy after the sync, and exits 1 when it does not. A
  failed stop used to be ignored, so the database of a running instance was
  copied; it now ends the sync before anything is copied.
- **`healthcheck-multi.sh` reports crash-looping sites.** It skipped every
  unit that was not `active`, and `ocms@.service` restarts a binary that
  exits, so a site crash-looping at startup (systemd reports `activating`)
  passed the cron check. `activating` and `failed` units now count as down
  and are alerted on, but not restarted: systemd already restarts a crash
  loop, and a `failed` unit (a stop that did not end cleanly) may have been
  stopped on purpose. `inactive` units are still skipped.
- `healthcheck-multi.sh` restarted and alerted on a dead site every five
  minutes for ever, because its restart cooldown was as long as the cron
  interval. A site is now restarted at most three times per outage, the
  count resetting once it is healthy, and each outage alerts once when it
  starts, once when the restarts run out, and once when the site recovers.
  Its state moved from `/tmp/ocms-health-*`, which any local user could
  write, to `/run/ocms-health/` (root only); the old files can be deleted.

## [0.29.1] - 2026-10-18

### Fixed
- **API keys outside a key policy no longer stop a production start**,
  reversing the 0.29.0 breaking change. An active key that breaks
  `OCMS_API_KEY_MAX_TTL_DAYS`, `OCMS_REQUIRE_API_KEY_EXPIRY` or
  `OCMS_REQUIRE_API_KEY_SOURCE_CIDRS` is logged by ID and name at startup,
  in the Event Log too, and requests with it are still refused. In 0.29.0
  one never-used key whose lifetime exceeded the limit stopped a production
  site from starting.
- `/health` now accepts an API key only under the checks the REST API
  applies (key policies, global and per-key source CIDRs, source-IP
  change), so a key the API refuses gets the public answer there too.

## [0.29.0] - 2026-10-18

### Breaking Changes
- **Stored timestamps are rewritten to UTC, once and for good.** A migration
  rewrites the timestamps stored with a zone in every table, module tables
  included, to UTC: values in Go's debug format
  (`2026-10-18 05:41:31.17 +0200 CEST m=+0.08`) and values with a non-UTC
  offset become `2026-10-18 03:41:31.17+00:00`. Times stored without a zone
  are left as they are: SQLite's `CURRENT_TIMESTAMP` text, already UTC, and
  Internal Analytics' local wall-clock times; values that look zoned but do
  not parse are left too and logged. The rewrite cannot be undone
  (`ocms migrate down` only forgets the migration): back up the database
  before upgrading.
- **Times are shown and returned in UTC.** Admin and public pages show dates
  and times in UTC on a host whose time zone is not UTC, where they used to
  show local time. The REST API, webhook payloads and content exports return
  times in UTC (`2026-10-18T03:41:31Z`) instead of the server's local offset
  (`2026-10-18T05:41:31+02:00`): the same instants, but clients that compare
  or display the raw strings see the change. The Docker image runs in UTC
  unless `TZ` is set.
- **An unreadable env file stops startup.** A server whose `.env` does not
  parse, or whose `OCMS_ENV_FILE` names a file it cannot read, no longer
  starts, and neither does `ocms migrate`; fix the file (godotenv's error
  names the line) before upgrading.
- **Long-lived API keys stop a production start.** In production,
  `OCMS_API_KEY_MAX_TTL_DAYS` defaults to 90 days, and the start check now
  reads the stored times correctly: an instance with an active API key that
  has no expiry, or whose lifetime from creation to expiry exceeds the limit,
  refuses to start. v0.28.0's check only caught keys without an expiry.
  Before upgrading, revoke such keys or set `OCMS_API_KEY_MAX_TTL_DAYS` (up
  to 365, or 0 to turn the limit off).

### Added
- **Role-based landing after login and an account dashboard** — editors now
  land on the admin dashboard at `/admin` after logging in, and public users
  on a new read-only account dashboard at `/account` (account details,
  English or Russian interface, logout), instead of the site homepage, from
  where they had to type `/admin`. A signed-in user who opens `/login` is
  sent to the same page. The account dashboard uses the admin layout with
  its own navigation, whatever the site theme. Resolves
  [#188](https://github.com/olegiv/ocms-go/issues/188). See
  `docs/login-security.md`.
- `ocms migrate up|down|status|version` runs the database migrations without
  starting the server, on the database `OCMS_DB_PATH` names in the
  environment, `.env` or the file `OCMS_ENV_FILE` names, as `serve` reads
  them, or on `-db <path>`; commands other than `up` refuse a database that
  is not there. `make migrate-up`, `migrate-down` and `migrate-status`, in the
  Makefile and in `site.mk` (with the site's env file), use it instead of the
  goose CLI, which does not know the Go migration that moves stored times to
  UTC: `goose down` failed on it, and `goose up` could apply later SQL
  migrations first, after which the server refused to start.

### Fixed
- A startup failure is logged before the error log file and the event log
  close, so it reaches `OCMS_ERROR_LOG_PATH` and, once the database is open,
  the Event Log too, not only stdout; a server that cannot listen (the port is
  taken) now exits instead of staying up with nothing served, and a serve
  failure that arrives together with a stop signal is no longer reported as a
  clean stop. Stop signals are caught before the port opens, so a signal sent
  as the server starts gets a graceful shutdown; connections still open when
  the 30-second shutdown ends are closed, and handlers still running,
  including ones the 30-second request timeout has already answered, get up to
  5 more seconds to return before the cleanup closes the database. The
  shutdown steps after that (modules, scheduled jobs, webhook deliveries, the
  cache) share a 10-second budget, of which the modules' shutdowns take at
  most 7 together (the migrator now waits 4 seconds for its imports instead
  of 10, and Internal Analytics 2 for its background work, including running
  cron jobs it used to leave running). A module or step still running when
  its time is spent, or one that panics, is logged and left behind, and the
  Event Log writer then gets 3 seconds of its own. `fly.toml`,
  `docker-compose.yml`, the systemd unit and `ocmsctl` give the app 60 seconds
  to stop; Fly's default of 5 seconds,
  Docker's of 10 and the 30 the unit and `ocmsctl` allowed killed it
  mid-drain. The start is recorded alongside serving, so a slow Event Log
  write delays neither the first requests nor a stop, and a failed write
  through the event service is logged at error level naming the lost event;
  that record, and those of the other code that logs a failed Event Log write,
  stay out of the Event Log (writing them there on a locked database waited
  out the busy timeout a second time), and a log entry the Event Log handler
  cannot store is reported in the log instead of dropped. The Event Log is
  written in the background, so a log call no longer waits for the database
  (on a locked one it waited up to 5 seconds); queued entries are written at
  shutdown within those 3 seconds, and entries dropped because the queue was
  full or left unwritten at shutdown are counted in the log. REST v2 error logs carry the request ID, method and route. The
  database's WAL and shared-memory files are made owner-only along with the
  database file. An in-memory database (`OCMS_DB_PATH=:memory:`) keeps a
  single connection; with the default pool each connection opened its own
  empty database. Times the app passes as `time.Time` are stored in UTC as
  `2006-01-02 15:04:05.999999999+00:00` (e.g. `2026-10-18
  03:41:31.179863+00:00`), which SQLite's date functions read and which sorts
  with the UTC times SQLite writes itself (`CURRENT_TIMESTAMP`), instead of
  the SQLite driver's default, Go's debug format in local time with a zone
  name and a monotonic-clock suffix (`+0200 CEST m=+0.08`).
- The server refuses to start when its env file cannot be read: the file
  `OCMS_ENV_FILE` names, missing or unreadable, or a `.env` that does not
  parse. It started without the settings in it, such as the database path or
  production mode; only a missing `.env` is still ignored.
- A checkbox form field stores every checked option, joined with `, `, and
  a form re-rendered for a validation error keeps exactly those checked (a
  box is no longer checked because its option is part of another's, such as
  `Post` in `Postcard`); only the first was kept. A value that is not one of
  the field's options is refused. Themes get `checkedOption` for their form
  templates.
- The category form saves its Position field; categories were created at 0
  and kept their position on save. A negative or non-numeric value is
  refused.
- The REST API sends the `page.created`, `page.updated`, `page.deleted`,
  `media.uploaded` and `media.deleted` webhook events, and scheduled
  publishing sends `page.published`; only the admin UI sent them, so
  integrations missed those changes. Events still in the one-second debounce
  window when the server stops are now delivered; the dispatcher stopped
  before flushing them and dropped them.
- `docker-compose.yml` passes every variable the app reads into the container,
  apart from the listen address, port and paths it fixes;
  `OCMS_TRUSTED_PROXIES` was commented out and `OCMS_API_ALLOWED_CIDRS` missing,
  so a production container could not start whatever `.env` said. Variables
  with a production default are passed without a value, so leaving them unset
  keeps that default, and an empty value (`OCMS_REQUIRE_FORM_CAPTCHA=` in
  `.env`) now counts as unset too instead of turning the default off.
- `deploy.sh` and `deploy-binary.sh` install the uploaded binary as
  `/opt/ocms/bin/ocms`, the one `ocmsctl` and `ocms@.service` run, and back that
  one up; they restarted the instances on the old binary. All three deploy
  scripts install before stopping any instance, so a failed upload or install
  leaves them running, and a failed backup stops the deploy instead of being
  reported as complete. `deploy-multi.sh`
  stops every site with `ocmsctl stop`, which also reaches a site started
  with `ocmsctl` rather than systemd; that site kept serving on its port, so
  the copy onto its binary failed ("Text file busy") after the units were
  stopped. The binary is now renamed into place. An upload whose name is a
  file the deploy itself uses (`REMOTE_BINARY=ocms`, say) goes to
  `ocms.upload` instead, so it neither overwrites the running binary nor
  the backup.
  The `setup-site.sh` usage example passes its own path check.
- `deploy-multi.sh` reports a site that fails to stop or start and carries on
  with the others; one failure ended the script, leaving every site it had
  stopped but not yet started down. A site that did not stop is not started.
- A page published by the publish toggle and by scheduled publishing at the
  same moment sends `page.published` once; both published it and sent the
  event. Scheduled publishing also skips a page unscheduled or rescheduled
  to a later time after it was listed, and the toggle no longer logs "Page
  published" when its update failed.
- Deleting media whose files cannot be removed from disk completes the
  delete: the records were already gone, but the admin UI and the REST API
  answered 500 (bulk delete counted a failure) and sent no `media.deleted`
  event. The admin UI now warns
  that the files stayed on disk, where they are still served, and the server
  logs them as an error, which the Event Log also records.
- The Developer module's generate and delete descriptions now say what it
  does: 3-7 menu items in every menu, not 5-20 in the main menu.
- `scripts/codex/commit-do.sh` removes the prepared message after committing,
  so a later run can no longer commit other staged changes under it.
- Tests that walk the repository skip the same directories, listed once in
  `internal/testutil/repotree`, including the gitignored `.audit/` and
  `output/`; local copies of older trees there failed some of them on a
  developer's checkout and blocked its pushes.

### Security
- A panic in a request handler no longer stops the server. The request timeout
  runs each handler in a goroutine of its own, which chi's panic recovery in
  front of it cannot reach, so any panic ended the process; the timeout now
  recovers it and logs it with its stack and request ID. It answers 500,
  without the headers the handler had set, or, if the response had already
  started, drops the connection so a partial page is not taken for a whole
  one. Handlers also set their headers apart from the timeout's 503: a handler
  setting headers as the timeout answered could end the process with
  concurrent map writes. What a handler writes after the timeout has answered
  is dropped instead of reaching a response that is already finished.
- The production start check for API key lifetimes
  (`OCMS_API_KEY_MAX_TTL_DAYS`, 90 days by default in production) now compares
  the stored times in Go. It compared them with SQLite's `datetime()`, which
  could not read the times the app stored, so it only ever caught keys without
  an expiry; a production instance with an active key whose lifetime exceeds
  the limit now refuses to start until the key is revoked or the limit raised.
- The language switch no longer redirects to another site when the Referer is
  a same-host URL whose path starts with `//`. It now uses the same Referer
  check as demo mode.
- Internal Analytics settings are guarded by a lock, so saving them no longer
  races with the tracker. Saving settings and running aggregation are now
  admin-only; editors keep the statistics pages. If its settings cannot be read
  at startup, Internal Analytics now runs with tracking off, skips expiry
  cleanup (logged as a failed run), refuses settings saves and retries the
  load at most once a minute from its hourly job and dashboard; it used to
  switch tracking on and save its defaults over the stored settings.
- hCaptcha, Privacy and Informer settings are guarded by a lock too, so saving
  or reloading them no longer races with the pages that render them.
- If its settings cannot be read at startup, the Privacy module now turns the
  consent banner on with Google Consent Mode denying ad and analytics storage
  (it used to switch off while other modules' trackers kept loading), and
  hCaptcha turns on wherever environment keys are set (it used to switch off).
  Their settings pages warn while they show these fallback values and disable
  saving; the forms refuse to save until the stored settings load (retried at
  most once a minute when next used, and at once by saving a form opened
  before the restart), and a form rendered from fallback values is refused
  even after they recover. The retry interval is timed with the monotonic
  clock, so a system clock change cannot delay or shorten it.
- The Privacy settings form refuses a services list that is not valid JSON;
  it used to save it as an empty list, dropping every configured service.
- Page slugs and single-segment aliases can no longer use the names whose
  exact URL a core route answers (`account`, `admin`, `blog`, `example`,
  `health`, `login`, `search`), since that route answers first. The admin form
  rejects them as slugs and aliases, the REST API as slugs, the Migrator
  suffixes them (`blog-2`), and content import rejects an archive containing
  one. The form also rejects multi-segment aliases that a route answers
  (`blog/tag/news`, anything below `uploads/`), aliases another page already
  uses and repeated aliases, and names the alias instead of dropping it on
  save. Existing pages stay editable while their slug is
  unchanged, and other multi-segment aliases such as `blog/post/55` are
  unaffected. `account`, `csp-report` and the built-in
  module routes `analytics`, `embed` and `example` are now also reserved
  language codes. Drift tests keep both lists in step with the router.
- `/account` is disallowed in `robots.txt`, and content redirects and
  first-party analytics now share one list of private paths (`/admin`, `/api`,
  `/account`). Pages whose slug merely starts with `admin` are now tracked.
- `/uploads`, `/static/dist` and custom theme static routes answer a directory
  URL with 404 instead of a file listing. A theme file the server cannot read
  is now a logged 500, and a missing one is no longer cached for a month.
- `X-XSS-Protection` is now `0`, which turns off the legacy browser XSS
  auditor; CSP remains the enforced protection. The reverse-proxy examples
  in `docs/reverse-proxy.md` match.
- The Content-Security-Policy is first-party by default for scripts, styles,
  connections and frames, apart from Google Fonts and YouTube frames (images
  may still come from any `https:` host).
  Google Tag Manager and Google Analytics hosts are allowed only while
  External Analytics is active, and hCaptcha hosts only while the hCaptcha
  module is active, whether or not they are configured; toggling a module
  takes effect without a restart. Module sources are accepted only as host
  sources for directives the base policy already has, so a bad value cannot
  widen or break the header. Custom modules declare
  their hosts with `module.CSPSourcer` (see `docs/custom-modules.md`). The
  unused `*.dify.ai` and `udify.app` entries are gone: the Dify widget talks
  only to the same-origin `/embed/dify` proxy.
- Every response carries `Cross-Origin-Opener-Policy: same-origin`, and
  `Cross-Origin-Resource-Policy: same-origin` except under `/uploads/`,
  `/static/` and `/themes/`, which stay embeddable (`cross-origin`) for feed
  readers and other sites.
- `docker-compose.yml` publishes the port on `127.0.0.1` by default (set
  `OCMS_PUBLISH_ADDRESS=0.0.0.0` when a proxy reaches it through another
  address) and runs the container with `no-new-privileges`, only the `CHOWN`,
  `DAC_READ_SEARCH`, `SETUID` and `SETGID` capabilities its entrypoint needs,
  and a read-only image filesystem. Temporary files go to
  `TMPDIR=/app/data/tmp` on the data volume, which the entrypoint creates.
- External Analytics settings are guarded by a lock, so saving them no longer
  races with page rendering, and an enabled Matomo server is now allowed by
  the CSP; before, the policy blocked `matomo.js` from its configured host.
  The Matomo URL must name a plain host or IPv4 address with an optional
  numeric port, so it cannot inject CSP sources or save a tracker the CSP
  would block. The GTM `<noscript>` iframe
  is allowed in `frame-src`.
- Security headers are set before every middleware that can answer on its
  own, so trailing-slash and content redirects, sentinel bans and timeouts
  carry the CSP, HSTS and COOP headers too.
- Browsers report CSP violations to `/csp-report` through `report-uri`.
  Reports are logged with bounded, sanitized fields and a per-IP rate limit.
  `report-to` is left out on purpose: Chrome ignores `report-uri` when it is
  present and did not deliver Reporting API reports in testing.
- Release archives published after v0.28.0 carry signed build-provenance
  attestations; verify one with
  `gh attestation verify <archive> --repo olegiv/ocms-go`.

#### Developer Tooling
- `make commit-do-local` commits only the staged files, after the test gate
  passes on exactly that tree; `make commit-prepare-local` always runs the
  test gate before drafting a message.
- The Claude command proxy (`make commit-prepare`, `make code-quality`, …)
  runs with `--permission-mode dontAsk` and a per-command tool allowlist
  instead of `--dangerously-skip-permissions`.
- `/release-gh-prepare` validates a version argument against a semver pattern
  before it reaches `git`, and `/update-wiki` asks for approval before the wiki
  commit and again before the push.
- The shared Claude Code tooling is updated: `/fly-deploy` and `/code-quality`
  auto-approve only the commands they run, `/code-quality` allows the
  documented `errcheck -ignoregenerated ./...`, and `/fly-deploy` reads a
  single-quoted app name from `fly.toml` correctly.
- Claude Code sessions in this repository run the shared Go toolchain hook
  (`.claude/settings.json`), which blocks Go builds and tests, including
  `scripts/test-gate.sh` and `make`, when `go` and its compiler differ. It
  needs the `.claude/shared` submodule (`git clone --recurse-submodules`).
  `setup-go-toolchain.sh` stays opt-in because it replaces `/usr/local/go`.
- Drift tests check that every literal translation key in Go code (in calls,
  constants, struct fields and lists), templ components, admin templates and
  theme templates exists in English and Russian, and that in-memory SQLite
  test databases keep a single connection. CI checks out the `.claude/shared`
  submodule so the tests that read the shared tooling run there too. CI also
  runs the race detector over the server stop, the request timeout, the Event
  Log writer and the module registry with its settings retry gate.
- `site.mk`'s `dev`, `run`, `stop`, `restart` and `migrate-*` targets stop
  when the site `.env` is missing; read with errors hidden, it left the
  database at `data/ocms.db` and the port at 8080, which `make stop` could
  kill in another server. `make test` warns.
- A drift test checks that module `Shutdown` methods, and the methods they
  call on their receiver, wait for their goroutines with `module.WaitWithin`
  rather than `Wait()` or a bare channel receive.

### Changed

#### Dependencies
- Update go-chi/chi 5.3.2 → 5.5.0, maxminddb-golang 2.7.0 → 2.8.0,
  golang.org/x/crypto 0.57.0 → 0.58.0, x/image 0.46.0 → 0.47.0, x/net
  0.60.0 → 0.61.0, x/text 0.42.0 → 0.43.0. goose stays at 3.28.0: 3.29.0
  requires a modernc libc newer than the one modernc.org/sqlite 1.60.1 is
  built against.
- Update tinymce 8.9.3 → 8.10.0 and swagger-ui-dist 5.33.1 → 5.33.3, with
  refreshed integrity hashes.

## [0.28.0] - 2026-10-12

### Added
- **Theme import and deletion** — administrators can upload a validated
  `.tar.gz` HTML theme at **Admin > Themes** and delete inactive custom
  themes without SSH or a server restart. Uploads are extracted into a
  private staging directory, checked for one named theme directory, a
  `theme.json` name and version, the HTML engine and every required page
  template (the eight pages the public handlers render, the form page
  included), then installed by atomic rename; they are limited to 20 MiB
  compressed, 100 MiB extracted and 2,000 entries; macOS `._*` metadata
  entries are ignored. Archive problems are reported in the admin, while
  internal failures show a generic message and are logged. Core and active
  themes are protected, both actions are blocked in demo mode, and a ready-to-upload
  `examples/themes/tiny-sample.tar.gz` theme is bundled for trying the flow:
  the import card links to it and `examples/README.md` describes it.
  See `docs/custom-themes.md` and the wiki's Theme System page.

### Security
- **Module admin routes are admin-only by default.** The module registry now
  mounts every module's admin routes behind an admin gate; a module that
  wants editor access opts in with `EditorAdminRoutes()` (only Internal
  Analytics does). Previously Privacy, External Analytics, Informer, Example,
  Sentinel and the Bookmarks sample were reachable by editors. A drift test
  keeps the opt-in list explicit.
- **External Analytics validates tracker identifiers.** GA4, GTM and Matomo
  values must match their documented formats on save, are escaped for the
  JavaScript context they are rendered in, and are skipped at render time if a
  stored value is malformed.
- **DB Manager is inactive by default** on new installs, caps SELECT results at
  1,000 rows and cancels statements after 10 seconds; a cancelled statement
  says so, and the query history records truncated results. Existing
  installs keep their chosen status.
- **Placeholder secrets are refused.** `OCMS_SESSION_SECRET` values copied
  from example files or docs (`replace-with…`, `change-me…`, `your-secret…`)
  fail startup in every environment, the public test-suite secret fails in
  production, and a placeholder `OCMS_EMBED_PROXY_TOKEN` fails as well.
- **Seeding never recreates the default admin** while any administrator
  account exists, so a renamed or deleted `admin@example.com` does not return
  on a restart that still has `OCMS_DO_SEED=true`.
- **Theme import requires password confirmation** and the form warns that an
  imported theme runs with the site's full privileges.
- **Theme import and deletion are recorded in the event log** (security
  category), including refused imports.
- **API key lookup no longer depends on the four-character prefix.** Keys
  store a SHA-256 lookup value next to the Argon2 hash, so a request that
  does not hold the key never reaches the verifier; keys created earlier are
  backfilled on first use. The health endpoint uses the same verifier.
- **Login lockout is scoped to email + client address** (5 failures) with an
  account-wide lock after 25 failures across addresses, so knowing an email
  no longer lets an attacker lock its owner out, and the theme-import
  password confirmation shares that lockout; IPv6 clients are keyed on their
  /64. Sessions now expire after 2 idle hours as well as 24 absolute hours.
- **Content import stages uploads on disk** instead of base64 in the session
  table (kept for two hours, the session idle timeout), reports unreadable
  archives generically and logs the detail.
- **Outbound URL checks judge well-known NAT64 and 6to4 addresses by the IPv4
  address they embed**, refuse the local-use NAT64 range `64:ff9b:1::/48`
  (its translator prefix length, and so the position of the embedded
  address, is not fixed) and block the discard-only, documentation and
  multicast IPv6 ranges in addition to the existing private ranges.
- **Dify API key is a password field** that never reaches the form data; a
  blank submission keeps the stored key, and a save is refused if the stored
  settings cannot be read.
- **Build and CI hardening:** `go.yml` runs govulncheck and `npm audit`,
  govulncheck and Dart Sass are pinned, the Docker builder uses `npm ci`
  and digest-pinned base images, `docker-compose.yml` mounts
  `custom/themes` read-write so theme import works while the rest of
  `custom/` stays read-only, and `.dockerignore` excludes local scanner and
  verification output.

## [0.27.0] - 2026-10-09

### Changed
- **Go 1.27.2** is now required for source builds; the Docker builder uses
  `golang:1.27.2-alpine`. This patch includes security fixes to Go tooling,
  TLS, HTML templates and HTTP handling. Prebuilt binaries must be rebuilt
  to incorporate the updated standard library.
- **Go dependencies** — update templ to 0.3.1070, Redis to 9.23.0,
  `golang.org/x/net` to 0.60.0, OAuth2 to 0.37.0 and go-retry to 0.5.0.
  Regenerate templ sources and align the release generator with the new version.
- **Frontend dependencies** — update Klaro to 0.7.22, Swagger UI to 5.33.1
  and TinyMCE to 8.9.3, refresh the npm lockfile and editor, consent manager
  and Swagger script integrity hashes. HTMX remains pinned to the published
  4.0.0 release.

### Added
- **Homepage and breadcrumb structured data** — language homepages emit
  WebSite JSON-LD at the configured root site URL. Published content, blog,
  category and tag archives show accessible, localized breadcrumbs with matching
  BreadcrumbList JSON-LD. Posts use Home → Blog → Post; static pages and taxonomy
  archives use Home → Current page. Pagination retains the same trail and uses
  the current canonical destination. Article markup and breadcrumbs share the
  existing nonce-bearing theme script; custom themes can adopt the new
  `Breadcrumbs` and `BreadcrumbLabel` fields. New schemas require a configured
  HTTP(S) origin and are omitted on draft previews, search and error pages.

### Fixed
- **Frontend stylesheet caching** — HTML theme stylesheet URLs now include the
  theme version; templ and fallback layouts use a startup version for main CSS.
  Returning visitors fetch the updated breadcrumb styles after deployment.
- **Asset dependency audit** — override the shared Parcel watcher to 2.6.0,
  removing the vulnerable `braces` dependency from the locked Tailwind and Sass
  dependency trees.

## [0.26.0] - 2026-10-08

### Added
- **RSS and Atom feeds** — core subscriptions for the latest 20 published
  posts site-wide, by category and by tag, with language-prefixed URLs.
  Entries use saved summaries or Unicode-safe plain-text excerpts and retain
  their identity across slug changes. Feeds respect **Exclude from lists**,
  require a configured HTTP(S) site origin, and support GET, HEAD and ETag
  revalidation. Shipped themes, the starter and the fallback layout advertise
  site and contextual subscriptions. Invalid legacy slugs are filtered before
  the 20-post limit; missing publication dates use creation dates for ordering.
  Ordering handles mixed time zones and fractional seconds. RSS summaries
  preserve literal markup as visible text.
  HEAD preserves negotiated compression headers. Endpoint and theme integration
  documentation is available in `docs/feeds.md` and the
  [wiki's Feeds page](https://github.com/olegiv/ocms-go/wiki/Feeds).

### Upgrade notes
- Configure a valid HTTP(S) `site_url` (or `OCMS_SITE_URL` at startup) to
  enable feed URLs and discovery links. Feeds return 503 when it is missing
  or invalid.
- No schema migration, dependencies or admin settings are added. Custom
  themes can render `BaseTemplateData.FeedLinks` to advertise subscriptions.

## [0.25.0] - 2026-10-07

### Added
- **MCP server for AI agents** — a new opt-in `mcp` module serves the Model
  Context Protocol over stateless Streamable HTTP at `POST /api/mcp`, built on
  the official Go SDK (`modelcontextprotocol/go-sdk` v1.8.0, protocol versions
  2024-11-05 through 2026-07-28). Ten read-only tools search, list and read
  pages (HTML or Markdown), media, tags and categories through the REST v2
  services, with the same visibility rules and validation; tool schemas come
  from the same struct tags. Access requires an API key with the new
  `mcp:access` permission, and every API key policy applies. Drafts are
  hidden unless an admin exposes them and the key holds `pages:read`. Calls are
  limited per IP and per key, JSON-RPC batches are rejected, each tool call is
  capped at 25 s, and a client disconnect or timeout cancels its database work
  on every protocol version. Each call is logged once with its outcome, without
  keys or arguments. The admin page at `/admin/mcp` shows client snippets, the
  drafts policy, instructions for agents, the tool catalog and the keys with MCP
  access. See `docs/mcp-module.md`.
- **MCP server card advertises the live endpoint** — while the MCP module is
  active, `/.well-known/mcp/server-card.json` names the endpoint in
  the SEP-1649 `transport` object and reports the preferred `protocolVersion`.
  While the module is inactive, it keeps the REST-only card.
- **Opt-in modules** — modules can implement `module.ActivationDefaulter` to
  register inactive until an administrator enables them.

### Changed
- REST v2 services keep the cause of internal errors
  (`v2.NewInternalError`), so logs can explain them and cancellations are
  recognized. Responses are unchanged.
- Module activation is serialized: concurrent activations of a module run its
  `Init` once.
- The API key form describes **Pages: read** as including unpublished drafts,
  which is what it grants in REST v2 and MCP.
- The MCP server card is served with `Cache-Control: no-cache` and, while the
  MCP module is active, reports the live server's identity. The
  `mcp_server_version` key now labels only the REST-bridge card.

### Fixed
- **Dify streamed replies** — retain SSE events and UTF-8 text across split
  network chunks, including split CRLF delimiters and the final event. Handle
  replacement messages, preserve conversation and message IDs, and show an
  error for failed workflows, malformed events or empty replies instead of
  leaving an empty assistant bubble.

### Upgrade notes
- The MCP module starts inactive. Enable **MCP Server** in **Admin → Modules**
  and create an API key with `mcp:access` before connecting an agent.
- Drafts remain hidden unless **Expose drafts to AI agents** is enabled at
  `/admin/mcp` and the key also has `pages:read`. That permission independently
  grants access to unpublished drafts through REST v2.
- Configure each key's source CIDRs for the networks its clients use, and
  include those networks in the global API allowlist when required. Claude's
  remote connectors use Anthropic's outbound range; local clients use their
  own public IP. Save source CIDRs before reactivating a key revoked after an
  IP change. See [MCP client setup](docs/mcp-module.md#connecting-clients).

## [0.24.0] - 2026-10-01

### Added
- **PHP-Nuke migration source** — import stories as posts, content pages,
  encyclopedias, topics and credited authors. Legacy table character sets are
  decoded during import, referenced local media is copied and rewritten in
  HTML attributes, and repeated imports reuse tracked content. Missing media
  and unsupported content are reported in the import summary. PHP-Nuke's
  query-string URLs are not preserved as aliases.
- **Shared-core site builds** — `site.mk` provides site-instance build and
  deployment targets, per-module registration files, module ownership tracking
  and a shared build lock. Module synchronization preserves modules owned by
  other sites, rejects ownership conflicts and unsafe symlinks, and generates
  site templ sources before copying them into core.
- **Development Git approval guard** — a best-effort DSH tripwire asks for
  explicit approval before Git history or remote mutations. Installation and
  documented coverage are described in `docs/dsh-onboarding.md`.
- **Pre-push test gate** — `make install-test-gate` installs a hook that runs
  the full Go suite before a push, with a fallback test session secret.

### Changed
- **HTMX 4.0.0 in the admin UI** — request lifecycle and error handlers use
  the new event names and response API. Admin layouts explicitly suppress
  swapping 4xx/5xx response bodies, preserving the previous error behavior.
  Public layouts no longer load HTMX automatically.
- Custom modules use one `imports_<module>.go` registration file per module
  instead of editing the shared `imports.go`. The bookmarks example exposes
  its count and favorites through routes instead of template functions.
- Replace the retired Go Report Card badge with a Go version badge sourced
  from `go.mod`.

### Fixed
- **Migrator language and URL handling** — Drupal and Elefant imports preserve
  language-aware taxonomy redirects and avoid collisions with destination
  pages, aliases and fixed or registered module routes. Import summaries are
  bounded, and cancellation stops import loops promptly.
- **PHP-Nuke imports** — correct nullable source-column handling, author
  profile merging and byline attribution, taxonomy reuse, slug allocation,
  progress totals, media reruns and references containing dotted paths,
  query strings or fragments. Summary and metadata fields strip source markup.
- **Analytics shutdown** — wait for tracking and aggregation goroutines before
  closing their resources, preventing shutdown races and flaky tests.
- Repository-scanning tests follow symlinked core checkouts, and media
  generator tests keep generated uploads inside their temporary directories.

### Security
- Add `safeNoteHTML` for stored theme notes, with an allowlist for inline
  formatting and hardened links. Its policy is isolated from the stricter
  footer policy so enabling note markup cannot widen footer permissions.
- Update vulnerable npm dependency resolutions, including js-yaml,
  baseline-browser-mapping and browserslist, and refresh vendored script
  integrity hashes for the updated assets.

### Dependencies
- **Go 1.27.1** is now required for source builds; the Docker builder uses
  `golang:1.27.1-alpine`. Prebuilt binaries do not require an installed Go
  toolchain.
- Update Go modules, including chi v5.3.2, mysql v1.10.1, go-sqlite3 v1.14.52,
  maxminddb v2.7.0, goose v3.28.0, goldmark v1.8.6, modernc.org/sqlite v1.60.1,
  x/crypto v0.57.0, x/net v0.59.0, x/image v0.46.0 and x/text v0.42.0.
- Update frontend assets to HTMX 4.0.0, Alpine.js and its plugins 3.17.4,
  TinyMCE 8.9.2 and swagger-ui-dist 5.33.0.

### Upgrade notes
- Install Go 1.27.1 or later before building from source.
- Move custom-module imports from `custom/modules/imports.go` into individual
  `custom/modules/imports_<module>.go` files. Keep site-owned modules in their
  site repositories and run `make sync-modules` from every owning site after
  a fresh shared-core clone. Custom template functions still require renderer
  placeholders; prefer routes as demonstrated by the bookmarks module.
- Review custom HTMX integrations for HTMX 4 event and response API changes.
  Public themes that use HTMX must load and configure it themselves, since
  the shared public layouts no longer include it. Custom admin layouts should
  preserve the shipped error-swap configuration.

## [0.23.0] - 2026-08-16

### Added

#### Migrator
- **Drupal 8–11 migration source** — a second source alongside Elefant. It
  reads a Drupal MySQL database and its public files directory and writes oCMS
  users, taxonomy, media, nodes, URL aliases and menus. The source schema is
  detected through `INFORMATION_SCHEMA` rather than assumed, so contrib-heavy
  Drupal 8/9/10/11 installs work and absent optional tables are reported
  instead of fatal. Node bundles map to page types through a configurable
  field; vocabularies map to flat tags or hierarchical categories. Path
  aliases become page slugs and `page_aliases` rows, and every imported page
  also gets a `node/<nid>` alias, so a migrated site keeps its existing URLs
  and inbound links. Only default-language content is imported; translations
  are counted and reported.
- **Background imports** — imports run detached instead of inline under the
  30s request timeout, which used to cancel a run part-way and leave
  half-written content behind. Jobs are tracked in a new
  `migrator_import_jobs` table with an htmx status card that polls every two
  seconds, a partial unique index guarding against concurrent imports across
  processes, heartbeats so a quiet stage is not reaped, and panic recovery.
- **Import notices** — expected outcomes (an optional source table the site
  does not have, out-of-scope translations, a `private://` file) are recorded
  and rendered separately from errors, so a clean import no longer reports
  itself as broken.
- **Per-source import options** — sources declare which options they honour,
  so the form offers only what the source acts on and a forged POST cannot
  record an option the source never reads.
- `OCMS_MIGRATOR_ALLOWED_DB_HOSTS`, `OCMS_REQUIRE_MIGRATOR_ALLOWED_DB_HOSTS`
  and `OCMS_MIGRATOR_ALLOWED_FILE_ROOTS` restrict which source databases and
  local media roots the Migrator may reach.

#### Configuration
- **`OCMS_SITE_URL`** writes the site URL into site config at startup, the way
  `OCMS_ACTIVE_THEME` overrides the theme. A containerized deploy previously
  had no way to set it, so the sitemap and agent-discovery documents answered
  503. The value must be scheme and host only — a path, query, fragment,
  credentials or an out-of-range port fails startup.

### Changed

#### Migrator
- The Migrator declares its allowed environments, so new installs no longer
  register it active.
- Deleting imported content leaves original content alone: menus, menu items,
  tags, categories, media and users that original content references are
  untracked rather than deleted, and an item whose delete fails keeps its
  tracking row so it can still be found.
- Shared source helpers moved to `sources/shared`; Elefant delegates to the
  same hardened DSN, path and prefix handling rather than keeping a copy.
- Imports invalidate content and menu caches, which no import path did before.

#### Content & routing
- Page lookups use the cache again. The cache scopes both its miss query and
  its slug keys by language, so a cache-configured site stops doing a database
  read on every page view without giving up the language boundary.
- A language code that collides with an existing page slug is rejected on both
  sides, and the decision is made inside the write transaction so two
  concurrent saves cannot both pass it. Every page-writing path — admin form,
  v2 API, Migrator and transfer import — reaches a guard suited to it.
- Page URL fields in the v2 API declare `uri-reference` rather than `uri`, so
  relative URLs and the empty string that clears a field keep working under
  huma v2.39.

#### Frontend
- Vendored scripts (htmx, Alpine, Alpine sort, TinyMCE, Klaro, Prism,
  swagger-ui) are cache-busted across all six layouts and the shipped themes.
  TinyMCE's `cache_suffix` propagates the version to the plugins, skins and
  icons it loads at runtime.

#### Deployment & Operations
- The generated Plesk nginx snippet no longer gives `proxy_pass` a URI, so
  percent-encoded request paths reach the app byte for byte. A media filename
  containing a space previously produced a 400.

### Fixed
- **htmx was inert across the entire admin UI.** Both layouts pinned an SRI
  hash for htmx 2.0.8 while the vendored file was 2.0.10, so browsers refused
  to execute it and no `hx-*` attribute did anything — degrading webhooks,
  media, redirects and the Migrator status card. Alpine had the identical bug.
- **Images with a space in the filename rendered broken.** `html/template`
  replaces a `srcset` URL containing a space with `#ZgotmplZ`, and browsers
  prefer `srcset`; all `/uploads` URLs now go through `model.MediaURL`.
- **WebP variants were JPEG bytes under a `.webp` name**, losing transparency.
  They are now real lossless VP8L WebP, encoded in pure Go.
- **Taxonomy archives absorbed post view counts.** Page stats matched
  `%/slug`, so a post whose slug doubled as a category or tag slug counted its
  own archive's views.
- **Deactivating a module could take the active theme down.** Module template
  functions resolve at template parse time, so a theme calling one had a hard
  dependency on that module being active at boot; every shipped module —
  built-in and custom — now registers a no-op placeholder.
- Drupal node import no longer aborts when the optional `node__body` table is
  absent, and repeated Drupal imports are idempotent.
- The page cache is invalidated after a version restore.
- Public form submissions are no longer treated as orphans by media cleanup.

### Security
- **Migrator DSN injection enabling local file read.** The Elefant source
  built its MySQL DSN with `fmt.Sprintf`, so a submitted database name could
  inject `allowAllFiles=true` and turn on `LOAD DATA LOCAL INFILE`, letting a
  hostile source server read files off the CMS host. Both sources now build
  DSNs through one hardened choke point that also enforces the host allowlist.
  Source database passwords are no longer persisted in the session store.
- **Imported users had a guessable password.** Both sources hashed a literal
  string that is in the repository, and the login handler applies no
  forced-reset gate, so anyone knowing an imported email address could sign in
  as that user. Both now hash a random secret whose plaintext never leaves the
  helper. Blocked Drupal accounts are no longer imported at all.
- **XSS in the admin image picker and in footer configuration.** Footer text
  is sanitized through an allowlist in every theme, and TinyMCE
  `insertContent` serializes its `<img>` through a DOM element so a
  filename-derived `alt` cannot break out of the attribute context.
- **M-03 / M-04: module admin routes gated to admins.** The dbmanager,
  hcaptcha and Migrator admin routes were reachable by any editor.
- **M-01: webhook redirects re-validated per hop**, so a 302 to a
  non-allowlisted host cannot leak the signing secret or custom headers.
- **L-01: the embed proxy re-checks its upstream-host allowlist on every
  redirect hop.**
- **M-02: suspicious page-HTML pre-filter hardened.** Inline `on*` handlers
  are matched structurally with an HTML tokenizer instead of a regex, closing
  a boundary-evasion class, and `<object>`, `<embed>`, `<svg>`, `<base>` and
  `srcdoc=` were added. The production startup audit reuses the same detector
  as the save path.
- **L-06: a low-entropy session secret blocks startup in production**,
  including repeated-block patterns that clear a distinct-character floor.
- **Module security posture is re-checked on runtime activation.** Production
  posture audits ran only at startup, so a module inactive at boot could be
  switched on from the admin UI without any of them re-running.
- Interpolated SQL identifiers are validated rather than trusted to be
  constants at every call site.
- Every vendored script now requires an integrity attribute and its digest is
  recomputed from the embedded bytes, so a stale hash fails the test suite
  instead of silently disabling the library in browsers.
- CodeQL alerts 40, 41, 42 and 43 closed.
- Image reads are capped at 100 MiB inside the processor, imported filenames
  are sanitized once for both the database row and the disk write, and media
  UUID shape is validated before deleting a media directory.

Security fixes in this release ship with drift tests verified against their bug
state, so the same class of defect cannot return through another code path.

### Dependencies
- Go 1.26.6. Update Go modules: huma v2.39.1, chi v5.3.1, go-redis v9.22.0,
  modernc.org/sqlite v1.56.0, go-sqlite3 v1.14.49, goose v3.27.3, goldmark
  v1.8.5, x/crypto v0.55.0, x/net v0.58.0, x/image v0.45.0, and x/text v0.41.0
  (GO-2026-5970, an infinite loop reachable from slug generation). maxminddb
  migrated to v2; added `nativewebp` for pure-Go WebP encoding.
- Update npm assets: Alpine.js 3.16.1, TinyMCE 8.8.2, swagger-ui-dist 5.32.13,
  Tailwind CSS 4.3.3. Fix brace-expansion DoS (GHSA-mh99-v99m-4gvg,
  GHSA-rgw5-rvv9-x895; Dependabot alerts #17 and #18) and bump js-yaml 4.3.1
  and immutable 5.1.9. Obsolete `overrides` pins removed now that npm resolves
  patched versions on its own.

## [0.22.0] - 2026-07-05

### Added
- **Linux ARM64 release binary** — releases now also publish a static (no-cgo)
  `ocms-linux-arm64.tar.gz`; new `make build-linux-arm64` target.

### Security
- Harden the release workflow: strict `vMAJOR.MINOR.PATCH` tag format, tag
  validation against the repository default branch, actions pinned to full
  commit SHAs, and non-empty release notes enforced. Tag creation is
  restricted to admins via a repository ruleset.
- Fix @babel/core arbitrary file read (CVE-2026-49356) by pinning a transitive
  override to 7.29.7; build-toolchain-only dependency, never run by the asset
  pipeline (Dependabot alert #15).

### Dependencies
- Update Go modules: chi v5.3.0, go-redis v9.21.0, modernc.org/sqlite v1.53.0,
  go-sqlite3 v1.14.47, goose v3.27.2, html-to-markdown v2.5.2.
- Update npm assets: TinyMCE 8.7.0, swagger-ui-dist 5.32.8, Tailwind CSS 4.3.2.

## [0.21.0] - 2026-07-01

### Added
- **`ocms init` / `ocms serve` CLI** — `ocms init <dir>` scaffolds a
  ready-to-run site (a `0600` `.env` with a freshly generated
  `OCMS_SESSION_SECRET`, plus `data/`, `uploads/`, `custom/` under a `0700`
  root); `ocms serve` starts the server. Bare `ocms` still serves, so
  systemd/Docker are unaffected.
- **Prebuilt release binaries** — pushing a `v*` tag publishes static (no-cgo)
  `ocms-linux-amd64.tar.gz` and `ocms-darwin-arm64.tar.gz` with
  `checksums.txt`. Prebuilt binaries need no libvips; `go install` is
  unsupported (the asset/embed pipeline must run first), so download-and-run is
  the supported path.

### Changed

#### Deployment & Operations
- `scripts/deploy/ocmsctl` detects each site's active log backend from its
  systemd unit drop-in (journal vs. configured file log); restored per-site
  file logging for `ocms@<site>.service`.
- `make build-linux-amd64` / `build-darwin-arm64` / `build-all-platforms` now
  produce static no-cgo binaries.

#### Demo
- Demo startup rotates the default admin password, skipping rotation when it is
  already non-default.

### Security
- Invalidate all active sessions on password change.
- Harden redirects: validate targets against the current origin and block
  `//host` protocol-relative bypass in referer redirects.
- Bump `golang.org/x/net` to v0.56.0 and `golang.org/x/image` to v0.43.0
  (GO-2026-5025, GO-2026-4961), both reachable from the Markdown and
  image-processing paths.
- Fix brace-expansion ReDoS (CVE-2026-45149); bump js-yaml to 4.3.0 in the
  build toolchain.

### Dependencies
- Update Go modules, npm dependencies, and swagger-ui-dist to 5.32.5.

## [0.20.0] - 2026-04-22

### Added

#### Agent-Ready Discovery
- Publish RFC 8288 `Link` header on `/` pointing to API Catalog,
  OpenAPI service-desc, and Swagger UI service-doc relations so agent
  scanners can find the REST API from a single homepage hit
- `GET /.well-known/api-catalog` (RFC 9727 linkset) declares stable
  API surfaces with media types and doc links
- `GET /.well-known/agent-skills/index.json` (v0.2.0) advertises the
  REST API capability with a real OpenAPI SHA-256 digest for client
  validation
- `GET /.well-known/mcp/server-card.json` (draft SEP-1649) exposes MCP
  server metadata; `transport` is `null` pending a future MCP transport
  implementation, with REST fallback via `capabilities.rest.openapi`
- `Content-Signal:` directive in `/robots.txt` declares training-data
  preferences (default `search=yes, ai-train=no, ai-input=yes`,
  configurable via `robots_content_signal` config key)
- New config keys: `robots_content_signal` and `mcp_server_version`

#### Markdown for Agents
- Content negotiation on `/` and `/{slug}`: callers sending
  `Accept: text/markdown` receive a plain-text Markdown representation
  instead of HTML theme output
- Response headers include `Content-Type: text/markdown; charset=utf-8`,
  `Vary: Accept` (for CDN cache separation), and `X-Markdown-Tokens`
  for agent context-budget estimation
- Conversion from stored TinyMCE HTML via
  `JohannesKaufmann/html-to-markdown/v2`; `<script>` and `<iframe>`
  stripped by construction
- 2 MB input cap to prevent CPU DoS on oversized pages; falls back to
  HTML on overflow
- Auth parity with the HTML path: draft pages remain admin/editor-only
  in both representations

#### Configuration
- `OCMS_HSTS_PRELOAD` environment variable (default `false`) enables
  the `; preload` HSTS directive in production without recompiling;
  opt-in for operators submitting domains to hstspreload.org

### Changed

#### Deployment & Operations
- `ocmsctl start|stop|restart` auto-delegates to `systemctl` when a
  site is enabled as `ocms@<site-id>.service`, eliminating manual
  `sudo systemctl` invocations. PID-file sites continue to work
  unchanged
- `ocmsctl start --foreground` still errors on systemd-enabled sites
  (unsupported)
- Delegation respects management intent: `start` defers to systemd
  when the unit is enabled; `stop`/`restart` only act when the unit
  is active, avoiding races with a PID-file process

#### Documentation
- `scripts/deploy/README.md` — new Troubleshooting sections for
  missing systemd drop-in files and "sites don't come back after
  reboot", plus clarification that the health-check cron only
  restarts `active` sites
- `docs/agent-ready.md` (new) describes discovery surfaces, Markdown
  negotiation, config keys, and local verification
- `docs/login-security.md` — Production Deployment Checklist calls
  out rotating the seeded `admin@example.com / changeme1234`
  credentials on first login
- `docs/reverse-proxy.md` — HSTS Preload section with the
  `OCMS_HSTS_PRELOAD` env var and hstspreload.org submission process

#### Dependencies
- Update htmx.org to 2.0.10
- Update Tailwind CSS to 4.2.4

### Fixed

#### Agent-Ready Content Negotiation
- `Accept: text/markdown;q=0` now correctly yields HTML
- Wildcard ranges (`*/*`, `text/*`) contribute to HTML quality without
  forcing markdown when HTML is listed with higher specificity
- Specificity tiers (explicit media type > wildcard) defer to explicit
  entries, so `Accept: text/html;q=0.2, text/markdown;q=0.8, */*`
  correctly prefers markdown

#### Login Protection
- Serialize `RecordFailedAttempt` and `RecordSuccessfulLogin` under a
  per-process mutex so concurrent requests cannot drop attempts or let
  an upsert re-lock a just-cleared account

### Security

#### Markdown Rendering (FIND-001, FIND-002)
- Markdown canonical URL requires configured `site_url`; no `r.Host`
  fallback, blocking attacker-supplied Host headers from landing in
  `[Source]` links (FIND-001)
- `sanitizeHeading` collapses newlines in H1 titles before writing
  markdown, blocking heading break-out (FIND-002)

#### Authentication (FIND-003, FIND-005)
- `auth.VerifyDummyPassword` runs constant-cost Argon2id verification
  on the unknown-email path, eliminating timing-based email
  enumeration (FIND-003)
- New `login_protection` SQLite table replaces the in-memory lockout
  map, so brute-force windows survive deploys, crashes, and OOM kills
  (FIND-005)

#### Session & CSP (FIND-006, FIND-007, FIND-008)
- Session cookie upgraded to `SameSite=Strict` (FIND-006)
- Remove unused `unpkg.com` and `esm.sh` from `script-src` and
  `connect-src` in both dev and prod CSPs (FIND-007)
- Add `upgrade-insecure-requests` to the production CSP so
  admin-authored HTML with `http://` subresources auto-upgrades
  (FIND-008)

#### Transport & Secrets (FIND-009, FIND-010, FIND-011)
- `OCMS_HSTS_PRELOAD` env var enables HSTS preload without
  recompiling; docs cover the hstspreload.org submission process
  (FIND-009)
- Broaden `.gitignore` to `.env*` and `*.api_keys` so secret-carrying
  files cannot be committed by accident (FIND-010)
- Production Deployment Checklist requires operators to rotate seeded
  admin credentials on first login (FIND-011)

Each security fix ships with a drift test that fails on the bug
state. FIND-004 (`unsafe-eval` for Alpine.js) remains open as a
structural dependency.

## [0.19.0] - 2026-04-20

### ⚠️ Breaking Changes

#### REST API
- `/api/v1` removed. Clients must migrate to `/api/v2`. The error envelope
  shape (`{error: {code, message, details}}`) is preserved, so for most
  callers only the base URL changes.

### Added

#### REST API v2
- New `/api/v2` surface generated from Go types via [huma v2](https://huma.rocks/)
  + humachi. OpenAPI 3.1 served live at `/api/v2/openapi.json` and
  `/api/v2/openapi.yaml`; Swagger UI self-hosted at `/api/v2/docs` (no CDN).
- `GET /api/v2/status` (public liveness) and `GET /api/v2/auth` (inspect the
  calling API key's prefix, name, and permissions).
- Single-file vs batch media upload: `POST /api/v2/media` accepts one file;
  `POST /api/v2/media/batch` accepts many and returns per-file errors.
- Per-permission OpenAPI Security scopes: every write op advertises its
  required permission (`pages:write`, `media:write`, `taxonomy:write`) in
  the spec, and the runtime middleware enforces the scope before huma
  parses the request body.

#### Developer Tooling
- `/pr-prepare` slash command that runs `pr-review-toolkit:code-reviewer`
  (and `silent-failure-hunter` when warranted) against the branch diff to
  catch blast-radius issues locally before opening a PR.

### Changed

#### Dependencies
- Update modernc.org/sqlite 1.48.2 → 1.49.1
- Promote gopkg.in/yaml.v3 from indirect to direct (used by
  `/api/v2/openapi.yaml` serving)

#### Admin UI
- Sidebar, API Keys page, and `/admin/docs` now link to `/api/v2` endpoints
  instead of `/api/v1`

### Removed

#### REST API
- Drop the entire `/api/v1` surface and the `internal/handler/api` package.
  The chronic spec drift that motivated the rewrite no longer has anywhere
  to hide.

### Security

#### API v2 Hardening
- Restore per-API-key rate limiter on write methods (10 rps / burst 20),
  matching v1; authenticated reads stay on the global IP-level limit only
- Mandatory API key authentication runs BEFORE huma parses the request
  body, so unauthenticated callers cannot force multipart / tempfile work
  on `POST /media`
- Permission check runs before body parse: a read-only key hitting a write
  op gets 403 without any body work
- Tiered request-body caps: 100 MiB for multipart file uploads, 1 MiB for
  JSON and form-urlencoded (v1-parity; v2's scaffold had no cap initially)
- Surface specific auth rejection reasons on writes ("API key expired",
  "access not allowed from this IP", "Too many authentication attempts"
  for Argon2 slot saturation, "Invalid Authorization header format") —
  v2's initial `OptionalAPIKeyAuth` collapsed them into a generic 401
- Declare `ApiKeyAuth` in `components.securitySchemes`; every write
  operation and `GET /auth` carry `Security` in the spec so Swagger UI
  shows the padlock and generated clients attach the Authorization header

#### Input Validation
- Validate `canonical_url` and `video_url` on pages: scheme allowlist
  (http/https only; `javascript:` and similar rejected) and 2048-char cap
- Sanitize media filename on `PUT /media/{id}` — strip path separators
  and HTML-dangerous characters (`<`, `>`, `&`, `#`, quotes, percent,
  backslash). Previously only the upload path sanitized
- Validate `language_code` for format (`util.IsValidLangCode`) and
  existence (`GetLanguageByCode`) on pages, tags, and categories before
  persisting
- Reject `folder_id` overflow: `strconv.ParseInt` replaces the hand-rolled
  `id * 10 + digit` scan that wrapped on 20-plus-digit inputs into bogus
  positive IDs
- Restrict `X-Forwarded-Proto` in the docs helper to `http` or `https`;
  other values ignored (previously trusted any value)

#### Information Disclosure
- Scrub non-domain errors in `UploadBatch` to a generic "Upload failed"
  message instead of passing raw filesystem / imaging library strings
  through to the API response

#### Observability
- Reinstate audit events on every successful v2 write (pages, media, tags,
  categories — 13 sites). v2's initial scaffold silently dropped v1's
  audit-log calls; `/admin/events` now sees API-driven changes again

#### Spec/Runtime Coherence
- Introduce `NullableInt64` JSON sentinel with a `SchemaProvider` override,
  so `PUT /api/v2/media/{id}` with `"folder_id": null` correctly clears
  the folder assignment (previously silently no-opped because `*int64`
  could not distinguish absent from null), and the OpenAPI schema
  advertises `integer | null` instead of the reflected struct shape

### Fixed

#### REST API v2
- Propagate `resolveLanguageCode` validation errors as 422 with field
  details instead of flattening to generic 500 in pages and taxonomy
  write paths
- Don't silently swallow `UpdateMedia` errors from the alt/caption step
  of `POST /media`: log via `slog.Warn` with media_id so operators can
  reconcile, and return the DTO that actually matches the persisted row

## [0.18.1] - 2026-04-14

### Changed

#### Themes
- Remove `{{if}}` guards on module template functions (always render)
- Update wiki embed hook syntax documentation

#### Analytics
- Add `article-content` selector to read tracker

#### Embed Proxy
- Strip default ports from render-time origin
- Honor `X-Forwarded-Host` from trusted proxies

#### Dependencies
- Update golang.org/x/crypto 0.49.0 → 0.50.0
- Update golang.org/x/image 0.38.0 → 0.39.0
- Update golang.org/x/net 0.52.0 → 0.53.0
- Update golang.org/x/text 0.35.0 → 0.36.0
- Update modernc.org/sqlite 1.48.1 → 1.48.2

### Fixed

#### Embed Proxy
- Fix token origin mismatch when site URL contains default port

#### Pages
- Clear `scheduled_at` on manual publish/unpublish
- Invalidate page cache on publish toggle
- Preserve page categories on form validation errors
- Skip featured image validation on unchanged media
- Filter unlisted posts from tag/category pages and search results
- Harden PageByID language code validation

#### API
- Preserve taxonomy language code in API updates

#### Admin UI
- Fix category translation redirect path
- Normalize root `parent_id` in menu AddItem
- Fix legacy-theme fallback and multi-proxy scheme parsing
- Fix Makefile `.PHONY` declaration

#### Modules
- Fix hCaptcha login lockout when module hooks inactive

#### Import
- Fix non-image import for double-dot filenames

#### Tests
- Skip DNS-dependent tests when network unavailable

#### Deployment
- Fix deploy symlink validation portability (Bash 3 compatibility)

### Security

#### Embed Proxy
- Mint embed proxy tokens at render time instead of page save
- Enforce embed proxy token verification in production
- Require static secret for embed token minting
- Tighten embed proxy rate limits

#### XSS Prevention
- Escape Alpine.js `x-data` values in page form slug, admin slug, and language edit views
- Escape page version preview body in admin modal
- Escape media folder names in HTMX create response
- Render custom CSS via sanitizing `safeCSS` helper
- Escape custom CSS in theme templates
- Validate Sentinel ban URLs before rendering
- Validate menu item URL schemes
- Harden javascript URI suspicious markup detection
- Consolidate XSS detection into `internal/security` package

#### API Authorization
- Enforce `pages:read` permission for draft page API access
- Enforce taxonomy permission for page tag auto-creation

#### Sitemap
- Key sitemap cache by configured `site_url` instead of Host header
- Require configured `site_url` for sitemap generation

#### hCaptcha
- Remove insecure default hCaptcha test keys
- Scrub persisted hCaptcha test keys on upgrade

#### Demo Mode
- Prevent IP address leak in events ban UI
- Rotate demo admin password on startup
- Remove demo admin password from startup log
- Disallow production seeding in demo mode
- Drop stale demo credentials from seeded homepage

#### Deployment
- Validate deploy script inputs before remote commands
- Restrict deploy symlink targets to custom directory
- Reject leading hyphens in validated CLI values
- Restrict `setup-site --path` to domain vhost directory

#### Data Protection
- Mitigate CSV formula injection in form submissions export
- Prevent symlink traversal in Elefant media import
- Use `crypto/rand` for imported user passwords
- Validate stored media filename during variant regeneration
- Stop exposing session token in public forms
- Prevent migrator password default disclosure

#### Infrastructure Hardening
- Prevent scheme-relative open redirects in trailing slash middleware
- Harden database directory and file permissions
- Harden `chmod` for SQLite file URI DSNs
- Image dimension guards before decode (DoS prevention)
- Bound rate limiter cache growth
- Bound webhook debouncer pending events
- Throttle concurrent API key hash verification (Argon2 DoS)
- Rate limit WARN event log persistence
- Limit 404 event logging to authenticated users
- Restrict developer module admin routes to admins
- Move Docker entrypoint out of writable app directory
- Add `noopener` to admin View Site and page preview links
- Harden theme image preview URLs
- Restore production default-credential startup guard

## [0.18.0] - 2026-04-09

### Added

#### Analytics
- Add views/reads tracking with Medium-style engagement metrics (read ratio, estimated read time)
- Add analytics dashboard with page-level view/read stats and retention reports
- Add view/read counters to page templates across all themes
- Add per-IP rate limiting to read beacon endpoint

#### Media
- Add OG image variant (1200×630) for social sharing across all themes

#### Deployment
- Follow symlinks in deploy custom content sync (`rsync -aL`)
- Add broken symlink validation before deploy to prevent failed deployments
- Pass git version, commit hash, and build time to Fly.io Docker builds

### Changed

#### Dependencies
- Update go-sqlite3 1.14.41 → 1.14.42

### Fixed

#### Analytics
- Fix multilingual stats and retention-bound reads
- Fix security and code quality issues from audit
- Extract shared extractIdentity helper to eliminate duplicate code

#### Admin UI
- Fix theme settings demo mode alert rendering one word per line (grid layout issue)

### Security
- Harden analytics auth and salt generation
- Fix security audit findings in analytics module (input validation, error handling)

## [0.17.0] - 2026-04-08

### Added

#### API
- Add structured event logging to all REST API handlers (pages, media, tags, categories) with category-scoped `apiLogger`
- Add `OCMS_ERROR_LOG_PATH` env var for separate error log file (5xx/ERROR messages)

#### Sentinel
- Add honeypot auto-ban: IPs that trigger form honeypot fields are automatically banned via `HookSecurityHoneypotTriggered` hook
- Add honeypot auto-ban toggle in Sentinel admin settings
- Add admin/editor exemption from honeypot auto-ban to prevent self-lockout

### Changed

#### Dependencies
- Update go-sqlite3 1.14.40 → 1.14.41

#### i18n
- Replace Unicode escape sequences with UTF-8 Cyrillic in locale files
- Add missing Klaro privacyPolicy translations

### Fixed

#### Database
- Fix SQLITE_BUSY errors by setting WAL journal mode and busy timeout via DSN parameters

### Security
- Replace chi's `RealIP` middleware with trusted-proxy-aware IP resolution; chi's middleware blindly trusts `True-Client-IP` / `X-Forwarded-For` headers from any source, allowing external attackers to spoof `127.0.0.1` and evade IP-based banning
- Gate author email on API key authentication to prevent account enumeration via `?include=author`
- Remove API key names from event log metadata to prevent infrastructure topology leakage
- Truncate Sentinel auto-ban notes/URL fields to 255 chars to prevent unbounded DB storage
- Restrict error log file permissions to 0600 (owner-only) with fchmod enforcement on pre-existing files
- Add session cookie pre-check in Sentinel middleware to avoid panic-recovery control flow
- Add `OCMS_TRUSTED_PROXIES` hint to docker-compose.yml for reverse proxy deployments

## [0.16.0] - 2026-04-06

### ⚠️ Breaking Changes

#### Deployment
- **sites.conf format changed**: column 2 is now the full instance directory instead of the vhost path; deploy scripts no longer append `/ocms` automatically
- Existing deployments must migrate sites.conf before updating scripts (see `scripts/deploy/README.md`)

### Added

#### Video Embedding
- Add video embedding widget for pages with YouTube, Vimeo, and Dailymotion support
- Add optional `video_title` field displayed above embedded video
- Add `video_url` and `video_title` to REST API page responses and import/export schema

#### Admin UI
- Add collapsible admin sidebar with persistent state
- Add page type filter to admin page list
- Add column sorting to admin page and tag lists
- Add editable created_at and published_at dates in page editor

#### Migrator
- Add webpage import source for importing pages from external URLs
- Add `OCMS_UPLOADS_DIR` support in migrator module

#### Deployment
- Add `--path` flag in setup-site.sh for configurable instance paths
- Add generate-logrotate.sh for dynamic logrotate config from sites.conf
- Add upgrade sequence with migration and rollback steps to deploy docs

#### Configuration
- Add `OCMS_HCAPTCHA_DISABLED` env var to force-disable hCaptcha
- `OCMS_ACTIVE_THEME` env var now overrides DB/admin setting

#### Theme
- Add hero image and style settings to starter theme
- Style category badges in starter theme

#### Developer Tooling
- Add `/create-page` CLI command for page creation via API or direct DB

### Changed

#### Theme
- Consolidate footer into single line with bullet separators (default, starter)

#### Code Quality
- Deduplicate form page template data (delegate to FrontendHandler)
- Fix 28 code quality issues across 20 files (import shadowing, unused params, cyclomatic complexity, if-else chains, unkeyed struct literals)

### Fixed

#### Pages
- Fix created_at mutation in generic UpdatePage query (now a separate dedicated query)
- Fix published_at not clearing when unpublishing via edit form
- Fix TinyMCE external link prompt for internal paths
- Fix embedBody placeholder

#### Configuration
- Fix .env loading and blog title translation
- Fix search snippet cleanup

### Security
- Sanitize Klaro cookie patterns against safe character allowlist (PRIV-001)
- Validate GCM consent types against known Google Consent Mode v2 allowlist (PRIV-002)
- Fix CSP and security audit findings since v0.14.0
- Filter unpublished content from Dify KB generation
- Skip menu items referencing unpublished pages in KB generation

## [0.15.0] - 2026-04-04

### Added

#### Dify Knowledge Base
- Add Dify knowledge base file downloads (site-content.md, user-guide.md) for AI chatbot training
- Add batch SQLC queries for page categories and tags to optimize KB generation

#### Wiki
- Add GitHub Wiki as git submodule at `wiki/` with `/update-wiki` command
- Add wiki sync requirement to CLAUDE.md

#### Theme
- Add shared image lightbox for all themes
- Show all page categories in post cards as pills
- Add module HTML injection support for templ-based frontend layouts

#### API
- Add API error logging for failed requests
- Add tag auto-creation on page save via API
- Return 422 for tag validation errors and pre-validate tag IDs

#### Testing
- Raise test coverage across all packages (~15,600 new test lines)
- Add make coverage and coverage-html targets

### Changed

#### Theme
- Use larger images in post and related cards
- Stack post card image above content on mobile

#### Build
- Move security reports to `.audit/` directory (gitignored)
- Update SECURITY.md with current versions
- Update shared Claude Code submodule

### Fixed

#### Security
- Fix email disclosure in Dify KB exports: author fallback no longer uses email, admin email replaced with contact-us link (KB-001, KB-002)
- Fix stale module template functions after toggle: funcs now fetched per-request via provider interface (INJ-001)

#### Performance
- Fix N+1 queries in KB generation with batch SQLC queries, reducing from O(2N+1) to 3 queries (KB-003)

#### Theme
- Fix mobile horizontal scrollbar on blog page

#### Build
- Fix wiki submodule URL from SSH to HTTPS for portability
- Fix macOS-only `open` command in coverage-html Makefile target

### Security
- Remove email address disclosure from Dify knowledge base exports (KB-001, KB-002)
- Fix deactivated modules continuing to inject HTML until server restart (INJ-001)

## [0.14.0] - 2026-04-04

### Added

#### Analytics
- Add global IP/CIDR exclusion list in Site Configuration for filtering internal traffic
- Add self-referral filtering using site_url config (www-aware, case-insensitive)
- Add one-time migration to purge historical self-referral data
- Add IP exclusion hint to external analytics settings page

#### Admin UI
- Add multi-line text config type with textarea rendering
- Add per-line IP/CIDR validation with localized error messages (EN, RU)

#### Editor
- Add code block language selector and Prism.js syntax highlighting
- Add Prism.js assets to default and starter theme layouts

### Changed

#### Dependencies
- Update Alpine.js 3.15.10 → 3.15.11
- Update go-sqlite3 1.14.38 → 1.14.40
- Update modernc.org/sqlite 1.48.0 → 1.48.1

### Fixed

#### Analytics
- Fix data race on cached analytics module fields (siteDomain, excludedIPs)
- Fix unhandled errors in analytics self-referral purge migration
- Fix stale config caches not refreshing after admin changes
- Fix EventService IP exclusion only working for shared instance

### Security
- Add frame-ancestors CSP directive
- Add 64 KB size limit for multi-line text config fields
- Add server-side IP/CIDR validation for excluded IPs config

## [0.12.0] - 2026-04-02

### Added

#### Users
- Add author profile fields: avatar, bio, website URL, LinkedIn, GitHub
- Render author info (avatar, bio, social links) on public page templates
- Add author profile section to admin user form with i18n (EN, RU)

### Changed

#### Dependencies
- Update Alpine.js packages 3.15.9 → 3.15.10
- Update TinyMCE 8.3.2 → 8.4.0
- Update go-sqlite3 1.14.37 → 1.14.38

### Fixed

#### Admin UI
- Fix preformatted text invisible in editor
- Fix Alpine.js SRI hash after dependency update

### Security
- Add URL scheme validation for profile URLs (reject javascript:, data:)
- Add domain validation for LinkedIn and GitHub profile URLs
- Add path traversal protection for relative avatar paths
- Add max-length enforcement for profile fields (bio: 500, URLs: 255)

## [0.11.0] - 2026-03-31

### Added

#### Pages
- Add summary field: optional textarea (max 500 chars) replaces auto-generated excerpt on frontend listings
- Add draft page preview for admin and editor users with noindex/nofollow protection

### Changed

#### Theme
- Move page hero text below featured image in developer theme

#### Media
- Relax variant skip threshold so medium-sized images get all variants

#### Dependencies
- Update Alpine.js packages 3.15.8 → 3.15.9
- Update goldmark 1.8.1 → 1.8.2
- Update modernc.org/sqlite 1.47.0 → 1.48.0

### Fixed

#### Media
- Fix OG image picker and featured image variant selection in admin
- Fix OG image falling back to missing variant
- Keep OG and featured image on form validation errors

#### Admin UI
- Fix Alpine.js SRI hash after dependency update
- Fix tag selector dropdown in Alpine.js 3.15
- Fix tag creation from page editor

## [0.10.2] - 2026-03-27

### Added

#### SEO
- Add OG article meta tags: `article:published_time`, `article:modified_time`, `article:author`, `article:section`, `article:tag`
- Add `<link rel="canonical">` to homepage

#### Deployment
- Add "Disabling a Site" section to deploy docs
- Add timestamps to deploy script log output
- Strip ANSI colors when logging to file

### Fixed

#### SEO
- Fix double slashes in sitemap.xml URLs when site URL has trailing slash

#### Modules
- Fix crash when enabling a module that was inactive at server startup

#### Deployment
- Fix backup script reporting false error exit code in Plesk scheduler
- Fix logrotate creating log files with wrong ownership (use copytruncate)
- Fix logrotate not matching nested vhost paths
- Add `su` directive for backup log rotation

### Security
- Fix brace-expansion DoS vulnerability CVE-2026-33750 (npm override to 5.0.5)
- Bump picomatch 4.0.3 → 4.0.4

### Changed
- Merge deployment docs into single `scripts/deploy/README.md`

## [0.10.1] - 2026-03-25

### Added

#### Deployment
- Add binary-only deploy script (`deploy-binary.sh`) for sites using embedded themes
- Support multiple instances in `deploy-binary.sh` to avoid version skew
- Add `deploy-binary` Makefile target
- Add `--skip-binary` flag to deploy script

#### Observability
- Log server start/stop events to admin event log (`/admin/events`)
- Add module no-op template placeholders (privacy, analytics-ext, embed)

#### Documentation
- Add missing make targets to README (build variants, sqlc, templ, deploy-binary)

### Changed
- Update goldmark 1.7.17 → 1.8.1
- Update golang.org/x/image 0.37.0 → 0.38.0
- Simplify logs gitignore (ignore entire directory)
- Disable form captcha requirement for demo

### Fixed
- Fix false positive in `javascript:` suspicious markup detection
- Fix sync-prod-to-dev.sh for macOS and path handling
- Fix custom content detection and remote path in deploy script
- Fix informerBar template error when module is inactive

## [0.10.0] - 2026-03-22

### Added

#### templUI Component Migration
- Convert admin forms to templUI components (input, textarea, selectbox, checkbox, dialog, dropdown)
- Add StatCard and StatusBanner reusable components
- Convert pages, media, and remaining admin search inputs to templUI
- Add grid image variant for admin media cards

#### Admin UI Improvements
- Add pagination to Sentinel banned IPs list
- Add search and language filters to tags list
- Add per-page selector to admin pagers
- Add bulk pager actions for admin lists
- Add 13 missing admin translation keys
- Style pagination footer with muted background
- Add reusable action buttons with left-aligned layout

#### Build Pipeline
- Add templUI JS files to build pipeline for reliable deployment
- Track templUI JS in source directory for fresh clone support

#### Documentation
- Document production security override flags in example configs
- Update module docs to use self-registration pattern
- Add Modules section and git tracking info to custom/README

### Changed
- Pin klaro to 0.7.21 stable release (0.7.22 not tagged as latest)
- Disable production security enforcement for Fly demo instance
- Reduce templUI input focus ring from 3px to 1px
- Polish card styling and dashboard header heights

### Fixed
- Fix form hint inline layout (add display:block globally)
- Fix checkbox alignment in SEO section (flex-start instead of center)
- Fix selectbox value reads for media and editor
- Fix selectbox and class collision issues
- Fix per-page selector for templUI selectbox
- Fix open redirect and CSP nonce fallback
- Fix CSP violation on events ban button
- Fix analytics date range off-by-one
- Fix menu builder Alpine.js title binding errors
- Fix language edit form and style readonly inputs
- Fix forms field builder JS error
- Fix media search input placeholder overlap

### Security
- Harden production defaults and webhook policy
- Allow IPv6 webhook host allowlist entries

## [0.9.0] - 2026-02-18

### Added

#### Admin UI Migration to templ + Tailwind CSS
- Migrate all admin pages from html/template to templ components
- Type-safe view models and store-to-view conversion layer (`internal/handler/templ.go`)
- Hybrid frontend render engine dispatch for gradual migration
- templUI component integration: buttons, badges, cards, alerts, tables, inputs, labels, pagination, page headers
- Tailwind CSS build step in Dockerfile
- `HcaptchaWidgetHTML()`, `AdminLangOptions()` renderer helpers for templ views

#### Embed Proxy (Dify Integration)
- Backend proxy for Dify API calls with plain text output rendering
- Signed embed proxy auth tokens with enforcement
- Embed proxy rate budget and abuse auditing
- HTTPS requirement for embed endpoints
- Embed upstream host allowlist and policy enforcement
- Admin-only restriction for embed settings

#### API Key Security Policies
- Source CIDR allowlists (global and per-key)
- Expiry policy and maximum lifetime enforcement
- Source IP anomaly detection and automatic revocation
- Default expiry for new API keys
- Legacy non-expiring API key warnings

#### Page Content Security
- HTML sanitization policy on write paths
- Block suspicious page markup in production
- Markup policy enforcement on imports, API writes, and version restores

#### Form Submission Hardening
- Public form submission payload size caps
- Form field value length caps
- Optional captcha policy for public forms
- Webhook field redaction and payload minimization

#### Production Startup Gates
- Block startup on default admin credentials
- Require embed origin, trusted proxy, API CIDR, and captcha configuration
- Security signal summary in health endpoint

#### CSP Nonce Support
- CSP nonce wiring across the entire render pipeline
- Nonce applied to all inline scripts and style tags

#### Developer Tooling
- AGENTS.md repo guidelines for AI agents
- Codex-compatible commit workflow scripts and commands
- templUI CLI commands and frontend-developer agent

### Changed
- Update Go to 1.26.0
- Remove unused legacy admin, auth, and public HTML templates
- Make logout POST-only across UI and routing
- Trust proxy headers only from configured trusted proxies
- Fail closed on malformed X-Forwarded-For chains

### Fixed
- Fix cross-platform WebM MIME type detection
- Fix admin language switcher type assertion
- Fix developer theme engine selection
- Sanitize informer text instead of escaping
- Harden admin fallback redirect URL handling

### Security
- Trusted proxy IP resolution with fail-closed behavior
- Webhook URL SSRF protection and destination auditing
- Upload MIME validation hardening and extension canonicalization
- JSON and multipart request body size caps
- Harden JSON decoding for admin, API, and Sentinel endpoints
- Embed proxy origin allowlist and rate limiting
- HTTPS policy enforcement for outbound URLs
- Security audit remediation (SEC-001 through SEC-008)

## [0.8.0] - 2026-02-12

### Added

#### Custom Modules
- Custom bookmarks module example in `custom/modules/`
- `init()` self-registration pattern for custom modules
- Custom module documentation, tests, and translations

#### Custom Themes
- Sample custom theme "Starter" with magazine-style card layout
- Starter theme tests, translations, and documentation

#### Scheduler Admin UI
- Scheduler admin interface with task management

#### Demo Mode
- Bookmarks module and theme settings read-only in demo mode

### Changed
- Update Go dependencies

### Fixed
- Fix scheduler SSRF and schedule override issues
- Fix bookmarks module role checks and 404 handling
- Fix taxonomy links losing language prefix
- Fix dockerignore excluding custom modules

## [0.7.0] - 2026-02-09

### Added

#### Informer Module
- Dismissible notification bar with flow layout and HTML content support
- Cookie-based dismissal tracking with reset capability
- Daily auto-reset for demo deployments
- Klaro cookie consent integration (essential purpose and cookie policy)
- Full i18n support (English and Russian translations)

#### Demo Mode Security
- Read-only content protection (blocks create/edit/delete/unpublish)
- Module and theme settings protection
- Form submission CSV export blocking
- SQL execution blocking in DB Manager module
- IP address masking in event logs
- Theme switching still permitted for demo testing
- Comprehensive test coverage for all restrictions

#### Theme Enhancements
- Hero section settings for developer theme
- Hero image placed inside terminal body
- Terminal frame visible when hero text is off

### Changed
- Update Go to 1.25.7
- Update `golang.org/x/sys` to v0.41.0
- Replace `GOGC=50` with `GOMEMLIMIT=200MiB` in Fly.io config

### Fixed
- Fix OOM crash on login for 256MB Fly.io VMs (Argon2id memory params)
- Fix sentinel middleware not intercepting requests
- Fix duplicate sentinel event log entries
- Restore sentinel ban UI in events template
- Fix template crash on forms submissions page
- Fix swapped `writeJSONError` arguments in modules handler
- Remove dead demo upload size limit code

### Security
- Fix Cookie 'Secure' attribute not set to true (code scanning alerts #33, #34, #36)

## [0.6.0] - 2026-02-06

### Added

#### Fly.io Deployment
- Full deployment configuration for oCMS demo instances
- Demo media seeding with image variants and featured images
- Deploy script with tests and documentation
- `/fly-deploy` Claude Code command for streamlined deployment

#### Event Log Enhancements
- Ban IP button directly from event log entries
- Event URL included in ban context for audit trail

#### Admin UX
- `maxlength` attributes on all admin text inputs for input validation

### Changed
- Update go-chi to v5.2.5
- Gate demo seeding on `OCMS_DO_SEED` environment variable

### Fixed
- Form page header to match other admin pages
- Demo seeding: larger images and improved deploy script
- Deploy script whitespace trimming for machine ID

## [0.5.0] - 2026-02-05

### Added

#### Privacy Module
- Klaro consent library integration for GDPR compliance
- Google Consent Mode v2 (GCM v2) support
- Admin interface for configuring consent services

#### Sentinel Module
- IP banning with admin CRUD interface
- Country detection using GeoIP service
- Auto-ban paths configuration for automated blocking
- IP whitelist support for trusted addresses
- Self-ban prevention for administrators
- Settings to enable/disable IP ban check and auto-ban
- Skip auto-ban for authenticated admin/editor users

#### Global URL Redirects
- Admin CRUD interface for managing redirects
- Wildcard support with prefix matching
- Redirect caching for performance

#### Routing Enhancements
- Trailing slash redirect middleware
- Legacy blog tag redirect (`/blog/tag/{slug}` → `/tag/{slug}`)
- `countryName` template function for GeoIP lookups

### Changed
- SQLC regenerated with v1.26.0 format
- Page metadata (date/author) hidden for page type content

### Fixed
- Open URL redirect security vulnerability (CWE-601)
- Redirect cache and translation format issues
- Multi-wildcard IP pattern matching in Sentinel
- Flash message calls in Sentinel module handlers
- Alias validation to support path-like URLs
- Theme tests for privacy module functions
- Services JSON escaping in privacy admin template

### Security
- Fixed open URL redirect in legacy blog tag redirect (CWE-601)

## [0.4.0] - 2026-02-04

### Added

#### Docker Support
- Complete Docker deployment support with multi-stage build
- Entrypoint script for proper volume permissions
- Dockerfile supporting Go 1.25+ toolchain

#### Editor Upgrade
- Switch from TipTap to TinyMCE 8 editor
- GPL license key configuration for TinyMCE 8
- Security: Add `rel="noopener noreferrer"` to all links
- Disable automatic URL conversion in editor

#### Forms
- Integrate public forms with theme system for consistent styling
- Improved form 404 handling using FrontendHandler

#### Event Logging
- Track 403 and 404 HTTP errors in event log

#### Developer Module
- Add missing 'small' image variant in test data generator

### Changed
- Update Alpine.js dependencies to version 3.15.8
- Rename CacheContext to Context in cache package
- Show all config fields on newly created empty sites
- Add Google Analytics to development CSP

### Fixed
- Fix daily analytics aggregation logging and error handling
- Fix empty site homepage crash by setting PageType for generated pages
- Fix sidebar template using wrong field name for category count
- Fix translatable config to persist form values in base config row
- Fix theme tests by adding missing template functions
- Fix Docker volume permissions with entrypoint script

## [0.3.0] - 2026-02-03

### Added

#### DB Manager Module
- SQL query execution interface for administrators
- Read-only and write query support with confirmation dialogs
- Query history and result display
- Admin-only access enforcement

#### Page Caching
- Context-aware page caching with automatic admin bypass
- Cache invalidation on content updates

#### Page Types
- New page type field for content organization
- "Exclude from lists" option for utility pages

#### Analytics Enhancements
- On-demand full aggregation for analytics data
- Improved timezone handling in aggregation

#### Media Library
- Regenerate variants button on media edit page
- Unified media dropzone component across admin

#### Security & CI
- SECURITY.md vulnerability reporting guide
- GitHub security workflows and CI badges

### Changed
- Editor preserves HTML formatting in source mode
- Tag cloud ordered by usage count instead of alphabetically
- Refactored module handlers to eliminate duplicate code
- Switched to GitHub default CodeQL setup

### Fixed
- TestMakeUniqueSlug failing due to incomplete table schema
- Template float comparison error in analytics
- Timezone handling in RunFullAggregation
- Code quality warnings from golangci-lint

## [0.2.0] - 2026-02-01

### Added

#### Embedded Themes Architecture
- Core themes (default, developer) embedded directly in binary
- Custom themes supported in `custom/themes/` directory
- Dual-source theme loading (embedded + custom)
- Core/Custom badges in admin theme list
- Windows compatibility for embedded theme static files

#### Event Logging Enhancements
- Request URL column in events table tracks which admin page triggered actions
- Expanded event coverage for all admin operations:
  - Media: upload, delete
  - Tags/Categories: create, update
  - Menus: create, update, delete
  - API Keys: create, revoke
  - Webhooks: create, update, delete
- URL column displayed in admin events list

#### Analytics Dashboard
- View counts with percentages in Browser and Countries sections
- `formatNumber` template function for thousand separators

#### Module System Enhancements
- Module active status management with toggle on/off functionality
- Persist module active status to database across restarts
- Middleware to block routes for inactive modules (404 for public, redirect for admin)
- Skip inactive modules' template functions
- Admin UI toggle switch for enabling/disabling modules

#### Admin UI Localization (i18n)
- Full i18n support for admin interface using embedded JSON locale files
- English and Russian translations included
- Language detection from Accept-Language header with database fallback
- Translatable flash messages for authentication events
- Dynamic module translation loading from embedded filesystems

#### Module Translation Support
- Modules can embed their own locale files in `locales/` directory
- Automatic translation loading during module initialization
- Developer module fully localized (English + Russian)
- Example module with i18n demonstration

#### Developer Module
- Confirmation dialog before generating test data
- i18n support for all UI text and messages

#### Theme Settings
- Favicon upload option in theme settings
- ICO file upload support

#### Database
- Opt-in database seeding via `OCMS_DO_SEED` environment variable
- Production-to-development sync script for development workflow

### Changed
- Refactored user retrieval in handlers to use `middleware.GetUserID` helpers
- Improved error handling by explicitly handling encoding/writing errors
- Suppressed resource cleanup errors using anonymous functions for consistency
- Refactored `fetchPagesForEntity` to eliminate duplicate code
- Migrated golangci-lint config to v2 format
- Updated Alpine.js packages to 3.15.6

### Fixed
- Alpine.js SRI integrity hash mismatch
- Nil pointer panic in Favicon handler
- CodeQL alert #28: sanitize URL before img.src assignment
- Security and API issues in media picker

### Security
- URL sanitization before img.src assignment
- Media picker API security improvements

## [0.1.0] - 2026-02-01

### Security
- Fixed multiple XSS vulnerabilities (reflected and DOM-based)
- Fixed path injection vulnerabilities in theme and media handling
- Replaced SHA-256 with Argon2id for API key hashing
- Fixed cookie Secure attribute for production deployments
- Blocked TIFF format to mitigate CVE-2023-36308

### Added
- **GeoIP Analytics**: Country detection using MaxMind GeoLite2 database
- **Form Builder**: New captcha field type with hCaptcha support
- **Forms i18n**: Full translation support for public forms
- **Event Log**: IP address tracking for audit trail
- **Deployment**: Single-instance deployment script for Ubuntu/Plesk

### Changed
- Consolidated duplicate code for better maintainability
- Added revive linter for code quality
- Menu items now sorted by position consistently

## [0.0.0] - 2026-01-31

### Added
- Initial release with full CMS functionality
- **Content**: Pages with versioning, media library with image variants, categories, tags, form builder
- **Themes**: Multiple themes, hot-switching, RTL support
- **Modules**: Extensible plugin system with lifecycle hooks
- **REST API**: Full CRUD, API key auth, rate limiting, built-in docs
- **Security**: Argon2id, RBAC, CSRF, login protection, security headers
- **SEO**: Meta tags, Open Graph, sitemap.xml, robots.txt
- **i18n**: Multi-language content, URL prefixes, admin translations
- **Webhooks**: Event-driven with HMAC signatures and retry logic
- **Import/Export**: JSON/ZIP with conflict resolution
- **Caching**: In-memory + Redis support

[Unreleased]: https://github.com/olegiv/ocms-go/compare/v0.40.0...HEAD
[0.40.0]: https://github.com/olegiv/ocms-go/compare/v0.39.0...v0.40.0
[0.39.0]: https://github.com/olegiv/ocms-go/compare/v0.38.0...v0.39.0
[0.38.0]: https://github.com/olegiv/ocms-go/compare/v0.37.0...v0.38.0
[0.37.0]: https://github.com/olegiv/ocms-go/compare/v0.36.0...v0.37.0
[0.36.0]: https://github.com/olegiv/ocms-go/compare/v0.35.0...v0.36.0
[0.35.0]: https://github.com/olegiv/ocms-go/compare/v0.34.0...v0.35.0
[0.34.0]: https://github.com/olegiv/ocms-go/compare/v0.33.0...v0.34.0
[0.33.0]: https://github.com/olegiv/ocms-go/compare/v0.32.0...v0.33.0
[0.32.0]: https://github.com/olegiv/ocms-go/compare/v0.31.0...v0.32.0
[0.31.0]: https://github.com/olegiv/ocms-go/compare/v0.30.0...v0.31.0
[0.30.0]: https://github.com/olegiv/ocms-go/compare/v0.29.1...v0.30.0
[0.29.1]: https://github.com/olegiv/ocms-go/compare/v0.29.0...v0.29.1
[0.29.0]: https://github.com/olegiv/ocms-go/compare/v0.28.0...v0.29.0
[0.28.0]: https://github.com/olegiv/ocms-go/compare/v0.27.0...v0.28.0
[0.27.0]: https://github.com/olegiv/ocms-go/compare/v0.26.0...v0.27.0
[0.26.0]: https://github.com/olegiv/ocms-go/compare/v0.25.0...v0.26.0
[0.25.0]: https://github.com/olegiv/ocms-go/compare/v0.24.0...v0.25.0
[0.24.0]: https://github.com/olegiv/ocms-go/compare/v0.23.0...v0.24.0
[0.23.0]: https://github.com/olegiv/ocms-go/compare/v0.22.0...v0.23.0
[0.22.0]: https://github.com/olegiv/ocms-go/compare/v0.21.0...v0.22.0
[0.21.0]: https://github.com/olegiv/ocms-go/compare/v0.20.0...v0.21.0
[0.20.0]: https://github.com/olegiv/ocms-go/compare/v0.19.0...v0.20.0
[0.19.0]: https://github.com/olegiv/ocms-go/compare/v0.18.1...v0.19.0
[0.18.1]: https://github.com/olegiv/ocms-go/compare/v0.18.0...v0.18.1
[0.18.0]: https://github.com/olegiv/ocms-go/compare/v0.17.0...v0.18.0
[0.17.0]: https://github.com/olegiv/ocms-go/compare/v0.16.0...v0.17.0
[0.16.0]: https://github.com/olegiv/ocms-go/compare/v0.15.0...v0.16.0
[0.15.0]: https://github.com/olegiv/ocms-go/compare/v0.14.0...v0.15.0
[0.14.0]: https://github.com/olegiv/ocms-go/compare/v0.12.0...v0.14.0
[0.12.0]: https://github.com/olegiv/ocms-go/compare/v0.11.0...v0.12.0
[0.11.0]: https://github.com/olegiv/ocms-go/compare/v0.10.2...v0.11.0
[0.10.2]: https://github.com/olegiv/ocms-go/compare/v0.10.1...v0.10.2
[0.10.1]: https://github.com/olegiv/ocms-go/compare/v0.10.0...v0.10.1
[0.10.0]: https://github.com/olegiv/ocms-go/compare/v0.9.0...v0.10.0
[0.9.0]: https://github.com/olegiv/ocms-go/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/olegiv/ocms-go/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/olegiv/ocms-go/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/olegiv/ocms-go/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/olegiv/ocms-go/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/olegiv/ocms-go/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/olegiv/ocms-go/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/olegiv/ocms-go/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/olegiv/ocms-go/compare/v0.0.0...v0.1.0
[0.0.0]: https://github.com/olegiv/ocms-go/releases/tag/v0.0.0
