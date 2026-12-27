// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/joho/godotenv"

	apiv2 "github.com/olegiv/ocms-go/internal/api/v2"
	apiv2media "github.com/olegiv/ocms-go/internal/api/v2/media"
	apiv2pages "github.com/olegiv/ocms-go/internal/api/v2/pages"
	apiv2taxonomy "github.com/olegiv/ocms-go/internal/api/v2/taxonomy"
	"github.com/olegiv/ocms-go/internal/cache"
	"github.com/olegiv/ocms-go/internal/config"
	"github.com/olegiv/ocms-go/internal/dbfile"
	"github.com/olegiv/ocms-go/internal/dbsnapshot"
	"github.com/olegiv/ocms-go/internal/demo"
	"github.com/olegiv/ocms-go/internal/handler"
	"github.com/olegiv/ocms-go/internal/i18n"
	"github.com/olegiv/ocms-go/internal/logging"
	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/module"
	"github.com/olegiv/ocms-go/internal/oauth"
	"github.com/olegiv/ocms-go/internal/preview"
	"github.com/olegiv/ocms-go/internal/render"
	"github.com/olegiv/ocms-go/internal/scheduler"
	"github.com/olegiv/ocms-go/internal/security"
	"github.com/olegiv/ocms-go/internal/seo"
	"github.com/olegiv/ocms-go/internal/service"
	"github.com/olegiv/ocms-go/internal/session"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/internal/theme"
	"github.com/olegiv/ocms-go/internal/themes"
	"github.com/olegiv/ocms-go/internal/util"
	"github.com/olegiv/ocms-go/internal/version"
	"github.com/olegiv/ocms-go/internal/webhook"
	"github.com/olegiv/ocms-go/modules/analytics_ext"
	"github.com/olegiv/ocms-go/modules/analytics_int"
	"github.com/olegiv/ocms-go/modules/dbmanager"
	"github.com/olegiv/ocms-go/modules/developer"
	"github.com/olegiv/ocms-go/modules/embed"
	"github.com/olegiv/ocms-go/modules/example"
	"github.com/olegiv/ocms-go/modules/hcaptcha"
	"github.com/olegiv/ocms-go/modules/informer"
	"github.com/olegiv/ocms-go/modules/mcpserver"
	"github.com/olegiv/ocms-go/modules/migrator"
	"github.com/olegiv/ocms-go/modules/privacy"
	"github.com/olegiv/ocms-go/modules/sentinel"
	"github.com/olegiv/ocms-go/modules/snippets"
	"github.com/olegiv/ocms-go/web"

	// Custom modules — loaded via init() self-registration
	_ "github.com/olegiv/ocms-go/custom/modules"
)

// Version information - injected at build time via ldflags
var (
	appVersion   = "dev"
	appGitCommit = "unknown"
	appBuildTime = "unknown"
)

// crudHandlers defines the standard CRUD handler methods.
type crudHandlers struct {
	List     http.HandlerFunc
	NewForm  http.HandlerFunc
	Create   http.HandlerFunc
	EditForm http.HandlerFunc
	Update   http.HandlerFunc
	Delete   http.HandlerFunc
}

// registerCRUD registers standard CRUD routes for a resource.
// Routes: GET /, GET /new, POST /, GET /{id}, PUT /{id}, POST /{id}, DELETE /{id}
func registerCRUD(r chi.Router, base, baseID string, h crudHandlers) {
	r.Get(base, h.List)
	r.Get(base+handler.RouteSuffixNew, h.NewForm)
	r.Post(base, h.Create)
	r.Get(baseID, h.EditForm)
	r.Put(baseID, h.Update)
	r.Post(baseID, h.Update) // HTML forms can't send PUT
	r.Delete(baseID, h.Delete)
}

// registerSettingsRoutes registers a settings page with Get, Put, and Post (for HTML forms).
func registerSettingsRoutes(r chi.Router, route string, get, update http.HandlerFunc) {
	r.Get(route, get)
	r.Put(route, update)
	r.Post(route, update) // HTML forms can't send PUT
}

func registerSessionTestRoutes(r chi.Router, sessionManager *scs.SessionManager) {
	r.Get("/session/set", func(w http.ResponseWriter, r *http.Request) {
		value := r.URL.Query().Get("value")
		if value == "" {
			value = "test-value"
		}
		sessionManager.Put(r.Context(), "test_key", value)
		w.Header().Set(handler.HeaderContentType, "text/plain; charset=utf-8")
		_, _ = fmt.Fprintf(w, "Session value set: %s\n", value)
	})

	r.Get("/session/get", func(w http.ResponseWriter, r *http.Request) {
		value := sessionManager.GetString(r.Context(), "test_key")
		w.Header().Set(handler.HeaderContentType, "text/plain; charset=utf-8")
		if value == "" {
			_, _ = fmt.Fprintln(w, "No session value found")
		} else {
			_, _ = fmt.Fprintf(w, "Session value: %s\n", value)
		}
	})
}

func configureFrontend404(r chi.Router, frontendHandler *handler.FrontendHandler, moduleRegistry *module.Registry) {
	// Chi gives this fallback to mounted routers that have no 404 handler.
	// Look up aliases on module mounts and keep the default plain 404 for misses.
	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		if module.IsPublicRouteRequest(req) && frontendHandler.RedirectRequestedPageAlias(w, req) {
			return
		}
		http.NotFound(w, req)
	})
	frontendHandler.SetNonPage404Namespace(func(segment string) bool {
		if public, classified := frontend404Segments[segment]; classified {
			return !public
		}
		return moduleRegistry.HasPublicRouteSegment(segment)
	})
}

func isAPIv2Write(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// limitAPIv2RequestBody caps writes before huma parses them. Only multipart
// uploads get the larger budget so the JSON decoder never sees oversized input.
func limitAPIv2RequestBody(next http.Handler) http.Handler {
	const (
		maxV2MultipartBodyBytes int64 = 100 << 20 // 100 MiB
		maxV2JSONBodyBytes      int64 = 1 << 20   // 1 MiB
	)
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if isAPIv2Write(req.Method) {
			limit := maxV2JSONBodyBytes
			if strings.HasPrefix(req.Header.Get("Content-Type"), "multipart/") {
				limit = maxV2MultipartBodyBytes
			}
			req.Body = http.MaxBytesReader(w, req.Body, limit)
		}
		next.ServeHTTP(w, req)
	})
}

func useAPIv2Middleware(r chi.Router, db *sql.DB) {
	apiV2RateLimiter := middleware.NewGlobalRateLimiter(100, 200)
	r.Use(apiV2RateLimiter.Middleware())
	r.Use(limitAPIv2RequestBody)
	// Auth is required for write methods and for the authenticated-only
	// /auth meta endpoint; other GETs accept unauthenticated calls and
	// apply published-only visibility instead. Using ConditionalAPIKeyAuth
	// preserves the specific rejection reasons (expired, IP policy, slot
	// saturation, etc.) that OptionalAPIKeyAuth swallowed, while still
	// allowing public reads of /api/v2/{status,pages,media,tags,categories}.
	r.Use(middleware.ConditionalAPIKeyAuth(db, func(req *http.Request) bool {
		return isAPIv2Write(req.Method) || req.URL.Path == "/api/v2/auth"
	}))
	// Per-API-key throttle on mutation routes only. v1 applied this limiter
	// to the protected write group; applying it to reads (GET /pages, etc.)
	// would break legitimate authenticated bulk-read flows that key-holders
	// rely on. The global IP limiter above still caps unauthenticated and
	// read-side abuse.
	writeThrottle := middleware.APIRateLimit(10, 20)
	r.Use(func(next http.Handler) http.Handler {
		throttled := writeThrottle(next)
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if isAPIv2Write(req.Method) {
				throttled.ServeHTTP(w, req)
			} else {
				next.ServeHTTP(w, req)
			}
		})
	})
}

// oauthEndpoints are the OAuth authorization server handlers.
type oauthEndpoints interface {
	Discovery(http.ResponseWriter, *http.Request)
	ProtectedResourceMetadata() http.Handler
	Token(http.ResponseWriter, *http.Request)
	Revoke(http.ResponseWriter, *http.Request)
	Register(http.ResponseWriter, *http.Request)
}

// registerOAuthRoutes mounts the OAuth authorization server. Every route but
// revocation answers only while mcpActive reports the MCP module active:
// /api/mcp is the only resource the server protects, so with the module off
// there is nothing to authorize, register a client for or issue a token for,
// and an unauthenticated request must not reach client registration or the
// client metadata fetch (2026-11-03 audit A-13). Revocation stays available
// so a client can still retire the tokens it holds.
func registerOAuthRoutes(r chi.Router, s oauthEndpoints, authorize http.HandlerFunc, mcpActive func(*http.Request) (bool, error),
	apiLimit, htmlLimit, csrf func(http.Handler) http.Handler) {
	gate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			active, err := mcpActive(req)
			if err != nil {
				slog.Error("failed to check whether the MCP module is active", "error", err)
				http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
				return
			}
			if !active {
				http.NotFound(w, req)
				return
			}
			next.ServeHTTP(w, req)
		})
	}
	r.Group(func(r chi.Router) {
		r.Use(apiLimit)
		r.Post("/oauth/revoke", s.Revoke)
		r.Group(func(r chi.Router) {
			r.Use(gate)
			r.Get("/.well-known/oauth-authorization-server", s.Discovery)
			r.Handle(oauth.MetadataPath, s.ProtectedResourceMetadata())
			r.Post("/oauth/token", s.Token)
			r.Post("/oauth/register", s.Register)
		})
	})
	r.With(htmlLimit, gate, csrf).Get("/oauth/authorize", authorize)
	r.With(htmlLimit, gate, csrf).Post("/oauth/authorize", authorize)
}

func registerPreviewRoutes(r chi.Router, h *handler.FrontendHandler) {
	r.Route("/preview", func(pr chi.Router) {
		pr.Get("/pages/{id}/revisions/{revision}", h.PreviewSession)
		limiter := middleware.NewGlobalRateLimiter(2, 20)
		pr.With(limiter.HTMLMiddleware()).Get("/share", h.PreviewShareLanding)
		pr.With(limiter.HTMLMiddleware()).Post("/share/open", h.PreviewShare)
		pr.Get("/", http.NotFound)
		pr.NotFound(http.NotFound)
	})
	r.Get("/{lang}/preview/pages/{id}/revisions/{revision}", h.PreviewSession)
}

// registerFrontendRoutes registers common frontend public routes on the given router.
func registerFrontendRoutes(r chi.Router, h *handler.FrontendHandler) {
	for _, feed := range []struct {
		filename string
		handler  http.HandlerFunc
	}{
		{"rss.xml", h.RSSFeed},
		{"atom.xml", h.AtomFeed},
	} {
		for _, feedRoute := range []string{"/" + feed.filename, "/{taxonomy:category|tag}/{slug}/" + feed.filename} {
			r.Get(feedRoute, feed.handler)
			r.Head(feedRoute, feed.handler)
		}
	}
	r.Get(handler.RouteRoot, h.Home)
	r.Get(handler.RouteSuffixSearch, h.Search)
	r.Get(handler.RouteBlog, h.Blog)
	r.Get(handler.RouteCategorySlug, h.Category)
	r.Get(handler.RouteTagSlug, h.Tag)
	r.Get(handler.RoutePageByID, h.PageByID)
	r.Get(handler.RouteParamSlug, h.Page)

	// Legacy blog tag URL redirect: /blog/tag/{slug} -> /tag/{slug}
	r.Get("/blog/tag/{slug}", func(w http.ResponseWriter, req *http.Request) {
		slug := chi.URLParam(req, "slug")
		// Validate slug to prevent open URL redirect (CWE-601)
		if !util.IsValidSlug(slug) {
			http.NotFound(w, req)
			return
		}

		// Build target URL
		var targetPath string
		lang := middleware.GetLanguagePrefix(req)
		if lang != "" {
			// Validate language code to prevent open URL redirect (CWE-601)
			if !util.IsValidLangCode(lang) {
				http.NotFound(w, req)
				return
			}
			targetPath = "/" + lang + "/tag/" + slug
		} else {
			targetPath = "/tag/" + slug
		}

		// Parse and verify URL is local (no hostname) to prevent open redirect
		target, err := url.Parse(strings.ReplaceAll(targetPath, "\\", "/"))
		if err != nil || target.Hostname() != "" {
			http.NotFound(w, req)
			return
		}
		http.Redirect(w, req, target.String(), http.StatusMovedPermanently)
	})
}

// mountLanguageAwareFrontendRoutes mounts a child router whose language
// middleware runs before endpoint selection. This lets the middleware strip a
// verified active language prefix while leaving inactive one-segment paths for
// the normal page-slug route.
func mountLanguageAwareFrontendRoutes(
	r chi.Router,
	languageMiddleware func(http.Handler) http.Handler,
	configure func(chi.Router),
) {
	frontendRouter := chi.NewRouter()
	frontendRouter.Use(languageMiddleware)
	configure(frontendRouter)
	r.Mount(handler.RouteRoot, frontendRouter)
}

// frontend404Segments classifies core, non-private route namespaces. Module
// namespaces come from the routes registered by the module registry.
// TestTopLevelRoutesClassifyFrontend404s keeps this policy in step with routing.
var frontend404Segments = map[string]bool{
	"blog": true, "category": true, "forms": true, "page": true, "search": true, "tag": true,
	".well-known": false, "atom.xml": false, "csp-report": false, "favicon.ico": false,
	"health": false, "language": false, "login": false, "logout": false, "robots.txt": false,
	"rss.xml": false, "session": false, "sitemap.xml": false, "static": false, "themes": false, "uploads": false,
}

func logSeedingSecuritySignals(ctx context.Context, cfg *config.Config, events *service.EventService, hasDefaultAdminCreds bool) {
	if cfg == nil || events == nil {
		return
	}

	// LogEvent logs a failed write itself, naming the event.
	if cfg.DoSeed {
		_ = events.LogSecurityEvent(ctx, "warning", "Database seeding is enabled", nil, "", "", map[string]any{
			"environment":   cfg.Env,
			"seed_enabled":  true,
			"default_admin": store.DefaultAdminEmail,
		})
	}

	if hasDefaultAdminCreds {
		_ = events.LogSecurityEvent(ctx, "warning", "Default seeded admin credentials are still active", nil, "", "", map[string]any{
			"environment":   cfg.Env,
			"default_admin": store.DefaultAdminEmail,
		})
	}
}

// parseCommand routes argv (excluding the program name). A leading "-" or an
// unknown token keeps the legacy serve behavior, so bare `ocms`, `ocms -version`,
// and systemd/Docker invocations are unaffected.
func parseCommand(args []string) (cmd string, rest []string) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return "serve", args
	}
	switch args[0] {
	case "init":
		return "init", args[1:]
	case "migrate":
		return "migrate", args[1:]
	case "mfa-reset":
		return "mfa-reset", args[1:]
	case "serve":
		return "serve", args[1:]
	default:
		return "serve", args
	}
}

