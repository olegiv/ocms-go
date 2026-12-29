# Custom Themes

## Import and Delete Themes from the Admin

Administrators can install themes at **Admin > Themes** without SSH or a server
restart. Upload a `.tar.gz` archive containing exactly one theme directory:

```text
mytheme/
  theme.json
  templates/
    layouts/base.html
    pages/{home,page,list,404,category,tag,search,form}.html
    partials/                 (optional)
  static/                     (optional)
  locales/                    (optional)
```

The directory name is the theme identifier: 1–64 characters, starting with a
lowercase ASCII letter or digit, followed by lowercase letters, digits, hyphens,
or underscores. `theme.json` must specify a nonempty `name` and `version`; its
`engine` must be `html` or omitted. Every required page must define a `content`
block as described below. Templates are parsed using the site's registered
template functions before installation. Template parsing does not guarantee
that every template will render correctly with every content item.

Package a theme from the directory containing it:

```bash
COPYFILE_DISABLE=1 tar -czf mytheme.tar.gz mytheme
```

`COPYFILE_DISABLE=1` stops macOS `tar` from adding `._*` metadata entries;
any that are present are ignored during import but still count toward the
limits below.

Uploads are limited to **20 MiB compressed**, **100 MiB decompressed** (including
tar headers and padding), and **2,000 file/directory entries**. Archives may contain
only regular files and directories. Links, special files, sparse files, duplicate paths,
absolute paths, and traversal paths are rejected. File modes are normalized to
0644 and directory modes to 0755; archive permissions and ownership are ignored.

The process needs write access to `OCMS_CUSTOM_DIR/themes`; the first import
creates `OCMS_CUSTOM_DIR` and its `themes` directory when they do not exist
yet, so it also needs write access to their parent in that case. Imports are
validated in a private temporary directory and installed by atomic rename. They
appear immediately, remain inactive, and survive restart. Existing directories
and embedded theme names cannot be replaced through the UI.

To remove an **inactive custom theme**, click **Delete**, then confirm. Active
themes and custom overrides of embedded themes are protected; activate another
theme before removing an active custom theme. Saved settings and widgets remain
in the database for reinstallation. Deletion first hides and unregisters the
theme, then removes its files. Cleanup failures are logged with the hidden
directory name; the theme remains unavailable. Problems with an archive or a
theme name are reported in the admin; other failures show a generic message
and are written to the server log. Hidden `.theme-import-*` and
`.theme-delete-*` directories left by a crash are ignored at startup and may be
removed while the server is stopped.

Import and deletion are disabled in demo mode. These controls assume a single
running instance with shared access to its custom theme directory.

An imported theme runs with the site's full privileges: its templates use the
site's template functions (including `safeHTML` and `safeURL`) and its scripts
run same-origin under the site's Content Security Policy, so a malicious
archive is equivalent to an administrator account. The import form states this,
and every import must be confirmed with the administrator's current password;
install only archives from sources you trust and have reviewed. Editing,
replacing, creating, and exporting themes in the browser are not included.

Custom themes extend or replace oCMS core themes without modifying core code. They live in `custom/themes/` and are loaded automatically at startup.

## Bundled Sample Archive

Upload [`examples/themes/tiny-sample.tar.gz`](../examples/themes/tiny-sample.tar.gz)
at **Admin > Themes**, then activate **Tiny Sample**. The import card links to
the archive on GitHub, and [`examples/README.md`](../examples/README.md)
describes it. The archive contains a minimal HTML theme with all eight required
page templates, responsive CSS, and an SVG preview. It has no JavaScript or
external asset dependencies.

The `tiny-sample` identifier is distinct from `starter`. The archive lives outside
`custom/themes/`, so it is ready to import rather than already installed. Extract
it to edit the templates; the included README describes its scope. This sample
is intended for import testing and small content sites; it omits widgets,
custom menus, and theme settings.

## Quick Start

Create a custom theme in three steps:

### 1. Create the theme directory

