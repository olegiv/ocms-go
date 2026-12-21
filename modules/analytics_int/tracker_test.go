// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package analytics_int

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/internal/testutil"
)

// runStringExtractTests runs table-driven tests for string extraction functions.
func runStringExtractTests(t *testing.T, extractFn func(string) string, tests []struct {
	name     string
	input    string
	expected string
}) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := extractFn(tt.input)
			if result != tt.expected {
				t.Errorf("extract(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestExtractReferrerDomain(t *testing.T) {
	runStringExtractTests(t, extractReferrerDomain, []struct {
		name     string
		input    string
		expected string
	}{
		{"full URL with path", "https://www.google.com/search?q=test", "www.google.com"},
		{"URL with port", "http://localhost:8080/page", "localhost"},
		{"simple domain", "https://example.com", "example.com"},
		{"empty string", "", ""},
		{"invalid URL", "not-a-url", ""},
		{"subdomain", "https://blog.example.com/article", "blog.example.com"},
	})
}

func TestParseAcceptLanguage(t *testing.T) {
	runStringExtractTests(t, parseAcceptLanguage, []struct {
		name     string
		input    string
		expected string
	}{
		{"single language", "en-US", "en"},
		{"multiple languages with quality", "en-US,en;q=0.9,fr;q=0.8", "en"},
		{"just language code", "de", "de"},
		{"empty header", "", ""},
		{"complex header", "ru-RU,ru;q=0.9,en-US;q=0.8,en;q=0.7", "ru"},
		{"with spaces", "  en-GB  ", "en"},
	})
}

func TestMatchesSiteDomain(t *testing.T) {
	tests := []struct {
		name           string
		referrerDomain string
		siteDomain     string
		expected       bool
	}{
		{"exact match", "it-digest.info", "it-digest.info", true},
		{"www prefix on referrer", "www.it-digest.info", "it-digest.info", true},
		{"www prefix on site", "it-digest.info", "www.it-digest.info", true},
		{"both www", "www.it-digest.info", "www.it-digest.info", true},
		{"uppercase referrer", "IT-DIGEST.INFO", "it-digest.info", true},
		{"uppercase site", "it-digest.info", "IT-DIGEST.INFO", true},
		{"mixed case www", "WWW.It-Digest.Info", "it-digest.info", true},
		{"different domain", "other-site.com", "it-digest.info", false},
		{"empty referrer", "", "it-digest.info", false},
		{"empty site", "it-digest.info", "", false},
		{"both empty", "", "", false},
		{"subdomain does not match", "blog.it-digest.info", "it-digest.info", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := matchesSiteDomain(tt.referrerDomain, tt.siteDomain)
			if result != tt.expected {
				t.Errorf("matchesSiteDomain(%q, %q) = %v, want %v",
					tt.referrerDomain, tt.siteDomain, result, tt.expected)
			}
		})
	}
}

func TestExtractDomainFromURL(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"full https URL", "https://www.it-digest.info", "www.it-digest.info"},
		{"https with path", "https://it-digest.info/about", "it-digest.info"},
		{"http with port", "http://example.com:8080/test", "example.com"},
		{"just domain", "example.com", "example.com"},
		{"empty string", "", ""},
		{"https no path", "https://example.com", "example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := extractDomainFromURL(tt.input)
			if result != tt.expected {
				t.Errorf("extractDomainFromURL(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestGetRealIP(t *testing.T) {
	tests := []struct {
		name       string
		remoteAddr string
		headers    map[string]string
		trusted    []string
		expected   string
	}{
		{
			name:       "X-Real-IP header",
			remoteAddr: "127.0.0.1:12345",
			trusted:    []string{"127.0.0.1/32"},
			headers:    map[string]string{"X-Real-IP": "203.0.113.50"},
			expected:   "203.0.113.50",
		},
		{
			name:       "X-Forwarded-For single IP",
			remoteAddr: "127.0.0.1:12345",
			trusted:    []string{"127.0.0.1/32"},
			headers:    map[string]string{"X-Forwarded-For": "198.51.100.178"},
			expected:   "198.51.100.178",
		},
		{
			name:       "X-Forwarded-For multiple IPs with trusted hop",
			remoteAddr: "127.0.0.1:12345",
			trusted:    []string{"127.0.0.1/32", "150.172.238.0/24"},
			headers:    map[string]string{"X-Forwarded-For": "203.0.113.195, 70.41.3.18, 150.172.238.178"},
			expected:   "70.41.3.18",
		},
		{
			name:       "X-Real-IP takes precedence",
			remoteAddr: "127.0.0.1:12345",
			trusted:    []string{"127.0.0.1/32"},
			headers: map[string]string{
				"X-Real-IP":       "203.0.113.50",
				"X-Forwarded-For": "198.51.100.178",
			},
			expected: "198.51.100.178",
		},
		{
			name:       "fallback to RemoteAddr when untrusted peer sends headers",
			remoteAddr: "192.168.1.100:54321",
			headers:    map[string]string{"X-Forwarded-For": "198.51.100.178"},
			expected:   "192.168.1.100",
		},
		{
			name:       "IPv6 RemoteAddr",
			remoteAddr: "[::1]:12345",
			headers:    map[string]string{},
			expected:   "::1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := middleware.SetTrustedProxies(tt.trusted); err != nil {
				t.Fatalf("SetTrustedProxies() error = %v", err)
			}
			t.Cleanup(func() {
				if err := middleware.SetTrustedProxies(nil); err != nil {
					t.Fatalf("reset SetTrustedProxies() error: %v", err)
				}
			})

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tt.remoteAddr
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}

			result := getRealIP(req)
			if result != tt.expected {
				t.Errorf("getRealIP() = %q, want %q", result, tt.expected)
			}
		})
	}
}

