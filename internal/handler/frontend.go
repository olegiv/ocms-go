// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

// Package handler provides HTTP handlers for the application.
package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/a-h/templ"
	"github.com/go-chi/chi/v5"

	"github.com/olegiv/ocms-go/internal/cache"
	"github.com/olegiv/ocms-go/internal/contentpath"
	"github.com/olegiv/ocms-go/internal/i18n"
	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/preview"
	"github.com/olegiv/ocms-go/internal/security"
	"github.com/olegiv/ocms-go/internal/seo"
	mdneg "github.com/olegiv/ocms-go/internal/seo/markdown"
	"github.com/olegiv/ocms-go/internal/service"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/internal/theme"
	"github.com/olegiv/ocms-go/internal/util"
	"github.com/olegiv/ocms-go/internal/video"
	"github.com/olegiv/ocms-go/modules/snippets"
)

// PageView represents a page with computed fields for template rendering.
// SECURITY: Body is rendered as trusted HTML from admin-authored CMS content.
// Deployments can enable OCMS_SANITIZE_PAGE_HTML to sanitize page HTML on save
// and before rendering for additional defense in depth.
type PageView struct {
	ID                    int64
	Title                 string
	Slug                  string
	Body                  template.HTML
	Excerpt               string
	URL                   string
	Status                string
	Type                  string // "page", "post", etc.
	PublishedAt           *time.Time
	PublishedAtFormatted  string
	CreatedAt             time.Time
	UpdatedAt             time.Time
	FeaturedImage         string
	FeaturedImageSmall    string // Small variant for grid views (~400px)
	FeaturedImageMedium   string // Medium variant for mobile grid views
	FeaturedImageLarge    string // Large variant for single page views
	FeaturedImageOG       string // OG variant optimized for social sharing (1200x630)
	FeaturedImageOGWidth  int
	FeaturedImageOGHeight int
	FeaturedImageID       int64         // Media ID for translation lookup
	FeaturedImageAlt      string        // Alt text (default language)
	HideFeaturedImage     bool          // Show image below title instead of hero banner
	VideoURL              string        // Original video URL
	VideoTitle            string        // Optional video title/caption
	VideoEmbedHTML        template.HTML // Server-generated safe iframe embed
	ReadingTime           int           // Estimated reading time in minutes
	Highlight             string        // Search result highlight
	Author                *AuthorView
	Category              *CategoryView
	Categories            []CategoryView
	Tags                  []TagView
	// Language context for partials
	LangCode   string
	LangPrefix string
	// SEO fields
	MetaTitle       string
	MetaDescription string
	MetaKeywords    string
	OGImage         string
	OGImageWidth    int
	OGImageHeight   int
	OGImageType     string
	NoIndex         bool
	NoFollow        bool
	CanonicalURL    string
}

// AuthorView represents an author for template rendering.
type AuthorView struct {
	ID          int64
	Name        string
	Email       string
	Avatar      string
	Bio         string
	WebsiteURL  string
	LinkedInURL string
	GitHubURL   string
	TelegramURL string
}

// CategoryView represents a category for template rendering.
type CategoryView struct {
	ID          int64
	Name        string
	Slug        string
	Description string
	URL         string
	PageCount   int64
}

// TagView represents a tag for template rendering.
type TagView struct {
	ID          int64
	Name        string
	Slug        string
	Description string
	URL         string
	PageCount   int64
}

// Pagination holds pagination data for templates.
type Pagination struct {
	CurrentPage int
	TotalPages  int
	TotalItems  int64
	PerPage     int
	HasPrev     bool
	HasNext     bool
	HasFirst    bool
	HasLast     bool
	PrevURL     string
	NextURL     string
	FirstURL    string
	LastURL     string
	Pages       []PaginationPage
}

// PaginationPage represents a single page link in pagination.
type PaginationPage struct {
	Number     int
	URL        string
	IsCurrent  bool
	IsEllipsis bool
}

// SiteData holds site-wide data for templates.
type SiteData struct {
	SiteName       string
	Description    string
	URL            string
	DefaultOGImage string
	StatusPageURL  string
	Theme          *theme.Config
	Settings       map[string]string
	CurrentYear    int
}

// BaseTemplateData contains common fields expected by all frontend templates.
type BaseTemplateData struct {
	// Shared only among the copies made for this render.
	snippetOptIn *bool

	// SEO Meta
	Title                string
	MetaDescription      string
	MetaKeywords         string
	Canonical            string
	FeaturedImage        string
	Robots               string               // Robots directive (index,follow / noindex,nofollow)
	OGImage              string               // Open Graph image (absolute URL)
	OGImageWidth         int                  // Open Graph image width
	OGImageHeight        int                  // Open Graph image height
	OGImageType          string               // Open Graph image MIME type (e.g. image/jpeg)
	OGType               string               // Open Graph type (website, article)
	OGURL                string               // Open Graph canonical URL
	ArticlePublishedTime string               // article:published_time (ISO 8601)
	ArticleModifiedTime  string               // article:modified_time (ISO 8601)
	ArticleAuthor        string               // article:author
	ArticleSection       string               // article:section (primary category)
	ArticleTags          []string             // article:tag
	JSONLD               template.JS          // JSON-LD structured data
	FeedLinks            []FeedLink           // Site and contextual taxonomy subscriptions.
	Breadcrumbs          []FrontendBreadcrumb // Visible trail, also used for JSON-LD.
	BreadcrumbLabel      string               // Localized navigation landmark label.

	// Site info
	SiteName    string
	SiteURL     string
	SiteLogo    string
	SiteTagline string
	RequestURI  string
	CurrentPath string
	Year        int

	// Layout options
	BodyClass   string
	ShowSidebar bool

	// Page - set when rendering a single page (for Open Graph article type)
	Page *PageView

	// Site data
	Site SiteData

	// Theme settings - key-value pairs from theme configuration
	ThemeSettings map[string]string
	CustomCSS     string

	// Menus - MainMenu/FooterMenu for code, Navigation/FooterNav for templates
	MainMenu       []MenuItem
	FooterMenu     []MenuItem
	Navigation     []MenuItem
	FooterNav      []MenuItem
	DemoBackOffice *MenuItem

	// Footer
	FooterText    string
	CopyrightText string
	StatusPageURL string // Public status page link; empty hides it
	FooterWidgets []FooterWidget
	SocialLinks   []SocialLink

	// Search
	ShowSearch  bool
	SearchQuery string

	// Widgets - map of widget area ID to widgets
	Widgets map[string][]service.WidgetView

	// Language support
	CurrentLanguage    *LanguageView     // Current language for the request
	Languages          []LanguageView    // All active languages
	Translations       []TranslationLink // Available translations for current page
	HrefLangs          []HrefLangLink    // hreflang links for SEO
	LangCode           string            // Current language code (shortcut)
	LangDirection      string            // Current language direction (ltr/rtl)
	LangPrefix         string            // URL prefix for current language (e.g., "/ru" or "" for default)
	HomeURL            string            // Canonical home path ("/" for default, "/ru" for non-default)
	ShowLanguagePicker bool              // Whether to show language picker
	CSPNonce           string            // CSP nonce for inline scripts
	PageOrigin         string            // Normalized scheme://host the page is served from — used by template funcs like embedBody that need to bind render-time tokens to the page origin

	// Module-rendered HTML for templ-based layouts (aggregated from all active modules).
	// HTML themes use template funcs directly; templ layouts use these fields.
	ModuleHeadHTML    template.HTML // Before </head>: privacy consent, analytics, embeds
	ModuleBodyTopHTML template.HTML // After <body>: informer bar, analytics noscript
	ModuleBodyEndHTML template.HTML // Before </body>: embed widgets (chat, etc.)
}

// FooterWidget represents a widget in the footer area.
type FooterWidget struct {
	Title   string
	Content template.HTML
}

// SocialLink represents a social media link.
type SocialLink struct {
	Name string
	URL  string
	Icon template.HTML
}

// LanguageView represents a language for template rendering.
type LanguageView struct {
	ID         int64
	Code       string
	Name       string
	NativeName string
	Direction  string
	IsDefault  bool
	IsCurrent  bool
}

// TranslationLink represents a translation for the language switcher.
type TranslationLink struct {
	Language  LanguageView
	URL       string // Full URL to the translated page
	PageTitle string // Title of the translated page
	HasPage   bool   // Whether a translation exists for this language
}

// HrefLangLink represents an hreflang link for SEO.
type HrefLangLink struct {
	Lang string // Language code (e.g., "en", "ru", "x-default")
	Href string // Full URL
}

// MenuItem represents a menu item for templates.
type MenuItem struct {
	Title    string
	URL      string
	Target   string
	Children []MenuItem
	IsActive bool
}

// RecentPost holds minimal data for sidebar recent posts widget.
type RecentPost struct {
	URL   string
	Title string
	Date  string
}

// HomeData holds data for the homepage template.
type HomeData struct {
	BaseTemplateData
	Page             *PageView
	FeaturedPages    []PageView
	RecentPages      []PageView
	Categories       []CategoryView
	Tags             []TagView
	RecentPosts      []RecentPost // For sidebar widget
	HeroEnabled      bool
	HeroTitle        string
	HeroSubtitle     string
	HeroCTA          string
	HeroCTAURL       string
	DemoLinks        []MenuItem
	HeroImage        string
	ShowAllPostsLink bool
}

// PageData holds data for single page templates.
type PageData struct {
	BaseTemplateData
	Page          *PageView
	RelatedPages  []PageView
	ShowAuthorBox bool
	// Sidebar data for themes that show sidebar on single pages
	Categories  []CategoryView
	Tags        []TagView
	RecentPages []PageView
}

// ListData holds data for list templates (blog, archives).
type ListData struct {
	BaseTemplateData
	Pages       []PageView
	Pagination  Pagination
	Description string // Optional description for list pages (blog, archives, etc.)
	// Sidebar data for themes that show sidebar on list pages
	Categories  []CategoryView
	Tags        []TagView
	RecentPages []PageView
}

// SubcategoryView represents a subcategory with page count for template rendering.
type SubcategoryView struct {
	ID          int64
	Name        string
	Slug        string
	Description string
	URL         string
	Count       int64
}

// CategoryPageData holds data for category archive templates.
type CategoryPageData struct {
	BaseTemplateData
	Category      CategoryView
	Pages         []PageView
	Pagination    Pagination
	PageCount     int
	Subcategories []SubcategoryView
	// Sidebar data for themes that show sidebar on category pages
	Categories  []CategoryView
	Tags        []TagView
	RecentPages []PageView
}

// TagPageData holds data for tag archive templates.
type TagPageData struct {
	BaseTemplateData
	Tag         TagView
	Pages       []PageView
	Pagination  Pagination
	PageCount   int
	RelatedTags []TagView
	// Sidebar data for themes that show sidebar on tag pages
	Categories  []CategoryView
	Tags        []TagView
	RecentPages []PageView
}

// SearchData holds data for search results templates.
type SearchData struct {
	BaseTemplateData
	Query           string
	Pages           []PageView
	Pagination      Pagination
	ResultCount     int
	PopularSearches []string
	// Sidebar data for themes that show sidebar on search page
	Categories  []CategoryView
	Tags        []TagView
	RecentPages []PageView
}

// NotFoundData holds data for 404 templates.
type NotFoundData struct {
	BaseTemplateData
	SuggestedPages []PageView
}

// FrontendHandler handles public frontend routes.
// ModuleTemplateFuncsProvider returns template functions from active modules.
// Calling this per-request ensures toggled modules are reflected immediately.
type ModuleTemplateFuncsProvider interface {
	AllTemplateFuncs() template.FuncMap
}

type FrontendHandler struct {
	db                  *sql.DB
	queries             *store.Queries
	themeManager        *theme.Manager
	menuService         *service.MenuService
	widgetService       *service.WidgetService
	searchService       *service.SearchService
	cacheManager        *cache.Manager
	eventService        *service.EventService
	logger              *slog.Logger
	sanitizePages       bool
	videoRegistry       *video.Registry
	moduleFuncsProvider ModuleTemplateFuncsProvider
	snippetsActive      func() bool
	nonPage404Namespace func(string) bool
	agentShareAllowed   preview.AgentSharePolicy

	// openAPISpecProvider returns the served OpenAPI 3.1 document as bytes
	// (identical to what /api/v2/openapi.json emits). When set, the SHA-256
	// of those bytes is advertised in /.well-known/agent-skills/index.json
	// so agents enforcing the v0.2.0 integrity contract can verify the
	// skill reference. Computed lazily on first request and cached for the
	// process lifetime — the spec is deterministic from compiled-in Go types.
	openAPISpecProvider func() ([]byte, error)
	openAPISHA256Mu     sync.Mutex
	openAPISHA256Val    string

	// mcpEndpointProvider reports the live MCP endpoint for the server card,
	// or nil while the MCP module is inactive. Consulted per request because
	// the module can be toggled at runtime from Admin > Modules.
	mcpEndpointProvider func(context.Context) *seo.MCPEndpoint
}

// NewFrontendHandler creates a new FrontendHandler.
// If menuService is nil, a new one will be created. Pass a shared menuService for cache consistency.
func NewFrontendHandler(db *sql.DB, themeManager *theme.Manager, cacheManager *cache.Manager, logger *slog.Logger, menuService *service.MenuService, eventService *service.EventService) *FrontendHandler {
	if menuService == nil {
		// Create MenuService using cacheManager's MenuCache for stats tracking
		var menuCache *cache.MenuCache
		if cacheManager != nil {
			menuCache = cacheManager.Menus
		}
		menuService = service.NewMenuService(db, menuCache)
	}
	return &FrontendHandler{
		db:            db,
		queries:       store.New(db),
		themeManager:  themeManager,
		menuService:   menuService,
		widgetService: service.NewWidgetService(db),
		searchService: service.NewSearchService(db),
		cacheManager:  cacheManager,
		eventService:  eventService,
		logger:        logger,
		videoRegistry: video.NewRegistry(),
	}
}

// SetSanitizePageHTML configures optional frontend sanitization of page HTML.
func (h *FrontendHandler) SetSanitizePageHTML(enabled bool) {
	h.sanitizePages = enabled
}

// SetModuleTemplateFuncsProvider sets the provider used to fetch module template functions
// per-request. This ensures toggled modules take effect immediately without server restart.
func (h *FrontendHandler) SetModuleTemplateFuncsProvider(p ModuleTemplateFuncsProvider) {
	h.moduleFuncsProvider = p
}

// SetOpenAPISpecProvider wires in the v2 OpenAPI JSON bytes source used to
// compute the SHA-256 advertised in /.well-known/agent-skills/index.json.
// Called from main.go once the v2 docs server is ready.
func (h *FrontendHandler) SetOpenAPISpecProvider(fn func() ([]byte, error)) {
	h.openAPISpecProvider = fn
}

// SetMCPEndpointProvider wires the source of the live MCP endpoint advertised
// in /.well-known/mcp/server-card.json. The provider must return nil while no
// MCP transport is reachable, so the card keeps declaring "transport": null.
func (h *FrontendHandler) SetMCPEndpointProvider(fn func(context.Context) *seo.MCPEndpoint) {
	h.mcpEndpointProvider = fn
}

