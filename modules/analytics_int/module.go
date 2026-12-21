// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package analytics_int

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"html"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/robfig/cron/v3"

	"github.com/olegiv/ocms-go/internal/geoip"
	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/module"
)

//go:embed locales
var localesFS embed.FS

// Module implements the internal analytics module.
type Module struct {
	module.BaseModule
	ctx      *module.Context
	settings *Settings
	geoIP    *geoip.Lookup
	cron     *cron.Cron

	// settingsMu guards settings: the tracker reads it on every frontend
	// request while the settings form and salt rotation write it. The
	// helpers in settings.go and getCurrentSalt are the only code that
	// touches the field; TestSettingsAccessHoldsTheLock checks that every
	// access takes the lock.
	settingsMu sync.RWMutex
	// settingsWriteMu orders database reloads, form saves and salt rotation.
	// Writers take it before settingsMu when they need both.
	settingsWriteMu sync.Mutex

	// reload tracks whether the stored settings are in effect. While they
	// cannot be read the module runs on fallback values with tracking off,
	// and nothing that would act on them runs (expiry cleanup, salt saves,
	// settings saves). The hourly aggregation and the dashboard retry the
	// load at most once per module.SettingsRetryInterval
	// (retrySettingsLoad); the weekly expiry cleanup and a settings save
	// reload at once (ensureSettingsLoaded).
	reload module.SettingsReloadGate

	// bgWG tracks the goroutines the module starts, so Shutdown can wait for
	// in-flight writes, up to bgShutdownWait, before GeoIP closes; Shutdown
	// adds one that waits for running cron jobs. bgCancel cancels bgCtx,
	// which ends the startup catch-up and is the parent of the cron jobs'
	// contexts.
	bgWG     sync.WaitGroup
	bgCtx    context.Context
	bgCancel context.CancelFunc

	// Accepted views get a short grace period for tracking lookups,
	// salt rotation and their first insert.
	// Retries use bgCtx and stop immediately on shutdown.
	trackingCtx    context.Context
	cancelTracking context.CancelFunc
	viewRetries    chan struct{}
}

// bgShutdownWait is how long Shutdown waits for the module's background work
// and running cron jobs: a small part of module.ShutdownTimeout, which the
// modules share. A page view or read takes milliseconds, and the cron jobs'
// queries get bgCtx, which Shutdown cancels first.
const bgShutdownWait = 2 * time.Second

// New creates a new internal analytics module.
func New() *Module {
	return &Module{
		BaseModule: module.NewBaseModule(
			"analytics_int",
			"1.0.1",
			"Internal Analytics",
		),
		geoIP: geoip.NewLookup(),
	}
}

// Init initializes the module.
func (m *Module) Init(ctx *module.Context) error {
	m.ctx = ctx
	m.trackingCtx, m.cancelTracking = context.WithCancel(context.Background())
	m.viewRetries = make(chan struct{}, 4)

	// Load settings. If they cannot be read, run with tracking off and write
	// nothing: the defaults would switch tracking on, and saving them with the
	// new salt below would overwrite the administrator's stored settings.
	// The hourly aggregation, the expiry cleanup, the dashboard and settings
	// saves retry the load (see reload).
	settings, err := m.loadSettings()
	loaded := err == nil && settings != nil
	if err == nil && settings != nil {
		m.reload.MarkLoaded()
	} else {
		ctx.Logger.Error("failed to load analytics_int settings; tracking is off until they load", "error", err)
		settings = &Settings{
			Enabled:           false,
			RetentionDays:     365,
			SaltRotationHours: 24,
			ExcludePaths:      []string{},
		}
	}
	// Ensure we have a salt
	if settings.CurrentSalt == "" {
		if salt := generateRandomSalt(); salt != "" {
			settings.CurrentSalt = salt
			settings.SaltCreatedAt = timeNow()
			if loaded {
				if err := m.saveSettings(settings); err != nil {
					ctx.Logger.Warn("failed to save analytics_int salt", "error", err)
				}
			}
		}
	}
	m.storeSettings(settings)

	// Initialize GeoIP lookup with path from config
	geoIPPath := ""
	if ctx.Config != nil {
		geoIPPath = ctx.Config.GeoIPDBPath
	}
	if err := m.geoIP.Init(geoIPPath); err != nil {
		ctx.Logger.Warn("GeoIP database not available, country detection disabled",
			"error", err,
			"path", geoIPPath,
		)
	} else if geoIPPath == "" {
		ctx.Logger.Info("GeoIP not configured, country detection disabled. Set OCMS_GEOIP_DB_PATH to enable.")
	} else {
		ctx.Logger.Info("GeoIP database loaded", "path", geoIPPath)
	}

	// Start aggregation scheduler
	m.StartAggregator()

	// Schedule periodic GeoIP database reload (check for updates every hour)
	m.scheduleGeoIPReload()

	ctx.Logger.Info("Internal Analytics module initialized",
		"enabled", settings.Enabled,
		"retention_days", settings.RetentionDays,
		"geoip_enabled", m.geoIP.IsEnabled(),
	)

	return nil
}

