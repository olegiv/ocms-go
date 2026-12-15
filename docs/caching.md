# Caching

oCMS uses a multi-layer caching system to improve performance while ensuring data freshness.

## Public HTML

oCMS sends `Cache-Control: no-store` on all public theme HTML, including forms,
themed 404s and HTML error pages. Each request gets a fresh Content Security
Policy (CSP) nonce. Reusing a cached page would repeat that nonce and could
keep serving content after an edit, unpublish or deletion. oCMS omits `ETag`
and `Last-Modified` for this HTML and never returns a 304 for it. The API
reference page (`/api/v2/docs`) carries a nonce too and is also sent with
`no-store`.

When proxies and CDNs honor the header, every request for this HTML reaches
oCMS. The server still caches page data, menus and configuration, and browsers
and CDNs can still cache static assets. Markdown responses on the same URLs,
feeds, the sitemap and redirects keep their own cache policies. Some
browsers may limit back/forward caching. Public page views still count in
internal analytics. Previews retain `private, no-store` and stay out of analytics.

If a proxy or CDN previously cached HTML, [purge those copies once after upgrading](reverse-proxy.md#html-and-cdn-caching).

## RSS and Atom feeds

[Feeds](feeds.md) are generated from current database data on every request.
They use `Cache-Control: public, no-cache` and deterministic weak ETags;
matching `If-None-Match` validators return a bodyless 304. Content changes are
visible on the next request without clearing the page cache. HEAD retains GET's
representation headers, including negotiated compression, and omits the body.
Error responses use `no-store`.

## Cache Types

| Cache | Purpose | Invalidation |
|-------|---------|--------------|
| **Config** | Site settings (site_name, etc.) | On config update |
| **Sitemap** | Generated sitemap.xml | On page, tag, category, and language changes, theme activation and settings, and Migrator imports. Expires after 1 hour |
| **Pages** | Published page content | On page create/update/delete |
| **Menus** | Menu structure and items | On menu/item changes |
| **Languages** | Active languages list | On language changes |
| **Translations** | Entity translations | On translation changes |

## Context-Aware Page Caching

The in-memory page cache stores published page data by language, user role and slug:

```
{language}:{role}:{slug}
```

Examples:
- `en:anonymous:about-us` - English, anonymous visitor
- `en:admin:about-us` - English, admin user
- `ru:anonymous:about-us` - Russian, anonymous visitor

This ensures users see content appropriate for their language and access level.

### Role Levels

| Role | Level | Description |
|------|-------|-------------|
| `anonymous` | 0 | Not logged in |
| `public` | 0 | Logged in, no special permissions |
| `editor` | 1 | Can edit content |
| `admin` | 2 | Full system access |

## Admin Panel

**Admin routes (`/admin/*`) bypass the cache** for site configuration lookups to ensure administrators always see fresh data. This is configured in `cmd/ocms/main.go`:

```go
// Admin routes: no cache for site config
r.Use(middleware.LoadSiteConfig(db, nil))
```

Public frontend handlers read site configuration through the cache manager (`cacheManager.GetConfig`) for performance.

## Cache Backends

### In-Memory (Default)

- Single-instance caching
- No external dependencies
- Lost on restart

### Redis (Optional)

- Connected at startup when `OCMS_REDIS_URL` is set; if Redis is unreachable, oCMS logs a warning and falls back to memory
- The backend type and health are shown at `/admin/cache`, and "clear all" also removes the Redis keys under `OCMS_CACHE_PREFIX`
- The config, sitemap, page, menu, language and translation caches are held in each instance's own memory. They are not stored in Redis and are not shared between instances, so each instance invalidates only its own copies

Configure with environment variables:

```bash
OCMS_REDIS_URL=redis://localhost:6379/0
OCMS_CACHE_PREFIX=ocms:
OCMS_CACHE_TTL=3600
```

## Cache Statistics

View cache statistics at `/admin/cache`:

- Hit rate per cache type
- Number of cached items
- Cache backend status (Redis/Memory)

## Manual Cache Clearing

Clear caches from the admin panel (`/admin/cache`) or programmatically:

```go
cacheManager.ClearAll()           // Clear everything
cacheManager.InvalidateConfig()   // Clear config
cacheManager.InvalidateSitemap()  // Clear sitemap
cacheManager.InvalidatePages()    // Clear all pages
cacheManager.InvalidatePage(id)   // Clear specific page
cacheManager.InvalidateMenus()    // Clear menus
cacheManager.InvalidateLanguages() // Clear languages
cacheManager.InvalidateTranslations() // Clear translations
```

## Automatic Invalidation

Caches are automatically invalidated when content changes:

- **Page created/updated/deleted** → Page cache + Sitemap cache
- **Tag or category created/updated/deleted in admin or REST** → Sitemap cache. Deletions also clear affected pages from the page cache.
- **Menu/item changed** → Menu cache
- **Config changed** → Config cache
- **Language changed** → Language cache
- **Translation changed** → Translation cache for that entity type

## Cache Preloading

On startup, oCMS preloads frequently accessed data:

```go
cacheManager.Preload(ctx, "")
```

This loads:
- Site configuration
- All menus
- Active languages
- Sitemap (only when `siteURL` is non-empty; startup passes an empty value, so the sitemap is built on the first `/sitemap.xml` request)