```
custom/themes/mytheme/
├── theme.json              # Theme configuration (required)
├── templates/
│   ├── layouts/
│   │   └── base.html       # Base HTML layout
│   ├── pages/
│   │   ├── home.html       # Homepage
│   │   ├── page.html       # Single page/post
│   │   ├── list.html       # Post listing/archive
│   │   ├── 404.html        # Error page
│   │   ├── category.html   # Category archive
│   │   ├── tag.html        # Tag archive
│   │   ├── search.html     # Search results
│   │   └── form.html       # Public form
│   └── partials/
│       ├── header.html     # Site header
│       ├── footer.html     # Site footer
│       ├── sidebar.html    # Sidebar widgets
│       ├── pagination.html # Page navigation
│       ├── post-card.html  # Reusable card component
│       └── language-switcher.html
├── static/
│   ├── css/theme.css       # Theme styles
│   └── js/theme.js         # Theme scripts
└── locales/                # Optional translation overrides
    ├── en/messages.json
    └── ru/messages.json
```

### 2. Configure the theme

Create `theme.json`:

```json
{
    "name": "My Theme",
    "version": "1.0.0",
    "author": "Your Name",
    "description": "A brief description of the theme",
    "screenshot": "screenshot.svg",
    "templates": {
        "home": "pages/home.html",
        "page": "pages/page.html",
        "list": "pages/list.html",
        "404": "pages/404.html",
        "category": "pages/category.html",
        "tag": "pages/tag.html",
        "search": "pages/search.html"
    },
    "settings": [],
    "widget_areas": []
}
```

### 3. Activate the theme

Set the environment variable (takes precedence over admin UI setting):

```env
OCMS_ACTIVE_THEME=mytheme
```

Or activate from **Admin > Themes** in the dashboard (used as fallback when the env var is not set).

## How It Works

At startup, the theme manager:

1. Loads embedded core themes (`default`, `developer`) from the binary
2. Scans `custom/themes/` for external theme directories
3. External themes override embedded themes with the same name
4. Parses all templates with the registered function map
5. Loads theme-specific translations from `locales/` directories

Custom themes are filesystem-based — no Go code is needed (unlike custom modules).

## Theme Configuration

### theme.json