// Shutdown cleans up resources.
func (m *Module) Shutdown() error {
	if m.bgCancel != nil {
		m.bgCancel()
	}
	if m.cancelTracking != nil {
		// Drain healthy writes, but interrupt SQLite's five-second busy
		// handler well before the two-second shutdown limit.
		timer := time.AfterFunc(250*time.Millisecond, m.cancelTracking)
		defer timer.Stop()
		defer m.cancelTracking()
	}
	if m.cron != nil {
		// Stop returns at once; its context ends when the running jobs do.
		jobs := m.cron.Stop()
		m.bgWG.Go(func() { <-jobs.Done() })
	}
	// Wait before closing GeoIP, so an in-flight page view still gets its
	// country. Work still running at the limit is left behind: it can find
	// the database closed, and GeoIP closed, so a public address gets no
	// country.
	var err error
	if !module.WaitWithin(&m.bgWG, bgShutdownWait) {
		err = fmt.Errorf("background work still running after %s; left behind", bgShutdownWait)
	}
	if m.geoIP != nil {
		_ = m.geoIP.Close()
	}
	if m.ctx != nil {
		m.ctx.Logger.Info("Internal Analytics module shutting down")
	}
	return err
}

// scheduleGeoIPReload schedules periodic GeoIP database reloads.
// This allows the database to be updated without restarting the application.
func (m *Module) scheduleGeoIPReload() {
	if m.cron == nil || !m.geoIP.IsEnabled() {
		return
	}

	const (
		defaultSchedule = "0 * * * *"
		jobName         = "geoip_reload"
	)

	schedule := defaultSchedule
	if m.ctx.SchedulerRegistry != nil {
		schedule = m.ctx.SchedulerRegistry.GetEffectiveSchedule("analytics_int", jobName, defaultSchedule)
	}

	cronFunc := func() {
		if err := m.geoIP.Reload(); err != nil {
			m.ctx.Logger.Debug("GeoIP reload check", "error", err)
		}
	}

	entryID, err := m.cron.AddFunc(schedule, cronFunc)
	if err != nil {
		m.ctx.Logger.Warn("failed to schedule GeoIP reload", "error", err)
		return
	}

	if m.ctx.SchedulerRegistry != nil {
		m.ctx.SchedulerRegistry.Register(
			"analytics_int", jobName,
			"Reload GeoIP database for country detection",
			defaultSchedule,
			m.cron, entryID, cronFunc, nil,
		)
	}
}

// RegisterRoutes registers public routes.
// POST /analytics/read is an analytics beacon endpoint — intentionally CSRF-exempt
// because it only records anonymous engagement data (no session state changed,
// no user data modified). Frontend JS sends beacons via navigator.sendBeacon.
// Rate limited to 2 req/s per IP with burst of 5 to prevent abuse.
func (m *Module) RegisterRoutes(r chi.Router) {
	readLimiter := middleware.NewGlobalRateLimiter(2.0, 5)
	r.With(readLimiter.Middleware()).Post("/analytics/read", m.handleRecordRead)
}

// RegisterAdminRoutes registers admin routes.
func (m *Module) RegisterAdminRoutes(r chi.Router) {
	r.Get("/internal-analytics", m.handleDashboard)
	r.Get("/internal-analytics/report", m.handleViewsReadsReport)
	r.Get("/internal-analytics/api/stats", m.handleAPIStats)
	r.Get("/internal-analytics/api/realtime", m.handleRealtime)
	r.Post("/internal-analytics/settings", m.handleSaveSettings)
	r.Post("/internal-analytics/aggregate", m.handleRunAggregation)
}