// openAPISHA256 returns the cached SHA-256 of the OpenAPI JSON document, or
// an empty string when no provider is wired / computation fails. Successful
// digests are cached for the process lifetime; failures are NOT cached so a
// transient marshal error doesn't permanently pin an empty hash.
func (h *FrontendHandler) openAPISHA256() string {
	h.openAPISHA256Mu.Lock()
	defer h.openAPISHA256Mu.Unlock()
	if h.openAPISHA256Val != "" {
		return h.openAPISHA256Val
	}
	if h.openAPISpecProvider == nil {
		return ""
	}
	raw, err := h.openAPISpecProvider()
	if err != nil {
		if h.logger != nil {
			h.logger.Error("compute OpenAPI SHA-256", "error", err)
		}
		return ""
	}
	h.openAPISHA256Val = seo.ComputeSHA256Hex(raw)
	return h.openAPISHA256Val
}

// callModuleHTMLFuncs calls named template functions and concatenates their HTML output.
// origin is the normalized scheme://host of the incoming request; it is passed to
// template funcs as a second positional argument so modules that need it (e.g. the
// embed module, which mints render-time proxy tokens bound to the page origin) can
// consume it. Funcs that only care about the nonce ignore the extra argument.
func (h *FrontendHandler) callModuleHTMLFuncs(funcs template.FuncMap, nonce, origin string, names ...string) template.HTML {
	var sb strings.Builder
	for _, name := range names {
		fn, ok := funcs[name]
		if !ok {
			continue
		}
		if f, ok := fn.(func(...any) template.HTML); ok {
			if result := f(nonce, origin); result != "" {
				sb.WriteString(string(result))
			}
		}
	}
	return template.HTML(sb.String())
}

// requestPageOrigin returns a normalized scheme://host for the page being
// served. Origin/Referer headers are intentionally ignored: for top-level
// navigation GETs a browser usually omits Origin entirely and Referer
// points at the *previous* page (often external), so trusting either
// would bind the render-time proxy token to the wrong origin and make
// the widget's subsequent fetches fail downstream validation.
//
// Host resolution prefers X-Forwarded-Host (leftmost value) when the
// immediate peer is a configured trusted proxy — this handles deployments
// where a reverse proxy rewrites the inbound Host to an internal upstream
// name. Untrusted clients can still send X-Forwarded-Host, but it is
// ignored to prevent spoofing the bound origin.
func requestPageOrigin(r *http.Request) string {
	if r == nil {
		return ""
	}
	host := resolveRequestHost(r)
	if host == "" {
		return ""
	}
	scheme := resolveRequestScheme(r)
	return strings.ToLower(scheme + "://" + canonicalHost(host, scheme))
}

// resolveRequestHost returns the public host the page is served from,
// honouring X-Forwarded-Host only when the request comes from a configured
// trusted proxy. Falls back to r.Host. Untrusted clients can set this
// header but it is ignored to prevent spoofing the bound origin.
func resolveRequestHost(r *http.Request) string {
	if middleware.WasFromTrustedProxy(r) {
		if fwd := firstForwardedValue(r.Header.Get("X-Forwarded-Host")); fwd != "" {
			return fwd
		}
	}
	return r.Host
}

// resolveRequestScheme returns "http" or "https" for the request, preferring
// the TLS state on the connection, then X-Forwarded-Proto (leftmost value).
// X-Forwarded-Proto is honoured only when the immediate peer is a trusted
// proxy, matching the X-Forwarded-Host gate so untrusted clients cannot
// spoof the bound scheme.
func resolveRequestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if middleware.WasFromTrustedProxy(r) {
		if proto := firstForwardedValue(r.Header.Get("X-Forwarded-Proto")); proto != "" {
			return strings.ToLower(proto)
		}
	}
	return "http"
}

// firstForwardedValue returns the leftmost value of a possibly comma-separated
// forwarded header (e.g., X-Forwarded-Host, X-Forwarded-Proto), trimmed.
// Returns "" if the input is empty or only whitespace.
func firstForwardedValue(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	if comma := strings.Index(v, ","); comma >= 0 {
		v = strings.TrimSpace(v[:comma])
	}
	return v
}

// canonicalHost strips a default port from host when it matches the scheme's
// default (80 for http, 443 for https). Browsers omit default ports when
// serializing the Origin header (RFC 6454 §6.2), so a render-time token
// bound to "example.com:443" would not match the "example.com" the widget's
// subsequent fetches send. Uses net.SplitHostPort so IPv6 literals like
// "[::1]:80" round-trip correctly — SplitHostPort returns the bare IPv6
// address without brackets, so we re-bracket it on the way out.
func canonicalHost(host, scheme string) string {
	h, p, err := net.SplitHostPort(host)
	if err != nil {
		// No port present (or malformed) — return verbatim.
		return host
	}
	if (scheme == "http" && p == "80") || (scheme == "https" && p == "443") {
		if strings.Contains(h, ":") {
			return "[" + h + "]"
		}
		return h
	}
	return host
}

// trustedPageBody returns page HTML for rendering, optionally sanitizing to
// strip scripts and dangerous attributes.
func (h *FrontendHandler) trustedPageBody(raw string) template.HTML {
	if !h.sanitizePages {
		return template.HTML(raw)
	}
	return template.HTML(security.SanitizePageHTML(raw))
}

// markdownLabels returns user-visible strings for markdown rendering, using
// the language resolved from the request (falls back to default translator).
func (h *FrontendHandler) markdownLabels(r *http.Request) mdneg.Labels {
	lang := ""
	if info := middleware.GetLanguage(r); info != nil {
		lang = info.Code
	}
	return mdneg.Labels{
		RecentPosts: i18n.T(lang, "frontend.recent_posts"),
		PublishedOn: i18n.T(lang, "frontend.published_on"),
		Source:      i18n.T(lang, "frontend.source"),
	}
}

// Home handles the homepage.
func (h *FrontendHandler) Home(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Get current language for filtering
	var languageCode string
	if langInfo := middleware.GetLanguage(r); langInfo != nil {
		languageCode = langInfo.Code
	} else {
		h.renderNotFound(w, r)
		return
	}

	// Get base template data
	base := h.getBaseTemplateData(r, "", "")
	base.MetaDescription = base.Site.Description
	base.Canonical = strings.TrimRight(h.getSiteURL(ctx, r), "/") + base.HomeURL
	base.OGURL = base.Canonical
	base.BodyClass = "home"
	base.JSONLD = seo.BuildWebSiteSchema(&seo.SiteConfig{
		SiteName: base.SiteName, SiteURL: base.SiteURL, SiteDescription: base.Site.Description,
	})

	// Get recent published posts (not pages) filtered by language
	var recentPages []store.Page
	var err error
	if languageCode != "" {
		recentPages, err = h.queries.ListPublishedPostsByLanguage(ctx, store.ListPublishedPostsByLanguageParams{
			LanguageCode: languageCode,
			Limit:        10,
			Offset:       0,
		})
	} else {
		recentPages, err = h.queries.ListPublishedPosts(ctx, store.ListPublishedPostsParams{
			Limit:  10,
			Offset: 0,
		})
	}
	if err != nil {
		h.logger.Error("failed to get recent pages", "error", err)
		h.renderInternalError(w)
		return
	}

	// Convert to PageViews
	recentPageViews := make([]PageView, 0, len(recentPages))
	for _, p := range recentPages {
		pv := h.pageToView(ctx, p, languageCode, base.LangPrefix)
		recentPageViews = append(recentPageViews, pv)
	}

	// Content negotiation: serve Markdown when the client prefers it.
	// See docs/agent-ready.md and internal/seo/markdown.
	//
	// Markdown emits absolute URLs to agents, so require configured site_url
	// — never fall back to r.Host, which is attacker-controlled and would
	// let a crafted Host header redirect LLM callers to a phishing domain.
	// When unset, fall through to the HTML path.
	if mdneg.WantsMarkdown(r) {
		if siteURL := strings.TrimRight(h.getConfiguredSiteURL(ctx), "/"); siteURL != "" {
			mdRecent := make([]mdneg.RecentPost, 0, len(recentPageViews))
			for _, pv := range recentPageViews {
				mdRecent = append(mdRecent, mdneg.RecentPost{
					Title:       pv.Title,
					URL:         siteURL + pv.URL,
					PublishedAt: pv.PublishedAt,
					Excerpt:     pv.Excerpt,
				})
			}
			body := mdneg.HomeToMarkdown(base.SiteName, base.Site.Description, siteURL+base.HomeURL, mdRecent, h.markdownLabels(r))
			mdneg.WriteMarkdown(w, body)
			return
		}
	}

	// Get categories and tags filtered by language
	var categoryViews []CategoryView
	var tagViews []TagView

	if languageCode != "" {
		taxonomyPrefixes := map[string]string{languageCode: base.LangPrefix}
		// Get categories with usage counts filtered by language
		categoriesWithCount, err := h.queries.GetCategoryUsageCountsByLanguage(ctx, languageCode)
		if err != nil {
			h.logger.Error("failed to get categories", "error", err)
		}
		categoryViews = make([]CategoryView, 0, len(categoriesWithCount))
		for _, c := range categoriesWithCount {
			entityURL, ok := canonicalTaxonomyEntityURL(taxonomyPrefixes, c.LanguageCode, redirectCategory, c.Slug)
			if !ok {
				continue
			}
			categoryViews = append(categoryViews, CategoryView{
				ID:          c.ID,
				Name:        c.Name,
				Slug:        c.Slug,
				Description: c.Description.String,
				URL:         entityURL,
				PageCount:   c.UsageCount,
			})
		}

		// Get tags with usage counts filtered by language
		tagsWithCount, err := h.queries.GetTagUsageCountsByLanguage(ctx, store.GetTagUsageCountsByLanguageParams{
			LanguageCode:   languageCode,
			LanguageCode_2: languageCode,
			Limit:          20,
			Offset:         0,
		})
		if err != nil {
			h.logger.Error("failed to get tags", "error", err)
		}
		tagViews = make([]TagView, 0, len(tagsWithCount))
		for _, t := range tagsWithCount {
			entityURL, ok := canonicalTaxonomyEntityURL(taxonomyPrefixes, t.LanguageCode, redirectTag, t.Slug)
			if !ok {
				continue
			}
			tagViews = append(tagViews, TagView{
				ID:        t.ID,
				Name:      t.Name,
				Slug:      t.Slug,
				URL:       entityURL,
				PageCount: t.UsageCount,
			})
		}
	} else {
		// Fallback to all languages
		categoriesWithCount, err := h.queries.GetCategoryUsageCounts(ctx)
		if err != nil {
			h.logger.Error("failed to get categories", "error", err)
		}
		categoryViews = make([]CategoryView, 0, len(categoriesWithCount))
		for _, c := range categoriesWithCount {
			categoryViews = append(categoryViews, CategoryView{
				ID:          c.ID,
				Name:        c.Name,
				Slug:        c.Slug,
				Description: c.Description.String,
				URL:         redirectCategory + c.Slug,
				PageCount:   c.UsageCount,
			})
		}

		tagsWithCount, err := h.queries.GetTagUsageCounts(ctx, store.GetTagUsageCountsParams{
			Limit:  20,
			Offset: 0,
		})
		if err != nil {
			h.logger.Error("failed to get tags", "error", err)
		}
		tagViews = make([]TagView, 0, len(tagsWithCount))
		for _, t := range tagsWithCount {
			tagViews = append(tagViews, TagView{
				ID:        t.ID,
				Name:      t.Name,
				Slug:      t.Slug,
				URL:       redirectTag + t.Slug,
				PageCount: t.UsageCount,
			})
		}
	}

	// Build RecentPosts for sidebar (first 5 posts)
	recentPosts := make([]RecentPost, 0, 5)
	for i, pv := range recentPageViews {
		if i >= 5 {
			break
		}
		date := ""
		if pv.PublishedAt != nil {
			date = pv.PublishedAt.Format("Jan 2, 2006")
		}
		recentPosts = append(recentPosts, RecentPost{
			URL:   pv.URL,
			Title: pv.Title,
			Date:  date,
		})
	}

	// Set language cookie if detected from URL
	if langInfo := middleware.GetLanguage(r); langInfo != nil {
		middleware.SetLanguageCookie(w, langInfo.Code)
	}

	// Build homepage translations for language switcher
	if base.ShowLanguagePicker {
		base.Translations, base.HrefLangs = h.getHomepageTranslations(base.LangCode, base.SiteURL, base.Languages)
	}

	// Enable sidebar for homepage
	base.ShowSidebar = true

	data := HomeData{
		BaseTemplateData: base,
		RecentPages:      recentPageViews,
		Categories:       categoryViews,
		Tags:             tagViews,
		RecentPosts:      recentPosts,
		HeroEnabled:      true,
		HeroTitle:        base.SiteName,
		HeroSubtitle:     base.Site.Description,
		ShowAllPostsLink: len(recentPageViews) > 6,
	}

	if base.DemoBackOffice != nil {
		data.HeroSubtitle = i18n.T(languageCode, "demo.home.intro")
		data.HeroCTA = base.DemoBackOffice.Title
		data.HeroCTAURL = base.DemoBackOffice.URL
		data.DemoLinks = []MenuItem{{Title: i18n.T(languageCode, "demo.home.github"), URL: "https://github.com/olegiv/ocms-go"}}
		article, err := h.queries.GetPublishedPageBySlug(ctx, store.DemoArticleSlug)
		if err == nil {
			if prefix, ok := h.canonicalPageLanguagePrefix(ctx, article); ok {
				data.DemoLinks = append(data.DemoLinks, MenuItem{
					Title: i18n.T(languageCode, "demo.home.read_article", article.Title),
					URL:   languagePrefixedURL(prefix, "/"+article.Slug),
				})
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			h.logger.Warn("cannot load demo walkthrough article", "error", err)
		}
	}

	h.render(w, r, "home", data)
}

// Page handles single page display.
// publishedPageForRoute reads the published page this URL owns, through the
// page cache when one is configured.
//
// Both paths are scoped to the same language: slugs are unique site-wide
// rather than per language, so an unscoped read would hand a request routed to
// one language a page belonging to another.
func (h *FrontendHandler) publishedPageForRoute(
	ctx context.Context, cacheCtx cache.Context, slug, languageCode string,
) (store.Page, error) {
	if h.cacheManager != nil {
		cached, err := h.cacheManager.GetPublishedPageBySlug(ctx, cacheCtx, slug)
		if err != nil {
			return store.Page{}, err
		}
		if cached == nil {
			return store.Page{}, sql.ErrNoRows
		}
		return *cached, nil
	}
	return contentpath.PublishedPage(ctx, h.queries, slug, languageCode)
}

func (h *FrontendHandler) Page(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	slug := chi.URLParam(r, "slug")
	explicitLangCode, validExplicitLanguage := explicitPageLanguage(r)
	if !validExplicitLanguage {
		h.renderNotFound(w, r)
		return
	}

	// Resolve the language owned by this URL before looking up the page. An
	// explicit prefix was already verified by Language middleware; an
	// unprefixed URL belongs only to the active configured default language.
	// This prevents globally unique slugs from exposing non-default, inactive,
	// orphaned, or legacy-unsafe language content at the root namespace.
	routeLanguageCode := explicitLangCode
	if routeLanguageCode == "" {
		defaultLang, err := h.queries.GetDefaultLanguage(ctx)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (!defaultLang.IsActive ||
			!util.IsValidLangCode(defaultLang.Code) || util.IsReservedLanguageCode(defaultLang.Code))) {
			h.renderNotFound(w, r)
			return
		}
		if err != nil {
			h.logger.Error("failed to resolve default page language", "slug", util.BoundedLogField(slug), "error", err)
			h.renderInternalError(w)
			return
		}
		routeLanguageCode = defaultLang.Code
	}

	// The cache context is built from the language this URL owns rather than
	// from request context, so the key, the cache's miss query and the routing
	// boundary all name the same language.
	cacheCtx := cache.NewContext(routeLanguageCode, cache.RoleFromUser(middleware.GetUser(r)))
	page, err := h.publishedPageForRoute(ctx, cacheCtx, slug, routeLanguageCode)

	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// Slug not found - check if it's an alias
			if h.redirectPageAlias(w, r, slug) {
				return
			}

			// Draft preview for admin/editor users
			if user := middleware.GetUser(r); user != nil && (user.Role == model.RoleAdmin || user.Role == model.RoleEditor) {
				draftPage, draftErr := h.queries.GetPageBySlug(ctx, slug)
				if draftErr == nil && draftPage.Status != PageStatusPublished &&
					draftPage.LanguageCode == routeLanguageCode {
					h.renderRevisionPreview(w, r, draftPage.ID, draftPage.Revision)
					return
				}
			}

			if err != nil {
				h.renderNotFound(w, r)
				return
			}
		} else {
			h.logger.Error("failed to get page", "slug", util.BoundedLogField(slug), "error", err)
			h.renderInternalError(w)
			return
		}
	}
	canonicalLanguagePrefix, ok := h.canonicalPageLanguagePrefix(ctx, page)
	if !ok {
		h.renderNotFound(w, r)
		return
	}

	// Content negotiation: serve Markdown when the client prefers it.
	// Runs after the draft-preview guard above, so drafts stay gated to
	// admins/editors in both representations. Falls through to HTML on
	// conversion error so a bad payload never blanks a page.
	//
	// Requires configured site_url (same reasoning as Home): markdown
	// emits absolute canonical URLs to agents, and r.Host is attacker-
	// controlled. Without site_url we fall through to HTML.
	if mdneg.WantsMarkdown(r) {
		if siteURL := strings.TrimRight(h.getConfiguredSiteURL(ctx), "/"); siteURL != "" {
			var publishedAt *time.Time
			if page.PublishedAt.Valid {
				t := page.PublishedAt.Time
				publishedAt = &t
			}
			canonicalPath := "/" + page.Slug
			if canonicalLanguagePrefix != "" {
				canonicalPath = "/" + canonicalLanguagePrefix + "/" + page.Slug
			}
			canonical := siteURL + canonicalPath
			mdBody, mdErr := mdneg.PageToMarkdown(page.Title, page.Summary, page.Body, canonical, publishedAt, h.markdownLabels(r))
			if mdErr != nil {
				slog.Error("markdown conversion failed", "error", mdErr, "slug", util.BoundedLogField(page.Slug))
			} else {
				mdneg.WriteMarkdown(w, mdBody)
				return
			}
		}
	}

	// Update language context based on page's language (fixes translated pages like /slug-ru)
	// This ensures that when visiting a translated page directly, the UI language matches the content
	if pageLang, err := h.queries.GetLanguageByCode(ctx, page.LanguageCode); err == nil {
		r = requestWithFrontendLanguage(r, pageLang)
		ctx = r.Context()

		// Set language cookie to remember the preference
		middleware.SetLanguageCookie(w, pageLang.Code)
	} else {
		h.renderNotFound(w, r)
		return
	}

	// Get base template data first (for site info and language context)
	// Note: We use empty title/excerpt initially, will update after pageView is created
	base := h.getBaseTemplateData(r, "", "")

	// Convert to PageView
	pageView := h.pageToView(ctx, page, base.LangCode, base.LangPrefix)

	// Update base data with page title and excerpt
	base.Title = pageView.Title
	base.MetaDescription = pageView.Excerpt

	// Use the best available variant for single page featured image
	switch {
	case pageView.FeaturedImageLarge != "":
		pageView.FeaturedImage = pageView.FeaturedImageLarge
	case pageView.FeaturedImageMedium != "":
		pageView.FeaturedImage = pageView.FeaturedImageMedium
	}

	// Get related pages (same category)
	var relatedPages []PageView
	if pageView.Category != nil {
		related, err := h.queries.ListPublishedPagesByCategoryAndLanguage(ctx, store.ListPublishedPagesByCategoryAndLanguageParams{
			CategoryID:   pageView.Category.ID,
			LanguageCode: base.LangCode,
			Limit:        4,
			Offset:       0,
		})
		if err == nil {
			for _, p := range related {
				if p.ID != page.ID {
					relatedPages = append(relatedPages, h.pageToView(ctx, p, base.LangCode, base.LangPrefix))
				}
			}
			// Limit to 3 related pages
			if len(relatedPages) > 3 {
				relatedPages = relatedPages[:3]
			}
		}
	}

	// Build SEO meta with fallbacks
	siteConfig := &seo.SiteConfig{
		SiteName:        base.SiteName,
		SiteURL:         base.SiteURL,
		SiteDescription: base.Site.Description,
		DefaultOGImage:  base.Site.DefaultOGImage,
	}

	var authorName string
	if pageView.Author != nil {
		authorName = pageView.Author.Name
	}

	var categoryName string
	if pageView.Category != nil {
		categoryName = pageView.Category.Name
	}
	var tagNames []string
	for _, t := range pageView.Tags {
		tagNames = append(tagNames, t.Name)
	}
	modifiedAt := pageView.UpdatedAt

	pageData := &seo.PageData{
		Title:           pageView.Title,
		Body:            string(pageView.Body),
		Slug:            pageSEOSlug(base.LangPrefix, pageView.Slug),
		MetaTitle:       pageView.MetaTitle,
		MetaDescription: pageView.MetaDescription,
		MetaKeywords:    pageView.MetaKeywords,
		OGImageURL:      pageView.OGImage,
		FeaturedImage:   pageView.FeaturedImage,
		NoIndex:         pageView.NoIndex,
		NoFollow:        pageView.NoFollow,
		CanonicalURL:    pageView.CanonicalURL,
		PublishedAt:     pageView.PublishedAt,
		ModifiedAt:      &modifiedAt,
		AuthorName:      authorName,
		CategoryName:    categoryName,
		Tags:            tagNames,
	}

	meta := seo.BuildMeta(pageData, siteConfig)

	// Apply SEO meta with fallbacks to base template data
	base.Title = meta.Title
	base.MetaDescription = meta.Description
	base.MetaKeywords = meta.Keywords
	base.Canonical = meta.Canonical
	base.FeaturedImage = pageView.FeaturedImage
	base.Robots = meta.Robots
	base.OGImage = meta.OGImage
	base.OGImageWidth = pageView.OGImageWidth
	base.OGImageHeight = pageView.OGImageHeight
	base.OGImageType = pageView.OGImageType
	base.OGType = meta.OGType
	base.OGURL = meta.OGURL
	base.ArticlePublishedTime = meta.ArticlePublishedTime
	base.ArticleModifiedTime = meta.ArticleModifiedTime
	base.ArticleAuthor = meta.ArticleAuthor
	base.ArticleSection = meta.ArticleSection
	base.ArticleTags = meta.ArticleTags
	base.BodyClass = "single-page"

	// Force noindex for draft/unpublished pages (preview mode)
	if page.Status != PageStatusPublished {
		base.Robots = "noindex, nofollow"
	}

	// Build JSON-LD structured data
	base.JSONLD = seo.BuildArticleSchema(pageData, siteConfig, page.UpdatedAt)
	base.setBreadcrumbs(pageView.Title, pageView.URL, pageView.Type == "post")
	if page.Status == PageStatusPublished {
		base.JSONLD = seo.CombineJSONLD(base.JSONLD, base.breadcrumbSchema())
	}

	// Get translations for language switcher and hreflang
	if base.ShowLanguagePicker {
		translations, hrefLangs := h.getPageTranslations(ctx, page.ID, base.LangCode, base.SiteURL)
		base.Translations = translations
		base.HrefLangs = hrefLangs
	}

	// Set language cookie if detected from URL
	if langInfo := middleware.GetLanguage(r); langInfo != nil {
		middleware.SetLanguageCookie(w, langInfo.Code)
	}

	// Fetch sidebar data for themes that show sidebar on single pages
	languageCode := page.LanguageCode
	sidebarCategories, sidebarTags, sidebarRecent := h.getSidebarData(ctx, languageCode, base.LangPrefix)

	data := PageData{
		BaseTemplateData: base,
		Page:             &pageView,
		RelatedPages:     relatedPages,
		ShowAuthorBox:    true,
		Categories:       sidebarCategories,
		Tags:             sidebarTags,
		RecentPages:      sidebarRecent,
	}

	h.render(w, r, "page", data)
}