The `theme.json` file is the only required file. It defines the theme's metadata, template mappings, settings, and widget areas.

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `name` | string | Yes | Display name |
| `version` | string | Yes | Semantic version. Also the asset cache-buster — see [Cache Busting](#cache-busting) |
| `author` | string | No | Theme author |
| `description` | string | No | Brief description |
| `screenshot` | string | No | Preview image filename |
| `templates` | object | No | Currently ignored: each page type renders from `templates/pages/{type}.html` |
| `settings` | array | No | Configurable theme settings |
| `widget_areas` | array | No | Widget placement areas |

### Template Mapping

The `templates` object is read from `theme.json` but not used when pages render: each page type renders from `templates/pages/{type}.html`, the paths this example lists:

```json
{
    "templates": {
        "home": "pages/home.html",
        "page": "pages/page.html",
        "list": "pages/list.html",
        "404": "pages/404.html",
        "category": "pages/category.html",
        "tag": "pages/tag.html",
        "search": "pages/search.html"
    }
}
```

### Settings

Theme settings appear in **Admin > Themes > Settings** and allow users to customize the theme without editing code.

Supported setting types: `color`, `select`, `image`, `text`.

```json
{
    "settings": [
        {
            "key": "accent_color",
            "label": "Accent Color",
            "type": "color",
            "default": "#3b82f6"
        },
        {
            "key": "show_sidebar",
            "label": "Show Sidebar",
            "type": "select",
            "default": "yes",
            "options": ["yes", "no"]
        },
        {
            "key": "hero_image",
            "label": "Hero Image",
            "type": "image",
            "default": ""
        }
    ]
}
```

Access settings in templates via `.ThemeSettings`:

```html
{{if eq (index .ThemeSettings "show_sidebar") "yes"}}
    {{template "sidebar.html" .}}
{{end}}
```

### Widget Areas

Define areas where admins can place widgets:

```json
{
    "widget_areas": [
        {
            "id": "sidebar",
            "name": "Sidebar",
            "description": "Widgets displayed in the sidebar"
        },
        {
            "id": "footer-1",
            "name": "Footer Column 1",
            "description": "First footer widget area"
        }
    ]
}
```

Render widgets in templates:

```html
{{range (index .Widgets "sidebar")}}
    <div class="widget widget-{{.Type}}">
        {{if .Title}}<h3>{{.Title}}</h3>{{end}}
        {{.Content}}
    </div>
{{end}}
```

## Templates

### Template Types

Templates are organized into three categories:

**Layouts** (`templates/layouts/`) — Named by relative path (e.g., `layouts/base.html`). The base layout wraps all page content.

**Partials** (`templates/partials/`) — Named by filename only (e.g., `header.html`). Reusable components included with `{{template "header.html" .}}`.

**Pages** (`templates/pages/`) — Each page template defines a `{{define "content"}}` block that gets injected into the base layout. Internally parsed with a `content_` prefix (e.g., `content_home`).

### Base Layout

The base layout (`layouts/base.html`) provides the HTML shell. Required elements:

```html
<!DOCTYPE html>
<html lang="{{.LangCode}}">
<head>
    <!-- SEO meta tags -->
    <meta name="description" content="{{.MetaDescription}}">
    <link rel="canonical" href="{{.Canonical}}">

    <!-- Open Graph -->
    <meta property="og:type" content="{{.OGType}}">
    <meta property="og:title" content="{{.Title}}">

    <!-- Theme assets -->
    <link rel="stylesheet" href="/themes/mytheme/static/css/theme.css">

    <!-- Integration hooks (required) -->
    <!-- Optional support for administrator-managed scripts -->
    {{.EnableSnippets}}

    {{privacyHead .CSPNonce}}
    {{analyticsExtHead .CSPNonce}}
    {{embedHead .CSPNonce .PageOrigin}}
</head>
<body>
    <!-- Integration hooks (required): the informer bar sits at the top of the page -->
    {{informerBar .CSPNonce}}
    {{analyticsExtBody .CSPNonce}}

    {{template "header.html" .}}

    <main>
        {{template "content" .}}
    </main>

    {{template "sidebar.html" .}}
    {{template "footer.html" .}}

    <!-- Integration hooks (required) -->
    {{embedBody .CSPNonce .PageOrigin}}

    <script src="/themes/mytheme/static/js/theme.js"></script>
</body>
</html>
```

### Page Templates

Each page template must define a `"content"` block:

```html
{{define "content"}}
<article>
    <h1>{{.Page.Title}}</h1>
    <div>{{.Page.Body}}</div>
</article>
{{end}}
```

### Partials

Partials define a named block matching their filename:

```html
{{define "header.html"}}
<header>
    <a href="/">{{.SiteName}}</a>
    <nav>
        {{range .Navigation}}
            <a href="{{.URL}}">{{.Title}}</a>
        {{end}}
    </nav>
</header>
{{end}}
```

### Integration Hooks

Themes must include these function calls for oCMS features to work:

| Hook | Location | Purpose |
|------|----------|---------|
| `{{privacyHead .CSPNonce}}` | `<head>` | Privacy consent scripts |
| `{{analyticsExtHead .CSPNonce}}` | `<head>` | External analytics head scripts |
| `{{analyticsExtBody .CSPNonce}}` | After `<body>` | External analytics noscript fallbacks |
| `{{embedHead .CSPNonce .PageOrigin}}` | `<head>` | Embedded head content |
| `{{embedBody .CSPNonce .PageOrigin}}` | Before `</body>` | Embedded body content |
| `{{informerBar .CSPNonce}}` | After `<body>` | Informer bar widget |

### Header and Footer Scripts

To support [administrator-managed snippets](snippets-module.md), add
`{{.EnableSnippets}}` once in the top-level context of `templates/layouts/base.html`.
Keep explicit `</head>` and `</body>` tags. The call returns an empty string.
After the layout renders, oCMS inserts site code followed by detail-page code
immediately before each closing tag, after theme and module assets. Each
request receives fresh nonces. Snippet text is never parsed as a Go template.

Layouts that omit the call continue to work unchanged and receive no snippets.
Default, Developer and Starter already opt in. Keep using `{{.CSPNonce}}` for
scripts authored directly in the theme.

### Structured data and breadcrumbs

`.JSONLD` contains complete, HTML-safe JSON-LD for the existing script block:

```html
{{if .JSONLD}}
<script nonce="{{.CSPNonce}}" type="application/ld+json">{{.JSONLD}}</script>
{{end}}
```

It may be one schema object or an array of schema objects. Do not marshal it
again or assume every response is an Article. Existing themes using this block
receive the new schemas automatically.

Language homepages emit WebSite with the localized site name and description,
and the configured root site URL (without a language prefix). No SearchAction
is advertised. Published pages retain their Article markup and add
BreadcrumbList. Blog, category and tag archives emit BreadcrumbList alone.
The new schemas require `site_url` to be an HTTP(S) origin with no credentials,
query, fragment or subdirectory. They never use the request Host as a fallback.
Draft previews retain their existing Article markup only; search, form and
error pages do not receive new schemas.

`.Breadcrumbs` is a slice of `{Label, URL, Active}` navigation steps.
`.BreadcrumbLabel` is the localized accessible label for the navigation landmark.
Home and Blog labels follow the content language; the final label is the actual
content or taxonomy name. Posts use Home → Blog → Post; static pages and
category/tag archives use Home → Current page. Category parents are not added.
Pagination preserves the trail and the current item's canonical URL; a manual
page canonical override is also used for that item's structured destination.

To show the trail, copy the starter theme's `partials/breadcrumbs.html` and place
`{{template "breadcrumbs.html" .}}` inside your main content container. Render
the active label as text with `aria-current="page"`, link preceding items, and
hide separators from assistive technology. The shared handler data supplies
both visible navigation and structured markup. New structured data is omitted
when the site origin is invalid, while visible navigation remains available.

Validate representative posts and archives with Google's
[Rich Results Test](https://search.google.com/test/rich-results), and homepage
WebSite data with the [Schema Markup Validator](https://validator.schema.org/).
WebSite site-name markup does not promise a rich result or a ranking change.

### Template Data

Common data available in all templates:

| Field | Type | Description |
|-------|------|-------------|
| `.Title` | string | Page title |
| `.SiteName` | string | Site name |
| `.LangCode` | string | Current language code |
| `.LangPrefix` | string | URL prefix for current language |
| `.HomeURL` | string | Canonical home path (`/` for default, `/fr` for non-default); use this for logo and home links instead of appending `/` to `.LangPrefix` |
| `.MetaDescription` | string | Page meta description |
| `.Canonical` | string | Canonical URL |
| `.JSONLD` | template.JS | Serialized schema object or array; render in one nonce-bearing application/ld+json script |
| `.Breadcrumbs` | array of `FrontendBreadcrumb` | Shared visible/structured trail with `Label`, `URL`, `Active` |
| `.BreadcrumbLabel` | string | Localized accessible label for the breadcrumb navigation |
| `.FeedLinks` | array of `FeedLink` | Current-language site subscriptions, plus contextual category/tag subscriptions; each link has `Title`, `MIMEType` and absolute `URL` |
| `.Page` | object | Current page data |
| `.Pages` | array | List of pages (for list/archive views) |
| `.Categories` | array | Available categories |
| `.Tags` | array | Available tags |
| `.Navigation` | array | Header navigation items |
| `.FooterNav` | array | Footer navigation items |
| `.StatusPageURL` | string | Public status page URL from the **Status Page URL** site setting; empty when unset. Bundled themes link it as "Status" (`{{TTheme .LangCode "frontend.status_page"}}`) in the footer, with `target="_blank" rel="nofollow noopener noreferrer"` |
| `.ThemeSettings` | map | Theme setting values |
| `.Widgets` | map | Widgets by area |
| `.Pagination` | object | Pagination state |
| `.SearchQuery` | string | Current search term |
| `.Year` | int | Current year |

### Feed Discovery

Render the feed links in the base layout's `<head>`:

```html
{{range .FeedLinks}}
<link rel="alternate" type="{{.MIMEType}}" title="{{.Title}}" href="{{.URL}}">
{{end}}
```

Core themes, the starter and fallback layout already include this loop. The list
is empty when the configured site origin is missing or invalid. See
[RSS and Atom feeds](feeds.md) for endpoints, visibility and HTTP behavior.

### Checkbox Fields in Forms

A checkbox field's checked options reach `pages/form.html` in `.Values` joined with
`, `. Use `checkedOption` to mark a box checked when a form is shown again after a
validation error; it matches whole options, so `Post` is not checked by `Postcard`:

```html
<input type="checkbox" name="{{$fieldName}}" value="{{$opt}}"
       {{if checkedOption (index $.Values $fieldName) $opt}}checked{{end}}>
```

`contains` matches substrings of the joined value and checks such boxes wrongly.
When loading a custom HTML theme, oCMS logs the theme and template location if
it finds a `contains` condition that emits a `checked` attribute in the form or a
partial it calls. Replace that condition with `checkedOption` as shown above.

## Translations

Theme translations override global translations for specific keys. The `TTheme` template function checks the active theme's translations first, then falls back to the global i18n catalog.

### File Format

Place translations in `locales/{lang}/messages.json`:

```json
{
    "$schema": "../../../../../.schema/i18n-schema.json",
    "language": "en",
    "messages": [
        {
            "id": "frontend.read_more",
            "message": "Read more",
            "translation": "Read the full article"
        }
    ]
}
```

Each message has:
- `id` — Translation key (must match keys used in templates)
- `message` — Original English text (reference)
- `translation` — The theme's custom translation

### Using Translations in Templates

Use `TTheme` for theme-aware translations:

```html
<!-- Theme translation with global fallback -->
<a href="{{.Page.Slug}}">{{TTheme .LangCode "frontend.read_more"}}</a>

<!-- Regular global translation (no theme override) -->
<span>{{T .LangCode "nav.dashboard"}}</span>
```

### Supported Languages

oCMS supports `en` (English) and `ru` (Russian). Theme translations for both languages must contain the same set of keys.

### Common Override Keys

Themes typically override these frontend-facing keys:

| Key | Default Text | Purpose |
|-----|-------------|---------|
| `frontend.read_more` | Read more | Post card link |
| `frontend.all_posts` | All Posts | Archive page title |
| `frontend.recent_posts` | Recent Posts | Homepage section |
| `frontend.view_all_posts` | View All Posts | Homepage link |
| `frontend.page_not_found` | Page Not Found | 404 title |
| `frontend.go_home` | Go Home | 404 link |
| `frontend.related_posts` | Related Posts | Post page section |
| `search.title` | Search | Search page title |
| `search.placeholder` | Search... | Search input hint |
| `sidebar.categories` | Categories | Sidebar heading |
| `sidebar.tags` | Tags | Sidebar heading |

## Static Assets

Static files (CSS, JS, images) live in `static/` and are served at `/themes/{name}/static/`.

```html
<!-- CSS -->
<link rel="stylesheet" href="/themes/mytheme/static/css/theme.css">

<!-- JS -->
<script src="/themes/mytheme/static/js/theme.js"></script>

<!-- Images -->
<img src="/themes/mytheme/static/img/logo.svg">
```

### Cache Busting

Theme assets are served with `Cache-Control: public, max-age=2592000` — 30 days —
and no ETag (`serveThemeStaticFile` in `cmd/ocms/main.go`). Nothing revalidates
inside that window, and oCMS does not fingerprint asset filenames. **An edited
CSS or JS file therefore never reaches a returning visitor** until the cache
expires, even though the deploy succeeded and the server is serving the new file.

Version the URLs from `theme.json` and bump `version` whenever an asset changes:

```html
{{- $v := "" -}}
{{- with .Site.Theme }}{{ $v = printf "?v=%s" .Version }}{{ end -}}
...
<link rel="stylesheet" href="/themes/mytheme/static/css/theme.css{{$v}}">
<script defer src="/themes/mytheme/static/js/theme.js{{$v}}"></script>
```

The shipped HTML themes include this version suffix on their theme stylesheet
URLs. The templ and fallback layouts use the existing startup cache-busting
helper for `/static/dist/main.css`, so its `?v=` token changes on process restart.
Keep these suffixes when customizing a layout; bump the HTML theme's version
and restart the instance whenever its stylesheet changes.

Two traps:

- **`theme.json` is read once, at startup** (`LoadThemes`), so a bumped version
  changes nothing until the process restarts. Locally, restart the dev server —
  editing the file while it runs leaves the old version in every URL. A deploy
  that restarts the instance picks it up by itself.
- Forgetting the bump fails silently and asymmetrically: a first-time visitor
  sees the new CSS, so the change looks deployed, while everyone who has
  visited before keeps the old copy for up to 30 days.

The bundled themes (`default`, `developer`, `starter`) add the token to their
stylesheet URL only. Their `theme.js` and other assets are linked bare, so the
same 30 days apply to them — add the token to every asset of any theme you
iterate on.

### CSS Best Practices

- Use a unique class prefix (e.g., `mt-` for "my theme") to avoid collisions
- Define CSS custom properties in `:root` for easy customization
- Include responsive breakpoints for mobile support
- Use the BEM naming convention within your prefix

### JavaScript Best Practices

- Wrap all code in an IIFE to avoid global namespace pollution
- Use `DOMContentLoaded` for initialization
- Keep dependencies minimal — Alpine.js and htmx are already loaded by oCMS

The bundled `/static/dist/js/alpine.min.js` uses the Alpine CSP build in every
environment.
If your layout pins this asset's integrity hash, copy the updated script tag
from the starter theme. Register components with `Alpine.data()`
on `alpine:init` from a theme script and call their methods from Alpine
attributes. Move inline function bodies, arrow functions, and browser-global
access into those methods. See the [Alpine CSP build documentation](https://alpinejs.dev/advanced/csp)
for the supported expression syntax.

## Overriding Core Themes

To customize a core theme (`default` or `developer`), create a theme with the same name:

```
custom/themes/default/    # Overrides the embedded 'default' theme
```

The custom version completely replaces the core version. Copy the core theme's templates from `internal/themes/default/` as a starting point.

## Testing

Theme tests verify the theme's structure, configuration, and template parsing.

Run starter theme tests:

```bash
OCMS_SESSION_SECRET=test-secret-key-32-bytes-long!!! go test -v ./custom/themes/starter/...
```

Key areas to test:
- `theme.json` is valid and parseable
- All required template files exist
- Page templates define `{{define "content"}}` blocks
- Partials define named blocks matching their filenames
- Base layout includes required HTML structure and integration hooks
- Static assets exist and are non-empty
- Locale files are valid JSON with consistent keys across languages
- Theme loads successfully via the theme manager
- Templates parse without errors
- Translations are loaded and retrievable

## Reference Implementation

See the starter theme at `custom/themes/starter/` for a complete working example with:

- Full template coverage (home, page, list, 404, category, tag, search, form)
- Card-based grid layout with magazine-style typography
- Theme settings (accent color, sidebar toggle, hero style, favicon)
- Widget areas (sidebar, footer columns)
- Multi-language support (English, Russian)
- Responsive design with mobile navigation
- CSS custom properties for easy customization
- Comprehensive test suite

Activate it with: `OCMS_ACTIVE_THEME=starter`