// TemplateFuncs returns template functions provided by the module.
func (m *Module) TemplateFuncs() template.FuncMap {
	return template.FuncMap{
		"analyticsPostStats": func(slug string) PageStats {
			if m.ctx == nil || m.ctx.DB == nil || !m.IsEnabled() {
				return PageStats{}
			}
			return m.getPageStats(context.Background(), "/"+slug)
		},
		"analyticsShowPostStats": func() bool {
			settings := m.settingsSnapshot()
			return settings.Enabled && settings.ShowPostStats
		},
		// analyticsIntReadTracker returns static JS with a server-generated nonce.
		// IMPORTANT: never interpolate user-controlled data — template.HTML bypasses auto-escape.
		"analyticsIntReadTracker": func(args ...any) template.HTML {
			if !m.IsEnabled() {
				return ""
			}
			nonce := ""
			if len(args) > 0 {
				if n, ok := args[0].(string); ok {
					nonce = n
				}
			}
			return template.HTML(m.readTrackerScript(nonce)) //nolint:gosec // static JS with sanitized nonce
		},
	}
}

// validNonceRe matches base64-encoded CSP nonce values (safe for HTML attributes).
var validNonceRe = regexp.MustCompile(`^[A-Za-z0-9+/=_-]{8,64}$`)

// readTrackerScript returns the inline JavaScript for read tracking.
// The nonce must be a server-generated CSP nonce; never pass user-controlled data.
func (m *Module) readTrackerScript(nonce string) string {
	nonceAttr := ""
	if nonce != "" && validNonceRe.MatchString(nonce) {
		nonceAttr = ` nonce="` + html.EscapeString(nonce) + `"`
	}
	return `<script` + nonceAttr + `>
(function(){
  if(document.body&&!document.body.classList.contains('single-page'))return;
  var sent=false,startTime=Date.now();
  var content=document.querySelector('.page-content,.article-content,.st-article__body,.dev-article-body');
  if(!content)return;
  var words=content.textContent.split(/\s+/).length;
  var minTime=Math.max(5,Math.min(20,Math.round(words/200*60*0.1)));
  function getScrollPercent(){
    var rect=content.getBoundingClientRect();
    var contentTop=rect.top+window.pageYOffset;
    var contentHeight=rect.height;
    if(contentHeight===0)return 0;
    var scrolled=window.pageYOffset+window.innerHeight-contentTop;
    return Math.min(100,Math.max(0,Math.round(scrolled/contentHeight*100)));
  }
  var intervalId;
  function trySend(){
    if(sent)return;
    var elapsed=Math.round((Date.now()-startTime)/1000);
    var depth=getScrollPercent();
    if(depth>=60&&elapsed>=minTime){
      sent=true;
      clearInterval(intervalId);
      var data=JSON.stringify({path:location.pathname,scroll_depth:depth,time_on_page:elapsed});
      if(navigator.sendBeacon){
        navigator.sendBeacon('/analytics/read',new Blob([data],{type:'application/json'}));
      }else{
        var x=new XMLHttpRequest();
        x.open('POST','/analytics/read');
        x.setRequestHeader('Content-Type','application/json');
        x.send(data);
      }
    }
  }
  var scrollTimer;
  window.addEventListener('scroll',function(){
    clearTimeout(scrollTimer);
    scrollTimer=setTimeout(trySend,200);
  },{passive:true});
  intervalId=setInterval(trySend,5000);
})();
</script>`
}

// AdminURL returns the admin dashboard URL.
func (m *Module) AdminURL() string {
	return "/admin/internal-analytics"
}

// EditorAdminRoutes opts the module in for editors: it reports first-party
// statistics that editors use, and every handler re-checks the role:
// requireEditorAuth for the statistics pages, requireAdminAuth for settings
// and aggregation.
func (m *Module) EditorAdminRoutes() bool { return true }

// SidebarLabel returns the display label for the admin sidebar.
func (m *Module) SidebarLabel() string {
	return "Analytics"
}