// PageByID handles /page/{id} - redirects to the canonical slug URL.
// This provides a permanent, stable URL that won't break if the page slug changes.
func (h *FrontendHandler) PageByID(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	idStr := chi.URLParam(r, "id")

	// Parse the page ID
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		h.renderNotFound(w, r)
		return
	}

	// Build cache context from request (language + user role)
	cacheCtx := h.getCacheContext(r)

	// Get published page by ID (try cache first, then database)
	var page store.Page
	if h.cacheManager != nil {
		pagePtr, cacheErr := h.cacheManager.GetPublishedPageByID(ctx, cacheCtx, id)
		if cacheErr == nil && pagePtr != nil {
			page = *pagePtr
		} else {
			err = cacheErr
		}
	} else {
		page, err = contentpath.PublishedPageByID(ctx, h.queries, id)
	}

	if err != nil {
		h.renderNotFound(w, r)
		return
	}

	languagePrefix, ok := h.canonicalPageLanguagePrefix(ctx, page)
	if !ok {
		h.logger.Warn("invalid page slug or language code for PageByID redirect", "page_id", page.ID, "slug", util.BoundedLogField(page.Slug), "language_code", page.LanguageCode)
		h.renderNotFound(w, r)
		return
	}

	// HTTP 301 Moved Permanently - signals that this URL permanently redirects to the canonical
	if !writePermanentPageRedirect(w, languagePrefix, page.Slug) {
		h.renderNotFound(w, r)
	}
}

// Category handles category archive display.
func (h *FrontendHandler) Category(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	slug := chi.URLParam(r, "slug")

	// Taxonomy URLs are canonical by language: a verified prefix owns its
	// language, while an unprefixed URL always belongs to the default language.
	routeLanguage, validLanguage, err := h.taxonomyRouteLanguage(ctx, r)
	if err != nil {
		h.logger.Error("failed to resolve category route language", "slug", util.BoundedLogField(slug), "error", err)
		h.renderInternalError(w)
		return
	}
	if !validLanguage {
		h.renderNotFound(w, r)
		return
	}

	// Get category; contentpath finds it only in the route's language, so a
	// row that comes back is already in that language.
	category, err := contentpath.Category(ctx, h.queries, slug, routeLanguage.Code)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			h.renderNotFound(w, r)
			return
		}
		h.logger.Error("failed to get category", "slug", util.BoundedLogField(slug), "error", err)
		h.renderInternalError(w)
		return
	}
	r = requestWithFrontendLanguage(r, routeLanguage)
	ctx = r.Context()
	languageCode := routeLanguage.Code

	// Pagination
	page := h.getPageNum(r)
	offset := (page - 1) * defaultPerPage
	limit := int64(defaultPerPage)

	// Get base template data first to access LangPrefix
	title := "Category: " + category.Name
	base := h.getBaseTemplateData(r, title, category.Description.String)
	base.addFeedLinks("/category/"+category.Slug, base.SiteName+" — "+category.Name)

	// Fetch pages for this category (with optional language filter)
	pages, total, err := h.fetchPagesForEntity(ctx, category.ID, languageCode, limit, int64(offset), false)
	if err != nil {
		h.logger.Error("failed to get pages for category", "category", util.BoundedLogField(slug), "error", err)
		h.renderInternalError(w)
		return
	}

	// Convert to PageViews
	pageViews := make([]PageView, 0, len(pages))
	for _, p := range pages {
		pageViews = append(pageViews, h.pageToView(ctx, p, base.LangCode, base.LangPrefix))
	}

	categoryView := CategoryView{
		ID:          category.ID,
		Name:        category.Name,
		Slug:        category.Slug,
		Description: category.Description.String,
		URL:         base.LangPrefix + redirectCategory + category.Slug,
	}
	base.BodyClass = "archive category"
	base.setBreadcrumbs(categoryView.Name, categoryView.URL, false)
	base.JSONLD = base.breadcrumbSchema()
	if base.ShowLanguagePicker {
		base.Translations, base.HrefLangs = h.getCategoryTranslations(ctx, category.ID, base.LangCode, base.SiteURL)
	}

	// Build pagination with language prefix
	pagination := h.buildPagination(page, int(total), fmt.Sprintf("%s/category/%s", base.LangPrefix, slug))

	// Fetch sidebar data for themes that show sidebar on category pages
	sidebarCategories, sidebarTags, sidebarRecent := h.getSidebarData(ctx, languageCode, base.LangPrefix)

	data := CategoryPageData{
		BaseTemplateData: base,
		Category:         categoryView,
		Pages:            pageViews,
		Pagination:       pagination,
		PageCount:        int(total),
		Categories:       sidebarCategories,
		Tags:             sidebarTags,
		RecentPages:      sidebarRecent,
	}

	h.render(w, r, "category", data)
}

// Tag handles tag archive display.
func (h *FrontendHandler) Tag(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	slug := chi.URLParam(r, "slug")

	// Taxonomy URLs are canonical by language: a verified prefix owns its
	// language, while an unprefixed URL always belongs to the default language.
	routeLanguage, validLanguage, err := h.taxonomyRouteLanguage(ctx, r)
	if err != nil {
		h.logger.Error("failed to resolve tag route language", "slug", util.BoundedLogField(slug), "error", err)
		h.renderInternalError(w)
		return
	}
	if !validLanguage {
		h.renderNotFound(w, r)
		return
	}

	// Get tag; as with categories, a row that comes back is in the route's language.
	tag, err := contentpath.Tag(ctx, h.queries, slug, routeLanguage.Code)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			h.renderNotFound(w, r)
			return
		}
		h.logger.Error("failed to get tag", "slug", util.BoundedLogField(slug), "error", err)
		h.renderInternalError(w)
		return
	}
	r = requestWithFrontendLanguage(r, routeLanguage)
	ctx = r.Context()
	languageCode := routeLanguage.Code

	// Pagination
	page := h.getPageNum(r)
	offset := (page - 1) * defaultPerPage
	limit := int64(defaultPerPage)

	// Get base template data first to access LangPrefix
	title := "Tag: " + tag.Name
	base := h.getBaseTemplateData(r, title, "")
	base.addFeedLinks("/tag/"+tag.Slug, base.SiteName+" — "+tag.Name)

	// Fetch pages for this tag (with optional language filter)
	pages, total, err := h.fetchPagesForEntity(ctx, tag.ID, languageCode, limit, int64(offset), true)
	if err != nil {
		h.logger.Error("failed to get pages for tag", "tag", util.BoundedLogField(slug), "error", err)
		h.renderInternalError(w)
		return
	}

	// Convert to PageViews
	pageViews := make([]PageView, 0, len(pages))
	for _, p := range pages {
		pageViews = append(pageViews, h.pageToView(ctx, p, base.LangCode, base.LangPrefix))
	}

	tagView := TagView{
		ID:   tag.ID,
		Name: tag.Name,
		Slug: tag.Slug,
		URL:  base.LangPrefix + redirectTag + tag.Slug,
	}
	base.BodyClass = "archive tag"
	base.setBreadcrumbs(tagView.Name, tagView.URL, false)
	base.JSONLD = base.breadcrumbSchema()
	if base.ShowLanguagePicker {
		base.Translations, base.HrefLangs = h.getTagTranslations(ctx, tag.ID, base.LangCode, base.SiteURL)
	}

	// Build pagination with language prefix
	pagination := h.buildPagination(page, int(total), fmt.Sprintf("%s/tag/%s", base.LangPrefix, slug))

	// Fetch sidebar data for themes that show sidebar on tag pages
	sidebarCategories, sidebarTags, sidebarRecent := h.getSidebarData(ctx, languageCode, base.LangPrefix)

	data := TagPageData{
		BaseTemplateData: base,
		Tag:              tagView,
		Pages:            pageViews,
		Pagination:       pagination,
		PageCount:        int(total),
		Categories:       sidebarCategories,
		Tags:             sidebarTags,
		RecentPages:      sidebarRecent,
	}

	h.render(w, r, "tag", data)
}