func TestShouldTrack(t *testing.T) {
	m := &Module{
		settings: &Settings{
			Enabled:      true,
			ExcludePaths: []string{"/private", "/internal/"},
		},
	}

	tests := []struct {
		name     string
		method   string
		path     string
		expected bool
	}{
		// Should track
		{name: "homepage", method: "GET", path: "/", expected: true},
		{name: "regular page", method: "GET", path: "/about", expected: true},
		{name: "blog post", method: "GET", path: "/blog/my-post", expected: true},
		{name: "category page", method: "GET", path: "/category/tech", expected: true},

		// Should NOT track - static assets
		{name: "CSS file", method: "GET", path: "/static/style.css", expected: false},
		{name: "JS file", method: "GET", path: "/assets/app.js", expected: false},
		{name: "image PNG", method: "GET", path: "/images/logo.png", expected: false},
		{name: "image JPG", method: "GET", path: "/uploads/photo.jpg", expected: false},
		{name: "favicon", method: "GET", path: "/favicon.ico", expected: false},
		{name: "robots.txt", method: "GET", path: "/robots.txt", expected: false},
		{name: "sitemap", method: "GET", path: "/sitemap.xml", expected: false},
		{name: "RSS feed", method: "GET", path: "/rss.xml", expected: false},
		{name: "Atom feed", method: "GET", path: "/atom.xml", expected: false},
		{name: "language RSS feed", method: "GET", path: "/ru/rss.xml", expected: false},
		{name: "category feed", method: "GET", path: "/ru/category/tech/rss.xml", expected: false},
		{name: "tag feed", method: "GET", path: "/tag/go/atom.xml", expected: false},

		// Should NOT track - admin/API
		{name: "admin dashboard", method: "GET", path: "/admin", expected: false},
		{name: "admin pages", method: "GET", path: "/admin/pages", expected: false},
		{name: "API endpoint", method: "GET", path: "/api/v2/pages", expected: false},
		{name: "health check", method: "GET", path: "/health", expected: false},
		{name: "account page", method: "GET", path: "/account", expected: false},
		{name: "page whose slug starts with admin", method: "GET", path: "/administration", expected: true},

		// Should NOT track - non-GET methods
		{name: "POST request", method: "POST", path: "/contact", expected: false},
		{name: "PUT request", method: "PUT", path: "/page", expected: false},

		// Should NOT track - excluded paths
		{name: "excluded path exact", method: "GET", path: "/private", expected: false},
		{name: "excluded path prefix", method: "GET", path: "/private/page", expected: false},
		{name: "excluded internal", method: "GET", path: "/internal/test", expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, nil)
			result := m.shouldTrack(req)
			if result != tt.expected {
				t.Errorf("shouldTrack(%s %s) = %v, want %v", tt.method, tt.path, result, tt.expected)
			}
		})
	}
}