// TranslationsFS returns module translations.
func (m *Module) TranslationsFS() embed.FS {
	return localesFS
}

// Migrations returns database migrations.
func (m *Module) Migrations() []module.Migration {
	return []module.Migration{
		{
			Version:     1,
			Description: "Create page_analytics_views table",
			Up: func(db *sql.DB) error {
				_, err := db.Exec(`
					CREATE TABLE IF NOT EXISTS page_analytics_views (
						id INTEGER PRIMARY KEY AUTOINCREMENT,
						visitor_hash TEXT NOT NULL,
						path TEXT NOT NULL,
						page_id INTEGER,
						referrer_domain TEXT NOT NULL DEFAULT '',
						country_code TEXT NOT NULL DEFAULT '',
						browser TEXT NOT NULL DEFAULT '',
						os TEXT NOT NULL DEFAULT '',
						device_type TEXT NOT NULL DEFAULT 'desktop',
						language TEXT NOT NULL DEFAULT '',
						session_hash TEXT NOT NULL,
						created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
					);
					CREATE INDEX IF NOT EXISTS idx_pav_created_at ON page_analytics_views(created_at);
					CREATE INDEX IF NOT EXISTS idx_pav_path ON page_analytics_views(path);
					CREATE INDEX IF NOT EXISTS idx_pav_session ON page_analytics_views(session_hash, created_at);
					CREATE INDEX IF NOT EXISTS idx_pav_visitor ON page_analytics_views(visitor_hash, created_at);
				`)
				return err
			},
			Down: func(db *sql.DB) error {
				_, err := db.Exec(`DROP TABLE IF EXISTS page_analytics_views`)
				return err
			},
		},
		{
			Version:     2,
			Description: "Create page_analytics_hourly table",
			Up: func(db *sql.DB) error {
				_, err := db.Exec(`
					CREATE TABLE IF NOT EXISTS page_analytics_hourly (
						id INTEGER PRIMARY KEY AUTOINCREMENT,
						hour_start DATETIME NOT NULL,
						path TEXT NOT NULL,
						views INTEGER NOT NULL DEFAULT 0,
						unique_visitors INTEGER NOT NULL DEFAULT 0,
						UNIQUE(hour_start, path)
					);
					CREATE INDEX IF NOT EXISTS idx_pah_hour ON page_analytics_hourly(hour_start);
					CREATE INDEX IF NOT EXISTS idx_pah_path ON page_analytics_hourly(path, hour_start);
				`)
				return err
			},
			Down: func(db *sql.DB) error {
				_, err := db.Exec(`DROP TABLE IF EXISTS page_analytics_hourly`)
				return err
			},
		},
		{
			Version:     3,
			Description: "Create page_analytics_daily table",
			Up: func(db *sql.DB) error {
				_, err := db.Exec(`
					CREATE TABLE IF NOT EXISTS page_analytics_daily (
						id INTEGER PRIMARY KEY AUTOINCREMENT,
						date DATE NOT NULL,
						path TEXT NOT NULL,
						views INTEGER NOT NULL DEFAULT 0,
						unique_visitors INTEGER NOT NULL DEFAULT 0,
						bounces INTEGER NOT NULL DEFAULT 0,
						UNIQUE(date, path)
					);
					CREATE INDEX IF NOT EXISTS idx_pad_date ON page_analytics_daily(date);
					CREATE INDEX IF NOT EXISTS idx_pad_path ON page_analytics_daily(path, date);
				`)
				return err
			},
			Down: func(db *sql.DB) error {
				_, err := db.Exec(`DROP TABLE IF EXISTS page_analytics_daily`)
				return err
			},
		},
		{
			Version:     4,
			Description: "Create page_analytics_referrers table",
			Up: func(db *sql.DB) error {
				_, err := db.Exec(`
					CREATE TABLE IF NOT EXISTS page_analytics_referrers (
						id INTEGER PRIMARY KEY AUTOINCREMENT,
						date DATE NOT NULL,
						referrer_domain TEXT NOT NULL,
						views INTEGER NOT NULL DEFAULT 0,
						unique_visitors INTEGER NOT NULL DEFAULT 0,
						UNIQUE(date, referrer_domain)
					);
					CREATE INDEX IF NOT EXISTS idx_par_date ON page_analytics_referrers(date);
				`)
				return err
			},
			Down: func(db *sql.DB) error {
				_, err := db.Exec(`DROP TABLE IF EXISTS page_analytics_referrers`)
				return err
			},
		},
		{
			Version:     5,
			Description: "Create page_analytics_tech table",
			Up: func(db *sql.DB) error {
				_, err := db.Exec(`
					CREATE TABLE IF NOT EXISTS page_analytics_tech (
						id INTEGER PRIMARY KEY AUTOINCREMENT,
						date DATE NOT NULL,
						browser TEXT NOT NULL,
						os TEXT NOT NULL,
						device_type TEXT NOT NULL,
						views INTEGER NOT NULL DEFAULT 0,
						UNIQUE(date, browser, os, device_type)
					);
					CREATE INDEX IF NOT EXISTS idx_pat_date ON page_analytics_tech(date);
				`)
				return err
			},
			Down: func(db *sql.DB) error {
				_, err := db.Exec(`DROP TABLE IF EXISTS page_analytics_tech`)
				return err
			},
		},
		{
			Version:     6,
			Description: "Create page_analytics_geo table",
			Up: func(db *sql.DB) error {
				_, err := db.Exec(`
					CREATE TABLE IF NOT EXISTS page_analytics_geo (
						id INTEGER PRIMARY KEY AUTOINCREMENT,
						date DATE NOT NULL,
						country_code TEXT NOT NULL,
						views INTEGER NOT NULL DEFAULT 0,
						unique_visitors INTEGER NOT NULL DEFAULT 0,
						UNIQUE(date, country_code)
					);
					CREATE INDEX IF NOT EXISTS idx_pag_date ON page_analytics_geo(date);
				`)
				return err
			},
			Down: func(db *sql.DB) error {
				_, err := db.Exec(`DROP TABLE IF EXISTS page_analytics_geo`)
				return err
			},
		},
		{
			Version:     7,
			Description: "Create page_analytics_settings table",
			Up: func(db *sql.DB) error {
				_, err := db.Exec(`
					CREATE TABLE IF NOT EXISTS page_analytics_settings (
						id INTEGER PRIMARY KEY CHECK (id = 1),
						enabled INTEGER NOT NULL DEFAULT 1,
						retention_days INTEGER NOT NULL DEFAULT 365,
						exclude_paths TEXT NOT NULL DEFAULT '[]',
						current_salt TEXT NOT NULL DEFAULT '',
						salt_created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
						salt_rotation_hours INTEGER NOT NULL DEFAULT 24,
						updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
					);
					INSERT OR IGNORE INTO page_analytics_settings (id) VALUES (1);
				`)
				return err
			},
			Down: func(db *sql.DB) error {
				_, err := db.Exec(`DROP TABLE IF EXISTS page_analytics_settings`)
				return err
			},
		},
		{
			Version:     8,
			Description: "Add exclude_ips column to page_analytics_settings",
			Up: func(db *sql.DB) error {
				_, err := db.Exec(`ALTER TABLE page_analytics_settings ADD COLUMN exclude_ips TEXT NOT NULL DEFAULT '[]'`)
				return err
			},
			Down: func(db *sql.DB) error {
				// SQLite doesn't support DROP COLUMN before 3.35.0; recreate is complex.
				// Since this is just a column addition, the down migration is a no-op.
				return nil
			},
		},
		{
			Version:     9,
			Description: "Purge self-referral data matching site domain",
			Up: func(db *sql.DB) error {
				var siteURL string
				err := db.QueryRow(`SELECT value FROM config WHERE key = 'site_url'`).Scan(&siteURL)
				if err != nil || siteURL == "" {
					return nil // site_url not configured, nothing to purge
				}

				parsed, _ := url.Parse(siteURL)
				host := ""
				if parsed != nil {
					host = parsed.Host
				}
				if host == "" {
					host = siteURL
				}
				if idx := strings.LastIndex(host, ":"); idx > 0 {
					host = host[:idx]
				}
				host = strings.TrimSpace(host)
				if host == "" {
					return nil
				}

				domain := strings.TrimPrefix(strings.ToLower(host), "www.")
				wwwDomain := "www." + domain

				if _, err := db.Exec(`UPDATE page_analytics_views SET referrer_domain = '' WHERE LOWER(referrer_domain) IN (?, ?)`, domain, wwwDomain); err != nil {
					slog.Error("migration 9: failed to purge self-referral views", "error", err, "domain", domain)
				}
				if _, err := db.Exec(`DELETE FROM page_analytics_referrers WHERE LOWER(referrer_domain) IN (?, ?)`, domain, wwwDomain); err != nil {
					slog.Error("migration 9: failed to purge self-referral referrers", "error", err, "domain", domain)
				}
				return nil
			},
			Down: func(db *sql.DB) error {
				return nil // data purge is not reversible
			},
		},
		{
			Version:     10,
			Description: "Create page_analytics_reads table for read tracking",
			Up: func(db *sql.DB) error {
				_, err := db.Exec(`
					CREATE TABLE IF NOT EXISTS page_analytics_reads (
						id INTEGER PRIMARY KEY AUTOINCREMENT,
						visitor_hash TEXT NOT NULL,
						path TEXT NOT NULL,
						page_id INTEGER,
						session_hash TEXT NOT NULL,
						scroll_depth INTEGER NOT NULL DEFAULT 0,
						time_on_page INTEGER NOT NULL DEFAULT 0,
						created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
					);
					CREATE INDEX IF NOT EXISTS idx_reads_created_at ON page_analytics_reads(created_at);
					CREATE INDEX IF NOT EXISTS idx_reads_path ON page_analytics_reads(path);
					CREATE UNIQUE INDEX IF NOT EXISTS idx_reads_session_path ON page_analytics_reads(session_hash, path);
				`)
				return err
			},
			Down: func(db *sql.DB) error {
				_, err := db.Exec(`DROP TABLE IF EXISTS page_analytics_reads`)
				return err
			},
		},
		{
			Version:     11,
			Description: "Add show_post_stats column to page_analytics_settings",
			Up: func(db *sql.DB) error {
				_, err := db.Exec(`ALTER TABLE page_analytics_settings ADD COLUMN show_post_stats INTEGER NOT NULL DEFAULT 1`)
				return err
			},
			Down: func(db *sql.DB) error {
				return nil
			},
		},
	}
}