// Blog handles the blog listing page displaying all published posts.
func (h *FrontendHandler) Blog(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Get current language for filtering
	var languageCode string
	if langInfo := middleware.GetLanguage(r); langInfo != nil {
		languageCode = langInfo.Code
	} else {
		h.renderNotFound(w, r)
		return
	}

	// Pagination
	page := h.getPageNum(r)
	offset := (page - 1) * defaultPerPage

	// Get base template data first to access LangPrefix
	base := h.getBaseTemplateData(r, "", "")

	// Get published posts (not pages) filtered by language
	var pages []store.Page
	var total int64
	var err error

	if languageCode != "" {
		pages, err = h.queries.ListPublishedPostsByLanguage(ctx, store.ListPublishedPostsByLanguageParams{
			LanguageCode: languageCode,
			Limit:        int64(defaultPerPage),
			Offset:       int64(offset),
		})
		if err != nil {
			h.logger.Error("failed to get blog posts", "error", err)
			h.renderInternalError(w)
			return
		}

		total, err = h.queries.CountPublishedPostsByLanguage(ctx, languageCode)
		if err != nil {
			h.logger.Error("failed to count blog posts", "error", err)
			total = 0
		}
	} else {
		pages, err = h.queries.ListPublishedPosts(ctx, store.ListPublishedPostsParams{
			Limit:  int64(defaultPerPage),
			Offset: int64(offset),
		})
		if err != nil {
			h.logger.Error("failed to get blog posts", "error", err)
			h.renderInternalError(w)
			return
		}

		total, err = h.queries.CountPublishedPosts(ctx)
		if err != nil {
			h.logger.Error("failed to count blog posts", "error", err)
			total = 0
		}
	}

	// Convert to PageViews
	pageViews := make([]PageView, 0, len(pages))
	for _, p := range pages {
		pageViews = append(pageViews, h.pageToView(ctx, p, base.LangCode, base.LangPrefix))
	}
	base.BodyClass = "archive blog"
	base.setBreadcrumbs(breadcrumbTranslation(base.LangCode, "frontend.blog", "Blog"), base.LangPrefix+"/blog", false)
	base.JSONLD = base.breadcrumbSchema()

	// Build pagination with language prefix
	pagination := h.buildPagination(page, int(total), base.LangPrefix+"/blog")

	// Fetch sidebar data for themes that show sidebar on list pages
	sidebarCategories, sidebarTags, sidebarRecent := h.getSidebarData(ctx, languageCode, base.LangPrefix)

	data := ListData{
		BaseTemplateData: base,
		Pages:            pageViews,
		Pagination:       pagination,
		Categories:       sidebarCategories,
		Tags:             sidebarTags,
		RecentPages:      sidebarRecent,
	}

	h.render(w, r, "list", data)
}

// Search handles search results display using FTS5 full-text search.
func (h *FrontendHandler) Search(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query().Get("q")

	// Get current language for filtering
	var languageCode string
	if langInfo := middleware.GetLanguage(r); langInfo != nil {
		languageCode = langInfo.Code
	} else {
		h.renderNotFound(w, r)
		return
	}

	// Get base template data early for language prefix
	base := h.getBaseTemplateData(r, "Search", "")
	base.BodyClass = "search"

	// Fetch sidebar data (categories, tags, recent pages) filtered by language
	sidebarCategories, sidebarTags, sidebarRecent := h.getSidebarData(ctx, languageCode, base.LangPrefix)

	// If no query, show empty search page
	if query == "" {
		base.BodyClass = "search"
		data := SearchData{
			BaseTemplateData: base,
			Query:            "",
			Pages:            []PageView{},
			Categories:       sidebarCategories,
			Tags:             sidebarTags,
			RecentPages:      sidebarRecent,
		}
		h.render(w, r, "search", data)
		return
	}

	// Pagination
	page := h.getPageNum(r)
	offset := (page - 1) * defaultPerPage

	// Use FTS5 search service with language filtering
	searchResults, total, err := h.searchService.SearchPublishedPages(ctx, service.SearchParams{
		Query:        query,
		Limit:        defaultPerPage,
		Offset:       offset,
		LanguageCode: languageCode,
	})
	if err != nil {
		h.logger.Error("failed to search pages", "query", util.BoundedLogField(query), "error", err)
		h.renderInternalError(w)
		return
	}

	// Convert search results to PageViews
	pageViews := make([]PageView, 0, len(searchResults))
	for _, sr := range searchResults {
		pageViews = append(pageViews, h.searchResultToPageView(ctx, sr, base.LangPrefix))
	}

	// Update base template title with search query
	base.Title = fmt.Sprintf("Search: %s", query)

	// Build pagination with language prefix
	pagination := h.buildPagination(page, int(total), fmt.Sprintf("%s/search?q=%s", base.LangPrefix, query))

	data := SearchData{
		BaseTemplateData: base,
		Query:            query,
		Pages:            pageViews,
		Pagination:       pagination,
		ResultCount:      int(total),
		Categories:       sidebarCategories,
		Tags:             sidebarTags,
		RecentPages:      sidebarRecent,
	}

	h.render(w, r, "search", data)
}

func (h *FrontendHandler) searchResultToPageView(ctx context.Context, sr service.SearchResult, langPrefix string) PageView {
	pv := PageView{
		ID:      sr.ID,
		Title:   sr.Title,
		Slug:    sr.Slug,
		Body:    h.trustedPageBody(sr.Body),
		Excerpt: sr.Excerpt,
		// SearchPublishedPages escapes the excerpt and adds only <mark>.
		Highlight: sr.Highlight,
		URL:       languagePrefixedURL(langPrefix, "/"+sr.Slug),
		Status:    sr.Status,
		Type:      sr.PageType,
		CreatedAt: sr.CreatedAt,
		UpdatedAt: sr.UpdatedAt,
	}

	if sr.PublishedAt.Valid {
		t := sr.PublishedAt.Time
		pv.PublishedAt = &t
		pv.PublishedAtFormatted = t.Format("Jan 2, 2006")
	}

	if sr.FeaturedImageID.Valid {
		media, err := h.queries.GetMediaByID(ctx, sr.FeaturedImageID.Int64)
		if err == nil {
			pv.FeaturedImage = model.MediaURL("thumbnail", media.Uuid, media.Filename)
			pv.FeaturedImageSmall = model.MediaURL("small", media.Uuid, media.Filename)
			pv.FeaturedImageMedium = model.MediaURL("medium", media.Uuid, media.Filename)
			pv.FeaturedImageID = media.ID
			pv.FeaturedImageAlt = media.Alt.String
		}
	}

	return pv
}

// NotFound renders the 404 page.
func (h *FrontendHandler) NotFound(w http.ResponseWriter, r *http.Request) {
	h.renderNotFound(w, r)
}

// NotFoundWithoutSnippets renders the site's 404 for a non-frontend route.
func (h *FrontendHandler) NotFoundWithoutSnippets(w http.ResponseWriter, r *http.Request) {
	h.renderNotFoundWithSnippets(w, r, false)
}

// Sitemap generates and serves the sitemap.xml file.
func (h *FrontendHandler) Sitemap(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	siteURL := h.getConfiguredSiteURL(ctx)
	if siteURL == "" {
		h.logger.Warn("sitemap requested without configured site_url")
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "Sitemap is unavailable until site_url is configured", http.StatusServiceUnavailable)
		return
	}

	// Get sitemap from cache (or generate it)
	var xmlContent []byte
	var err error

	if h.cacheManager != nil {
		xmlContent, err = h.cacheManager.GetSitemap(ctx, siteURL)
	} else {
		// Fallback: generate sitemap directly (no caching)
		xmlContent, err = h.generateSitemap(ctx, siteURL)
	}

	if err != nil {
		logAndHTTPError(w, "Failed to generate sitemap", http.StatusInternalServerError, "failed to generate sitemap", "error", err)
		return
	}

	// Send response
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600") // Browser cache for 1 hour
	_, _ = w.Write(xmlContent)
}

// generateSitemap generates sitemap XML without caching.
func (h *FrontendHandler) generateSitemap(ctx context.Context, siteURL string) ([]byte, error) {
	builder := seo.NewSitemapBuilder(siteURL)
	defaultLang, err := h.queries.GetDefaultLanguage(ctx)
	if err != nil {
		return nil, fmt.Errorf("resolve the single default language for sitemap: %w", err)
	}
	activeLanguages, err := h.queries.ListActiveLanguages(ctx)
	if err != nil {
		return nil, fmt.Errorf("list active languages for sitemap: %w", err)
	}
	for _, language := range activeLanguages {
		if !util.IsValidLangCode(language.Code) || util.IsReservedLanguageCode(language.Code) {
			continue
		}
		builder.AddLanguageHomepage(language.Code, language.ID == defaultLang.ID)
	}

	// Add published pages (excluding noindex pages)
	pages, err := h.queries.ListPublishedPagesForSitemap(ctx)
	if err != nil {
		h.logger.Error("failed to get pages for sitemap", "error", err)
	} else {
		for _, p := range pages {
			builder.AddPage(seo.SitemapPage{
				Slug:         p.Slug,
				LanguageCode: p.LanguageCode,
				IsDefault:    p.IsDefault,
				UpdatedAt:    p.UpdatedAt,
			})
		}
	}

	// Add categories
	categories, err := h.queries.ListCategoriesForSitemap(ctx)
	if err != nil {
		h.logger.Error("failed to get categories for sitemap", "error", err)
	} else {
		for _, c := range categories {
			builder.AddCategory(seo.SitemapCategory{
				Slug:         c.Slug,
				LanguageCode: c.LanguageCode,
				IsDefault:    c.IsDefault,
				UpdatedAt:    c.UpdatedAt,
			})
		}
	}

	// Add tags
	tags, err := h.queries.ListTagsForSitemap(ctx)
	if err != nil {
		h.logger.Error("failed to get tags for sitemap", "error", err)
	} else {
		for _, t := range tags {
			builder.AddTag(seo.SitemapTag{
				Slug:         t.Slug,
				LanguageCode: t.LanguageCode,
				IsDefault:    t.IsDefault,
				UpdatedAt:    t.UpdatedAt,
			})
		}
	}

	return builder.Build()
}

// Robots generates and serves the robots.txt file.
func (h *FrontendHandler) Robots(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	siteURL := h.getSiteURL(ctx, r)

	// Check for robots_disallow_all config (for staging sites)
	disallowAll := false
	var disallowStr string
	if h.cacheManager != nil {
		disallowStr, _ = h.cacheManager.GetConfig(ctx, "robots_disallow_all")
	} else if cfg, err := h.queries.GetConfigByKey(ctx, "robots_disallow_all"); err == nil {
		disallowStr = cfg.Value
	}
	disallowAll = disallowStr == "1" || disallowStr == "true"

	// Get extra robots.txt rules from config
	extraRules := ""
	if h.cacheManager != nil {
		extraRules, _ = h.cacheManager.GetConfig(ctx, "robots_txt_extra")
	} else if cfg, err := h.queries.GetConfigByKey(ctx, "robots_txt_extra"); err == nil {
		extraRules = cfg.Value
	}

	// Get Content-Signal directive value from config (contentsignals.org).
	// When the config key is unset, fall back to a conservative default:
	// allow search indexing and live agent inference, block training-data
	// collection. Operators can override via the robots_content_signal
	// config key, or set it to "off" / "none" / "disabled" to suppress the
	// directive entirely.
	const defaultContentSignal = "search=yes, ai-train=no, ai-input=yes"
	contentSignal := ""
	if h.cacheManager != nil {
		contentSignal, _ = h.cacheManager.GetConfig(ctx, model.ConfigKeyRobotsContentSignal)
	} else if cfg, err := h.queries.GetConfigByKey(ctx, model.ConfigKeyRobotsContentSignal); err == nil {
		contentSignal = cfg.Value
	}
	switch strings.ToLower(strings.TrimSpace(contentSignal)) {
	case "":
		contentSignal = defaultContentSignal
	case "off", "none", "disabled":
		contentSignal = ""
	}

	// Build robots.txt
	robotsContent := seo.GenerateRobotsWithSignal(siteURL, disallowAll, extraRules, contentSignal)

	// Send response
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400") // Cache for 24 hours
	_, _ = w.Write([]byte(robotsContent))
}

// Security generates and serves the security.txt file (RFC 9116).
func (h *FrontendHandler) Security(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	siteURL := h.getSiteURL(ctx, r)

	// Get security contact from config
	var contact string
	if h.cacheManager != nil {
		contact, _ = h.cacheManager.GetConfig(ctx, "security_contact")
	} else if cfg, err := h.queries.GetConfigByKey(ctx, "security_contact"); err == nil {
		contact = cfg.Value
	}

	// If no contact configured, return 404
	if contact == "" {
		http.NotFound(w, r)
		return
	}

	// Get optional security policy URL
	var policy string
	if h.cacheManager != nil {
		policy, _ = h.cacheManager.GetConfig(ctx, "security_policy")
	} else if cfg, err := h.queries.GetConfigByKey(ctx, "security_policy"); err == nil {
		policy = cfg.Value
	}

	// Build security.txt with 1 year expiry
	config := seo.SecurityTxtConfig{
		Contact:            []string{contact},
		PreferredLanguages: "en",
	}

	if policy != "" {
		config.Policy = policy
	}

	// Set canonical URL
	if siteURL != "" {
		// Trim first: site_url set through the admin UI may carry a trailing
		// slash, and a Canonical of "https://example.com//.well-known/..." does
		// not identify the route that served this document.
		config.Canonical = strings.TrimRight(siteURL, "/") + "/.well-known/security.txt"
	}

	builder := seo.NewSecurityTxtBuilder(config)
	securityContent := builder.Build()

	// Send response
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400") // Cache for 24 hours
	_, _ = w.Write([]byte(securityContent))
}