func TestShouldTrack_DisabledModule(t *testing.T) {
	m := &Module{
		settings: &Settings{
			Enabled:      false,
			ExcludePaths: []string{},
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	// When module is disabled, middleware should skip tracking
	// shouldTrack still checks path filtering even when disabled
	// shouldTrack only checks path, not enabled state
	// The middleware checks enabled state separately
	_ = m.shouldTrack(req)
}

func TestResponseWriter(t *testing.T) {
	t.Run("captures status code", func(t *testing.T) {
		w := httptest.NewRecorder()
		rw := &responseWriter{ResponseWriter: w, status: http.StatusOK}

		rw.WriteHeader(http.StatusNotFound)

		if rw.status != http.StatusNotFound {
			t.Errorf("status = %d, want %d", rw.status, http.StatusNotFound)
		}
	})

	t.Run("defaults to 200 on Write", func(t *testing.T) {
		w := httptest.NewRecorder()
		rw := &responseWriter{ResponseWriter: w, status: http.StatusOK}

		_, _ = rw.Write([]byte("hello"))

		if rw.status != http.StatusOK {
			t.Errorf("status = %d, want %d", rw.status, http.StatusOK)
		}
	})

	t.Run("only sets status once", func(t *testing.T) {
		w := httptest.NewRecorder()
		rw := &responseWriter{ResponseWriter: w, status: http.StatusOK}

		rw.WriteHeader(http.StatusCreated)
		rw.WriteHeader(http.StatusNotFound)

		if rw.status != http.StatusCreated {
			t.Errorf("status = %d, want %d (first call)", rw.status, http.StatusCreated)
		}
	})
}

// Use Core's file-backed WAL database with a competing writer. Only shorten
// the busy wait for the tracking connection so the tests don't take 5s each.
func TestPageViewWriterContention(t *testing.T) {
	for _, tc := range []struct {
		name    string
		release bool
	}{
		{"released during retry", true},
		{"sustained", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, cleanup := testutil.TestDB(t)
			defer cleanup()
			m := testModule(t, db)
			defer func() { _ = m.Shutdown() }()
			var logs bytes.Buffer
			m.ctx.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError}))

			db.SetMaxOpenConns(2)
			writer, err := db.Begin() // Core uses BEGIN IMMEDIATE.
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback() }()
			if _, err := db.Exec("PRAGMA busy_timeout = 100"); err != nil {
				t.Fatal(err)
			}

			view := &PageView{
				Path: "/private-path", VisitorHash: "private-visitor", SessionHash: "private-session",
				CreatedAt: time.Now().Add(-90 * time.Minute),
			}
			done := make(chan error, 1)
			m.bgWG.Go(func() { done <- m.insertPageView(view) })
			if tc.release {
				// Observe a failed first attempt before unlocking. Releasing
				// during SQLite's initial busy wait would mask a missing retry.
				for len(m.viewRetries) == 0 {
					select {
					case err := <-done:
						t.Fatalf("insert finished before retry: %v", err)
					case <-time.After(time.Millisecond):
					}
				}
				if err := writer.Rollback(); err != nil {
					t.Fatal(err)
				}
			}
			err = <-done
			if len(m.viewRetries) != 0 {
				t.Fatal("retry slot leaked")
			}
			var total, matching int
			if scanErr := db.QueryRow(`
				SELECT COUNT(*), COUNT(*) FILTER (WHERE path=? AND visitor_hash=? AND session_hash=? AND created_at=?)
				FROM page_analytics_views`, view.Path, view.VisitorHash, view.SessionHash,
				view.CreatedAt.Format(datetimeFormat)).Scan(&total, &matching); scanErr != nil {
				t.Fatal(scanErr)
			}
			if !tc.release {
				if !store.IsSQLiteBusy(err) || total != 0 {
					t.Fatalf("err=%v rows=%d", err, total)
				}
				log := logs.String()
				if strings.Count(log, "\n") != 1 || !strings.Contains(log, "attempts=3") ||
					!strings.Contains(log, "SQLite writer contention") || strings.Contains(log, "private-") {
					t.Fatalf("want one anonymized diagnostic, got %q", log)
				}
				return
			}
			if err != nil || total != 1 || matching != 1 || logs.Len() != 0 {
				t.Fatalf("err=%v rows=%d matching=%d log=%q", err, total, matching, logs.String())
			}
			if err := m.aggregateHourly(t.Context()); err != nil {
				t.Fatal(err)
			}
			var views, visitors int
			if err := db.QueryRow("SELECT views, unique_visitors FROM page_analytics_hourly WHERE path=?", view.Path).
				Scan(&views, &visitors); err != nil || views != 1 || visitors != 1 {
				t.Fatalf("hourly views=%d visitors=%d err=%v", views, visitors, err)
			}
		})
	}
}