// GetTrackingMiddleware returns the tracking middleware for use in router setup.
// This should be called after Init() to ensure settings are loaded.
func (m *Module) GetTrackingMiddleware() func(next http.Handler) http.Handler {
	return m.TrackingMiddleware()
}

// IsEnabled returns whether analytics tracking is enabled.
func (m *Module) IsEnabled() bool {
	settings := m.settingsSnapshot()
	return settings.Enabled
}

// getSiteDomain reads the site domain from the config table on each call.
// This ensures config changes take effect immediately without restart.
func (m *Module) getSiteDomain() string {
	if m.ctx == nil || m.ctx.DB == nil {
		return ""
	}

	var siteURL string
	err := m.ctx.DB.QueryRowContext(m.trackingCtx, `SELECT value FROM config WHERE key = 'site_url'`).Scan(&siteURL)
	if err != nil || siteURL == "" {
		return ""
	}

	return extractDomainFromURL(siteURL)
}

// extractDomainFromURL extracts the hostname from a URL string,
// stripping the scheme, port, and path.
func extractDomainFromURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}

	host := parsed.Host
	if host == "" {
		// Might be a plain domain without scheme
		host = rawURL
	}

	// Remove port if present
	if idx := strings.LastIndex(host, ":"); idx > 0 {
		host = host[:idx]
	}

	return strings.TrimSpace(host)
}

// getExcludedIPs reads the excluded IPs list from the global config table.
// This ensures config changes take effect immediately without restart.
func (m *Module) getExcludedIPs() []string {
	if m.ctx == nil || m.ctx.DB == nil {
		return nil
	}

	var value string
	err := m.ctx.DB.QueryRowContext(m.trackingCtx, `SELECT value FROM config WHERE key = 'excluded_ips'`).Scan(&value)
	if err != nil || value == "" {
		return nil
	}

	var ips []string
	for _, line := range strings.Split(value, "\n") {
		ip := strings.TrimSpace(line)
		if ip != "" {
			ips = append(ips, ip)
		}
	}
	return ips
}