// APICatalog serves /.well-known/api-catalog per RFC 9727, advertising the
// oCMS v2 REST API surface (OpenAPI spec, Swagger UI, health endpoint).
// Content-Type is application/linkset+json as required by the RFC.
func (h *FrontendHandler) APICatalog(w http.ResponseWriter, r *http.Request) {
	siteURL, ok := h.requireConfiguredSiteURL(w, r, "api-catalog")
	if !ok {
		return
	}
	body := seo.BuildAPICatalog(siteURL)

	w.Header().Set("Content-Type", "application/linkset+json")
	w.Header().Set("Cache-Control", "public, max-age=3600") // 1 hour
	_, _ = w.Write(body)
}

// AgentSkillsIndex serves /.well-known/agent-skills/index.json per the
// Agent Skills Discovery RFC (v0.2.0). The declared skill references the
// live OpenAPI document, and its sha256 is the digest of that document,
// computed on first use and cached (openAPISHA256).
func (h *FrontendHandler) AgentSkillsIndex(w http.ResponseWriter, r *http.Request) {
	siteURL, ok := h.requireConfiguredSiteURL(w, r, "agent-skills index")
	if !ok {
		return
	}
	body := seo.BuildAgentSkillsIndex(siteURL, h.openAPISHA256())

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(body)
}

// MCPServerCard serves /.well-known/mcp/server-card.json following the
// draft SEP-1649 schema while the MCP module is active. While the module is
// inactive no transport is published ("transport": null) and the card points
// at the REST API via capabilities.rest.openapi; while it is active the card
// names the Streamable HTTP endpoint.
func (h *FrontendHandler) MCPServerCard(w http.ResponseWriter, r *http.Request) {
	siteURL, ok := h.requireConfiguredSiteURL(w, r, "MCP server card")
	if !ok {
		return
	}
	siteURL = strings.TrimSpace(siteURL)
	u, err := url.Parse(siteURL)
	port := uint16(1)
	if err == nil && u != nil && u.Port() != "" {
		_, err = fmt.Sscanf(u.Port(), "%d", &port)
	}
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || port == 0 ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(siteURL, "#") || strings.Trim(u.EscapedPath(), "/") != "" {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "MCP server card is unavailable until site_url is a valid HTTP(S) origin", http.StatusServiceUnavailable)
		return
	}
	siteURL = u.Scheme + "://" + u.Host
	version := ""
	if h.cacheManager != nil {
		version, _ = h.cacheManager.GetConfig(r.Context(), model.ConfigKeyMCPServerVersion)
	} else if cfg, err := h.queries.GetConfigByKey(r.Context(), model.ConfigKeyMCPServerVersion); err == nil {
		version = cfg.Value
	}
	var endpoint *seo.MCPEndpoint
	if h.mcpEndpointProvider != nil {
		endpoint = h.mcpEndpointProvider(r.Context())
	}
	body := seo.BuildMCPServerCard(siteURL, version, endpoint)

	w.Header().Set("Content-Type", "application/json")
	// The card changes when the MCP module is toggled at runtime, so caches
	// must revalidate: a stale card would advertise an endpoint that answers
	// 404, or hide one that is live.
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(body)
}

// pageToView converts a store.Page to a PageView with computed fields.
func (h *FrontendHandler) pageToView(ctx context.Context, p store.Page, langCode, langPrefix string) PageView {
	pv := PageView{
		ID:         p.ID,
		Title:      p.Title,
		Slug:       p.Slug,
		Body:       h.trustedPageBody(p.Body),
		URL:        languagePrefixedURL(langPrefix, "/"+p.Slug),
		Status:     p.Status,
		Type:       p.PageType,
		CreatedAt:  p.CreatedAt,
		UpdatedAt:  p.UpdatedAt,
		LangCode:   langCode,
		LangPrefix: langPrefix,
	}

	// Set published date
	if p.PublishedAt.Valid {
		t := p.PublishedAt.Time
		pv.PublishedAt = &t
		pv.PublishedAtFormatted = t.Format("Jan 2, 2006")
	}

	// Use custom summary if set, otherwise auto-generate from body
	if p.Summary != "" {
		pv.Excerpt = p.Summary
	} else {
		pv.Excerpt = h.generateExcerpt(p.Body, 200)
	}

	// Calculate reading time (approximately 200 words per minute)
	wordCount := len(strings.Fields(h.generateExcerpt(p.Body, len(p.Body))))
	pv.ReadingTime = (wordCount + 199) / 200 // Round up
	if pv.ReadingTime < 1 {
		pv.ReadingTime = 1
	}

	// Get featured image (thumbnail for listings - single page handlers can override to large)
	var featuredMediaUUID, featuredMediaFilename, featuredMediaMimeType string
	var featuredVariants []store.MediaVariant
	if p.FeaturedImageID.Valid {
		media, err := h.queries.GetMediaByID(ctx, p.FeaturedImageID.Int64)
		if err == nil {
			featuredMediaUUID = media.Uuid
			featuredMediaFilename = media.Filename
			featuredMediaMimeType = media.MimeType
			pv.FeaturedImage = model.MediaURL("thumbnail", media.Uuid, media.Filename)
			pv.FeaturedImageID = media.ID
			pv.FeaturedImageAlt = media.Alt.String

			// Only set variant URLs for variants that were actually generated
			variants, varErr := h.queries.GetMediaVariants(ctx, media.ID)
			if varErr == nil {
				featuredVariants = variants
				for _, v := range variants {
					switch v.Type {
					case "small":
						pv.FeaturedImageSmall = model.MediaURL("small", media.Uuid, media.Filename)
					case "medium":
						pv.FeaturedImageMedium = model.MediaURL("medium", media.Uuid, media.Filename)
					case "large":
						pv.FeaturedImageLarge = model.MediaURL("large", media.Uuid, media.Filename)
					case "og":
						pv.FeaturedImageOG = model.MediaURL("og", media.Uuid, media.Filename)
						pv.FeaturedImageOGWidth = int(v.Width)
						pv.FeaturedImageOGHeight = int(v.Height)
					}
				}
			}
		}
	}

	// Set hide featured image option
	pv.HideFeaturedImage = p.HideFeaturedImage == 1

	// Set video embed if URL is present
	if p.VideoUrl != "" {
		pv.VideoURL = p.VideoUrl
		pv.VideoTitle = p.VideoTitle
		if embedHTML, err := h.videoRegistry.EmbedHTML(p.VideoUrl); err == nil {
			pv.VideoEmbedHTML = embedHTML
		}
	}

	// Get author
	author, err := h.queries.GetPageAuthor(ctx, p.ID)
	if err == nil {
		pv.Author = &AuthorView{
			ID:          author.ID,
			Name:        author.Name,
			Email:       author.Email,
			Avatar:      author.Avatar,
			Bio:         author.Bio,
			WebsiteURL:  author.WebsiteUrl,
			LinkedInURL: author.LinkedinUrl,
			GitHubURL:   author.GithubUrl,
			TelegramURL: author.TelegramUrl,
		}
	}

	// Load taxonomy associations before building views so every association URL
	// is derived from the taxonomy entity's own active language, not the page's
	// request prefix. Associations whose language has no public canonical route
	// are omitted instead of emitting a guaranteed-404 link.
	categories, err := h.queries.GetCategoriesForPage(ctx, p.ID)
	tags, tagsErr := h.queries.GetTagsForPage(ctx, p.ID)
	if (err == nil && len(categories) > 0) || (tagsErr == nil && len(tags) > 0) {
		languages, languagesErr := h.queries.ListActiveLanguages(ctx)
		if languagesErr == nil {
			prefixes := canonicalTaxonomyLanguagePrefixes(languages)
			pv.Categories = make([]CategoryView, 0, len(categories))
			for _, c := range categories {
				entityURL, ok := canonicalTaxonomyEntityURL(prefixes, c.LanguageCode, redirectCategory, c.Slug)
				if err != nil || !ok {
					continue
				}
				pv.Categories = append(pv.Categories, CategoryView{
					ID:          c.ID,
					Name:        c.Name,
					Slug:        c.Slug,
					Description: c.Description.String,
					URL:         entityURL,
				})
			}
			if len(pv.Categories) > 0 {
				// Set primary category to the first publicly routable association.
				pv.Category = &pv.Categories[0]
			}

			pv.Tags = make([]TagView, 0, len(tags))
			for _, tag := range tags {
				entityURL, ok := canonicalTaxonomyEntityURL(prefixes, tag.LanguageCode, redirectTag, tag.Slug)
				if tagsErr != nil || !ok {
					continue
				}
				pv.Tags = append(pv.Tags, TagView{
					ID:   tag.ID,
					Name: tag.Name,
					Slug: tag.Slug,
					URL:  entityURL,
				})
			}
		}
	}

	// Populate SEO fields
	pv.MetaTitle = p.MetaTitle
	pv.MetaDescription = p.MetaDescription
	pv.MetaKeywords = p.MetaKeywords
	pv.NoIndex = p.NoIndex != 0
	pv.NoFollow = p.NoFollow != 0
	pv.CanonicalURL = p.CanonicalUrl

	// Get OG image (from og_image_id or fall back to best featured image variant).
	// Variant priority: og > large > medium > original.
	switch {
	case p.OgImageID.Valid:
		ogMedia, err := h.queries.GetMediaByID(ctx, p.OgImageID.Int64)
		if err == nil {
			pv.OGImage = model.MediaURL(model.VariantOriginal, ogMedia.Uuid, ogMedia.Filename)
			pv.OGImageType = ogMedia.MimeType
			variants, varErr := h.queries.GetMediaVariants(ctx, ogMedia.ID)
			if varErr == nil {
				bestOG := pickOGVariant(variants)
				if bestOG != nil {
					pv.OGImage = model.MediaURL(bestOG.Type, ogMedia.Uuid, ogMedia.Filename)
					pv.OGImageWidth = int(bestOG.Width)
					pv.OGImageHeight = int(bestOG.Height)
				}
			}
		}
	case len(featuredVariants) > 0:
		// Fall back to featured image — pick best variant for OG
		pv.OGImageType = featuredMediaMimeType
		if bestOG := pickOGVariant(featuredVariants); bestOG != nil {
			pv.OGImage = model.MediaURL(bestOG.Type, featuredMediaUUID, featuredMediaFilename)
			pv.OGImageWidth = int(bestOG.Width)
			pv.OGImageHeight = int(bestOG.Height)
		} else {
			pv.OGImage = pv.FeaturedImage // thumbnail as last resort
		}
	case pv.FeaturedImage != "":
		pv.OGImage = pv.FeaturedImage
	}

	return pv
}

// pickOGVariant selects the best image variant for Open Graph tags.
// Priority: og > large > medium.
func pickOGVariant(variants []store.MediaVariant) *store.MediaVariant {
	ogPriority := map[string]int{"og": 3, "large": 2, "medium": 1}
	var best *store.MediaVariant
	bestPri := 0
	for i := range variants {
		if pri, ok := ogPriority[variants[i].Type]; ok && pri > bestPri {
			best = &variants[i]
			bestPri = pri
		}
	}
	return best
}

// generateExcerpt creates a text excerpt from HTML content.
func (h *FrontendHandler) generateExcerpt(htmlContent string, maxLen int) string {
	// Simple HTML stripping (for a more robust solution, use a proper HTML parser)
	var result strings.Builder
	inTag := false
	for _, r := range htmlContent {
		if r == '<' {
			inTag = true
			continue
		}
		if r == '>' {
			inTag = false
			continue
		}
		if !inTag {
			result.WriteRune(r)
		}
	}

	text := strings.TrimSpace(result.String())
	// Unescape HTML entities (e.g., &nbsp; -> actual space)
	text = html.UnescapeString(text)
	// Collapse whitespace
	text = strings.Join(strings.Fields(text), " ")

	if len(text) <= maxLen {
		return text
	}

	// Truncate at word boundary
	truncated := text[:maxLen]
	lastSpace := strings.LastIndex(truncated, " ")
	if lastSpace > maxLen/2 {
		truncated = truncated[:lastSpace]
	}

	return truncated + "..."
}

// getSidebarData fetches categories, tags, and recent pages for sidebar display.
// languageCode: if non-empty, filters by language; if empty, shows all languages.
// langPrefix: URL prefix for current language (used in PageView for template context).
func (h *FrontendHandler) getSidebarData(ctx context.Context, languageCode, langPrefix string) ([]CategoryView, []TagView, []PageView) {
	var categoryViews []CategoryView
	var tagViews []TagView
	var recentPageViews []PageView

	if languageCode != "" {
		taxonomyPrefixes := map[string]string{languageCode: langPrefix}
		// Get categories with usage counts filtered by language
		categoriesWithCount, err := h.queries.GetCategoryUsageCountsByLanguage(ctx, languageCode)
		if err != nil {
			h.logger.Error("failed to get sidebar categories", "error", err)
		}
		categoryViews = make([]CategoryView, 0, len(categoriesWithCount))
		for _, c := range categoriesWithCount {
			entityURL, ok := canonicalTaxonomyEntityURL(taxonomyPrefixes, c.LanguageCode, redirectCategory, c.Slug)
			if !ok {
				continue
			}
			categoryViews = append(categoryViews, CategoryView{
				ID:          c.ID,
				Name:        c.Name,
				Slug:        c.Slug,
				Description: c.Description.String,
				URL:         entityURL,
				PageCount:   c.UsageCount,
			})
		}

		// Get tags with usage counts filtered by language
		tagsWithCount, err := h.queries.GetTagUsageCountsByLanguage(ctx, store.GetTagUsageCountsByLanguageParams{
			LanguageCode:   languageCode,
			LanguageCode_2: languageCode,
			Limit:          20,
			Offset:         0,
		})
		if err != nil {
			h.logger.Error("failed to get sidebar tags", "error", err)
		}
		tagViews = make([]TagView, 0, len(tagsWithCount))
		for _, t := range tagsWithCount {
			entityURL, ok := canonicalTaxonomyEntityURL(taxonomyPrefixes, t.LanguageCode, redirectTag, t.Slug)
			if !ok {
				continue
			}
			tagViews = append(tagViews, TagView{
				ID:        t.ID,
				Name:      t.Name,
				Slug:      t.Slug,
				URL:       entityURL,
				PageCount: t.UsageCount,
			})
		}

		// Get recent posts (not pages) filtered by language
		recentPages, err := h.queries.ListPublishedPostsByLanguage(ctx, store.ListPublishedPostsByLanguageParams{
			LanguageCode: languageCode,
			Limit:        5,
			Offset:       0,
		})
		if err != nil {
			h.logger.Error("failed to get sidebar recent posts", "error", err)
		}
		recentPageViews = make([]PageView, 0, len(recentPages))
		for _, p := range recentPages {
			recentPageViews = append(recentPageViews, h.pageToView(ctx, p, languageCode, langPrefix))
		}
	} else {
		// Fallback to all languages (for single-language sites)
		categoriesWithCount, err := h.queries.GetCategoryUsageCounts(ctx)
		if err != nil {
			h.logger.Error("failed to get sidebar categories", "error", err)
		}
		categoryViews = make([]CategoryView, 0, len(categoriesWithCount))
		for _, c := range categoriesWithCount {
			categoryViews = append(categoryViews, CategoryView{
				ID:          c.ID,
				Name:        c.Name,
				Slug:        c.Slug,
				Description: c.Description.String,
				URL:         redirectCategory + c.Slug,
				PageCount:   c.UsageCount,
			})
		}

		tagsWithCount, err := h.queries.GetTagUsageCounts(ctx, store.GetTagUsageCountsParams{
			Limit:  20,
			Offset: 0,
		})
		if err != nil {
			h.logger.Error("failed to get sidebar tags", "error", err)
		}
		tagViews = make([]TagView, 0, len(tagsWithCount))
		for _, t := range tagsWithCount {
			tagViews = append(tagViews, TagView{
				ID:        t.ID,
				Name:      t.Name,
				Slug:      t.Slug,
				URL:       redirectTag + t.Slug,
				PageCount: t.UsageCount,
			})
		}

		recentPages, err := h.queries.ListPublishedPosts(ctx, store.ListPublishedPostsParams{
			Limit:  5,
			Offset: 0,
		})
		if err != nil {
			h.logger.Error("failed to get sidebar recent posts", "error", err)
		}
		recentPageViews = make([]PageView, 0, len(recentPages))
		for _, p := range recentPages {
			recentPageViews = append(recentPageViews, h.pageToView(ctx, p, languageCode, langPrefix))
		}
	}

	return categoryViews, tagViews, recentPageViews
}

