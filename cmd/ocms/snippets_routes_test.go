// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	apiv2 "github.com/olegiv/ocms-go/internal/api/v2"
	"github.com/olegiv/ocms-go/internal/module"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/internal/util"
	"github.com/olegiv/ocms-go/modules/snippets"
)

type blogFeedModule struct{ module.BaseModule }

func (*blogFeedModule) RegisterRoutes(r chi.Router) {
	r.Get("/blog/feed", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
}

type widgetsModule struct{ module.BaseModule }

func (*widgetsModule) RegisterRoutes(r chi.Router) {
	r.Route("/widgets", func(widgets chi.Router) {
		widgets.Get("/list", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
		widgets.Route("/custom", func(custom chi.Router) {
			custom.NotFound(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "widget not found", http.StatusNotFound)
			})
		})
	})
}

func TestProductionSnippetNotFoundIsolation(t *testing.T) {
	const (
		child    = "OCMS_TEST_PRODUCTION_SNIPPET_404"
		dbPath   = "snippets.db"
		password = "snippet-test-password"
		marker   = "snippet404Marker()"
		origin   = "https://not-found-styles.example.test"
	)
	if os.Getenv(child) != "1" {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProductionSnippetNotFoundIsolation$")
		cmd.Dir = t.TempDir()
		cmd.Env = []string{
			child + "=1", "OCMS_ENV=development", "OCMS_DO_SEED=true", "OCMS_DB_PATH=" + dbPath,
			"OCMS_SEED_ADMIN_PASSWORD=" + password, "OCMS_SESSION_SECRET=test-secret-key-32-bytes-long!!!",
			"OCMS_SITE_URL=http://127.0.0.1:8080", "OCMS_ACTIVE_THEME=default", "OCMS_OAUTH_ENABLED=true",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("production 404 router: %v\n%s", err, out)
		}
		return
	}

	db, err := store.NewDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	if err = store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO languages (code, name, native_name, is_active) VALUES ('fr', 'French', 'Français', 1)`); err != nil {
		t.Fatal(err)
	}
	// Register only in this test's child process.
	module.RegisterCustomModule(&blogFeedModule{module.NewBaseModule("test_blog_feed", "1.0.0", "Blog feed fixture")})
	module.RegisterCustomModule(&widgetsModule{module.NewBaseModule("test_widgets", "1.0.0", "Mounted widgets fixture")})
	inspect := func(r chi.Router) error {
		var cookies []*http.Cookie
		request := func(method, path string, form url.Values) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			for _, cookie := range cookies {
				req.AddCookie(cookie)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			return w
		}
		login := request(http.MethodPost, "/login", url.Values{"email": {store.DefaultAdminEmail}, "password": {password}})
		response := login.Result()
		cookies = response.Cookies()
		if closeErr := response.Body.Close(); closeErr != nil {
			return closeErr
		}
		if login.Code != http.StatusSeeOther || len(cookies) == 0 {
			return fmt.Errorf("seeded admin login: status %d, location %q", login.Code, login.Header().Get("Location"))
		}
		page := request(http.MethodPost, "/admin/pages", url.Values{
			"title": {"Alias target"}, "slug": {"alias-target"}, "status": {"published"},
			"page_type": {"page"}, "language_code": {"en"}, "aliases[]": {"api/guide", "widgets/help", "widgets/custom/help"},
		})
		if page.Code != http.StatusSeeOther || page.Header().Get("Location") != "/admin/pages" {
			return fmt.Errorf("save alias target: status %d, location %q", page.Code, page.Header().Get("Location"))
		}
		checkAlias := func(t *testing.T) {
			for _, path := range []string{"/api/guide", "/widgets/help"} {
				t.Run(path, func(t *testing.T) {
					w := request(http.MethodGet, path, nil)
					if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/alias-target" {
						t.Fatalf("alias: status %d, location %q", w.Code, w.Header().Get("Location"))
					}
				})
			}
		}
		t.Run("alias-with-module-off", checkAlias)

		toggle := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/admin/modules/"+snippets.Name+"/toggle",
			strings.NewReader(fmt.Sprintf(`{"active":true,"password":%q}`, password)))
		toggle.Header.Set("Content-Type", "application/json")
		toggle.Header.Set("Sec-Fetch-Site", "same-origin")
		for _, cookie := range cookies {
			toggle.AddCookie(cookie)
		}
		enabled := httptest.NewRecorder()
		r.ServeHTTP(enabled, toggle)
		if enabled.Code != http.StatusOK {
			return fmt.Errorf("enable snippets: status %d, body %s", enabled.Code, enabled.Body)
		}
		head := `<link rel="stylesheet" href="` + origin + `/a.css"><script>` + marker + `</script>`
		saved := request(http.MethodPost, "/admin/snippets", url.Values{"snippet_head": {head}, "snippet_footer": {""}, "snippet_version": {"0"}})
		if saved.Code != http.StatusSeeOther || saved.Header().Get("Location") != "/admin/snippets" {
			return fmt.Errorf("save site snippets: status %d, location %q", saved.Code, saved.Header().Get("Location"))
		}
		t.Run("alias-with-module-on", checkAlias)
		for _, path := range []string{"/blog/feed", "/widgets/list"} {
			if w := request(http.MethodGet, path, nil); w.Code != http.StatusNoContent {
				return fmt.Errorf("module fixture %s: status %d", path, w.Code)
			}
		}

		paths := []string{
			"/admin/unknown", "/api/v2/unknown", "/api/mcp/unknown", "/account/unknown", "/login/unknown",
			"/preview/unknown", "/health/unknown", "/.well-known/unknown", "/oauth/unknown", "/session/unknown",
			"/static/unknown", "/themes/unknown", "/uploads/unknown", "/embed/unknown", "/analytics/unknown",
			"/csp-report/unknown", "/logout/unknown", "/language/unknown", "/example/unknown", "/api",
			"/ordinary/unknown", "/ordinary-unknown", "/blog/unknown", "/fr/ordinary/unknown", "/fr/widgets/unknown",
			"/widgets/unknown", "/widgets/custom/help",
		}
		// Exercise namespaces discovered at registration time too, including
		// custom modules and core routes whose paths the AST scan cannot resolve.
		if walkErr := chi.Walk(r, func(_ string, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			segment, _, _ := strings.Cut(strings.TrimPrefix(pattern, "/"), "/")
			if segment == "" || strings.ContainsAny(segment, "{*") || util.IsPrivateRoutePath("/"+segment) {
				return nil
			}
			if _, classified := frontend404Segments[segment]; !classified {
				path := "/" + segment + "/unknown"
				if !slices.Contains(paths, path) {
					paths = append(paths, path)
				}
			}
			return nil
		}); walkErr != nil {
			return walkErr
		}
		for _, path := range paths {
			t.Run(path, func(t *testing.T) {
				if path != "/admin/unknown" {
					cookies = nil
				}
				w := request(http.MethodGet, path, nil)
				if w.Code != http.StatusNotFound {
					t.Fatalf("status %d, want 404", w.Code)
				}
				// Themed HTML carries a per-request CSP nonce: no cache may keep it.
				if cacheControl := w.Result().Header.Values("Cache-Control"); strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") &&
					!slices.Contains(cacheControl, "no-store") {
					t.Fatalf("HTML 404 Cache-Control = %q, want no-store", cacheControl)
				}
				public := path == "/ordinary/unknown" || path == "/ordinary-unknown" || path == "/blog/unknown" ||
					path == "/fr/ordinary/unknown" || path == "/fr/widgets/unknown"
				if strings.Contains(w.Body.String(), marker) != public ||
					strings.Contains(w.Header().Get("Content-Security-Policy"), origin) != public {
					t.Fatal("unexpected snippet HTML or stylesheet origin on 404")
				}
				switch path {
				case "/api/v2/unknown":
					var problem apiv2.ErrorBody
					if decodeErr := json.Unmarshal(w.Body.Bytes(), &problem); decodeErr != nil || problem.Error.Code != "not_found" {
						t.Fatalf("expected REST API not_found response, got %q", w.Body.String())
					}
				case "/api/mcp/unknown":
					if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
						t.Fatalf("expected MCP transport 404, got %s", w.Header().Get("Content-Type"))
					}
				case "/widgets/unknown":
					if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || strings.Contains(w.Body.String(), `nonce=`) {
						t.Fatalf("expected plain module 404 without nonce markup, got %q: %q", w.Header().Get("Content-Type"), w.Body.String())
					}
				case "/widgets/custom/help":
					if w.Body.String() != "widget not found\n" {
						t.Fatalf("expected module's custom 404, got %q", w.Body.String())
					}
				}
			})
		}
		return nil
	}
	if err = run(false, inspect); err != nil {
		t.Fatal(err)
	}
}