func main() {
	// Subcommand dispatch. "init" scaffolds, "migrate" runs migrations and
	// "mfa-reset" removes an account's second factor, then each exits; "serve" (the default) falls through to the normal flag
	// parsing and run() path below.
	switch cmd, rest := parseCommand(os.Args[1:]); cmd {
	case "init":
		if err := runInit(rest); err != nil {
			slog.Error("init failed", "error", err)
			os.Exit(1)
		}
		return
	case "migrate":
		if err := runMigrate(rest); err != nil {
			slog.Error("migrate failed", "error", err)
			os.Exit(1)
		}
		return
	case "mfa-reset":
		if err := runMFAReset(rest); err != nil {
			slog.Error("mfa-reset failed", "error", err)
			os.Exit(1)
		}
		return
	case "serve":
		os.Args = append([]string{os.Args[0]}, rest...)
	}

	// Parse CLI flags
	showVersion := flag.Bool("version", false, "Show version information")
	flag.BoolVar(showVersion, "v", false, "Show version information (shorthand)")
	openBrowser := flag.Bool("open", false, "Open the website and admin URLs in a browser (local development only)")
	showHelp := flag.Bool("help", false, "Show help information")
	flag.BoolVar(showHelp, "h", false, "Show help information (shorthand)")

	flag.Usage = func() {
		_, _ = fmt.Fprintf(os.Stderr, "oCMS - Open Content Management System\n\n")
		_, _ = fmt.Fprintf(os.Stderr, "Usage: %s [command] [options]\n\n", os.Args[0])
		_, _ = fmt.Fprintf(os.Stderr, "Commands:\n")
		_, _ = fmt.Fprintf(os.Stderr, "  init <dir>    Scaffold a new site directory (.env + data dirs) and exit\n")
		_, _ = fmt.Fprintf(os.Stderr, "  migrate <cmd> Run database migrations (up, down, status, version) and exit\n")
		_, _ = fmt.Fprintf(os.Stderr, "  mfa-reset <email>  Remove an account's two-factor authentication and exit\n")
		_, _ = fmt.Fprintf(os.Stderr, "  serve         Start the server (default when no command is given)\n\n")
		_, _ = fmt.Fprintf(os.Stderr, "Options:\n")
		flag.PrintDefaults()
		_, _ = fmt.Fprintf(os.Stderr, "\nEnvironment Variables:\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_SESSION_SECRET    Session encryption key (required, min 32 bytes)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_MFA_KEY           Secret that seals authenticator-app secrets (min 32 bytes; unset disables authenticator apps)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REQUIRE_MFA       Require a second factor for every account (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_DB_PATH           SQLite database path (default: ./data/ocms.db)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_SERVER_PORT       Server port (default: 8080)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_ENV               Environment: development|staging|production (default: production, with the same hardening in staging)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REQUIRE_FORM_CAPTCHA  Require captcha for all public forms (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_WEBHOOK_FORM_DATA_MODE  form.submitted payload mode: redacted|none|full (default: redacted)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REQUIRE_WEBHOOK_FORM_DATA_MINIMIZATION  Reject production startup when webhook payload mode is full (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_CUSTOM_DIR        Custom content directory (default: ./custom)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_ACTIVE_THEME      Active theme name (default: default)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REDIS_URL         Redis URL for distributed caching (optional)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_TRUSTED_PROXIES   Comma-separated trusted proxy CIDRs/IPs (optional)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REQUIRE_TRUSTED_PROXIES  Reject production startup when trusted proxies are not configured (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_API_ALLOWED_CIDRS Comma-separated CIDRs/IPs allowed for API key access (optional)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REQUIRE_API_ALLOWED_CIDRS  Reject API key auth when global source CIDRs are not configured (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REQUIRE_API_KEY_EXPIRY  Reject API keys without expiration (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REQUIRE_API_KEY_SOURCE_CIDRS  Reject API keys without per-key CIDR restrictions (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REVOKE_API_KEY_ON_SOURCE_IP_CHANGE  Deactivate API keys when source IP changes without per-key CIDRs (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_API_KEY_MAX_TTL_DAYS  Maximum API key lifetime in days (0 disables, default: 0; production default when unset: 90)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_EMBED_ALLOWED_ORIGINS   Comma-separated allowed origins for embed proxy routes (optional)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_EMBED_ALLOWED_UPSTREAM_HOSTS   Comma-separated allowed hosts for embed provider endpoints (optional)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REQUIRE_EMBED_ALLOWED_ORIGINS  Reject production startup when embed proxy is active without origin allowlist (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REQUIRE_EMBED_ALLOWED_UPSTREAM_HOSTS  Reject production startup when embed proxy is active without upstream host allowlist (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_EMBED_PROXY_TOKEN   Secret used to issue short-lived signed embed proxy tokens\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REQUIRE_EMBED_PROXY_TOKEN  Enforce embed proxy token requirement outside production as well (default: false)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REQUIRE_HTTPS_OUTBOUND  Require HTTPS for outbound integration URLs (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_WEBHOOK_ALLOWED_HOSTS   Comma-separated allowed destination hosts for webhooks (optional)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REQUIRE_WEBHOOK_ALLOWED_HOSTS  Reject production startup when active webhooks exist without destination host allowlist (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_SANITIZE_PAGE_HTML  Sanitize page HTML on save and before rendering to visitors (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REQUIRE_SANITIZE_PAGE_HTML  Reject production startup when page HTML sanitization is disabled (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_BLOCK_SUSPICIOUS_PAGE_HTML  Reject page writes with suspicious HTML markup (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "  OCMS_REQUIRE_BLOCK_SUSPICIOUS_PAGE_HTML  Reject production startup when suspicious page markup blocking is disabled (default: false; production default when unset: true)\n")
		_, _ = fmt.Fprintf(os.Stderr, "\nFor more information, see: https://github.com/olegiv/ocms-go\n")
	}

	flag.Parse()

	// Handle -h/-help flag
	if *showHelp {
		flag.Usage()
		os.Exit(0)
	}

	// Handle -v/-version flag
	if *showVersion {
		_, _ = fmt.Printf("ocms %s (commit: %s, built: %s)\n", appVersion, appGitCommit, appBuildTime)
		os.Exit(0)
	}

	if err := run(*openBrowser, nil); err != nil {
		var logged loggedRunError
		if !errors.As(err, &logged) {
			slog.Error("application exited with error", "error", err)
		}
		os.Exit(1)
	}
}

// shutdownTimeout is how long a stop waits for requests in flight before the
// remaining connections are closed.
const shutdownTimeout = 30 * time.Second

// handlerDrainTimeout is the longest a stop then waits for handlers still
// running, which the request timeout or a forced close can leave behind, so
// they can finish before run's deferred cleanup closes the database; any
// still running after it are logged and the cleanup proceeds.
const handlerDrainTimeout = 5 * time.Second

// cleanupTimeout bounds the shutdown steps run's deferred cleanup takes after
// the server has stopped (module shutdowns, the webhook dispatcher, the
// scheduler, the cache), so the process exits within a deployment's stop
// grace period: the modules' module.ShutdownTimeout and three seconds for
// the other steps.
const cleanupTimeout = module.ShutdownTimeout + 3*time.Second

// eventLogCloseTimeout is how long the Event Log writer gets to write what is
// queued at exit. It follows the shutdown steps outside their budget, so a
// step that overran the budget cannot leave it no time.
const eventLogCloseTimeout = 3 * time.Second

// cleanupBudget shares a time limit among run's deferred shutdown steps: the
// clock starts with the first step, and each waits only for what is left
// (at least minCleanupWait). A step still running then, or one that panics,
// is logged and left behind, so the steps after it and the exit go ahead.
type cleanupBudget struct {
	limit    time.Duration
	once     sync.Once
	deadline time.Time
}

// minCleanupWait is the least a shutdown step is waited for, so quick steps
// after a spent budget still finish.
const minCleanupWait = 100 * time.Millisecond

// within runs the named step and waits for it until the budget runs out.
func (b *cleanupBudget) within(name string, step func()) {
	b.once.Do(func() { b.deadline = time.Now().Add(b.limit) })
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if p := recover(); p != nil {
				slog.Error("shutdown step panicked; continuing", "step", name, "panic", p, "stack", string(debug.Stack()))
			}
		}()
		step()
	}()
	timer := time.NewTimer(max(time.Until(b.deadline), minCleanupWait))
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		slog.Warn("shutdown step did not finish within the cleanup budget; continuing", "step", name, "budget", b.limit)
	}
}

// stopPolicy says how serveUntilStopped stops the server.
type stopPolicy struct {
	// timeout is how long Shutdown waits for connections to go idle before
	// the remaining ones are closed.
	timeout time.Duration
	// drain is how long it then waits for inflight to drop to zero.
	drain time.Duration
	// inflight counts the running handlers. middleware.Timeout runs each
	// handler in a goroutine of its own and stops waiting for it when the
	// request times out or its connection closes, so the count comes from
	// countInFlight, registered right after Timeout.
	inflight *atomic.Int64
}

// countInFlight counts the handlers running in inflight. Registered right
// after middleware.Timeout, it runs in the goroutine Timeout starts for the
// work, so the count includes handlers Timeout no longer waits for.
func countInFlight(inflight *atomic.Int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			inflight.Add(1)
			defer inflight.Add(-1)
			next.ServeHTTP(w, r)
		})
	}
}

// recordServerEvent writes a server lifecycle event to the Event Log;
// LogEvent logs a failed write itself, naming the event.
func recordServerEvent(events *service.EventService, message string, metadata map[string]any) {
	_ = events.LogSystemEvent(context.Background(), model.EventLevelInfo, message, nil, "", "", metadata)
}

// serveUntilStopped serves on listener until quit receives a signal or the
// server fails. It runs started alongside, once Serve has begun (the
// listener is already bound, so connections made meanwhile queue), and
// waits for it before returning; a slow started does not delay a stop. On a
// signal it shuts the server down gracefully, waiting up to stop.timeout
// for connections to go idle, then closes the ones still open: a handler's
// next read or write fails, and once its request body has been read its
// context is cancelled. Either way it then waits up to stop.drain for the
// handlers counted in stop.inflight to return, logging any still running.
// It returns nil, or the shutdown or serve error. A server that fails first
// is returned as it is, without a shutdown.
func serveUntilStopped(srv *http.Server, listener net.Listener, quit <-chan os.Signal, stop stopPolicy, started func()) error {
	// Serve's failure, if any, is sent before the channel closes; after
	// Shutdown, Serve returns http.ErrServerClosed and the channel closes
	// with nothing in it.
	serveErr := make(chan error, 1)
	go func() {
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
		close(serveErr)
	}()
	startedDone := make(chan struct{})
	go func() {
		defer close(startedDone)
		started()
	}()
	defer func() { <-startedDone }()
	return waitForStop(quit, serveErr, func() error {
		slog.Info("shutting down server...")
		ctx, cancel := context.WithTimeout(context.Background(), stop.timeout)
		defer cancel()
		err := srv.Shutdown(ctx)
		if err != nil {
			err = errors.Join(err, srv.Close())
		}
		if !waitForHandlers(stop.inflight, stop.drain) {
			slog.Warn("requests still running after the server stopped", "requests", stop.inflight.Load())
		}
		return err
	})
}