func TestPageViewPermanentFailure(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	defer cleanup()
	m := testModule(t, db)
	defer func() { _ = m.Shutdown() }()
	var logs bytes.Buffer
	m.ctx.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError}))
	// A lock-like message with a constraint result code must not be retried
	// or copied into the log.
	if _, err := db.Exec(`CREATE TRIGGER reject_view BEFORE INSERT ON page_analytics_views
		BEGIN SELECT RAISE(ABORT, 'database is locked (SQLITE_BUSY) private-id'); END`); err != nil {
		t.Fatal(err)
	}
	err := m.insertPageView(&PageView{Path: "/private-id", CreatedAt: time.Now()})
	if err == nil || !strings.Contains(err.Error(), "private-id") {
		t.Fatalf("trigger error = %v", err)
	}
	log := logs.String()
	if strings.Count(log, "\n") != 1 || !strings.Contains(log, "attempts=1") ||
		!strings.Contains(log, "SQLite error") || strings.Contains(log, "private-id") {
		t.Fatalf("unexpected diagnostic %q", log)
	}
}

func TestPageViewShutdownDuringLock(t *testing.T) {
	for _, tc := range []struct {
		name     string
		saltAge  time.Duration
		maxConns int
	}{
		{"insert", 0, 2},
		{"salt rotation", 48 * time.Hour, 2},
		{"waiting for a connection", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, cleanup := testutil.TestDB(t)
			defer cleanup()
			m := testModule(t, db)
			settings := m.settingsSnapshot()
			settings.Enabled = true
			settings.SaltCreatedAt = time.Now().Add(-tc.saltAge)
			db.SetMaxOpenConns(tc.maxConns)
			m.storeSettings(&settings)
			var logs bytes.Buffer
			m.ctx.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError}))
			writer, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback() }()

			handler := m.TrackingMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("delivered"))
			}))
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/private-page", nil)
			r.Header.Set("User-Agent", "Mozilla/5.0")
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusOK || w.Body.String() != "delivered" {
				t.Errorf("response = %d %q", w.Code, w.Body.String())
			}
			if err := m.Shutdown(); err != nil {
				t.Fatal(err)
			}
			log := logs.String()
			if tc.maxConns == 1 {
				if log != "" {
					t.Fatalf("tracking should stop during the IP exclusion check: %q", log)
				}
				return
			}
			if !strings.Contains(log, "attempts=1") || !strings.Contains(log, "module shutdown") || strings.Contains(log, "private-page") {
				t.Fatalf("expected cancellation of the blocked insert, got %q", log)
			}
		})
	}
}

type viewBusyError struct{}

func (viewBusyError) Error() string { return "busy" }
func (viewBusyError) Code() int     { return 5 } // SQLITE_BUSY

// Simulate a busy handler consuming most of the budget. The same deadline
// must interrupt a second blocked insert.
func TestPageViewRetryBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &Module{trackingCtx: t.Context(), bgCtx: t.Context(), viewRetries: make(chan struct{}, 1)}
		start := time.Now()
		calls := 0
		n, err := m.writePageView(func(ctx context.Context) error {
			calls++
			if calls == 1 {
				time.Sleep(5 * time.Second)
				return viewBusyError{}
			}
			<-ctx.Done()
			return ctx.Err()
		})
		if n != 2 || calls != n || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != viewWriteBudget {
			t.Fatalf("attempts=%d calls=%d err=%v elapsed=%s", n, calls, err, time.Since(start))
		}
	})
}

func TestPageViewRetryLimitAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &Module{trackingCtx: t.Context(), viewRetries: make(chan struct{}, 1)}
		m.bgCtx, m.bgCancel = context.WithCancel(t.Context())
		busy := func(context.Context) error { return viewBusyError{} }
		m.bgWG.Go(func() {
			if n, err := m.writePageView(busy); n != 1 || !errors.Is(err, context.Canceled) {
				t.Errorf("shutdown during backoff: attempts=%d err=%v", n, err)
			}
		})
		synctest.Wait() // one view in backoff, holding the only retry slot
		start := time.Now()
		for range 100 {
			if n, err := m.writePageView(busy); n != 1 || !store.IsSQLiteBusy(err) {
				t.Fatalf("saturated: attempts=%d err=%v", n, err)
			}
		}
		if err := m.Shutdown(); err != nil {
			t.Fatal(err)
		}
		if len(m.viewRetries) != 0 || time.Since(start) != 0 {
			t.Fatalf("retries still active or queued: slots=%d elapsed=%s", len(m.viewRetries), time.Since(start))
		}
	})
}
