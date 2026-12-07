# Sentinel Module

Sentinel is an IP security module for oCMS that provides IP banning, automatic banning via path patterns and honeypot triggers, and IP whitelisting. It operates as middleware early in the request chain, blocking banned IPs before they reach any handler.

## Overview

### Features

- Manual IP banning with wildcard pattern support
- Automatic banning of IPs that access forbidden paths (e.g., `/wp-admin*`, `*/phpmyadmin*`)
- Automatic banning of IPs that trigger form honeypot fields
- IP whitelisting to bypass all security checks
- GeoIP country detection for banned IPs (requires MaxMind GeoLite2 database)
- In-memory caching of all patterns for fast lookup
- Admin UI for managing bans, paths, whitelist, and settings
- Event logging for all auto-ban actions
- Safe: admins cannot ban their own IP, authenticated editors/admins skip path auto-ban
- Safe: automatic bans never land on a loopback, private-network or trusted-proxy address, which may stand for every visitor

### How It Works

Sentinel registers its middleware early in the global chain: after `RequestID`, the trusted-proxy real-IP step, `Logger`, `Recoverer` and `SecurityHeaders` (so a 403 from a ban still carries the security headers), and before compression, the request timeout, redirects and the session middleware. For every request, the middleware:

1. Checks if the module is active (skips if deactivated at runtime)
2. Checks the IP whitelist (whitelisted IPs bypass all checks)
3. Checks if the IP is banned (returns 403 Forbidden)
4. Checks auto-ban path patterns (returns 403 if matched, and bans the IP unless it is a shared address; see below)

Honeypot auto-banning works differently -- it fires via the hook system when a bot fills the hidden `_website` field on public forms.

## Admin Interface

Access Sentinel at **Admin > Modules > Sentinel** or directly at `/admin/sentinel`.

### Settings

| Setting | Default | Description |
|---------|---------|-------------|
| IP Ban Check | Enabled | Block requests from banned IP addresses |
| Auto-Ban by Path | Enabled | Automatically ban IPs accessing forbidden paths |
| Auto-Ban on Honeypot | Enabled | Automatically ban IPs that fill honeypot fields in public forms |

All settings can be toggled independently from the admin UI.

### Banned IPs

Add IP bans manually with optional notes and URL context. Supports wildcard patterns:

| Pattern | Matches |
|---------|---------|
| `192.168.1.100` | Exact IP |
| `192.168.1.*` | Any IP in 192.168.1.0/24 |
| `192.168.*.*` | Any IP in 192.168.0.0/16 |
| `10*` | Partial match on the first octet: 10.x.x.x, 100.x.x.x, 101.x.x.x, etc. |

Bans from auto-ban (path or honeypot) store the triggering path or form URL (in the `url` column and the note) and the country code. Each one also writes an "IP auto-banned by Sentinel" entry to the admin event log, with the matched pattern and country as metadata.

### Auto-Ban Paths

Path patterns that trigger automatic IP banning when accessed. Supports wildcards:

| Pattern | Matches |
|---------|---------|
| `/wp-admin` | Exact path |
| `/wp-admin*` | Starts with `/wp-admin` |
| `*/phpmyadmin*` | Contains `/phpmyadmin` |
| `*/.env` | Ends with `/.env` |

Default paths seeded on first install:

- `/wp-admin*` -- WordPress admin
- `/wp-login*` -- WordPress login
- `*/.env` -- Environment files
- `*/xmlrpc.php` -- WordPress XML-RPC
- `/wp-includes*` -- WordPress includes
- `*/phpmyadmin*` -- phpMyAdmin
- `*/wp-content/plugins*` -- WordPress plugins

Authenticated admin/editor users are exempt from path-based auto-banning.

### Honeypot Auto-Ban

Public forms include a hidden `_website` field (invisible to real users via CSS). Bots that parse HTML and fill all fields will populate it, triggering an automatic ban.

The flow:
1. Bot submits form with `_website` field filled
2. Forms handler detects honeypot, logs a security warning event
3. Fires the `security.honeypot_triggered` hook
4. Sentinel hook handler checks the Auto-Ban on Honeypot setting, the whitelist, existing bans, and skips logged-in admins/editors
5. Bans the IP via the `sentinel_banned_ips` table, unless it is a shared address (see below)
6. Bot receives a fake success response (silent rejection)
7. All subsequent requests from a banned IP are blocked with 403

The ban record stores the form URL; `honeypot:<form_slug>` is recorded as the matched pattern in the event log entry.

### Shared Addresses Are Never Auto-Banned

Sentinel bans the client address oCMS resolves. Behind a reverse proxy that is not listed in `OCMS_TRUSTED_PROXIES`, that is the proxy's own address, shared by every visitor, so one scanner request to an auto-ban path would lock the whole site out. On 6 December 2026 this took the Fly.io demo down: a request for `/.env/.env` banned Fly's proxy address.

Neither automatic trigger (path or honeypot) therefore stores a ban on:

- loopback addresses (`127.0.0.0/8`, `::1`), as seen behind nginx or Apache on the same host
- private addresses (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `fc00::/7`), as used by Docker, Fly.io and LAN proxies
- link-local, unspecified and CGNAT (`100.64.0.0/10`) addresses
- any address listed in `OCMS_TRUSTED_PROXIES`