// languagePrefixedURL applies the already-validated request language prefix to
// an internal public path. Callers pass paths beginning with "/" and prefixes
// produced by BaseTemplateData (either empty or "/<language-code>").
func languagePrefixedURL(langPrefix, path string) string {
	return strings.TrimSuffix(langPrefix, "/") + "/" + strings.TrimPrefix(path, "/")
}

// canonicalTaxonomyLanguagePrefixes maps active, routable taxonomy languages
// to their public URL prefix. Invalid and reserved legacy codes are ignored,
// including a misconfigured default, until an administrator remediates them.
func canonicalTaxonomyLanguagePrefixes(languages []store.Language) map[string]string {
	prefixes := make(map[string]string, len(languages))
	for _, lang := range languages {
		if !lang.IsActive || !util.IsValidLangCode(lang.Code) || util.IsReservedLanguageCode(lang.Code) {
			continue
		}
		if lang.IsDefault {
			prefixes[lang.Code] = ""
			continue
		}
		prefixes[lang.Code] = "/" + lang.Code
	}
	return prefixes
}

func canonicalTaxonomyEntityURL(prefixes map[string]string, languageCode, route, slug string) (string, bool) {
	prefix, ok := prefixes[languageCode]
	if !ok || !util.IsValidSlug(slug) {
		return "", false
	}
	return languagePrefixedURL(prefix, route+slug), true
}

// pageSEOSlug returns the relative canonical path shape expected by the SEO
// package, which adds the configured site URL and its own leading slash.
func pageSEOSlug(langPrefix, slug string) string {
	return strings.TrimPrefix(languagePrefixedURL(langPrefix, "/"+slug), "/")
}

// getSiteData returns site-wide data for templates.
func (h *FrontendHandler) getSiteData(ctx context.Context) SiteData {
	site := SiteData{
		SiteName:    "oCMS",
		Description: "A simple content management system",
		CurrentYear: time.Now().Year(),
		Settings:    make(map[string]string),
	}

	// Get site config values from cache (single DB query on cache miss)
	if h.cacheManager != nil {
		if name, err := h.cacheManager.GetConfig(ctx, "site_name"); err == nil && name != "" {
			site.SiteName = name
		}
		if desc, err := h.cacheManager.GetConfig(ctx, "site_description"); err == nil && desc != "" {
			site.Description = desc
		}
		if siteURL, err := h.cacheManager.GetConfig(ctx, "site_url"); err == nil && siteURL != "" {
			site.URL = strings.TrimSuffix(strings.TrimSpace(siteURL), "/")
		}
		if ogImage, err := h.cacheManager.GetConfig(ctx, "default_og_image"); err == nil && ogImage != "" {
			site.DefaultOGImage = ogImage
		}
		if statusURL, err := h.cacheManager.GetConfig(ctx, model.ConfigKeyStatusPageURL); err == nil && statusURL != "" {
			site.StatusPageURL = statusURL
		}
	} else {
		// Fallback to direct DB queries if cache not available
		if cfg, err := h.queries.GetConfigByKey(ctx, "site_name"); err == nil {
			site.SiteName = cfg.Value
		}
		if cfg, err := h.queries.GetConfigByKey(ctx, "site_description"); err == nil {
			site.Description = cfg.Value
		}
		if cfg, err := h.queries.GetConfigByKey(ctx, "site_url"); err == nil {
			site.URL = strings.TrimSuffix(strings.TrimSpace(cfg.Value), "/")
		}
		if cfg, err := h.queries.GetConfigByKey(ctx, "default_og_image"); err == nil && cfg.Value != "" {
			site.DefaultOGImage = cfg.Value
		}
		if cfg, err := h.queries.GetConfigByKey(ctx, model.ConfigKeyStatusPageURL); err == nil && cfg.Value != "" {
			site.StatusPageURL = cfg.Value
		}
	}

	// Get active theme config and load theme settings
	if activeTheme := h.themeManager.GetActiveTheme(); activeTheme != nil {
		site.Theme = &activeTheme.Config

		// Load theme settings from cache
		configKey := "theme_settings_" + activeTheme.Name
		var settingsJSON string
		if h.cacheManager != nil {
			settingsJSON, _ = h.cacheManager.GetConfig(ctx, configKey)
		} else {
			if cfg, err := h.queries.GetConfigByKey(ctx, configKey); err == nil {
				settingsJSON = cfg.Value
			}
		}
		if settingsJSON != "" {
			var settings map[string]string
			if err := json.Unmarshal([]byte(settingsJSON), &settings); err == nil {
				site.Settings = settings
			}
		}
		// Note: defaults from theme.json are NOT merged here.
		// The CSS file contains defaults; ThemeSettings only holds user overrides.
	}

	return site
}

// getBaseTemplateData returns the base template data with common fields populated.
func (h *FrontendHandler) getBaseTemplateData(r *http.Request, title, metaDesc string) BaseTemplateData {
	ctx := r.Context()
	site := h.getSiteData(ctx)

	pageOrigin := requestPageOrigin(r)
	data := BaseTemplateData{
		Title:           title,
		MetaDescription: metaDesc,
		SiteName:        site.SiteName,
		SiteTagline:     site.Description,
		SiteURL:         site.URL,
		OGImage:         site.DefaultOGImage, // Default OG image for all pages
		RequestURI:      r.URL.RequestURI(),
		CurrentPath:     r.URL.Path,
		Year:            site.CurrentYear,
		Site:            site,
		ThemeSettings:   site.Settings,
		StatusPageURL:   site.StatusPageURL,
		ShowSearch:      true,
		SearchQuery:     r.URL.Query().Get("q"),
		CSPNonce:        middleware.GetCSPNonce(r),
		PageOrigin:      pageOrigin,
		HomeURL:         "/",
	}
	if h.snippetsEnabled() && !preview.IsRequest(ctx) {
		data.snippetOptIn = new(bool)
	}
	// Populate module HTML for templ-based layouts by calling known template funcs.
	// HTML themes call these directly; templ layouts need the aggregated output.
	// Fetched per-request so module toggle takes effect without restart.
	if h.moduleFuncsProvider != nil && !preview.IsRequest(ctx) {
		funcs := h.moduleFuncsProvider.AllTemplateFuncs()
		data.ModuleHeadHTML = h.callModuleHTMLFuncs(funcs, data.CSPNonce, pageOrigin, "privacyHead", "analyticsExtHead", "embedHead")
		data.ModuleBodyTopHTML = h.callModuleHTMLFuncs(funcs, data.CSPNonce, pageOrigin, "informerBar", "analyticsExtBody")
		data.ModuleBodyEndHTML = h.callModuleHTMLFuncs(funcs, data.CSPNonce, pageOrigin, "embedBody", "analyticsIntReadTracker")
	}

	// Get site logo and custom CSS
	data.SiteLogo = h.optionalConfigValue(ctx, model.SiteLogoConfigKey)
	data.CustomCSS = h.optionalConfigValue(ctx, "custom_css")

	// Load language info from middleware context FIRST (needed for menu loading)
	var langCode string
	if langInfo := middleware.GetLanguage(r); langInfo != nil {
		data.CurrentLanguage = &LanguageView{
			ID:         langInfo.ID,
			Code:       langInfo.Code,
			Name:       langInfo.Name,
			NativeName: langInfo.NativeName,
			Direction:  langInfo.Direction,
			IsDefault:  langInfo.IsDefault,
			IsCurrent:  true,
		}
		data.LangCode = langInfo.Code
		langCode = langInfo.Code
		data.LangDirection = langInfo.Direction
		if data.LangDirection == "" {
			data.LangDirection = "ltr"
		}
		// Set language prefix for URLs (empty for default language)
		if !langInfo.IsDefault {
			data.LangPrefix = "/" + langInfo.Code
		}
		data.HomeURL = frontendHomePath(data.LangPrefix)

		// Apply translated config values for current language
		if translatedName, err := h.queries.GetConfigTranslationByKeyAndLangCode(ctx, store.GetConfigTranslationByKeyAndLangCodeParams{
			ConfigKey: "site_name",
			Code:      langInfo.Code,
		}); err == nil && translatedName.Value != "" {
			data.SiteName = translatedName.Value
			data.Site.SiteName = translatedName.Value
		}
		if translatedDesc, err := h.queries.GetConfigTranslationByKeyAndLangCode(ctx, store.GetConfigTranslationByKeyAndLangCodeParams{
			ConfigKey: "site_description",
			Code:      langInfo.Code,
		}); err == nil && translatedDesc.Value != "" {
			data.SiteTagline = translatedDesc.Value
			data.Site.Description = translatedDesc.Value
		}
		// Get powered_by translation for footer
		if translatedPoweredBy, err := h.queries.GetConfigTranslationByKeyAndLangCode(ctx, store.GetConfigTranslationByKeyAndLangCodeParams{
			ConfigKey: "powered_by",
			Code:      langInfo.Code,
		}); err == nil && translatedPoweredBy.Value != "" {
			data.FooterText = translatedPoweredBy.Value
		}
		// Get copyright translation for footer
		if translatedCopyright, err := h.queries.GetConfigTranslationByKeyAndLangCode(ctx, store.GetConfigTranslationByKeyAndLangCodeParams{
			ConfigKey: "copyright",
			Code:      langInfo.Code,
		}); err == nil && translatedCopyright.Value != "" {
			data.CopyrightText = translatedCopyright.Value
		}
	}

	// Load menus by slug and language
	data.MainMenu = loadMenu(h.menuService, "main", r.URL.Path, langCode)
	data.FooterMenu = loadMenu(h.menuService, "footer", r.URL.Path, langCode)
	// Navigation/FooterNav are aliases for MainMenu/FooterMenu (for template compatibility)
	data.Navigation = data.MainMenu
	data.FooterNav = data.FooterMenu
	if middleware.IsDemoMode() {
		data.DemoBackOffice = &MenuItem{Title: i18n.T(langCode, "demo.home.open_admin"), URL: "/admin/"}
	}

	// Load widgets for the active theme
	if activeTheme := h.themeManager.GetActiveTheme(); activeTheme != nil && !preview.IsRequest(ctx) {
		data.Widgets = h.widgetService.GetAllWidgetsForTheme(ctx, activeTheme.Name)
	}

	// Load routable active languages for the public language picker. Legacy
	// invalid or reserved active rows remain manageable in admin, but must not
	// produce public links that collide with core routes.
	activeLanguages, err := h.queries.ListActiveLanguages(ctx)
	if err == nil {
		activeLanguages = routableLanguages(activeLanguages)
	}
	if len(activeLanguages) > 1 {
		data.ShowLanguagePicker = true
		data.Languages = make([]LanguageView, 0, len(activeLanguages))
		for _, lang := range activeLanguages {
			lv := LanguageView{
				ID:         lang.ID,
				Code:       lang.Code,
				Name:       lang.Name,
				NativeName: lang.NativeName,
				Direction:  lang.Direction,
				IsDefault:  lang.IsDefault,
				IsCurrent:  data.LangCode == lang.Code,
			}
			data.Languages = append(data.Languages, lv)
		}
	}

	// Load footer text values (fallback to database if cache unavailable)
	if data.FooterText == "" {
		data.FooterText = h.getConfigValue(ctx, "powered_by")
	}
	if data.CopyrightText == "" {
		data.CopyrightText = h.getConfigValue(ctx, "copyright")
	}
	if data.SiteURL != "" {
		canonicalURL := strings.TrimRight(data.SiteURL, "/") + canonicalFrontendPath(r, data.LangPrefix)
		data.Canonical = canonicalURL
		data.OGURL = canonicalURL
	}

	data.addFeedLinks("", data.SiteName)
	return data
}

func canonicalFrontendPath(r *http.Request, languagePrefix string) string {
	path := r.URL.EscapedPath()
	if path == "" {
		path = "/"
	}

	explicitCode := middleware.GetLanguagePrefix(r)
	if explicitCode != "" && languagePrefix == "" {
		explicitPrefix := "/" + explicitCode
		switch {
		case path == explicitPrefix:
			path = "/"
		case strings.HasPrefix(path, explicitPrefix+"/"):
			path = strings.TrimPrefix(path, explicitPrefix)
		}
	} else if explicitCode == "" && languagePrefix != "" {
		path = languagePrefixedURL(languagePrefix, path)
	}

	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	// Preserve functional search and pagination parameters while dropping
	// tracking and language-preference inputs. Page one canonicalizes to the
	// collection root; later pages are distinct indexable resources.
	canonicalQuery := make(url.Values)
	if path == "/search" || strings.HasSuffix(path, "/search") {
		if query := r.URL.Query().Get("q"); query != "" {
			canonicalQuery.Set("q", query)
		}
	}
	if pageNumber, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && pageNumber > 1 {
		canonicalQuery.Set("page", strconv.Itoa(pageNumber))
	}
	if encoded := canonicalQuery.Encode(); encoded != "" {
		path += "?" + encoded
	}
	return path
}

func frontendHomePath(languagePrefix string) string {
	if languagePrefix == "" {
		return "/"
	}
	return languagePrefix
}

func routableLanguages(languages []store.Language) []store.Language {
	result := make([]store.Language, 0, len(languages))
	for _, lang := range languages {
		if !util.IsValidLangCode(lang.Code) || util.IsReservedLanguageCode(lang.Code) {
			continue
		}
		result = append(result, lang)
	}
	return result
}

// loadMenu loads a menu by slug and language, and marks active items.
func loadMenu(ms *service.MenuService, slug, currentPath, langCode string) []MenuItem {
	if langCode == "" {
		return nil
	}
	items := ms.GetMenuForLanguage(slug, langCode)
	if items == nil {
		return nil
	}

	return menuItemsToView(items, currentPath)
}

// menuItemsToView converts service menu items to view items with active state.
func menuItemsToView(items []service.MenuItem, currentPath string) []MenuItem {
	result := make([]MenuItem, 0, len(items))
	for _, item := range items {
		mi := MenuItem{
			Title:    item.Title,
			URL:      item.URL,
			Target:   item.Target,
			IsActive: item.URL == currentPath,
			Children: menuItemsToView(item.Children, currentPath),
		}
		result = append(result, mi)
	}
	return result
}