// waitForHandlers waits up to limit for active to drop to zero and reports
// whether it did. A nil counter counts nothing.
func waitForHandlers(active *atomic.Int64, limit time.Duration) bool {
	if active == nil {
		return true
	}
	deadline := time.Now().Add(limit)
	for active.Load() > 0 {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

// waitForStop blocks until a stop signal arrives or the server fails.
// serveErr carries Serve's failure, if any, and closes once Serve returns. A
// failure that comes first is returned as it is, without a shutdown.
// Otherwise (a signal, or serveErr closing empty) waitForStop calls shutdown
// and returns its error wrapped; if shutdown succeeds it waits for serveErr
// and returns the failure it carried, so a failure that arrived together
// with the signal never exits as a clean stop.
func waitForStop(quit <-chan os.Signal, serveErr <-chan error, shutdown func() error) error {
	select {
	case <-quit:
	case err := <-serveErr:
		if err != nil {
			return err
		}
	}
	if err := shutdown(); err != nil {
		return fmt.Errorf("server shutdown: %w", err)
	}
	return <-serveErr
}

// loggedRunError marks a run failure that run has already logged.
type loggedRunError struct{ error }

func (e loggedRunError) Unwrap() error { return e.error }

// logRunFailure logs *runErr once and marks it as logged. run defers it so
// the failure is logged while the error log file and the event log are still
// open, before run's deferred closes shut them.
func logRunFailure(runErr *error) {
	var logged loggedRunError
	if *runErr == nil || errors.As(*runErr, &logged) {
		return
	}
	slog.Error("application exited with error", "error", *runErr)
	*runErr = loggedRunError{*runErr}
}

// parseLogLevel converts a log level string to slog.Level.
func parseLogLevel(level string) slog.Level {
	switch level {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func auditRequiredFormCaptchaPosture(ctx context.Context, db *sql.DB, hooks *module.HookRegistry, verifierEnabled bool) error {
	if hooks == nil || !hooks.HasHandlers(hcaptcha.HookFormCaptchaVerify) {
		return fmt.Errorf(
			"refusing to start in production: OCMS_REQUIRE_FORM_CAPTCHA is enabled but captcha verification is unavailable",
		)
	}
	if !verifierEnabled {
		return fmt.Errorf(
			"refusing to start in production: OCMS_REQUIRE_FORM_CAPTCHA is enabled but captcha verifier is not fully configured",
		)
	}

	const query = `
		SELECT COUNT(*)
		FROM forms f
		WHERE f.is_active = 1
		  AND NOT EXISTS (
		  	SELECT 1
		  	FROM form_fields ff
		  	WHERE ff.form_id = f.id
		  	  AND ff.type = 'captcha'
		  )
	`

	var formsMissingCaptcha int
	if err := db.QueryRowContext(ctx, query).Scan(&formsMissingCaptcha); err != nil {
		return fmt.Errorf("auditing form captcha posture: %w", err)
	}

	if formsMissingCaptcha > 0 {
		return fmt.Errorf(
			"refusing to start in production: %d active public form(s) are missing a captcha field while OCMS_REQUIRE_FORM_CAPTCHA is enabled",
			formsMissingCaptcha,
		)
	}

	return nil
}

func auditRequiredHTTPSOutboundPosture(ctx context.Context, db *sql.DB) error {
	countNonHTTPS := func(query string) (int, error) {
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			return 0, err
		}
		defer func() { _ = rows.Close() }()

		invalid := 0
		for rows.Next() {
			var rawURL string
			if err := rows.Scan(&rawURL); err != nil {
				return 0, err
			}
			parsed, err := url.Parse(strings.TrimSpace(rawURL))
			if err != nil || !strings.EqualFold(parsed.Scheme, "https") || strings.TrimSpace(parsed.Host) == "" {
				invalid++
			}
		}

		if err := rows.Err(); err != nil {
			return 0, err
		}
		return invalid, nil
	}

	invalidWebhooks, err := countNonHTTPS(`SELECT url FROM webhooks WHERE is_active = 1`)
	if err != nil {
		return fmt.Errorf("auditing webhook HTTPS posture: %w", err)
	}

	invalidTasks, err := countNonHTTPS(`SELECT url FROM scheduled_tasks WHERE is_active = 1`)
	if err != nil {
		return fmt.Errorf("auditing scheduler HTTPS posture: %w", err)
	}

	if invalidWebhooks > 0 || invalidTasks > 0 {
		return fmt.Errorf(
			"refusing to start in production: OCMS_REQUIRE_HTTPS_OUTBOUND is enabled but %d active webhook(s) and %d active scheduled task(s) use non-HTTPS URLs",
			invalidWebhooks,
			invalidTasks,
		)
	}

	return nil
}

func isMissingEmbedSettingsTable(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such table") && strings.Contains(msg, "embed_settings")
}

var errEmbedDNSUnavailable = errors.New("refusing to start in production: DNS lookup failed during embed HTTPS validation")

func auditRequiredEmbedHTTPSPosture(ctx context.Context, db *sql.DB) error {
	// DNS can lag behind network-online.target at boot. Close the query
	// before waiting, then repeat the complete check. Three 5s lookups
	// plus 4s and 8s waits fit inside the 30s deployment health window.
	for attempt := 0; ; attempt++ {
		err := auditEmbedHTTPSOnce(ctx, db)
		if !errors.Is(err, errEmbedDNSUnavailable) || attempt == 2 {
			return err
		}
		delay := 4 * time.Second << attempt
		slog.WarnContext(ctx, "DNS unavailable during embed HTTPS validation, retrying", "delay", delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func auditEmbedHTTPSOnce(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `SELECT provider, settings FROM embed_settings WHERE is_enabled = 1`)
	if err != nil {
		if isMissingEmbedSettingsTable(err) {
			return nil
		}
		return fmt.Errorf("auditing embed HTTPS posture: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var invalidCount int
	for rows.Next() {
		var providerID string
		var rawSettings string
		if err := rows.Scan(&providerID, &rawSettings); err != nil {
			return fmt.Errorf("auditing embed HTTPS posture: %w", err)
		}

		// Current built-in outbound embed provider is Dify.
		if providerID != "dify" {
			continue
		}

		var settings map[string]any
		if err := json.Unmarshal([]byte(rawSettings), &settings); err != nil {
			invalidCount++
			continue
		}

		apiEndpoint, _ := settings["api_endpoint"].(string)
		apiEndpoint = strings.TrimSpace(apiEndpoint)
		parsedEndpoint, err := url.Parse(apiEndpoint)
		if err != nil || !strings.EqualFold(parsedEndpoint.Scheme, "https") || strings.TrimSpace(parsedEndpoint.Host) == "" {
			invalidCount++
			continue
		}
		if err := util.ValidateWebhookURLContext(ctx, apiEndpoint); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// Resolver errors can contain the endpoint and DNS server.
			// Keep both out of startup logs. A missing name is definitive.
			if dns, ok := errors.AsType[*net.DNSError](err); ok {
				if dns.IsNotFound {
					return errors.New("refusing to start in production: embed provider hostname not found in DNS")
				}
				return errEmbedDNSUnavailable
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return errEmbedDNSUnavailable
			}
			invalidCount++
		}
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("auditing embed HTTPS posture: %w", err)
	}

	if invalidCount > 0 {
		return fmt.Errorf(
			"refusing to start in production: OCMS_REQUIRE_HTTPS_OUTBOUND is enabled but %d active embed provider endpoint(s) are invalid or non-HTTPS",
			invalidCount,
		)
	}

	return nil
}

func parseAllowedEmbedUpstreamHosts(raw string) (map[string]struct{}, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}

	entries := strings.Split(trimmed, ",")
	allowed := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		host := strings.TrimSpace(strings.ToLower(entry))
		host = strings.Trim(host, ".")
		if host == "" {
			return nil, fmt.Errorf("embed upstream host allowlist contains empty entry")
		}
		if strings.Contains(host, "://") || strings.Contains(host, "/") {
			return nil, fmt.Errorf("invalid embed upstream host allowlist entry %q", entry)
		}
		if _, _, err := net.SplitHostPort(host); err == nil {
			return nil, fmt.Errorf("embed upstream host allowlist entry must not include port: %q", entry)
		}
		if strings.Contains(host, ":") {
			return nil, fmt.Errorf("embed upstream host allowlist entry must not include port: %q", entry)
		}

		allowed[host] = struct{}{}
	}

	return allowed, nil
}

func auditEmbedUpstreamHostPosture(ctx context.Context, db *sql.DB, allowedHosts map[string]struct{}) error {
	if len(allowedHosts) == 0 {
		return nil
	}

	rows, err := db.QueryContext(ctx, `SELECT provider, settings FROM embed_settings WHERE is_enabled = 1`)
	if err != nil {
		if isMissingEmbedSettingsTable(err) {
			return nil
		}
		return fmt.Errorf("auditing embed upstream host posture: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var invalidCount int
	for rows.Next() {
		var providerID string
		var rawSettings string
		if err := rows.Scan(&providerID, &rawSettings); err != nil {
			return fmt.Errorf("auditing embed upstream host posture: %w", err)
		}
		if providerID != "dify" {
			continue
		}

		var settings map[string]any
		if err := json.Unmarshal([]byte(rawSettings), &settings); err != nil {
			invalidCount++
			continue
		}
		apiEndpoint, _ := settings["api_endpoint"].(string)
		parsedEndpoint, err := url.Parse(strings.TrimSpace(apiEndpoint))
		if err != nil {
			invalidCount++
			continue
		}
		host := strings.Trim(strings.ToLower(parsedEndpoint.Hostname()), ".")
		if host == "" {
			invalidCount++
			continue
		}
		if _, ok := allowedHosts[host]; !ok {
			invalidCount++
		}
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("auditing embed upstream host posture: %w", err)
	}

	if invalidCount > 0 {
		return fmt.Errorf(
			"refusing to start in production: OCMS_EMBED_ALLOWED_UPSTREAM_HOSTS is configured but %d active embed provider endpoint(s) use non-allowlisted hosts",
			invalidCount,
		)
	}

	return nil
}

func auditRequiredEmbedUpstreamHostPolicyPosture(ctx context.Context, db *sql.DB, configuredHosts string) error {
	if strings.TrimSpace(configuredHosts) != "" {
		return nil
	}

	var activeEmbedProviders int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM embed_settings WHERE is_enabled = 1`).Scan(&activeEmbedProviders); err != nil {
		return fmt.Errorf("auditing embed upstream host policy posture: %w", err)
	}
	if activeEmbedProviders > 0 {
		return fmt.Errorf(
			"refusing to start in production: embed proxy is active (%d provider(s)) but OCMS_EMBED_ALLOWED_UPSTREAM_HOSTS is not configured",
			activeEmbedProviders,
		)
	}

	return nil
}

func auditWebhookAllowedHostPosture(ctx context.Context, db *sql.DB, allowedHosts map[string]struct{}) error {
	if len(allowedHosts) == 0 {
		return nil
	}

	rows, err := db.QueryContext(ctx, `SELECT url FROM webhooks WHERE is_active = 1`)
	if err != nil {
		return fmt.Errorf("auditing webhook destination host posture: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var invalidCount int
	for rows.Next() {
		var rawURL string
		if err := rows.Scan(&rawURL); err != nil {
			return fmt.Errorf("auditing webhook destination host posture: %w", err)
		}
		if err := webhook.ValidateDestinationHostPolicy(rawURL, allowedHosts, false); err != nil {
			invalidCount++
		}
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("auditing webhook destination host posture: %w", err)
	}

	if invalidCount > 0 {
		return fmt.Errorf(
			"refusing to start in production: OCMS_WEBHOOK_ALLOWED_HOSTS is configured but %d active webhook(s) use non-allowlisted destination hosts",
			invalidCount,
		)
	}

	return nil
}

func auditRequiredWebhookAllowedHostPolicyPosture(ctx context.Context, db *sql.DB, configuredHosts string) error {
	if strings.TrimSpace(configuredHosts) != "" {
		return nil
	}

	var activeWebhooks int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM webhooks WHERE is_active = 1`).Scan(&activeWebhooks); err != nil {
		return fmt.Errorf("auditing webhook destination host policy posture: %w", err)
	}
	if activeWebhooks > 0 {
		return fmt.Errorf(
			"refusing to start in production: webhook delivery is active (%d webhook(s)) but OCMS_WEBHOOK_ALLOWED_HOSTS is not configured",
			activeWebhooks,
		)
	}

	return nil
}

// The three API key posture checks below log the active keys a production
// key policy rejects instead of refusing to start. Request authentication
// already refuses those keys (internal/middleware/api.go), so stopping the
// start turned one unusable key into a site that would not start: v0.29.0
// stopped a production instance over a never-used key whose lifetime
// exceeded OCMS_API_KEY_MAX_TTL_DAYS. A database error still stops it.

// auditRequiredAPIKeyExpiryPosture logs each active API key without an
// expiry while OCMS_REQUIRE_API_KEY_EXPIRY is enabled.
func auditRequiredAPIKeyExpiryPosture(ctx context.Context, db *sql.DB) error {
	return warnPolicyAPIKeys(ctx, db, "auditing API key expiry posture",
		`SELECT id, name FROM api_keys WHERE is_active = 1 AND expires_at IS NULL`,
		"API keys without an expiration are rejected while OCMS_REQUIRE_API_KEY_EXPIRY is enabled; set an expiry or revoke them")
}

// auditRequiredAPIKeyMaxTTLPosture logs each active API key that has no
// expiry or a lifetime longer than maxTTLDays. The times are compared in
// Go: SQLite's date functions cannot read the time.Time.String() text the
// driver stored before _time_format=sqlite, so the check used to skip every
// key the app created, and the driver parses both formats.
func auditRequiredAPIKeyMaxTTLPosture(ctx context.Context, db *sql.DB, maxTTLDays int) error {
	if maxTTLDays <= 0 {
		return nil
	}

	rows, err := db.QueryContext(ctx, `SELECT id, name, created_at, expires_at FROM api_keys WHERE is_active = 1`)
	if err != nil {
		return fmt.Errorf("auditing API key max TTL posture: %w", err)
	}
	defer func() { _ = rows.Close() }()
	maxTTL := time.Duration(maxTTLDays) * 24 * time.Hour
	var keys []string
	for rows.Next() {
		var id int64
		var name string
		var created time.Time
		var expires sql.NullTime
		if err := rows.Scan(&id, &name, &created, &expires); err != nil {
			return fmt.Errorf("auditing API key max TTL posture: %w", err)
		}
		if !expires.Valid || expires.Time.Sub(created) > maxTTL {
			keys = append(keys, fmt.Sprintf("%d: %s", id, name))
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("auditing API key max TTL posture: %w", err)
	}
	if len(keys) > 0 {
		slog.Warn("API key lifetimes exceed OCMS_API_KEY_MAX_TTL_DAYS and the keys are rejected; revoke them or raise the limit",
			"keys", strings.Join(keys, "; "), "max_ttl_days", maxTTLDays)
	}
	return nil
}

// auditRequiredAPIKeySourceCIDRPosture logs each active API key without a
// source CIDR while OCMS_REQUIRE_API_KEY_SOURCE_CIDRS is enabled.
func auditRequiredAPIKeySourceCIDRPosture(ctx context.Context, db *sql.DB) error {
	return warnPolicyAPIKeys(ctx, db, "auditing API key source CIDR posture", `
		SELECT k.id, k.name
		FROM api_keys k
		WHERE k.is_active = 1
		  AND NOT EXISTS (
		  	SELECT 1
		  	FROM api_key_source_cidrs c
		  	WHERE c.api_key_id = k.id
		  )
	`, "API keys without a source CIDR restriction are rejected while OCMS_REQUIRE_API_KEY_SOURCE_CIDRS is enabled; add one or revoke them")
}

// warnPolicyAPIKeys logs message once, listing every API key query returns
// as id and name; what wraps a database error. One record per check, as the
// Event Log keeps only the first of a run of warnings with one message.
func warnPolicyAPIKeys(ctx context.Context, db *sql.DB, what, query, message string) error {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = rows.Close() }()
	var keys []string
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		keys = append(keys, fmt.Sprintf("%d: %s", id, name))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if len(keys) > 0 {
		slog.Warn(message, "keys", strings.Join(keys, "; "))
	}
	return nil
}

func auditRequiredSuspiciousPageHTMLPosture(ctx context.Context, db *sql.DB) error {
	// Reuse the same detector as the save/API blocker (security.DetectSuspiciousHTMLTokens)
	// rather than a hard-coded SQL predicate, so this startup audit never drifts
	// from the runtime coverage — every pattern the blocker rejects on save is
	// also flagged here for pre-existing pages.
	rows, err := db.QueryContext(ctx, `SELECT body FROM pages`)
	if err != nil {
		return fmt.Errorf("auditing suspicious page html posture: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var suspiciousCount int
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return fmt.Errorf("auditing suspicious page html posture: %w", err)
		}
		if len(security.DetectSuspiciousHTMLTokens(body)) > 0 {
			suspiciousCount++
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("auditing suspicious page html posture: %w", err)
	}

	if suspiciousCount > 0 {
		return fmt.Errorf(
			"refusing to start in production: found %d page(s) with suspicious HTML markers while OCMS_REQUIRE_BLOCK_SUSPICIOUS_PAGE_HTML is enabled",
			suspiciousCount,
		)
	}

	return nil
}

// initI18nFromDB updates i18n settings from database (active languages, default language).
func initI18nFromDB(ctx context.Context, queries *store.Queries) {
	activeLanguages, activeErr := queries.ListActiveLanguages(ctx)
	defaultLang, defaultErr := queries.GetDefaultLanguage(ctx)
	if activeErr != nil || defaultErr != nil {
		return
	}
	activeCodes := make([]string, 0, len(activeLanguages))
	for _, lang := range activeLanguages {
		activeCodes = append(activeCodes, lang.Code)
	}
	i18n.ConfigureLanguages(activeCodes, defaultLang.Code)
	slog.Info("i18n languages set from database", "active", activeCodes, "default", defaultLang.Code)
}

// initCacheManager creates and starts the cache manager, preloads caches.
func initCacheManager(ctx context.Context, db *sql.DB, cfg *config.Config) *cache.Manager {
	cacheConfig := cache.Config{
		Type:             "memory",
		RedisURL:         cfg.RedisURL,
		Prefix:           cfg.CachePrefix,
		DefaultTTL:       time.Duration(cfg.CacheTTL) * time.Second,
		MaxSize:          cfg.CacheMaxSize,
		CleanupInterval:  time.Minute,
		FallbackToMemory: true,
	}
	if cfg.UseRedisCache() {
		cacheConfig.Type = "redis"
	}
	cacheManager := cache.NewManagerWithConfig(store.New(db), cacheConfig)
	cacheManager.Start()

	if err := cacheManager.Preload(ctx, ""); err != nil {
		slog.Warn("failed to preload caches", "error", err)
	}
	switch {
	case cacheManager.IsRedis():
		slog.Info(handler.LogCacheManagerInit, "backend", "redis", "url", cache.SanitizeRedisURL(cfg.RedisURL))
	case cacheManager.Info().IsFallback:
		slog.Warn(handler.LogCacheManagerInit, "backend", "memory", "note", "Redis unavailable, using fallback")
	default:
		slog.Info(handler.LogCacheManagerInit, "backend", "memory")
	}

	return cacheManager
}

// registerModules registers all application modules with the registry.
func registerModules(registry *module.Registry, sentinelModule *sentinel.Module, sessionManager *scs.SessionManager, eventService *service.EventService) (*analytics_int.Module, error) {
	modules := []module.Module{
		example.New(),
		developer.New(),
		analytics_ext.New(),
		embed.New(),
		hcaptcha.New(),
		privacy.New(),
		snippets.New(),
		informer.New(),
		mcpserver.New(),
	}

	for _, mod := range modules {
		if err := registry.Register(mod); err != nil {
			return nil, fmt.Errorf("registering %s module: %w", mod.Name(), err)
		}
	}

	sentinelModule.SetSessionManager(sessionManager)
	sentinelModule.SetActiveChecker(registry)
	sentinelModule.SetEventLogger(eventService)
	if err := registry.Register(sentinelModule); err != nil {
		return nil, fmt.Errorf("registering sentinel module: %w", err)
	}

	if err := registry.Register(migrator.New()); err != nil {
		return nil, fmt.Errorf("registering migrator module: %w", err)
	}
	if err := registry.Register(dbmanager.New()); err != nil {
		return nil, fmt.Errorf("registering dbmanager module: %w", err)
	}

	internalAnalyticsModule := analytics_int.New()
	if err := registry.Register(internalAnalyticsModule); err != nil {
		return nil, fmt.Errorf("registering analytics_int module: %w", err)
	}

	// Register custom modules (self-registered via init() in custom/modules/)
	for _, mod := range module.CustomModules() {
		if err := registry.Register(mod); err != nil {
			return nil, fmt.Errorf("registering custom module %s: %w", mod.Name(), err)
		}
	}

	return internalAnalyticsModule, nil
}

// serveThemeStaticFile serves a static file from an embedded or external theme.
func serveThemeStaticFile(w http.ResponseWriter, r *http.Request, themeManager *theme.Manager) {
	themeName := chi.URLParam(r, "themeName")
	thm, err := themeManager.GetTheme(themeName)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	// Security headers for static files. Cache-Control is set only when a
	// file is served, so a 404 during a deploy is not cached for a month.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")

	// Strip the prefix to get the requested file path
	reqPath := r.URL.Path
	prefix := fmt.Sprintf("/themes/%s/static/", themeName)
	requestedPath := strings.TrimPrefix(reqPath, prefix)
	if requestedPath == reqPath {
		http.NotFound(w, r)
		return
	}

	// Clean the path to resolve any .. sequences
	// Use path.Clean (not filepath.Clean) for URL paths - filepath.Clean uses
	// OS-specific separators (backslashes on Windows), which breaks embed.FS
	// lookups that require forward slashes.
	cleanPath := strings.TrimPrefix(path.Clean("/"+requestedPath), "/")

	// Reject paths that escape the static directory, are absolute or empty
	if !filepath.IsLocal(cleanPath) {
		http.NotFound(w, r)
		return
	}

	// Handle embedded vs external themes
	if thm.IsEmbedded && thm.EmbeddedFS != nil {
		serveEmbeddedThemeFile(w, r, thm.EmbeddedFS, themeName, cleanPath)
		return
	}

	// Serve from filesystem for external themes
	absStaticPath, err := filepath.Abs(thm.StaticPath)
	if err != nil {
		themeStaticFileServable(w, r, nil, err, themeName, cleanPath)
		return
	}
	absStaticPath = filepath.Clean(absStaticPath)

	absFilePath := filepath.Clean(filepath.Join(absStaticPath, cleanPath))

	// Verify containment using filepath.Rel (CodeQL-recognized pattern)
	rel, err := filepath.Rel(absStaticPath, absFilePath)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		http.NotFound(w, r)
		return
	}

	// Open the file before answering, so a file the server cannot read is a
	// logged 500 rather than a silent 403 from the file server.
	file, err := os.Open(absFilePath) // #nosec G304 -- contained in the theme's static directory above
	if err != nil {
		themeStaticFileServable(w, r, nil, err, themeName, cleanPath)
		return
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if !themeStaticFileServable(w, r, info, err, themeName, cleanPath) || info == nil {
		return
	}
	w.Header().Set("Cache-Control", themeStaticCacheControl)
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
}

// themeStaticCacheControl is the Cache-Control header of a served theme file.
const themeStaticCacheControl = "public, max-age=2592000"

// serveEmbeddedThemeFile serves static/<file> from an embedded theme's file
// system; themeStaticFileServable answers anything that cannot be served.
func serveEmbeddedThemeFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, themeName, file string) {
	embeddedPath := "static/" + file
	info, err := fs.Stat(fsys, embeddedPath)
	if !themeStaticFileServable(w, r, info, err, themeName, file) {
		return
	}
	data, err := fs.ReadFile(fsys, embeddedPath)
	if err != nil {
		themeStaticFileServable(w, r, nil, err, themeName, file)
		return
	}
	w.Header().Set("Cache-Control", themeStaticCacheControl)
	w.Header().Set("Content-Type", handler.ContentTypeByExtension(file))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

// themeStaticFileServable reports whether a theme static file whose lookup
// returned info and err can be served, and answers the request when it
// cannot. A missing file, a directory or a path the file system refuses
// (invalid UTF-8, a NUL byte, an overlong name) is a 404: anyone can request
// those. Any other error, such as a file or directory the server may not
// read, is logged and answered with an uncached 500, so a broken deployment
// is not mistaken for a missing asset.
func themeStaticFileServable(w http.ResponseWriter, r *http.Request, info fs.FileInfo, err error, themeName, file string) bool {
	switch {
	case err == nil && info != nil && !info.IsDir():
		return true
	case err == nil, errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrInvalid),
		errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.EINVAL),
		errors.Is(err, syscall.ENAMETOOLONG), errors.Is(err, syscall.EILSEQ):
		http.NotFound(w, r)
	default:
		slog.Error("failed to read theme static file", "error", err, "theme", themeName, "file", file)
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
	}
	return false
}

// runPostModulePostureAudits runs production security posture checks that depend on module state.
func runPostModulePostureAudits(ctx context.Context, cfg *config.Config, db *sql.DB, moduleRegistry *module.Registry, hookRegistry *module.HookRegistry) error {
	if !cfg.IsProductionLike() {
		return nil
	}
	if cfg.RequireEmbedAllowedOrigins && strings.TrimSpace(cfg.EmbedAllowedOrigins) == "" {
		var activeEmbedProviders int
		err := db.QueryRow(`SELECT COUNT(*) FROM embed_settings WHERE is_enabled = 1`).Scan(&activeEmbedProviders)
		if err != nil {
			return fmt.Errorf("auditing embed origin policy posture: %w", err)
		}
		if activeEmbedProviders > 0 {
			return fmt.Errorf(
				"refusing to start in production: embed proxy is active (%d provider(s)) but OCMS_EMBED_ALLOWED_ORIGINS is not configured",
				activeEmbedProviders,
			)
		}
	}
	if cfg.RequireEmbedAllowedUpstreamHosts {
		if err := auditRequiredEmbedUpstreamHostPolicyPosture(ctx, db, cfg.EmbedAllowedUpstreamHosts); err != nil {
			return err
		}
	}
	if cfg.RequireHTTPSOutbound {
		if err := auditRequiredHTTPSOutboundPosture(ctx, db); err != nil {
			return err
		}
		if err := auditRequiredEmbedHTTPSPosture(ctx, db); err != nil {
			return err
		}
	}
	if cfg.RequireFormCaptcha {
		captchaVerifierEnabled := false
		if mod, ok := moduleRegistry.Get("hcaptcha"); ok {
			if captchaMod, ok := mod.(*hcaptcha.Module); ok {
				captchaVerifierEnabled = captchaMod.IsEnabled()
			}
		}
		if err := auditRequiredFormCaptchaPosture(ctx, db, hookRegistry, captchaVerifierEnabled); err != nil {
			return err
		}
	}
	if cfg.RequireMigratorAllowedDBHosts &&
		strings.TrimSpace(cfg.MigratorAllowedDBHosts) == "" &&
		moduleRegistry.IsActive("migrator") {
		return fmt.Errorf(
			"refusing to start in production: migrator module is active but OCMS_MIGRATOR_ALLOWED_DB_HOSTS is not configured",
		)
	}
	return nil
}

// runPreModulePostureAudits runs production security posture checks that don't depend on modules.
func runPreModulePostureAudits(
	ctx context.Context,
	cfg *config.Config,
	db *sql.DB,
	hasDefaultAdminCreds bool,
	allowedEmbedUpstreamHosts map[string]struct{},
	allowedWebhookHosts map[string]struct{},
) error {
	if !cfg.IsProductionLike() {
		return nil
	}
	if hasDefaultAdminCreds {
		return fmt.Errorf(
			"refusing to start outside development: default seeded admin credentials are still active for %s; rotate credentials before startup",
			store.DefaultAdminEmail,
		)
	}
	if cfg.RequireBlockSuspiciousPageHTML {
		if err := auditRequiredSuspiciousPageHTMLPosture(ctx, db); err != nil {
			return err
		}
	}
	if cfg.RequireAPIKeyExpiry {
		if err := auditRequiredAPIKeyExpiryPosture(ctx, db); err != nil {
			return err
		}
	}
	if cfg.APIMaxTTLDays > 0 {
		if err := auditRequiredAPIKeyMaxTTLPosture(ctx, db, cfg.APIMaxTTLDays); err != nil {
			return err
		}
	}
	if cfg.RequireAPIKeySourceCIDRs {
		if err := auditRequiredAPIKeySourceCIDRPosture(ctx, db); err != nil {
			return err
		}
	}
	if len(allowedEmbedUpstreamHosts) > 0 {
		if err := auditEmbedUpstreamHostPosture(ctx, db, allowedEmbedUpstreamHosts); err != nil {
			return err
		}
	}
	if cfg.RequireWebhookAllowedHosts {
		if err := auditRequiredWebhookAllowedHostPolicyPosture(ctx, db, cfg.WebhookAllowedHosts); err != nil {
			return err
		}
	}
	if len(allowedWebhookHosts) > 0 {
		if err := auditWebhookAllowedHostPosture(ctx, db, allowedWebhookHosts); err != nil {
			return err
		}
	}
	return nil
}

// configureMiddlewareDefaults applies middleware security settings from configuration.
func configureMiddlewareDefaults(cfg *config.Config) error {
	if err := middleware.ConfigureTrustedProxies(cfg.TrustedProxies); err != nil {
		return fmt.Errorf("configuring trusted proxies: %w", err)
	}
	if err := middleware.ConfigureAPIAllowedCIDRs(cfg.APIAllowedCIDRs); err != nil {
		return fmt.Errorf("configuring API allowed CIDRs: %w", err)
	}
	if strings.TrimSpace(cfg.APIAllowedCIDRs) != "" {
		slog.Info("API source CIDR allowlist enabled")
	}
	middleware.SetRequireAPIAllowedCIDRs(cfg.RequireAPIAllowedCIDRs)
	if cfg.RequireAPIAllowedCIDRs {
		slog.Info("API global source CIDR requirement enabled")
	}
	middleware.SetRequireAPIKeyExpiry(cfg.RequireAPIKeyExpiry)
	if cfg.RequireAPIKeyExpiry {
		slog.Info("API key expiry enforcement enabled")
	}
	middleware.SetRequireAPIKeySourceCIDRs(cfg.RequireAPIKeySourceCIDRs)
	if cfg.RequireAPIKeySourceCIDRs {
		slog.Info("API key per-key source CIDR enforcement enabled")
	}
	middleware.SetRevokeAPIKeyOnSourceIPChange(cfg.RevokeAPIKeyOnSourceIPChange)
	if cfg.RevokeAPIKeyOnSourceIPChange {
		slog.Info("API key source IP anomaly auto-revocation enabled")
	}
	middleware.SetAPIKeyMaxTTLDays(cfg.APIMaxTTLDays)
	if cfg.APIMaxTTLDays > 0 {
		slog.Info("API key max lifetime policy enabled", "max_ttl_days", cfg.APIMaxTTLDays)
	}
	util.SetRequireHTTPSOutbound(cfg.RequireHTTPSOutbound)
	scheduler.SetRequireHTTPSOutbound(cfg.RequireHTTPSOutbound)
	if cfg.RequireHTTPSOutbound {
		slog.Info("HTTPS-only outbound URL policy enabled")
	}
	if err := webhook.ConfigureAllowedHosts(cfg.WebhookAllowedHosts); err != nil {
		return fmt.Errorf("configuring webhook allowed hosts: %w", err)
	}
	if strings.TrimSpace(cfg.WebhookAllowedHosts) != "" {
		slog.Info("webhook destination host allowlist enabled")
	}
	webhook.SetRequireAllowedHosts(cfg.RequireWebhookAllowedHosts)
	if cfg.RequireWebhookAllowedHosts {
		slog.Info("webhook destination host allowlist requirement enabled")
	}
	return nil
}

// logProductionSecurityWarnings logs slog warnings for disabled production security settings.
func logProductionSecurityWarnings(cfg *config.Config) {
	if !cfg.IsProductionLike() {
		return
	}
	if !cfg.RequireFormCaptcha {
		slog.Warn("production security warning: OCMS_REQUIRE_FORM_CAPTCHA is disabled")
	}
	if cfg.WebhookFormDataMode == "full" {
		slog.Warn("production security warning: OCMS_WEBHOOK_FORM_DATA_MODE=full may expose sensitive submission data to webhook endpoints")
	}
	if !cfg.RequireWebhookFormDataMinimization {
		slog.Warn("production security warning: OCMS_REQUIRE_WEBHOOK_FORM_DATA_MINIMIZATION is disabled")
	}
	if !cfg.RequireTrustedProxies {
		slog.Warn("production security warning: OCMS_REQUIRE_TRUSTED_PROXIES is disabled")
	}
	if strings.TrimSpace(cfg.APIAllowedCIDRs) == "" {
		slog.Warn("production security warning: OCMS_API_ALLOWED_CIDRS is not configured")
	}
	if !cfg.RequireAPIAllowedCIDRs {
		slog.Warn("production security warning: OCMS_REQUIRE_API_ALLOWED_CIDRS is disabled")
	}
	if !cfg.RequireAPIKeyExpiry {
		slog.Warn("production security warning: OCMS_REQUIRE_API_KEY_EXPIRY is disabled")
	}
	if !cfg.RequireAPIKeySourceCIDRs {
		slog.Warn("production security warning: OCMS_REQUIRE_API_KEY_SOURCE_CIDRS is disabled")
	}
	if !cfg.RevokeAPIKeyOnSourceIPChange {
		slog.Warn("production security warning: OCMS_REVOKE_API_KEY_ON_SOURCE_IP_CHANGE is disabled")
	}
	if cfg.APIMaxTTLDays <= 0 {
		slog.Warn("production security warning: OCMS_API_KEY_MAX_TTL_DAYS is not configured")
	}
	if strings.TrimSpace(cfg.EmbedAllowedOrigins) == "" {
		slog.Warn("production security warning: OCMS_EMBED_ALLOWED_ORIGINS is not configured")
	}
	if !cfg.RequireEmbedAllowedOrigins {
		slog.Warn("production security warning: OCMS_REQUIRE_EMBED_ALLOWED_ORIGINS is disabled")
	}
	// The database audits reject missing mandatory host lists only when
	// an embed provider or webhook is active. Until then empty lists are safe.
	if !cfg.RequireEmbedAllowedUpstreamHosts {
		if strings.TrimSpace(cfg.EmbedAllowedUpstreamHosts) == "" {
			slog.Warn("production security warning: OCMS_EMBED_ALLOWED_UPSTREAM_HOSTS is not configured")
		}
		slog.Warn("production security warning: OCMS_REQUIRE_EMBED_ALLOWED_UPSTREAM_HOSTS is disabled")
	}
	if strings.TrimSpace(cfg.EmbedProxyToken) == "" {
		slog.Warn("production security warning: OCMS_EMBED_PROXY_TOKEN is not configured; active embed proxy routes will be blocked at module init")
	}
	if !cfg.RequireHTTPSOutbound {
		slog.Warn("production security warning: OCMS_REQUIRE_HTTPS_OUTBOUND is disabled")
	}
	if !cfg.RequireWebhookAllowedHosts {
		if strings.TrimSpace(cfg.WebhookAllowedHosts) == "" {
			slog.Warn("production security warning: OCMS_WEBHOOK_ALLOWED_HOSTS is not configured")
		}
		slog.Warn("production security warning: OCMS_REQUIRE_WEBHOOK_ALLOWED_HOSTS is disabled")
	}
	if !cfg.SanitizePageHTML {
		slog.Warn("production security warning: OCMS_SANITIZE_PAGE_HTML is disabled")
	}
	if !cfg.RequireSanitizePageHTML {
		slog.Warn("production security warning: OCMS_REQUIRE_SANITIZE_PAGE_HTML is disabled")
	}
	if !cfg.BlockSuspiciousPageHTML {
		slog.Warn("production security warning: OCMS_BLOCK_SUSPICIOUS_PAGE_HTML is disabled")
	}
	if !cfg.RequireBlockSuspiciousPageHTML {
		slog.Warn("production security warning: OCMS_REQUIRE_BLOCK_SUSPICIOUS_PAGE_HTML is disabled")
	}
}

// applySiteURLOverride writes OCMS_SITE_URL into the site config, the same way
// OCMS_ACTIVE_THEME overrides the theme chosen in the admin UI.
//
// site_url is not seeded (it is absent from store.DefaultConfig), so a
// containerized deployment has no way to set it without logging into the admin
// UI — and until it is set the sitemap, the agent-discovery documents, and
// canonical/OG URLs all refuse to render. An empty OCMS_SITE_URL leaves
// whatever the admin UI holds untouched.
func applySiteURLOverride(ctx context.Context, db *sql.DB, rawURL string) error {
	siteURL := strings.TrimSpace(rawURL)
	if siteURL == "" {
		return nil
	}
	queries := store.New(db)

	parsed, err := url.Parse(siteURL)
	if err != nil {
		return fmt.Errorf("OCMS_SITE_URL is not a valid URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("OCMS_SITE_URL must use http or https, got %q", parsed.Scheme)
	}
	// Hostname(), not Host: "https://:443" parses to a non-empty Host of ":443"
	// with no hostname at all, and every generated link would point nowhere.
	if parsed.Hostname() == "" {
		return fmt.Errorf("OCMS_SITE_URL must include a hostname")
	}
	// url.Parse only checks that a port is numeric, so ":99999" survives and
	// would be baked into every canonical, sitemap and discovery link.
	if port := parsed.Port(); port != "" {
		number, perr := strconv.Atoi(port)
		if perr != nil || number < 1 || number > 65535 {
			return fmt.Errorf("OCMS_SITE_URL port %q is not in the range 1-65535", port)
		}
	}
	// Consumers build links by concatenating an absolute path onto this value —
	// internal/seo/sitemap.go:110, meta.go:351, wellknown.go:20 — so a query or
	// fragment silently swallows the path: "https://example.com?preview=1" plus
	// "/about" reads as a query, not a route.
	if parsed.RawQuery != "" || parsed.ForceQuery {
		return fmt.Errorf("OCMS_SITE_URL must not contain a query string")
	}
	if strings.Contains(siteURL, "#") {
		return fmt.Errorf("OCMS_SITE_URL must not contain a fragment")
	}
	// Credentials in the base would be published in every sitemap entry and
	// discovery document.
	if parsed.User != nil {
		return fmt.Errorf("OCMS_SITE_URL must not contain credentials")
	}

	// A path here would be advertised but not served: sitemap.xml, robots.txt,
	// /.well-known/* and /api/v2 are all registered at the router root (see run)
	// and nothing in the application mounts a base prefix, so a base of
	// https://example.com/blog publishes discovery links that 404 unless an
	// external rewrite happens to exist. Reject it rather than emit them.
	if strings.Trim(parsed.EscapedPath(), "/") != "" {
		return fmt.Errorf(
			"OCMS_SITE_URL must not contain a path (%q): routes are served from the "+
				"root and generated links would 404", parsed.EscapedPath())
	}

	// Store a canonical scheme://host base rather than the operator's exact
	// spelling. Consumers append an absolute path, and while most trim a
	// trailing slash first, some do not — internal/handler/frontend.go:1743
	// builds the security.txt Canonical as siteURL+"/.well-known/security.txt",
	// which on a value ending in "/" advertises a URL that does not identify the
	// route that served it. Normalising here fixes every consumer at once,
	// including the next one written.
	siteURL = parsed.Scheme + "://" + parsed.Host

	// Writing on every boot would churn updated_at and invalidate caches for a
	// value that has not changed. Compare the normalised form, or a value that
	// differs only by a trailing slash would be rewritten on every restart.
	if existing, gerr := queries.GetConfigByKey(ctx, model.ConfigKeySiteURL); gerr == nil &&
		existing.Value == siteURL {
		return nil
	} else if gerr != nil && !errors.Is(gerr, sql.ErrNoRows) {
		return fmt.Errorf("reading site_url config: %w", gerr)
	}

	defaultLang, err := queries.GetDefaultLanguage(ctx)
	if err != nil {
		return fmt.Errorf("getting default language for site_url: %w", err)
	}

	if _, err := queries.UpsertConfig(ctx, store.UpsertConfigParams{
		Key:          model.ConfigKeySiteURL,
		Value:        siteURL,
		Type:         model.ConfigTypeString,
		Description:  "Full site URL for canonical links and OG tags (set from OCMS_SITE_URL)",
		LanguageCode: defaultLang.Code,
		UpdatedAt:    time.Now(),
		UpdatedBy:    sql.NullInt64{Valid: false},
	}); err != nil {
		return fmt.Errorf("writing site_url config: %w", err)
	}

	slog.Info("site URL set from OCMS_SITE_URL", "site_url", siteURL)
	return nil
}

func loadModuleTemplateFuncs(renderer *render.Renderer, registry *module.Registry) {
	funcs := registry.AllTemplateFuncs()
	if len(funcs) == 0 {
		return
	}
	renderer.AddTemplateFuncs(funcs)
	if err := renderer.ReloadTemplates(); err != nil {
		slog.Warn("failed to reload admin templates with module funcs", "error", err)
	}
}

// loadActiveTheme determines and activates the appropriate theme.
func loadActiveTheme(ctx context.Context, queries *store.Queries, themeManager *theme.Manager, renderer *render.Renderer, cfg *config.Config) {
	themeManager.SetFuncMap(renderer.TemplateFuncs())
	if err := themeManager.LoadThemes(); err != nil {
		slog.Warn("failed to load themes", "error", err)
	}

	activeTheme := cfg.ActiveTheme
	if os.Getenv("OCMS_ACTIVE_THEME") != "" {
		slog.Info("active theme from environment", "theme", activeTheme)
	} else if dbConfig, err := queries.GetConfigByKey(ctx, "active_theme"); err == nil && dbConfig.Value != "" {
		activeTheme = dbConfig.Value
		slog.Info("active theme from database", "theme", activeTheme)
	}

	if themeManager.HasTheme(activeTheme) {
		if err := themeManager.SetActiveTheme(activeTheme); err != nil {
			slog.Warn("failed to set active theme", "theme", activeTheme, "error", err)
		}
	} else if themeManager.ThemeCount() > 0 {
		availableThemes := themeManager.ListThemesWithActive()
		if len(availableThemes) > 0 {
			if err := themeManager.SetActiveTheme(availableThemes[0].Name); err != nil {
				slog.Warn("failed to set fallback theme", "error", err)
			}
		}
	}
	slog.Info("theme manager initialized", "themes", themeManager.ThemeCount())
}

// loadEnvFile loads OCMS_ENV_FILE when it is set (site instance mode),
// otherwise .env in the working directory (standalone mode). Only a missing
// .env is not an error, as the environment may hold the settings. A file
// OCMS_ENV_FILE names that cannot be read, or an env file that does not
// parse, is: the settings it holds, such as the database or production
// mode, would otherwise be missing without a word.
func loadEnvFile() error {
	if envFile := os.Getenv("OCMS_ENV_FILE"); envFile != "" {
		if err := godotenv.Load(envFile); err != nil {
			return fmt.Errorf("reading OCMS_ENV_FILE %s: %w", envFile, err)
		}
		return nil
	}
	if err := godotenv.Load(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("reading .env: %w", err)
	}
	return nil
}

// loadConfig loads the configuration and parses the embed upstream and
// webhook destination host allowlists it names.
func loadConfig() (cfg *config.Config, embedUpstreamHosts, webhookHosts map[string]struct{}, err error) {
	cfg, err = config.Load()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("loading config: %w", err)
	}
	embedUpstreamHosts, err = parseAllowedEmbedUpstreamHosts(cfg.EmbedAllowedUpstreamHosts)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parsing OCMS_EMBED_ALLOWED_UPSTREAM_HOSTS: %w", err)
	}
	webhookHosts, err = webhook.ParseAllowedHosts(cfg.WebhookAllowedHosts)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parsing OCMS_WEBHOOK_ALLOWED_HOSTS: %w", err)
	}
	return cfg, embedUpstreamHosts, webhookHosts, nil
}

// openErrorLog opens the optional file that receives a copy of ERROR+ logs,
// readable by the owner only. It returns nil when filePath is empty.
func openErrorLog(filePath string) (*os.File, error) {
	if filePath == "" {
		return nil, nil
	}
	file, err := os.OpenFile(filePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, fmt.Errorf("opening error log file %s: %w", filePath, err)
	}
	// Enforce permissions on pre-existing files (OpenFile only sets mode on create).
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("setting error log file permissions %s: %w", filePath, err)
	}
	return file, nil
}

// closeErrorLog closes the error log file, if one is open.
func closeErrorLog(file *os.File) {
	if file != nil {
		_ = file.Close()
	}
}

// withErrorLog returns base, teeing ERROR+ records to errorLogFile when one
// is open.
func withErrorLog(base slog.Handler, errorLogFile *os.File) slog.Handler {
	if errorLogFile == nil {
		return base
	}
	errorHandler := slog.NewTextHandler(errorLogFile, &slog.HandlerOptions{Level: slog.LevelError})
	return logging.NewErrorFileHandler(base, errorHandler, slog.LevelError)
}

// openDatabase opens the SQLite database, restricts its file to the owner and
// applies the migrations. The caller closes the returned handle.
func openDatabase(dsn string) (*sql.DB, error) {
	slog.Info("initializing database", "path", dsn)
	db, err := store.NewDB(dsn)
	if err != nil {
		return nil, fmt.Errorf("initializing database: %w", err)
	}
	// Restrict database file permissions to the owner only, including the WAL
	// and shared-memory files: SQLite creates them on open with the database
	// file's mode, so a file that existed with a wider mode leaves them
	// readable too, and the WAL holds recent writes. Files SQLite creates
	// later take the database file's (now owner-only) mode. Skip non-file
	// DSNs such as ":memory:" where no real file exists on disk.
	if dbFilePath, isFileDSN := dbfile.Path(dsn); isFileDSN {
		for _, file := range []string{dbFilePath, dbFilePath + "-wal", dbFilePath + "-shm"} {
			if info, statErr := os.Stat(file); statErr == nil && info.Mode().IsRegular() {
				if err := os.Chmod(file, 0600); err != nil {
					_ = db.Close()
					return nil, fmt.Errorf("setting database file permissions: %w", err)
				}
			}
		}
	} else {
		slog.Debug("skipping database chmod for non-file sqlite dsn", "dsn", dsn)
	}

	slog.Info("running database migrations")
	if err := store.Migrate(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("running migrations: %w", err)
	}
	slog.Info("database ready")
	return db, nil
}

// seedDatabase applies the opt-in seed data and the OCMS_SITE_URL override
// and, in demo mode, rotates the demo and default admin passwords. It returns
// the demo admin password for this startup, or "" when there is none.
func seedDatabase(ctx context.Context, cfg *config.Config, db *sql.DB) (string, error) {
	if err := store.SeedWithAdminPassword(ctx, db, cfg.DoSeed, cfg.SeedAdminPassword); err != nil {
		return "", fmt.Errorf("seeding database: %w", err)
	}
	// Seed demo content if both base seeding and demo mode are enabled
	if cfg.DoSeed {
		if err := store.SeedDemo(ctx, db); err != nil {
			return "", fmt.Errorf("seeding demo content: %w", err)
		}
	}
	if err := applySiteURLOverride(ctx, db, cfg.SiteURL); err != nil {
		return "", err
	}
	demoAdminPassword, err := store.RotateDemoAdminPassword(ctx, db)
	if err != nil {
		return "", fmt.Errorf("rotating demo admin password: %w", err)
	}
	if demoAdminPassword != "" {
		slog.Warn(
			"demo admin password rotated for this startup",
			"email", store.DemoAdminEmail,
		)
	}
	if _, err := store.RotateDefaultAdminPassword(ctx, db); err != nil {
		return "", fmt.Errorf("rotating default admin password: %w", err)
	}
	return demoAdminPassword, nil
}

// seedDemoInformer seeds the informer module's demo settings when seeding or
// demo mode is on. It must run after module initialization has created the
// informer's table.
func seedDemoInformer(cfg *config.Config, db *sql.DB, registry *module.Registry, demoAdminPassword string) {
	if !cfg.DoSeed && !middleware.IsDemoMode() {
		return
	}
	if err := store.SeedDemoInformerSettings(db); err != nil {
		slog.Warn("failed to seed demo informer settings", "error", err)
		return
	}
	mod, ok := registry.Get("informer")
	if !ok {
		return
	}
	inf, ok := mod.(*informer.Module)
	if !ok {
		return
	}
	inf.SetDemoPassword(demoAdminPassword)
	if err := inf.ReloadSettings(); err != nil {
		slog.Warn("failed to reload informer settings after demo seed", "error", err)
	}
}

func run(openBrowser bool, inspectRouter func(chi.Router) error) (runErr error) {
	if err := loadEnvFile(); err != nil {
		return err
	}
	cfg, allowedEmbedUpstreamHosts, allowedWebhookHosts, err := loadConfig()
	if err != nil {
		return err
	}

	// Create version info from build-time injected values
	versionInfo := &version.Info{
		Version:   appVersion,
		GitCommit: appGitCommit,
		BuildTime: appBuildTime,
	}

	// Setup logger
	logLevel := parseLogLevel(cfg.LogLevel)
	stdoutHandler := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: logLevel,
	})

	// Optional: tee ERROR+ logs to a separate file
	errorLogFile, err := openErrorLog(cfg.ErrorLogPath)
	if err != nil {
		return err
	}
	defer closeErrorLog(errorLogFile)

	logger := slog.New(withErrorLog(stdoutHandler, errorLogFile))
	slog.SetDefault(logger)
	// From here on run logs its own failure, before the deferred closes of
	// the error log file (and, below, of the database behind the event log)
	// run; main would otherwise log it after they have closed.
	defer logRunFailure(&runErr)

	logProductionSecurityWarnings(cfg)

	if err := configureMiddlewareDefaults(cfg); err != nil {
		return err
	}

	// Initialize i18n system for admin UI localization
	if err := i18n.Init(logger); err != nil {
		return fmt.Errorf("initializing i18n: %w", err)
	}
	slog.Info("i18n system initialized", "languages", i18n.SupportedLanguages)

	dbDir := filepath.Dir(cfg.DBPath)
	if dbPath, ok := dbfile.Path(cfg.DBPath); ok {
		dbDir = filepath.Dir(dbPath)
		if err := os.MkdirAll(dbDir, 0o700); err != nil {
			return fmt.Errorf("creating data directory: %w", err)
		}
		lock, err := dbfile.Lock(dbPath, false)
		if err != nil {
			return fmt.Errorf("locking database: %w", err)
		}
		// Registered before opening SQLite so the lock outlives the connection.
		defer func() { _ = lock.Close() }()
	}

	// Reset demo data if overdue (only in demo mode)
	if middleware.IsDemoMode() {
		if err := demo.ResetIfNeeded(cfg.DBPath, cfg.UploadsDir, dbDir); err != nil {
			slog.Warn("demo reset check failed", "error", err)
		}
	}

	// Initialize database
	db, err := openDatabase(cfg.DBPath)
	if err != nil {
		return err
	}
	defer func(db *sql.DB) {
		err = db.Close()
		if err != nil {
			slog.Error("error closing database connection", "error", err)
		}
	}(db)
	// The shutdown steps share one time limit (cleanupTimeout), so a slow
	// one cannot hold the exit past a deployment's stop grace period.
	cleanup := &cleanupBudget{limit: cleanupTimeout}

	// Upgrade logger to also write WARN and ERROR logs to the Event Log database.
	// The handler chain is: EventLogHandler → ErrorFileHandler (optional) → stdout.
	upgradedStdout := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel})
	eventLogHandler := logging.NewEventLogHandler(withErrorLog(upgradedStdout, errorLogFile), db)
	logger = slog.New(eventLogHandler)
	slog.SetDefault(logger)

	// ocmsctl's backups and snapshots ask this process for a copy of its
	// database instead of opening it themselves (TestServerServesDatabaseCopies).
	// After the Event Log handler, so a failure to serve lands in the Event
	// Log; registered after the database's close, so it closes first.
	if dbPath, ok := dbfile.Path(cfg.DBPath); ok {
		copies, err := dbsnapshot.Serve(db, dbPath)
		if err != nil {
			slog.Error("database copies for ocmsctl unavailable: its backups of this site fail, or fall back to read-only copies if it never served one", "error", err)
		} else {
			defer func() {
				if err := copies.Close(); err != nil {
					slog.Warn("database copies: closing", "error", err)
				}
			}()
		}
	}
	slog.Info("event log integration enabled", "min_level", "warn")
	// The Event Log is written in the background: write what is queued,
	// the failure logged below included, before the database closes.
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), eventLogCloseTimeout)
		defer cancel()
		if err := eventLogHandler.Close(ctx); err != nil {
			slog.Error("the event log writer did not finish in time; continuing", "error", err, "timeout", eventLogCloseTimeout)
		}
	}()
	defer logRunFailure(&runErr) // while the event log database is still open
	eventService := service.NewEventService(db)

	// Seed default data
	ctx := context.Background()
	demoAdminPassword, err := seedDatabase(ctx, cfg, db)
	if err != nil {
		return err
	}

	// Update i18n from database settings
	queries := store.New(db)
	hasDefaultAdminCreds, err := store.HasDefaultAdminCredentials(ctx, queries)
	if err != nil {
		return fmt.Errorf("auditing default admin credentials: %w", err)
	}
	logSeedingSecuritySignals(ctx, cfg, eventService, hasDefaultAdminCreds)
	if err := runPreModulePostureAudits(ctx, cfg, db, hasDefaultAdminCreds, allowedEmbedUpstreamHosts, allowedWebhookHosts); err != nil {
		return err
	}
	initI18nFromDB(ctx, queries)

	// Initialize session manager
	sessionManager := session.New(db, cfg.IsDevelopment())
	middleware.SetSessionManager(sessionManager)
	slog.Info("session manager initialized")

	// Initialize language cookie security settings
	middleware.InitLanguageCookies(cfg.IsDevelopment())

	// Initialize cache manager
	cacheManager := initCacheManager(ctx, db, cfg)
	defer cleanup.within("cache", cacheManager.Stop)

	// Wire excluded IPs config into all event service instances for IP filtering
	service.SetGlobalConfigGetter(cacheManager.GetConfig)

	// Create shared MenuService using cache manager's MenuCache
	menuService := service.NewMenuService(db, cacheManager.Menus)

	// Initialize template renderer
	templatesFS, err := fs.Sub(web.Templates, "templates")
	if err != nil {
		return fmt.Errorf("getting templates fs: %w", err)
	}

	renderer, err := render.New(render.Config{
		TemplatesFS:    templatesFS,
		SessionManager: sessionManager,
		DB:             db,
		IsDev:          cfg.IsDevelopment(),
		MenuService:    menuService,
	})
	if err != nil {
		return fmt.Errorf("initializing renderer: %w", err)
	}
	slog.Info("template renderer initialized")

	// Initialize theme manager with embedded core themes and custom directory
	themeManager := theme.NewManager(themes.FS, cfg.CustomDir, logger)

	// Add theme manager's template functions (TTheme) to renderer
	renderer.AddTemplateFuncs(themeManager.TemplateFuncs())

	// Note: Theme loading is deferred until after modules are initialized
	// so that module template functions (like analyticsHead) are available

	// Initialize and start the webhook dispatcher before the scheduler, which
	// sends page.published for scheduled publishing. Its deferred stop then
	// runs after the scheduler's.
	webhookDispatcher := webhook.NewDispatcher(db, logger, webhook.DefaultConfig())
	webhookDispatcher.Start(ctx)
	defer cleanup.within("webhook dispatcher", webhookDispatcher.Stop)
	slog.Info("webhook dispatcher initialized")

	// Initialize scheduler registry and scheduler
	schedulerRegistry := scheduler.NewRegistry(db, logger)
	sched := scheduler.New(db, logger, schedulerRegistry)
	sched.SetWebhookDispatcher(webhookDispatcher)
	if startErr := startCoreScheduler(sched, cfg); startErr != nil {
		return fmt.Errorf("starting scheduler: %w", startErr)
	}
	defer cleanup.within("scheduler", sched.Stop)

	// Initialize task executor for user-created scheduled URL tasks
	taskExecutor := scheduler.NewTaskExecutor(db, logger, schedulerRegistry, sched.Cron())

	// Schedule daily demo reset at 01:00 UTC (if demo mode)
	if middleware.IsDemoMode() {
		if err := sched.AddDemoReset(cfg.DBPath, cfg.UploadsDir, dbDir); err != nil {
			return fmt.Errorf("adding demo reset job: %w", err)
		}
		slog.Info("demo reset scheduled", "schedule", "daily at 01:00 UTC")
	}

	// Initialize hook registry
	hookRegistry := module.NewHookRegistry(logger)

	// Initialize module registry
	moduleRegistry := module.NewRegistry(logger)

	// Modules may import or delete redirects during initialization and bulk
	// operations. Construct the one global middleware instance before module
	// initialization so its narrow invalidator can be shared with them.
	redirectsMiddleware := middleware.NewRedirectsMiddleware(db)

	// Create module context
	var oauthService *oauth.Service
	if cfg.OAuthEnabled {
		oauthService, err = oauth.New(db, oauth.Options{
			Issuer: cfg.SiteURL, Development: cfg.IsDevelopment(),
			AllowedHosts:          oauth.SplitAllowedHosts(cfg.OAuthCIMDAllowedHosts),
			PreRegisteredClients:  cfg.OAuthPreRegisteredClients,
			AllowDCR:              cfg.OAuthAllowDCR,
			DCRInitialAccessToken: cfg.OAuthDCRInitialAccessToken,
			AccessTTL:             time.Duration(cfg.OAuthAccessTTL) * time.Second,
			RefreshTTL:            time.Duration(cfg.OAuthRefreshTTLDays) * 24 * time.Hour,
		})
		if err != nil {
			return fmt.Errorf("initializing OAuth: %w", err)
		}
	}
	moduleCtx := &module.Context{
		Webhooks:                 webhookDispatcher,
		DB:                       db,
		Store:                    store.New(db),
		Logger:                   logger,
		Config:                   cfg,
		OAuth:                    oauthService,
		Render:                   renderer,
		Events:                   eventService,
		Hooks:                    hookRegistry,
		SchedulerRegistry:        schedulerRegistry,
		Cache:                    cacheManager,
		RedirectCacheInvalidator: redirectsMiddleware,
	}

	// Register all modules
	sentinelModule := sentinel.New()
	internalAnalyticsModule, err := registerModules(moduleRegistry, sentinelModule, sessionManager, eventService)
	if err != nil {
		return err
	}

	// Initialize all registered modules
	if err := moduleRegistry.InitAll(moduleCtx); err != nil {
		return fmt.Errorf("initializing modules: %w", err)
	}
	defer cleanup.within("modules", func() {
		if err := moduleRegistry.ShutdownAll(); err != nil {
			slog.Error("error shutting down modules", "error", err)
		}
	})

	// Seed demo informer settings (must run after module init creates the table)
	seedDemoInformer(cfg, db, moduleRegistry, demoAdminPassword)

	// Always initialize sentinel for middleware to work even if module is inactive.
	// InitAll skips Init() for inactive modules, but sentinel middleware is always
	// registered and needs its caches loaded. The middleware checks active status at runtime.
	if !moduleRegistry.IsActive("sentinel") {
		if err := sentinelModule.Init(moduleCtx); err != nil {
			slog.Warn("failed to pre-initialize sentinel for middleware", "error", err)
		}
	}

	// Set module registry on renderer for sidebar modules
	renderer.SetSidebarModuleProvider(moduleRegistry)

	if err := runPostModulePostureAudits(ctx, cfg, db, moduleRegistry, hookRegistry); err != nil {
		return err
	}

	// Set up hook registry to check module active status
	hookRegistry.SetIsModuleActive(moduleRegistry.IsActive)

	loadModuleTemplateFuncs(renderer, moduleRegistry)

	slog.Info("module system initialized", "modules", moduleRegistry.Count())

	// Load user-created scheduled tasks from DB
	if err := taskExecutor.LoadAndScheduleAll(); err != nil {
		slog.Error("failed to load scheduled tasks", "error", err)
	}

	// Register daily cleanup job for old task runs (>30 days)
	taskExecutor.RegisterCleanupJob()

	// Load themes (after modules provide their template functions)
	loadActiveTheme(ctx, queries, themeManager, renderer, cfg)

	// Create router
	// inflight counts the request handlers running, so a stop can wait for
	// them before the cleanup closes the database (serveUntilStopped).
	var inflight atomic.Int64
	r := chi.NewRouter()

	// Middleware stack
	r.Use(chimw.RequestID)
	r.Use(preview.RedactRequest)
	// Snapshot trusted-proxy status before RealIP overwrites RemoteAddr,
	// so downstream code (e.g. X-Forwarded-Proto resolution) can still
	// check the original peer via middleware.WasFromTrustedProxy.
	r.Use(middleware.AnnotateTrustedProxy)
	// Report a private proxy that is not trusted (a stale OCMS_TRUSTED_PROXIES)
	// while RemoteAddr is still the peer.
	r.Use(middleware.WarnUntrustedForwarding(slog.Default()))
	// Trusted-proxy-aware RealIP: only trusts forwarding headers from
	// configured OCMS_TRUSTED_PROXIES, preventing True-Client-IP /
	// X-Forwarded-For spoofing by external clients.
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ip := middleware.GetClientIP(r); ip != "" {
				r.RemoteAddr = ip
			}
			next.ServeHTTP(w, r)
		})
	})
	// Logger and Recoverer come before SecurityHeaders, so a panic in any
	// later middleware up to Timeout, including module code that
	// SecurityHeaders calls for the CSP, is logged and answered with a 500
	// instead of dropping the connection. Timeout recovers the panics behind
	// it itself.
	r.Use(middleware.RedactedRequestLogger(chimw.Logger))
	r.Use(chimw.Recoverer)
	// Security headers middleware (CSP, HSTS, X-Frame-Options, etc.). It runs
	// before every middleware that can answer on its own (bans, timeouts,
	// trailing-slash and content redirects), so those responses carry the
	// headers too (TestSecurityHeadersPrecedeAnsweringMiddleware).
	securityConfig := middleware.DefaultSecurityHeadersConfig(cfg.IsDevelopment())
	if cfg.HSTSPreload && !cfg.IsDevelopment() {
		securityConfig.HSTSPreload = true
	}
	// Third-party hosts join the CSP only while the module loading them is active.
	securityConfig.CSPSources = moduleRegistry.ActiveCSPSources
	r.Use(middleware.SecurityHeaders(securityConfig))
	r.Use(preview.Middleware)
	slog.Info("security headers middleware initialized",
		"hsts", !cfg.IsDevelopment(),
		"hsts_preload", securityConfig.HSTSPreload,
		"x_frame_options", "SAMEORIGIN",
	)

	// Sentinel IP ban check (always registered, checks active status at runtime)
	r.Use(sentinelModule.GetMiddleware())
	slog.Info("sentinel IP ban middleware registered")
	r.Use(chimw.Compress(5))                    // Gzip compression with level 5
	r.Use(chimw.GetHead)                        // Handle HEAD requests for uptime monitoring
	r.Use(middleware.Timeout(30 * time.Second)) // 30 second request timeout
	// Right after Timeout, so it counts handlers Timeout stops waiting for
	// (see stopPolicy).
	r.Use(countInFlight(&inflight))
	r.Use(middleware.StripTrailingSlash) // Redirect /path/ to /path (301)

	// Global redirects middleware (database-driven URL redirects)
	r.Use(redirectsMiddleware.Handler)

	// Request path middleware for logging context
	r.Use(middleware.RequestPath)

	r.Use(sessionManager.LoadAndSave)

	// CSRF protection middleware, attached to the route groups that take form
	// posts; the REST API and MCP routes are not behind it.
	csrfConfig := middleware.DefaultCSRFConfig([]byte(cfg.SessionSecret), cfg.IsDevelopment())
	csrfMiddleware := middleware.CSRF(csrfConfig)
	slog.Info("CSRF protection initialized", "secure", !cfg.IsDevelopment())

	// Initialize login protection
	loginProtection := middleware.NewLoginProtection(db, middleware.DefaultLoginProtectionConfig())
	slog.Info("login protection initialized",
		"ip_rate_limit", "0.5 req/s",
		"max_failed_attempts", 5,
		"lockout_duration", "15m",
	)

	// Initialize public rate limiter for auth routes (defense-in-depth)
	// 10 requests per second with burst of 20 per IP
	publicRateLimiter := middleware.NewGlobalRateLimiter(10.0, 20)
	slog.Info("public rate limiter initialized", "rate", "10 req/s", "burst", 20)

	// Dedicated public form submission limiter to reduce spam/flood abuse.
	// 1 request per second with a burst of 5 per IP.
	formSubmitRateLimiter := middleware.NewGlobalRateLimiter(1.0, 5)
	slog.Info("form submission rate limiter initialized", "rate", "1 req/s", "burst", 5)

	mfaService, err := newMFAService(db, cfg)
	if err != nil {
		return err
	}

	// Initialize handlers
	authHandler := handler.NewAuthHandler(db, renderer, sessionManager, loginProtection, hookRegistry, mfaService)
	authHandler.SetOAuthService(oauthService)
	adminHandler := handler.NewAdminHandler(db, renderer, sessionManager, cacheManager)
	usersHandler := handler.NewUsersHandler(db, renderer, sessionManager)
	usersHandler.SetMFAService(mfaService)
	usersHandler.SetLoginProtection(loginProtection)
	pagesHandler := handler.NewPagesHandler(db, renderer, sessionManager)
	pagesHandler.SetPreviewTTL(time.Duration(cfg.PreviewLinkTTLHours) * time.Hour)
	pagesHandler.SetBlockSuspiciousMarkup(cfg.BlockSuspiciousPageHTML)
	pagesHandler.SetSanitizePageHTML(cfg.SanitizePageHTML)
	if cfg.BlockSuspiciousPageHTML {
		slog.Info("page suspicious HTML blocking policy enabled")
	}
	configHandler := handler.NewConfigHandler(db, renderer, sessionManager, cacheManager)
	editorialHandler := handler.NewEditorialHandler(db, renderer, sessionManager)
	eventsHandler := handler.NewEventsHandler(db, renderer, sessionManager)
	taxonomyHandler := handler.NewTaxonomyHandler(db, renderer, sessionManager)
	taxonomyHandler.SetCacheManager(cacheManager)
	mediaHandler := handler.NewMediaHandler(db, renderer, sessionManager, cfg.UploadsDir)
	menusHandler := handler.NewMenusHandler(db, renderer, sessionManager)
	frontendHandler := handler.NewFrontendHandler(db, themeManager, cacheManager, logger, renderer.GetMenuService(), eventService)
	frontendHandler.SetAgentSharePolicy(mcpserver.AgentSharePolicy(cfg))
	frontendHandler.SetSanitizePageHTML(cfg.SanitizePageHTML)
	if cfg.SanitizePageHTML {
		slog.Info("frontend page HTML sanitization enabled")
	}
	frontendHandler.SetModuleTemplateFuncsProvider(moduleRegistry)
	snippetsActive := func() bool { return moduleRegistry.IsActive(snippets.Name) }
	pagesHandler.SetSnippetsActive(snippetsActive)
	frontendHandler.SetSnippetsActive(snippetsActive)
	// The MCP server card names the endpoint only while the module is active;
	// it can be toggled at runtime from Admin > Modules.
	frontendHandler.SetMCPEndpointProvider(func(requestCtx context.Context) *seo.MCPEndpoint {
		if !moduleRegistry.IsActive(mcpserver.ModuleName) {
			return nil
		}
		active, err := queries.IsModuleActive(requestCtx, mcpserver.ModuleName)
		if err != nil || !active {
			return nil
		}
		return mcpserver.ServerCardEndpoint()
	})
	formsHandler := handler.NewFormsHandler(db, renderer, sessionManager, hookRegistry, themeManager, cacheManager, renderer.GetMenuService(), frontendHandler)
	// Like chi access lines, public form outcomes must remain visible at
	// OCMS_LOG_LEVEL=warn without turning ordinary validation into warnings.
	formsHandler.SetSubmissionLogger(slog.New(slog.NewTextHandler(os.Stdout, nil)))
	formsHandler.SetRequireCaptcha(cfg.RequireFormCaptcha)
	if cfg.RequireFormCaptcha {
		slog.Info("public forms captcha policy enabled")
	}
	formsHandler.SetWebhookFormDataMode(cfg.WebhookFormDataMode)
	slog.Info("form webhook payload mode configured", "mode", cfg.WebhookFormDataMode)
	themesHandler := handler.NewThemesHandler(db, renderer, sessionManager, themeManager, cacheManager, eventService, loginProtection)
	widgetsHandler := handler.NewWidgetsHandler(db, renderer, sessionManager, themeManager)
	modulesHandler := handler.NewModulesHandler(db, renderer, sessionManager, moduleRegistry, hookRegistry)
	modulesHandler.SetPasswordConfirmation(loginProtection, eventService)
	cacheHandler := handler.NewCacheHandler(renderer, sessionManager, cacheManager, eventService)
	schedulerHandler := handler.NewSchedulerHandler(db, renderer, sessionManager, schedulerRegistry, taskExecutor, eventService)
	languagesHandler := handler.NewLanguagesHandler(db, renderer, sessionManager, cacheManager)
	apiKeysHandler := handler.NewAPIKeysHandler(db, renderer, sessionManager)
	apiKeysHandler.SetRequireSourceCIDRs(cfg.RequireAPIKeySourceCIDRs)
	apiKeysHandler.SetRequireExpiry(cfg.RequireAPIKeyExpiry)
	apiKeysHandler.SetMaxTTLDays(cfg.APIMaxTTLDays)
	webhooksHandler := handler.NewWebhooksHandler(db, renderer, sessionManager)
	redirectsHandler := handler.NewRedirectsHandler(db, renderer, sessionManager, redirectsMiddleware)
	importExportHandler := handler.NewImportExportHandler(db, renderer, sessionManager, cacheManager)
	importExportHandler.SetUploadDir(cfg.UploadsDir)
	importExportHandler.SetBlockSuspiciousMarkup(cfg.BlockSuspiciousPageHTML)
	importExportHandler.SetSanitizePageHTML(cfg.SanitizePageHTML)
	healthHandler := handler.NewHealthHandler(db, sessionManager, cfg.UploadsDir)
	docsHandler := handler.NewDocsHandler(renderer, sessionManager, cfg, moduleRegistry, healthHandler.StartTime(), versionInfo)

	// Set webhook dispatcher on handlers that dispatch events
	pagesHandler.SetDispatcher(webhookDispatcher)
	mediaHandler.SetDispatcher(webhookDispatcher)
	usersHandler.SetDispatcher(webhookDispatcher)
	formsHandler.SetDispatcher(webhookDispatcher)

	// Set cache manager on handlers that need cache invalidation
	pagesHandler.SetCacheManager(cacheManager)
	// Deleting media rewrites the pages that used it.
	mediaHandler.SetCacheManager(cacheManager)

	// Health check routes (public, returns additional details for authenticated callers)
	r.Get("/health", healthHandler.Health)
	r.Get("/health/live", healthHandler.Liveness)
	r.Get("/health/ready", healthHandler.Readiness)

	// Browsers post Content-Security-Policy violation reports here. The route
	// is anonymous, not CSRF-protected and never reads the session, so it
	// only logs, and a per-IP limit keeps one client from flooding the log.
	cspReportLimiter := middleware.NewGlobalRateLimiter(1.0, 10)
	r.With(cspReportLimiter.Middleware()).Post(handler.RouteCSPReport, handler.CSPReport)

	useFrontendMiddleware := func(r chi.Router) {
		// Optionally load user for context-aware caching (doesn't require login)
		r.Use(middleware.OptionalLoadUser(sessionManager, db))
		// Internal analytics tracking checks IsEnabled per request, so settings
		// that load or change after startup take effect without a restart. It
		// is installed for a module active, and so initialized, at startup: one
		// activated later would run Init while requests run its middleware.
		if moduleRegistry.IsActive(internalAnalyticsModule.Name()) {
			r.Use(internalAnalyticsModule.GetTrackingMiddleware())
		}
		// RFC 8288 Link header on "/" advertising the API catalog and
		// OpenAPI surface so AI agents can discover the programmable
		// interface from a single GET of the homepage.
		r.Use(middleware.LinkHeaders)
	}

	// Preview routes intentionally bypass analytics and normal page caches.
	r.Group(func(r chi.Router) {
		r.Use(middleware.OptionalLoadUser(sessionManager, db))
		registerPreviewRoutes(r, frontendHandler)
	})

	// Public discovery files are unprefixed routes. Keep them outside the
	// language-aware child router so /{lang}/... exposes only frontend content
	// routes, matching the existing public URL surface.
	r.Group(func(r chi.Router) {
		r.Use(middleware.Language(db))
		useFrontendMiddleware(r)
		r.Get("/sitemap.xml", frontendHandler.Sitemap)
		r.Get("/robots.txt", frontendHandler.Robots)
		r.Get("/.well-known/security.txt", frontendHandler.Security)
		// Agent-Ready discovery endpoints (see docs/agent-ready.md)
		r.Get("/.well-known/api-catalog", frontendHandler.APICatalog)
		r.Get("/.well-known/agent-skills/index.json", frontendHandler.AgentSkillsIndex)
		r.Get("/.well-known/mcp/server-card.json", frontendHandler.MCPServerCard)
	})

	// Public frontend content routes. The child router allows Language to
	// resolve and strip an active prefix before endpoint matching.
	mountLanguageAwareFrontendRoutes(r, middleware.Language(db), func(r chi.Router) {
		useFrontendMiddleware(r)
		// Default-language forms remain /forms/{slug}; active non-default
		// languages own /{lang}/forms/{slug} through the same verified prefix
		// stripping as pages and taxonomy.
		r.Group(func(r chi.Router) {
			r.Use(csrfMiddleware)
			r.Get(handler.RouteFormsSlug, formsHandler.Show)
			r.With(formSubmitRateLimiter.HTMLMiddleware()).Post(handler.RouteFormsSlug, formsHandler.Submit)
		})
		// Common frontend routes (RouteParamSlug catch-all is registered last)
		registerFrontendRoutes(r, frontendHandler)
		// A root-mounted child router owns unmatched multi-segment frontend
		// paths. Resolve those through the themed alias-aware 404 handler.
		r.NotFound(frontendHandler.NotFound)
	})

	// Auth routes (public, with CSRF and rate limiting)
	// Defense-in-depth: publicRateLimiter (10 req/s) + loginProtection (0.5 req/s on POST + account lockout)
	r.Group(func(r chi.Router) {
		r.Use(publicRateLimiter.HTMLMiddleware())
		r.Use(csrfMiddleware)
		r.Get(handler.RouteLogin, authHandler.LoginForm)
		r.With(loginProtection.Middleware()).Post(handler.RouteLogin, authHandler.Login)
		r.Get(handler.RouteLoginMFA, authHandler.LoginMFAForm)
		r.With(loginProtection.Middleware()).Post(handler.RouteLoginMFA, authHandler.LoginMFA)
		r.Get(handler.RouteLoginMFASetup, authHandler.LoginMFASetupForm)
		r.With(loginProtection.Middleware()).Post(handler.RouteLoginMFASetup, authHandler.LoginMFASetup)
		r.Post(handler.RouteLogout, authHandler.Logout)
		r.Post(handler.RouteLanguage, authHandler.SetLanguage)
	})

	if oauthService != nil {
		registerOAuthRoutes(r, oauthService, authHandler.OAuthAuthorize, func(req *http.Request) (bool, error) {
			// Toggled at runtime from Admin > Modules, like the server card.
			if !moduleRegistry.IsActive(mcpserver.ModuleName) {
				return false, nil
			}
			return queries.IsModuleActive(req.Context(), mcpserver.ModuleName)
		}, publicRateLimiter.Middleware(), publicRateLimiter.HTMLMiddleware(), csrfMiddleware)
	}

	// Account pages use the core layout and current database permissions.
	// The two-factor changes that check a code share the login rate limit.
	r.Group(func(r chi.Router) {
		r.Use(csrfMiddleware,
			middleware.Auth(sessionManager),
			middleware.LoadUser(sessionManager, db),
			middleware.LoadSiteConfig(db, nil),
		)
		r.Get(handler.RouteAccount, authHandler.Account)
		r.Get(handler.RouteAccountConnectedApps, authHandler.ConnectedApps)
		r.Post(handler.RouteAccountConnectedApps+"/revoke", authHandler.RevokeConnectedApp)
		r.Get(handler.RouteAccountSecurity, authHandler.Security)
		r.Post("/account/security/oauth/revoke", authHandler.RevokeOAuthGrant)
		r.Get(handler.RouteAccountSecurityTOTP, authHandler.TOTPSetupForm)
		r.With(loginProtection.Middleware()).Post(handler.RouteAccountSecurityTOTP, authHandler.TOTPSetup)
		r.With(loginProtection.Middleware()).Post(handler.RouteAccountSecurityRecoveryCodes, authHandler.RegenerateRecoveryCodes)
		r.With(loginProtection.Middleware()).Post(handler.RouteAccountSecurityDisable, authHandler.DisableTOTP)
	})

	// Session test routes (development only)
	if cfg.IsDevelopment() {
		registerSessionTestRoutes(r, sessionManager)
	}

	// Admin routes (protected with CSRF)
	r.Route("/admin", func(r chi.Router) {
		r.NotFound(frontendHandler.NotFoundWithoutSnippets)
		r.Use(csrfMiddleware)
		r.Use(middleware.Auth(sessionManager))
		r.Use(middleware.LoadUser(sessionManager, db))
		r.Use(middleware.LoadSiteConfig(db, nil)) // Admin: always query DB, no cache

		// Editor routes (editor + admin) - public users have no admin access
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireEditorWithEventLog(eventService))

			// Dashboard and common routes
			r.Get(handler.RouteRoot, adminHandler.Dashboard)
			r.Get("/api-docs", docsHandler.APIReference)
			if middleware.IsDemoMode() {
				r.Get("/demo/article", adminHandler.DemoArticle)
			}
			r.Post("/language", adminHandler.SetLanguage)
			r.Get("/events", eventsHandler.List)

			// Page management routes
			createPage, updatePage := pagesHandler.Create, pagesHandler.Update
			if middleware.IsDemoMode() {
				limitDraftSaves := middleware.NewGlobalRateLimiter(1, 8).HTMLMiddleware()
				createPage = limitDraftSaves(http.HandlerFunc(createPage)).ServeHTTP
				updatePage = limitDraftSaves(http.HandlerFunc(updatePage)).ServeHTTP
			}
			registerCRUD(r, handler.RoutePages, handler.RoutePagesID, crudHandlers{
				List: pagesHandler.List, NewForm: pagesHandler.NewForm, Create: createPage,
				EditForm: pagesHandler.EditForm, Update: updatePage, Delete: pagesHandler.Delete,
			})
			r.Post(handler.RoutePages+handler.RouteSuffixBulkDelete, pagesHandler.BulkDelete)
			r.Post(handler.RoutePagesID+"/publish", pagesHandler.TogglePublish)
			r.Get(handler.RoutePagesID+"/versions", pagesHandler.Versions)
			r.Get(handler.RoutePagesID+"/versions/{versionId}", pagesHandler.RevisionReview)
			r.Post(handler.RoutePagesID+"/claims/{index}", pagesHandler.CheckClaim)
			r.Post(handler.RoutePagesID+"/translation-review", pagesHandler.ReviewTranslation)
			r.Post(handler.RoutePagesID+"/preview-links", pagesHandler.CreatePreviewLink)
			r.Post(handler.RoutePagesID+"/preview-links/{linkID}/revoke", pagesHandler.RevokePreviewLink)
			r.Post(handler.RoutePagesID+"/versions/{versionId}/restore", pagesHandler.RestoreVersion)
			r.Post(handler.RoutePagesID+handler.RouteSuffixTranslate, pagesHandler.Translate)

			// Tag management routes
			registerCRUD(r, handler.RouteTags, handler.RouteTagsID, crudHandlers{
				List: taxonomyHandler.ListTags, NewForm: taxonomyHandler.NewTagForm, Create: taxonomyHandler.CreateTag,
				EditForm: taxonomyHandler.EditTagForm, Update: taxonomyHandler.UpdateTag, Delete: taxonomyHandler.DeleteTag,
			})
			r.Post(handler.RouteTags+handler.RouteSuffixBulkDelete, taxonomyHandler.BulkDeleteTags)
			r.Get(handler.RouteTags+handler.RouteSuffixSearch, taxonomyHandler.SearchTags)
			r.Post(handler.RouteTagsID+handler.RouteSuffixTranslate, taxonomyHandler.TranslateTag)

			// Category management routes
			registerCRUD(r, handler.RouteCategories, handler.RouteCategoriesID, crudHandlers{
				List: taxonomyHandler.ListCategories, NewForm: taxonomyHandler.NewCategoryForm, Create: taxonomyHandler.CreateCategory,
				EditForm: taxonomyHandler.EditCategoryForm, Update: taxonomyHandler.UpdateCategory, Delete: taxonomyHandler.DeleteCategory,
			})
			r.Get(handler.RouteCategories+handler.RouteSuffixSearch, taxonomyHandler.SearchCategories)
			r.Post(handler.RouteCategoriesID+handler.RouteSuffixTranslate, taxonomyHandler.TranslateCategory)

			// Media library routes
			r.Get(handler.RouteMedia, mediaHandler.Library)
			r.Get(handler.RouteMedia+"/api", mediaHandler.API) // JSON API for media picker
			r.Get(handler.RouteMedia+handler.RouteSuffixUpload, mediaHandler.UploadForm)
			r.Post(handler.RouteMedia+handler.RouteSuffixUpload, mediaHandler.Upload)
			r.Get(handler.RouteMediaID, mediaHandler.EditForm)
			r.Put(handler.RouteMediaID, mediaHandler.Update)
			r.Post(handler.RouteMediaID, mediaHandler.Update) // HTML forms can't send PUT
			r.Delete(handler.RouteMediaID, mediaHandler.Delete)
			r.Post(handler.RouteMedia+handler.RouteSuffixBulkDelete, mediaHandler.BulkDelete)
			r.Post(handler.RouteMediaID+handler.RouteSuffixMove, mediaHandler.MoveMedia)
			r.Post(handler.RouteMediaID+handler.RouteSuffixRegenerate, mediaHandler.RegenerateVariants)

			// Media folders
			r.Post(handler.RouteMedia+handler.RouteSuffixFolders, mediaHandler.CreateFolder)
			r.Put(handler.RouteMediaFoldersID, mediaHandler.UpdateFolder)
			r.Post(handler.RouteMediaFoldersID, mediaHandler.UpdateFolder) // HTML forms can't send PUT
			r.Delete(handler.RouteMediaFoldersID, mediaHandler.DeleteFolder)

			// Menu management routes
			registerCRUD(r, handler.RouteMenus, handler.RouteMenusID, crudHandlers{
				List: menusHandler.List, NewForm: menusHandler.NewForm, Create: menusHandler.Create,
				EditForm: menusHandler.EditForm, Update: menusHandler.Update, Delete: menusHandler.Delete,
			})
			r.Post(handler.RouteMenusID+"/items", menusHandler.AddItem)
			r.Put(handler.RouteMenusID+handler.RouteItemsItemID, menusHandler.UpdateItem)
			r.Delete(handler.RouteMenusID+handler.RouteItemsItemID, menusHandler.DeleteItem)
			r.Post(handler.RouteMenusID+handler.RouteSuffixReorder, menusHandler.Reorder)

			// Form management routes
			registerCRUD(r, handler.RouteForms, handler.RouteFormsID, crudHandlers{
				List: formsHandler.List, NewForm: formsHandler.NewForm, Create: formsHandler.Create,
				EditForm: formsHandler.EditForm, Update: formsHandler.Update, Delete: formsHandler.Delete,
			})
			r.Post(handler.RouteFormsID+"/fields", formsHandler.AddField)
			r.Put(handler.RouteFormsID+handler.RouteFieldsFieldID, formsHandler.UpdateField)
			r.Delete(handler.RouteFormsID+handler.RouteFieldsFieldID, formsHandler.DeleteField)
			r.Post(handler.RouteFormsID+"/fields/reorder", formsHandler.ReorderFields)

			// Form submissions routes
			r.Get(handler.RouteFormsID+"/submissions", formsHandler.Submissions)
			r.Get(handler.RouteFormsID+handler.RouteSubmissionsSubID, formsHandler.ViewSubmission)
			r.Delete(handler.RouteFormsID+handler.RouteSubmissionsSubID, formsHandler.DeleteSubmission)
			r.Post(handler.RouteFormsID+"/submissions"+handler.RouteSuffixBulkDelete, formsHandler.BulkDeleteSubmissions)
			r.Post(handler.RouteFormsID+"/submissions/export", formsHandler.ExportSubmissions)

			// Form translation route
			r.Post(handler.RouteFormsID+handler.RouteSuffixTranslate, formsHandler.TranslateForm)

			// Theme settings (not activation - that's admin only)
			registerSettingsRoutes(r, handler.RouteThemeSettings, themesHandler.Settings, themesHandler.SaveSettings)

			// Widget management routes
			r.Get(handler.RouteWidgets, widgetsHandler.List)
			r.Post(handler.RouteWidgets, widgetsHandler.Create)
			r.Get(handler.RouteWidgetsID, widgetsHandler.GetWidget)
			r.Put(handler.RouteWidgetsID, widgetsHandler.Update)
			r.Delete(handler.RouteWidgetsID, widgetsHandler.Delete)
			r.Post(handler.RouteWidgetsID+handler.RouteSuffixMove, widgetsHandler.MoveWidget)
			r.Post(handler.RouteWidgets+handler.RouteSuffixReorder, widgetsHandler.Reorder)

			// Register module admin routes. They are mounted in the editor group
			// so that modules which opt in (EditorAccessible) can serve editors;
			// every other module is gated admin-only inside AdminRouteAll.
			moduleRegistry.AdminRouteAll(r)
		})

		// Admin-only routes
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireAdminWithEventLog(eventService))
			r.Post(handler.RoutePagesID+"/preview-with-snippets", frontendHandler.PreviewWithSnippets)

			// User management routes
			registerCRUD(r, handler.RouteUsers, handler.RouteUsersID, crudHandlers{
				List: usersHandler.List, NewForm: usersHandler.NewForm, Create: usersHandler.Create,
				EditForm: usersHandler.EditForm, Update: usersHandler.Update, Delete: usersHandler.Delete,
			})
			r.Post(handler.RouteUsers+handler.RouteSuffixBulkDelete, usersHandler.BulkDelete)
			r.Post(handler.RouteUsersID+handler.RouteSuffixMFAReset, usersHandler.ResetMFA)

			// Language management routes
			registerCRUD(r, handler.RouteLanguages, handler.RouteLanguagesID, crudHandlers{
				List: languagesHandler.List, NewForm: languagesHandler.NewForm, Create: languagesHandler.Create,
				EditForm: languagesHandler.EditForm, Update: languagesHandler.Update, Delete: languagesHandler.Delete,
			})
			r.Post(handler.RouteLanguagesID+"/default", languagesHandler.SetDefault)

			// Configuration routes
			registerSettingsRoutes(r, handler.RouteConfig, configHandler.List, configHandler.Update)
			registerSettingsRoutes(r, handler.RouteEditorial, editorialHandler.Get, editorialHandler.Update)

			// Theme management routes (activation is admin only)
			r.Get("/themes", themesHandler.List)
			r.Post("/themes/activate", themesHandler.Activate)
			r.Post("/themes/import", themesHandler.Import)
			r.Post("/themes/{name}/delete", themesHandler.Delete)

			// Module management routes
			r.Get("/modules", modulesHandler.List)
			r.Post("/modules/{name}/toggle", modulesHandler.ToggleActive)
			r.Post("/modules/{name}/toggle-sidebar", modulesHandler.ToggleSidebar)

			// API key management routes
			registerCRUD(r, handler.RouteAPIKeys, handler.RouteAPIKeysID, crudHandlers{
				List: apiKeysHandler.List, NewForm: apiKeysHandler.NewForm, Create: apiKeysHandler.Create,
				EditForm: apiKeysHandler.EditForm, Update: apiKeysHandler.Update, Delete: apiKeysHandler.Delete,
			})
			r.Post(handler.RouteAPIKeys+handler.RouteSuffixBulkDelete, apiKeysHandler.BulkDelete)

			// Webhook management routes
			registerCRUD(r, handler.RouteWebhooks, handler.RouteWebhooksID, crudHandlers{
				List: webhooksHandler.List, NewForm: webhooksHandler.NewForm, Create: webhooksHandler.Create,
				EditForm: webhooksHandler.EditForm, Update: webhooksHandler.Update, Delete: webhooksHandler.Delete,
			})
			r.Get(handler.RouteWebhooksID+"/deliveries", webhooksHandler.Deliveries)
			r.Post(handler.RouteWebhooksID+"/test", webhooksHandler.Test)
			r.Post(handler.RouteWebhooksID+"/deliveries/{did}/retry", webhooksHandler.RetryDelivery)

			// Redirect management routes
			registerCRUD(r, handler.RouteRedirects, handler.RouteRedirectsID, crudHandlers{
				List: redirectsHandler.List, NewForm: redirectsHandler.NewForm, Create: redirectsHandler.Create,
				EditForm: redirectsHandler.EditForm, Update: redirectsHandler.Update, Delete: redirectsHandler.Delete,
			})
			r.Post(handler.RouteRedirectsID+"/toggle", redirectsHandler.Toggle)

			// Cache management routes
			r.Get("/cache", cacheHandler.Stats)
			r.Post("/cache/clear", cacheHandler.Clear)
			r.Post("/cache/clear/config", cacheHandler.ClearConfig)
			r.Post("/cache/clear/sitemap", cacheHandler.ClearSitemap)
			r.Post("/cache/clear/pages", cacheHandler.ClearPages)
			r.Post("/cache/clear/menus", cacheHandler.ClearMenus)
			r.Post("/cache/clear/languages", cacheHandler.ClearLanguages)

			// Scheduler management routes
			r.Get("/scheduler", schedulerHandler.List)
			r.Post("/scheduler/update", schedulerHandler.UpdateSchedule)
			r.Post("/scheduler/reset", schedulerHandler.ResetSchedule)
			r.Post("/scheduler/trigger/{source}/{name}", schedulerHandler.TriggerNow)
			// Scheduled task routes
			r.Get("/scheduler/tasks/new", schedulerHandler.TaskForm)
			r.Post("/scheduler/tasks", schedulerHandler.TaskCreate)
			r.Get("/scheduler/tasks/{id}/edit", schedulerHandler.TaskForm)
			r.Post("/scheduler/tasks/{id}", schedulerHandler.TaskUpdate)
			r.Post("/scheduler/tasks/{id}/toggle", schedulerHandler.TaskToggle)
			r.Post("/scheduler/tasks/{id}/delete", schedulerHandler.TaskDelete)
			r.Get("/scheduler/tasks/{id}/runs", schedulerHandler.TaskRuns)
			r.Post("/scheduler/tasks/{id}/trigger", schedulerHandler.TaskTrigger)

			// Import/Export routes
			r.Get(handler.RouteExport, importExportHandler.ExportForm)
			r.Post(handler.RouteExport, importExportHandler.Export)
			r.Get(handler.RouteImport, importExportHandler.ImportForm)
			r.Post(handler.RouteImport+"/validate", importExportHandler.ImportValidate)
			r.Post(handler.RouteImport, importExportHandler.Import)

			// Site documentation routes
			r.Get(handler.RouteDocs, docsHandler.Overview)
			r.Get(handler.RouteDocsSlug, docsHandler.Guide)
		})

	})

	// REST API v2 — huma-generated OpenAPI 3.1 at /api/v2.
	r.Route("/api/v2", func(r chi.Router) {
		useAPIv2Middleware(r, db)

		v2Queries := store.New(db)
		v2Events := service.NewEventService(db)
		apiV2 := apiv2.Register(r, apiv2.Deps{
			DB:      db,
			Queries: v2Queries,
			Cache:   cacheManager,
			Events:  v2Events,
		})
		pagesSvc := apiv2pages.NewService(db, v2Queries, cacheManager, v2Events, apiv2pages.Policy{
			BlockSuspiciousMarkup: cfg.BlockSuspiciousPageHTML,
			SanitizeHTML:          cfg.SanitizePageHTML,
		})
		pagesSvc.SetWebhookDispatcher(webhookDispatcher)
		apiv2pages.Register(apiV2.API, pagesSvc)
		mediaSvc := apiv2media.NewService(db, v2Queries, v2Events, cfg.UploadsDir)
		mediaSvc.SetWebhookDispatcher(webhookDispatcher)
		mediaSvc.SetCacheManager(cacheManager)
		apiv2media.Register(apiV2.API, mediaSvc)
		taxonomySvc := apiv2taxonomy.NewService(db, v2Queries, v2Events)
		taxonomySvc.SetCacheManager(cacheManager)
		apiv2taxonomy.Register(apiV2.API, taxonomySvc)
		apiV2Docs, err := apiv2.NewDocsServer(templatesFS, apiV2)
		if err != nil {
			slog.Error("v2 docs server init", "error", err)
			return
		}
		r.Get("/docs", apiV2Docs.ServeDocs)
		r.Get("/openapi.json", apiV2Docs.ServeOpenAPIJSON)
		r.Get("/openapi.yaml", apiV2Docs.ServeOpenAPIYAML)
		// Feed the agent-skills index the same OpenAPI JSON bytes the v2
		// docs server serves, so the advertised SHA-256 matches what
		// clients actually fetch at /api/v2/openapi.json.
		frontendHandler.SetOpenAPISpecProvider(apiV2Docs.OpenAPIJSONBytes)
	})
	slog.Info("REST API v2 mounted at /api/v2")

	// Favicon route - serve from theme settings or embedded default
	defaultFavicon, _ := web.Static.ReadFile("static/dist/favicon.ico")
	r.Get("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		frontendHandler.Favicon(w, r, defaultFavicon)
	})

	// Static file serving
	staticFS, err := fs.Sub(web.Static, "static/dist")
	if err != nil {
		return fmt.Errorf("getting static fs: %w", err)
	}
	// Static assets: cache for 1 year (31536000 seconds)
	staticHandler := middleware.StaticCache(31536000)(http.StripPrefix("/static/dist/", http.FileServer(middleware.NoDirectoryFS(http.FS(staticFS)))))
	r.Handle("/static/dist/*", staticHandler)

	// Serve uploaded media files from uploads directory (configured via OCMS_UPLOADS_DIR)
	// Uploads: cache for 1 week (604800 seconds)
	uploadsDirFS := http.Dir(cfg.UploadsDir)
	uploadsHandler := middleware.StaticCache(604800)(http.StripPrefix("/uploads/", middleware.SecureUploads(http.FileServer(middleware.NoDirectoryFS(uploadsDirFS)))))
	r.Handle("/uploads/*", uploadsHandler)

	// Serve theme static files with caching (1 month = 2592000 seconds)
	// Supports both embedded themes (from binary) and external themes (from filesystem)
	r.Get("/themes/{themeName}/static/*", func(w http.ResponseWriter, r *http.Request) {
		serveThemeStaticFile(w, r, themeManager)
	})

	// Register module public routes
	moduleRegistry.RouteAll(r)
	configureFrontend404(r, frontendHandler, moduleRegistry)

	// Create server with appropriate timeouts
	srv := &http.Server{
		Addr:              cfg.ServerAddr(),
		Handler:           r,
		ReadTimeout:       15 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      60 * time.Second, // Longer to allow for large uploads and slow connections
		IdleTimeout:       60 * time.Second, // Reduced from 120s to mitigate slowloris attacks
		MaxHeaderBytes:    1 << 20,          // 1MB max header size
	}

	// A route integration check can inspect the complete router before serving.
	if inspectRouter != nil {
		return inspectRouter(r)
	}

	// Catch stop signals before the port opens, so a signal sent once the
	// server answers always shuts it down gracefully. Stop catching them when
	// run returns, so a signal during the deferred cleanup ends the process
	// as usual.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)

	// Bind before serving, so a port that is taken ends run with the error
	// instead of leaving the process up with nothing listening.
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", cfg.ServerAddr(), err)
	}
	slog.Info("starting server", "addr", cfg.ServerAddr(), "env", cfg.Env)

	// The start is recorded alongside serving, so a slow Event Log write
	// holds up neither the first requests nor a stop.
	if err := serveUntilStopped(srv, listener, quit, stopPolicy{
		timeout:  shutdownTimeout,
		drain:    handlerDrainTimeout,
		inflight: &inflight,
	}, func() {
		showLocalSite(os.Stderr, listener.Addr(), cfg.ServerHost, cfg.IsDevelopment(), openBrowser, openLocalPage)
		recordServerEvent(eventService, "Server started", map[string]any{
			"addr":    cfg.ServerAddr(),
			"env":     cfg.Env,
			"version": appVersion,
		})
	}); err != nil {
		return fmt.Errorf("serving on %s: %w", cfg.ServerAddr(), err)
	}

	recordServerEvent(eventService, "Server stopped", nil)
	slog.Info("server stopped")
	return nil
}