A proxy on a public address (a CDN, a cloud load balancer, nginx on another host) is not in these classes. Until it is listed in `OCMS_TRUSTED_PROXIES`, one scan can still ban it, and with it every visitor.

A request to an auto-ban path still gets 403, and a honeypot submission still sees the usual success page; only the stored ban is skipped. The first time Sentinel skips an address, it records the security event "Sentinel did not auto-ban a shared address" in the event log, with a hint: list the proxy in `OCMS_TRUSTED_PROXIES` (see [Reverse proxy](reverse-proxy.md)), or, when it is already trusted, make it send `X-Forwarded-For`. Later refusals of the same address are logged at debug level only. Each process remembers at most 256 addresses this way. Manual bans are not limited: an admin can still ban a private address or range.

Keep `OCMS_TRUSTED_PROXIES` to your proxies' own addresses. A wide range stops automatic bans for every address in it, and the start-up clean-up below removes existing automatic bans in it.

On start-up Sentinel removes any automatic ban an older version stored on such an address. It logs the removal with the ban's URL, note and time, and records "Sentinel removed an auto-ban on a shared address" in the event log. A site locked out that way recovers on its next restart.

In demo mode (`OCMS_DEMO_MODE=true`) the Sentinel pages are read-only. The demo publishes its admin credentials, and a ban, auto-ban path (such as `/*`), whitelist entry or setting changed by one visitor would apply to all the others. A blocked change shows "Sentinel is read-only in demo mode". Banned addresses are shown masked, because automatic bans hold visitors' addresses.

### Every Trap Hit Is Banned

Sentinel bans every address that requests an auto-ban path or fills the honeypot field, whatever headers the request carries. Fetch metadata such as `Sec-Fetch-Site` is set by the client, so a scanner could forge it to avoid the ban; Sentinel never reads it.

This has a cost, accepted on purpose: missing an attacker is worse than banning a visitor by mistake. Any web page can embed an auto-ban path, such as `<img src="https://your-site/.env">`. The visitor's browser then requests it from the visitor's own address, and that address is banned. A signed-in admin is banned too: the session cookie is not sent with cross-site requests, and the ban check runs before the session is read.

To keep your own access:

- Whitelist the addresses you administer the site from (see below).
- If you are locked out, sign in from another network and remove the ban on the Sentinel page. Or delete it from the database and restart oCMS, which reloads bans on start-up:

  ```bash
  sqlite3 ./data/ocms.db "DELETE FROM sentinel_banned_ips WHERE ip_pattern = '203.0.113.7'"
  ```

### IP Whitelist

Whitelisted IPs bypass all Sentinel checks (ban check, auto-ban, honeypot ban). Use this for trusted services, monitoring systems, or office IPs. Supports the same wildcard patterns as banning.

## GeoIP Integration

Sentinel resolves country codes for banned IPs using the MaxMind GeoLite2-Country database. To enable:

1. Download `GeoLite2-Country.mmdb` from [MaxMind](https://dev.maxmind.com/geoip/geolite2-free-geolocation-data)
2. Set the `OCMS_GEOIP_DB_PATH` environment variable to the file path

Without GeoIP configured, country detection is disabled and the country code column remains empty.

## Database Tables

Sentinel manages its own tables via module migrations:

| Table | Description |
|-------|-------------|
| `sentinel_banned_ips` | Banned IP patterns with country code, notes, URL, timestamp |
| `sentinel_autoban_paths` | Path patterns that trigger auto-banning |
| `sentinel_whitelist` | Whitelisted IP patterns |
| `sentinel_settings` | Module settings (key-value pairs) |

## Admin Routes

| Method | Path | Description |
|--------|------|-------------|
| GET | `/admin/sentinel` | Sentinel dashboard |
| POST | `/admin/sentinel` | Create IP ban |
| POST | `/admin/sentinel/ban` | Ban IP via AJAX (from events page) |
| DELETE | `/admin/sentinel/{id}` | Remove IP ban |
| POST | `/admin/sentinel/paths` | Create auto-ban path |
| DELETE | `/admin/sentinel/paths/{id}` | Remove auto-ban path |
| POST | `/admin/sentinel/whitelist` | Create whitelist entry |
| DELETE | `/admin/sentinel/whitelist/{id}` | Remove whitelist entry |
| POST | `/admin/sentinel/settings` | Update settings |

## Template Functions

Sentinel provides template functions for use in themes:

| Function | Returns | Description |
|----------|---------|-------------|
| `sentinelVersion` | `string` | Module version |
| `sentinelIsActive` | `bool` | Whether Sentinel is active |
| `sentinelIsIPBanned(ip)` | `bool` | Check if an IP is banned |
| `sentinelIsIPWhitelisted(ip)` | `bool` | Check if an IP is whitelisted |

## Hook Integration

Sentinel listens for the `security.honeypot_triggered` hook, which is fired by the forms handler when a honeypot field is detected. The hook data is a `map[string]any` with:

| Key | Type | Description |
|-----|------|-------------|
| `ip` | `string` | Client IP address |
| `form_slug` | `string` | Form slug (e.g., `contact-us`) |
| `form_id` | `int64` | Form database ID |
| `request_url` | `string` | Full request URL |