// getConfigValue retrieves a config value, trying cache first then database.
func (h *FrontendHandler) getConfigValue(ctx context.Context, key string) string {
	if h.cacheManager != nil {
		if value, err := h.cacheManager.GetConfig(ctx, key); err == nil && value != "" {
			return value
		}
	}
	if cfg, err := h.queries.GetConfigByKey(ctx, key); err == nil && cfg.Value != "" {
		return cfg.Value
	}
	return ""
}

// getCacheContext builds a cache context from the HTTP request.
// It extracts the language code and user role for context-aware caching.
func (h *FrontendHandler) getCacheContext(r *http.Request) cache.Context {
	// Get language code from context
	var langCode string
	if langInfo := middleware.GetLanguage(r); langInfo != nil {
		langCode = langInfo.Code
	}

	// Get user role from context
	user := middleware.GetUser(r)
	role := cache.RoleFromUser(user)

	return cache.NewContext(langCode, role)
}

type availableEntityTranslation struct {
	languageID        int64
	languageCode      string
	languageName      string
	languageNative    string
	languageDirection string
	isDefault         bool
	entityID          int64
	slug              string
	title             string
}

func buildEntityTranslationLinks(
	translations []availableEntityTranslation,
	currentLangCode,
	siteURL,
	entityPathPrefix string,
) ([]TranslationLink, []HrefLangLink) {
	links := make([]TranslationLink, 0, len(translations))
	hrefLangs := make([]HrefLangLink, 0, len(translations)+1)
	defaultLangURL := ""

	for _, translation := range translations {
		if !util.IsValidLangCode(translation.languageCode) || util.IsReservedLanguageCode(translation.languageCode) {
			continue
		}

		language := LanguageView{
			ID:         translation.languageID,
			Code:       translation.languageCode,
			Name:       translation.languageName,
			NativeName: translation.languageNative,
			Direction:  translation.languageDirection,
			IsDefault:  translation.isDefault,
			IsCurrent:  translation.languageCode == currentLangCode,
		}
		hasEntity := translation.entityID != 0 && translation.slug != ""
		entityURL := frontendHomePath("")
		if !language.IsDefault {
			entityURL = frontendHomePath("/" + language.Code)
		}
		if hasEntity {
			prefix := ""
			if !language.IsDefault {
				prefix = "/" + language.Code
			}
			entityURL = prefix + entityPathPrefix + translation.slug
		}

		links = append(links, TranslationLink{
			Language: language, URL: entityURL, PageTitle: translation.title, HasPage: hasEntity,
		})
		if !hasEntity || siteURL == "" {
			continue
		}
		fullURL := strings.TrimRight(siteURL, "/") + entityURL
		hrefLangs = append(hrefLangs, HrefLangLink{Lang: language.Code, Href: fullURL})
		if language.IsDefault {
			defaultLangURL = fullURL
		}
	}

	if defaultLangURL != "" {
		hrefLangs = append(hrefLangs, HrefLangLink{Lang: "x-default", Href: defaultLangURL})
	}
	return links, hrefLangs
}

// getPageTranslations returns translation links for a page for the language switcher.
func (h *FrontendHandler) getPageTranslations(ctx context.Context, pageID int64, currentLangCode, siteURL string) ([]TranslationLink, []HrefLangLink) {
	rows, err := h.queries.GetPageAvailableTranslations(ctx, pageID)
	if err != nil {
		h.logger.Error("failed to get page translations", "pageID", pageID, "error", err)
		return nil, nil
	}
	translations := make([]availableEntityTranslation, 0, len(rows))
	for _, row := range rows {
		translations = append(translations, availableEntityTranslation{
			languageID: row.LanguageID, languageCode: row.LanguageCode,
			languageName: row.LanguageName, languageNative: row.LanguageNativeName,
			languageDirection: row.LanguageDirection, isDefault: row.IsDefault,
			entityID: row.PageID, slug: row.PageSlug, title: row.PageTitle,
		})
	}
	return buildEntityTranslationLinks(translations, currentLangCode, siteURL, "/")
}

func (h *FrontendHandler) getCategoryTranslations(ctx context.Context, categoryID int64, currentLangCode, siteURL string) ([]TranslationLink, []HrefLangLink) {
	rows, err := h.queries.GetCategoryAvailableTranslations(ctx, categoryID)
	if err != nil {
		h.logger.Error("failed to get category translations", "categoryID", categoryID, "error", err)
		return nil, nil
	}
	translations := make([]availableEntityTranslation, 0, len(rows))
	for _, row := range rows {
		translations = append(translations, availableEntityTranslation{
			languageID: row.LanguageID, languageCode: row.LanguageCode,
			languageName: row.LanguageName, languageNative: row.LanguageNativeName,
			languageDirection: row.LanguageDirection, isDefault: row.IsDefault,
			entityID: row.CategoryID, slug: row.CategorySlug, title: row.CategoryName,
		})
	}
	return buildEntityTranslationLinks(translations, currentLangCode, siteURL, "/category/")
}

func (h *FrontendHandler) getTagTranslations(ctx context.Context, tagID int64, currentLangCode, siteURL string) ([]TranslationLink, []HrefLangLink) {
	rows, err := h.queries.GetTagAvailableTranslations(ctx, tagID)
	if err != nil {
		h.logger.Error("failed to get tag translations", "tagID", tagID, "error", err)
		return nil, nil
	}
	translations := make([]availableEntityTranslation, 0, len(rows))
	for _, row := range rows {
		translations = append(translations, availableEntityTranslation{
			languageID: row.LanguageID, languageCode: row.LanguageCode,
			languageName: row.LanguageName, languageNative: row.LanguageNativeName,
			languageDirection: row.LanguageDirection, isDefault: row.IsDefault,
			entityID: row.TagID, slug: row.TagSlug, title: row.TagName,
		})
	}
	return buildEntityTranslationLinks(translations, currentLangCode, siteURL, "/tag/")
}

func (h *FrontendHandler) getFormTranslations(ctx context.Context, formID int64, currentLangCode, siteURL string) ([]TranslationLink, []HrefLangLink) {
	rows, err := h.queries.GetFormAvailableTranslations(ctx, formID)
	if err != nil {
		h.logger.Error("failed to get form translations", "formID", formID, "error", err)
		return nil, nil
	}
	translations := make([]availableEntityTranslation, 0, len(rows))
	for _, row := range rows {
		translations = append(translations, availableEntityTranslation{
			languageID: row.LanguageID, languageCode: row.LanguageCode,
			languageName: row.LanguageName, languageNative: row.LanguageNativeName,
			languageDirection: row.LanguageDirection, isDefault: row.IsDefault,
			entityID: row.FormID, slug: row.FormSlug, title: row.FormName,
		})
	}
	return buildEntityTranslationLinks(translations, currentLangCode, siteURL, "/forms/")
}

// getHomepageTranslations returns canonical homepage links and SEO alternates.
func (h *FrontendHandler) getHomepageTranslations(currentLangCode, siteURL string, languages []LanguageView) ([]TranslationLink, []HrefLangLink) {
	links := make([]TranslationLink, 0, len(languages))
	hrefLangs := make([]HrefLangLink, 0, len(languages)+1)
	defaultURL := ""
	for _, lang := range languages {
		prefix := ""
		if !lang.IsDefault {
			prefix = "/" + lang.Code
		}
		homeURL := frontendHomePath(prefix)

		links = append(links, TranslationLink{
			Language: LanguageView{
				ID:         lang.ID,
				Code:       lang.Code,
				Name:       lang.Name,
				NativeName: lang.NativeName,
				Direction:  lang.Direction,
				IsDefault:  lang.IsDefault,
				IsCurrent:  lang.Code == currentLangCode,
			},
			URL:       homeURL,
			PageTitle: "",
			HasPage:   true,
		})
		if siteURL != "" {
			fullURL := strings.TrimRight(siteURL, "/") + homeURL
			hrefLangs = append(hrefLangs, HrefLangLink{Lang: lang.Code, Href: fullURL})
			if lang.IsDefault {
				defaultURL = fullURL
			}
		}
	}
	if defaultURL != "" {
		hrefLangs = append(hrefLangs, HrefLangLink{Lang: "x-default", Href: defaultURL})
	}
	return links, hrefLangs
}

// getPageNum extracts page number from request query params.
func (h *FrontendHandler) getPageNum(r *http.Request) int {
	return ParsePageParam(r)
}

// fetchAndCount lists pages and counts total using the provided functions.
func fetchAndCount(list func() ([]store.Page, error), count func() (int64, error)) ([]store.Page, int64, error) {
	pages, err := list()
	if err != nil {
		return nil, 0, err
	}
	total, _ := count()
	return pages, total, nil
}

// fetchPagesForEntity fetches published pages for a category or tag with optional language filter.
func (h *FrontendHandler) fetchPagesForEntity(ctx context.Context, entityID int64, langCode string, limit, offset int64, isTag bool) ([]store.Page, int64, error) {
	hasLang := langCode != ""

	switch {
	case isTag && hasLang:
		return fetchAndCount(
			func() ([]store.Page, error) {
				return h.queries.ListPublishedPagesForTagAndLanguage(ctx, store.ListPublishedPagesForTagAndLanguageParams{
					TagID: entityID, LanguageCode: langCode, Limit: limit, Offset: offset})
			},
			func() (int64, error) {
				return h.queries.CountPublishedPagesForTagAndLanguage(ctx, store.CountPublishedPagesForTagAndLanguageParams{
					TagID: entityID, LanguageCode: langCode})
			},
		)
	case isTag:
		return fetchAndCount(
			func() ([]store.Page, error) {
				return h.queries.ListPublishedPagesForTag(ctx, store.ListPublishedPagesForTagParams{
					TagID: entityID, Limit: limit, Offset: offset})
			},
			func() (int64, error) { return h.queries.CountPublishedPagesForTag(ctx, entityID) },
		)
	case hasLang:
		return fetchAndCount(
			func() ([]store.Page, error) {
				return h.queries.ListPublishedPagesByCategoryAndLanguage(ctx, store.ListPublishedPagesByCategoryAndLanguageParams{
					CategoryID: entityID, LanguageCode: langCode, Limit: limit, Offset: offset})
			},
			func() (int64, error) {
				return h.queries.CountPublishedPagesByCategoryAndLanguage(ctx, store.CountPublishedPagesByCategoryAndLanguageParams{
					CategoryID: entityID, LanguageCode: langCode})
			},
		)
	default:
		return fetchAndCount(
			func() ([]store.Page, error) {
				return h.queries.ListPublishedPagesByCategory(ctx, store.ListPublishedPagesByCategoryParams{
					CategoryID: entityID, Limit: limit, Offset: offset})
			},
			func() (int64, error) { return h.queries.CountPublishedPagesByCategory(ctx, entityID) },
		)
	}
}

// defaultPerPage is the default number of items per page for pagination.
const defaultPerPage = 10

// getConfiguredSiteURL retrieves the site URL from config with cache fallback.
func (h *FrontendHandler) getConfiguredSiteURL(ctx context.Context) string {
	if h.cacheManager != nil {
		if siteURL, err := h.cacheManager.GetConfig(ctx, "site_url"); err == nil {
			return strings.TrimSpace(siteURL)
		}
	}
	if cfg, err := h.queries.GetConfigByKey(ctx, "site_url"); err == nil {
		return strings.TrimSpace(cfg.Value)
	}
	return ""
}

// optionalConfigValue returns a config value that may be unset. A missing row
// reads as "", and so does any other lookup failure, which is also logged.
func (h *FrontendHandler) optionalConfigValue(ctx context.Context, key string) string {
	if h.cacheManager != nil {
		value, err := h.cacheManager.GetConfig(ctx, key)
		if err != nil {
			slog.Error("failed to load config value", "key", key, "error", err)
		}
		return value
	}
	cfg, err := h.queries.GetConfigByKey(ctx, key)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			slog.Error("failed to load config value", "key", key, "error", err)
		}
		return ""
	}
	return cfg.Value
}

// getSiteURL retrieves the site URL from config with cache fallback.
// Falls back to request host if no config is set.
func (h *FrontendHandler) getSiteURL(ctx context.Context, r *http.Request) string {
	siteURL := h.getConfiguredSiteURL(ctx)
	if siteURL == "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		siteURL = scheme + "://" + r.Host
	}
	return siteURL
}

// requireConfiguredSiteURL returns the configured site URL, or writes a 503
// response and returns ok=false when site_url is unset. Agent-discovery
// documents (sitemap, api-catalog, agent-skills, MCP server card) emit
// absolute URLs that must be publicly reachable, so r.Host is not a safe
// fallback under reverse proxies that rewrite Host to an internal upstream.
func (h *FrontendHandler) requireConfiguredSiteURL(w http.ResponseWriter, r *http.Request, docName string) (string, bool) {
	siteURL := h.getConfiguredSiteURL(r.Context())
	if siteURL == "" {
		if h.logger != nil {
			h.logger.Warn(docName+" requested without configured site_url", "path", util.BoundedLogField(r.URL.Path))
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, docName+" is unavailable until site_url is configured", http.StatusServiceUnavailable)
		return "", false
	}
	return siteURL, true
}

// buildPaginationPages builds the page links with ellipsis for pagination.
// This is extracted to avoid duplication between frontend and admin pagination.
func buildPaginationPages[T any](currentPage, totalPages int, buildURL func(int) string, makePage func(number int, pageURL string, isCurrent, isEllipsis bool) T) []T {
	var pages []T

	start := currentPage - 2
	end := currentPage + 2
	if start < 1 {
		start = 1
		end = 5
	}
	if end > totalPages {
		end = totalPages
		start = end - 4
		if start < 1 {
			start = 1
		}
	}

	// Add first page and ellipsis if needed
	if start > 1 {
		pages = append(pages, makePage(1, buildURL(1), false, false))
		if start > 2 {
			pages = append(pages, makePage(0, "", false, true))
		}
	}

	// Add page numbers
	for i := start; i <= end; i++ {
		pages = append(pages, makePage(i, buildURL(i), i == currentPage, false))
	}

	// Add ellipsis and last page if needed
	if end < totalPages {
		if end < totalPages-1 {
			pages = append(pages, makePage(0, "", false, true))
		}
		pages = append(pages, makePage(totalPages, buildURL(totalPages), false, false))
	}

	return pages
}

// buildPagination creates pagination data for templates.
func (h *FrontendHandler) buildPagination(currentPage, totalItems int, baseURL string) Pagination {
	perPage := defaultPerPage
	totalPages := (totalItems + perPage - 1) / perPage
	if totalPages < 1 {
		totalPages = 1
	}

	pagination := Pagination{
		CurrentPage: currentPage,
		TotalPages:  totalPages,
		TotalItems:  int64(totalItems),
		PerPage:     perPage,
		HasPrev:     currentPage > 1,
		HasNext:     currentPage < totalPages,
		HasFirst:    currentPage > 1,
		HasLast:     currentPage < totalPages,
	}

	// Build URL helper
	buildURL := func(page int) string {
		if strings.Contains(baseURL, "?") {
			return fmt.Sprintf("%s&page=%d", baseURL, page)
		}
		return fmt.Sprintf("%s?page=%d", baseURL, page)
	}

	if pagination.HasPrev {
		pagination.PrevURL = buildURL(currentPage - 1)
	}
	if pagination.HasNext {
		pagination.NextURL = buildURL(currentPage + 1)
	}
	if pagination.HasFirst {
		pagination.FirstURL = buildURL(1)
	}
	if pagination.HasLast {
		pagination.LastURL = buildURL(totalPages)
	}

	// Build page links using shared helper
	pagination.Pages = buildPaginationPages(currentPage, totalPages, buildURL,
		func(number int, url string, isCurrent, isEllipsis bool) PaginationPage {
			return PaginationPage{Number: number, URL: url, IsCurrent: isCurrent, IsEllipsis: isEllipsis}
		})

	return pagination
}

// templComponent maps a template name and data to a templ.Component.
// Returns nil if no templ component is available for the given template/data pair.
func templComponent(templateName string, data any) templ.Component {
	switch templateName {
	case "home":
		if d, ok := data.(HomeData); ok {
			return FrontendHomePage(d)
		}
	case "page":
		if d, ok := data.(PageData); ok {
			return FrontendPageDetail(d)
		}
	case "list":
		if d, ok := data.(ListData); ok {
			return FrontendListPage(d)
		}
	case "category":
		if d, ok := data.(CategoryPageData); ok {
			return FrontendCategoryPage(d)
		}
	case "tag":
		if d, ok := data.(TagPageData); ok {
			return FrontendTagPage(d)
		}
	case "search":
		if d, ok := data.(SearchData); ok {
			return FrontendSearchPage(d)
		}
	case "404":
		if d, ok := data.(NotFoundData); ok {
			return FrontendNotFoundPage(d)
		}
	}
	return nil
}

// SetSnippetsActive supplies the live registry switch without capturing startup state.
func (h *FrontendHandler) SetSnippetsActive(active func() bool) { h.snippetsActive = active }

// SetNonPage404Namespace supplies the router's policy for non-private namespaces.
func (h *FrontendHandler) SetNonPage404Namespace(nonPage func(string) bool) {
	h.nonPage404Namespace = nonPage
}

func (h *FrontendHandler) snippetsEnabled() bool {
	return h.snippetsActive != nil && h.snippetsActive() && !middleware.IsDemoMode()
}

// EnableSnippets opts a layout in once for both positions. The caller only
// receives an empty string, never an executable fragment or a policy handle.
func (b BaseTemplateData) EnableSnippets() string {
	if b.snippetOptIn != nil {
		*b.snippetOptIn = true
	}
	return ""
}

func (b BaseTemplateData) snippetSwitch() *bool { return b.snippetOptIn }

type themedData interface{ snippetSwitch() *bool }

func (h *FrontendHandler) render(w http.ResponseWriter, r *http.Request, templateName string, data themedData) {
	mdneg.AddVaryAccept(w)
	active := h.themeManager.GetActiveTheme()
	var comp templ.Component
	if active == nil || active.RenderEngine() != theme.EngineHTML {
		comp = templComponent(templateName, data)
	}
	h.renderTheme(w, r, active, templateName, data, comp)
}

// setFrontendHTMLHeaders marks themed HTML as uncacheable: each response has
// its own CSP nonce. It keeps the preview middleware's "private, no-store" on
// 404 and 500 pages under the preview namespace. On public pages the private
// directive would stop internal analytics from counting the view.
func setFrontendHTMLHeaders(h http.Header) {
	h.Set("Content-Type", "text/html; charset=utf-8")
	if h.Get("Cache-Control") != "private, no-store" {
		h.Set("Cache-Control", "no-store")
	}
}

// renderTheme defers header commitment until both the layout and its
// response-specific stylesheet origins are known. Keep streaming templ
// responses when the module is off.
func (h *FrontendHandler) renderTheme(w http.ResponseWriter, r *http.Request, active *theme.Theme, name string, data themedData, comp templ.Component) {
	setFrontendHTMLHeaders(w.Header())
	nonce := middleware.GetCSPNonce(r)
	enabled := data.snippetSwitch()
	notFound := name == "404"
	var buf bytes.Buffer
	var err error
	switch {
	case active != nil && active.RenderEngine() == theme.EngineHTML:
		err = active.RenderPage(&buf, name, data)
	case comp != nil:
		var dst io.Writer = &buf
		stream := enabled == nil && !notFound
		if stream {
			dst = w
		}
		err = comp.Render(templ.WithNonce(r.Context(), nonce), dst)
		if err == nil && stream {
			return
		}
	default:
		err = fmt.Errorf("no templ component for %s", name)
	}
	if err != nil {
		slog.Error("theme render failed", "template", name, "error", err)
		if !notFound {
			h.renderInternalError(w)
			return
		}
		const fallback = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Page Not Found</title></head>
<body><h1>Page Not Found</h1></body></html>`
		w.WriteHeader(http.StatusNotFound)
		if _, writeErr := io.WriteString(w, fallback); writeErr != nil {
			slog.Error("failed to write fallback 404 page", "error", writeErr)
		}
		return
	}
	doc := buf.Bytes()
	if enabled != nil && *enabled {
		var pageID int64
		if detail, ok := data.(PageData); ok && detail.Page != nil {
			pageID = detail.Page.ID
		}
		body, origins, loadErr := snippets.InjectPublic(r.Context(), h.db, doc, pageID, nonce)
		if loadErr != nil {
			// A read failure must not queue another write to the same database.
			slog.ErrorContext(service.WithoutEventLog(r.Context()), "loading public snippets", "error", loadErr, "page_id", pageID)
		} else {
			doc = body
			middleware.AddStylesheetSources(w.Header(), origins)
		}
	}
	if notFound {
		w.WriteHeader(http.StatusNotFound)
	}
	_, _ = w.Write(doc)
}

// renderNotFound renders the 404 page.
// Before rendering 404, it checks if the requested path is a registered page alias.
// If so, it redirects to the canonical page URL (HTTP 301).
func (h *FrontendHandler) renderNotFound(w http.ResponseWriter, r *http.Request) {
	h.renderNotFoundWithSnippets(w, r, true)
}

func (h *FrontendHandler) renderNotFoundWithSnippets(w http.ResponseWriter, r *http.Request, allowSnippets bool) {
	if h.RedirectRequestedPageAlias(w, r) {
		return
	}
	segment, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if segment == "api" {
		http.NotFound(w, r)
		return
	}
	allowSnippets = allowSnippets && !util.IsPrivateRoutePath(r.URL.Path) &&
		(h.nonPage404Namespace == nil || !h.nonPage404Namespace(segment))

	// Log 404 for monitoring and debugging
	clientIP := middleware.GetClientIP(r)
	h.logger.Info("page not found",
		"status", http.StatusNotFound,
		"method", util.BoundedLogField(r.Method),
		"path", util.BoundedLogField(r.URL.Path),
		"ip", clientIP,
	)

	// Log 404 to event log (visible in admin panel)
	if h.eventService != nil {
		userID := middleware.GetUserIDPtr(r)
		// Avoid unauthenticated event-log flooding on public 404s.
		if userID != nil {
			metadata := map[string]any{
				"method": util.BoundedLogField(r.Method),
				"status": http.StatusNotFound,
			}
			_ = h.eventService.LogSystemEvent(r.Context(), "info", "Page not found", userID, clientIP, r.URL.Path, metadata)
		}
	}

	base := h.getBaseTemplateData(r, "Page Not Found", "")
	if !allowSnippets {
		base.snippetOptIn = nil
	}
	base.BodyClass = "error-404"

	// Get suggested pages in the current route language only. Applying the
	// current prefix to a page from another language would create a link that the
	// language-scoped Page handler correctly rejects.
	var suggestedPages []PageView
	languageCode := base.LangCode
	if languageCode == "" {
		if defaultLang, err := h.queries.GetDefaultLanguage(r.Context()); err == nil && defaultLang.IsActive &&
			util.IsValidLangCode(defaultLang.Code) && !util.IsReservedLanguageCode(defaultLang.Code) {
			languageCode = defaultLang.Code
		}
	}
	if languageCode != "" {
		pages, err := h.queries.ListPagesByLanguageAndStatus(r.Context(), store.ListPagesByLanguageAndStatusParams{
			LanguageCode: languageCode,
			Status:       PageStatusPublished,
			Limit:        5,
			Offset:       0,
		})
		if err == nil {
			for _, p := range pages {
				suggestedPages = append(suggestedPages, h.pageToView(r.Context(), p, base.LangCode, base.LangPrefix))
			}
		}
	}

	data := NotFoundData{
		BaseTemplateData: base,
		SuggestedPages:   suggestedPages,
	}
	h.render(w, r, "404", data)
}

// RedirectRequestedPageAlias checks the entire request path for a published
// page alias, with only the verified active language prefix removed.
func (h *FrontendHandler) RedirectRequestedPageAlias(w http.ResponseWriter, r *http.Request) bool {
	alias := pageAliasLookupPath(r)
	return alias != "" && h.redirectPageAlias(w, r, alias)
}

func pageAliasLookupPath(r *http.Request) string {
	prefix := middleware.GetLanguagePrefix(r)
	if path, redacted := preview.RedactedShareAliasPath(r.Context()); redacted {
		if prefix != "" {
			return ""
		}
		return contentpath.AliasPath(path, "")
	}
	return contentpath.AliasPath(r.URL.Path, prefix)
}

func explicitPageLanguage(r *http.Request) (string, bool) {
	code := ""
	if language := middleware.GetLanguage(r); language != nil {
		code = language.Code
	}
	return contentpath.ExplicitLanguage(middleware.GetLanguagePrefix(r), code)
}

func (h *FrontendHandler) taxonomyRouteLanguage(ctx context.Context, r *http.Request) (store.Language, bool, error) {
	explicitCode, validExplicitLanguage := explicitPageLanguage(r)
	if !validExplicitLanguage {
		return store.Language{}, false, nil
	}
	if explicitCode != "" {
		lang := middleware.GetLanguage(r)
		if lang == nil {
			return store.Language{}, false, nil
		}
		return store.Language{
			ID:         lang.ID,
			Code:       lang.Code,
			Name:       lang.Name,
			NativeName: lang.NativeName,
			IsDefault:  lang.IsDefault,
			IsActive:   true,
			Direction:  lang.Direction,
		}, true, nil
	}

	defaultLang, err := h.queries.GetDefaultLanguage(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Language{}, false, nil
	}
	if err != nil {
		return store.Language{}, false, err
	}
	if defaultLang.Code == "" || !defaultLang.IsActive || !util.IsValidLangCode(defaultLang.Code) ||
		util.IsReservedLanguageCode(defaultLang.Code) {
		return store.Language{}, false, nil
	}
	return defaultLang, true, nil
}

func requestWithFrontendLanguage(r *http.Request, lang store.Language) *http.Request {
	langInfo := middleware.LanguageInfo{
		ID:         lang.ID,
		Code:       lang.Code,
		Name:       lang.Name,
		NativeName: lang.NativeName,
		Direction:  lang.Direction,
		IsDefault:  lang.IsDefault,
	}
	ctx := context.WithValue(r.Context(), middleware.ContextKeyLanguage, langInfo)
	ctx = context.WithValue(ctx, middleware.ContextKeyLanguageCode, lang.Code)
	return r.WithContext(ctx)
}

// redirectPageAlias redirects an alias to the target page's canonical
// language-aware URL. An explicitly prefixed alias only resolves for a page in
// that same language, preventing one global alias from leaking across every
// active language prefix.
func (h *FrontendHandler) redirectPageAlias(w http.ResponseWriter, r *http.Request, alias string) bool {
	page, err := h.queries.GetPublishedPageByAlias(r.Context(), alias)
	if err != nil {
		return false
	}

	prefix, ok := h.canonicalAliasLanguagePrefix(r, page)
	if !ok {
		h.logger.Warn("invalid page slug for alias redirect", "page_id", page.ID, "slug", util.BoundedLogField(page.Slug), "path", util.BoundedLogField(r.URL.Path))
		return false
	}

	return writePermanentPageRedirect(w, prefix, page.Slug)
}

// canonicalPageLanguagePrefix resolves a stored page language to its only
// public canonical form. Inactive, orphaned, invalid, and reserved language
// codes fail closed, including unsafe legacy defaults.
func (h *FrontendHandler) canonicalPageLanguagePrefix(ctx context.Context, page store.Page) (string, bool) {
	prefix, ok, err := contentpath.PageLanguagePrefix(ctx, h.queries, page)
	return prefix, ok && err == nil
}

func (h *FrontendHandler) canonicalAliasLanguagePrefix(r *http.Request, page store.Page) (string, bool) {
	explicit, valid := explicitPageLanguage(r)
	if !valid {
		return "", false
	}
	prefix, ok, err := contentpath.AliasLanguagePrefix(r.Context(), h.queries, page, explicit)
	return prefix, ok && err == nil
}

// writePermanentPageRedirect emits only a same-origin path assembled from
// validated route segments. Writing the fixed local Location directly avoids
// passing request-derived data to the generic redirect API.
func writePermanentPageRedirect(w http.ResponseWriter, languageCode, slug string) bool {
	if !util.IsValidSlug(slug) {
		return false
	}

	location := "/" + slug
	if languageCode != "" {
		if !util.IsValidLangCode(languageCode) || util.IsReservedLanguageCode(languageCode) {
			return false
		}
		location = "/" + languageCode + "/" + slug
	}

	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusMovedPermanently)
	return true
}

// renderInternalError renders a 500 Internal Server Error page.
func (h *FrontendHandler) renderInternalError(w http.ResponseWriter) {
	setFrontendHTMLHeaders(w.Header())
	w.WriteHeader(http.StatusInternalServerError)
	if err := FrontendInternalErrorPage().Render(context.Background(), w); err != nil {
		slog.Error("failed to render 500 page", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}
}

// Favicon serves the favicon from theme settings or falls back to the default.
// It checks the active theme's "favicon" setting first, then theme's static favicon,
// and finally falls back to the embedded default favicon.
func (h *FrontendHandler) Favicon(w http.ResponseWriter, r *http.Request, defaultFavicon []byte) {
	ctx := r.Context()

	// Check active theme's settings for custom favicon
	if h.themeManager != nil {
		activeTheme := h.themeManager.GetActiveTheme()
		if activeTheme != nil {
			configKey := "theme_settings_" + activeTheme.Name
			var settingsJSON string
			if h.cacheManager != nil {
				settingsJSON, _ = h.cacheManager.GetConfig(ctx, configKey)
			} else {
				if cfg, err := h.queries.GetConfigByKey(ctx, configKey); err == nil {
					settingsJSON = cfg.Value
				}
			}

			if settingsJSON != "" {
				var settings map[string]string
				if err := json.Unmarshal([]byte(settingsJSON), &settings); err == nil {
					if faviconPath := settings["favicon"]; faviconPath != "" {
						// Check if it's a URL to uploaded media (starts with /uploads/)
						if strings.HasPrefix(faviconPath, "/uploads/") {
							// Redirect to the uploaded file for proper caching
							http.Redirect(w, r, faviconPath, http.StatusMovedPermanently)
							return
						}
					}
				}
			}
		}
	}

	// Serve the default embedded favicon
	w.Header().Set(HeaderContentType, "image/x-icon")
	w.Header().Set("Cache-Control", "public, max-age=31536000")
	_, _ = w.Write(defaultFavicon)
}
