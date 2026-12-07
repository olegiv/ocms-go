// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sentinel

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/alexedwards/scs/v2"
	"github.com/go-chi/chi/v5"

	"github.com/olegiv/ocms-go/internal/i18n"
	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/render"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/internal/testutil"
	"github.com/olegiv/ocms-go/internal/testutil/moduleutil"
)

// runInDemoMode runs the calling test again in a child process with
// OCMS_DEMO_MODE=true and reports whether this process is that child.
// IsDemoMode reads the variable once per process. The child must report the
// test itself as passed, so a renamed test cannot pass by matching nothing.
func runInDemoMode(t *testing.T) bool {
	t.Helper()
	if os.Getenv("OCMS_SENTINEL_DEMO_CHILD") == "1" {
		if !middleware.IsDemoMode() {
			t.Fatal("the child run must be in demo mode")
		}
		return true
	}
	pattern := "^" + regexp.QuoteMeta(t.Name()) + "$"
	cmd := exec.Command(os.Args[0], "-test.run="+pattern, "-test.count=1", "-test.v") // #nosec G204 -- re-runs this test binary
	cmd.Env = append(os.Environ(), "OCMS_DEMO_MODE=true", "OCMS_SENTINEL_DEMO_CHILD=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("demo-mode run failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: "+t.Name()) {
		t.Fatalf("demo-mode run did not run %s:\n%s", t.Name(), out)
	}
	return false
}

// adminRouter mounts the Sentinel admin routes behind a session and a
// signed-in admin, as the real admin group does, plus GET /flash, which pops
// the session's flash message.
func adminRouter(t *testing.T, db *sql.DB) *chi.Mux {
	t.Helper()
	if err := i18n.Init(nil); err != nil {
		t.Fatal(err)
	}
	sessions := scs.New()
	renderer, err := render.New(render.Config{TemplatesFS: fstest.MapFS{}, SessionManager: sessions})
	if err != nil {
		t.Fatal(err)
	}
	ctx, _ := moduleutil.TestModuleContext(t, db)
	ctx.Render = renderer
	m := New()
	moduleutil.RunMigrations(t, db, m.Migrations())
	if err := m.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	router := chi.NewRouter()
	router.Use(sessions.LoadAndSave)
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			admin := store.User{ID: 1, Role: roleAdmin}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), middleware.ContextKeyUser, admin)))
		})
	})
	m.RegisterAdminRoutes(router)
	router.Get("/flash", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, sessions.PopString(r.Context(), "flash"))
	})
	return router
}

// sentinelRows returns every stored ban, auto-ban path, whitelist entry and
// setting, so a test can tell whether a write slipped through.
func sentinelRows(t *testing.T, db *sql.DB) string {
	t.Helper()
	var rows []string
	for _, query := range []string{
		`SELECT ip_pattern FROM sentinel_banned_ips ORDER BY id`,
		`SELECT path_pattern FROM sentinel_autoban_paths ORDER BY id`,
		`SELECT ip_pattern FROM sentinel_whitelist ORDER BY id`,
		`SELECT key || '=' || value FROM sentinel_settings ORDER BY key`,
	} {
		rows = append(rows, queryStrings(t, db, query)...)
		rows = append(rows, "|")
	}
	return strings.Join(rows, " ")
}

// queryStrings returns the single string column query selects.
func queryStrings(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	result, err := db.Query(query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer func() { _ = result.Close() }()
	var values []string
	for result.Next() {
		var value string
		if err := result.Scan(&value); err != nil {
			t.Fatal(err)
		}
		values = append(values, value)
	}
	if err := result.Err(); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return values
}

// jsonError returns the "error" field of a JSON response, or "" if there is none.
func jsonError(w *httptest.ResponseRecorder) string {
	var reply struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Success {
		return ""
	}
	return reply.Error
}

// TestSentinelWritesBlockedInDemoMode fails when a Sentinel admin route that
// changes state is reachable in demo mode, or when its refusal is invisible.
// The demo publishes its admin credentials, so one visitor adding the auto-ban
// path "/*" or a wide ban would lock every other visitor out until the nightly
// reset: the same 403 outage the banned Fly proxy address caused on
// 6 December 2026. Every non-GET route is walked, so a new write route is
// covered without editing this test. The requests carry a signed-in admin and
// target existing rows, so a write that got through would change the tables.
//
// A refusal must be shown: fetch callers (DELETE, the event log's JSON Ban
// button) get a JSON 403 with the message, form posts a flash on the Sentinel
// page. middleware.BlockWriteInDemoMode's redirect and unread cookie showed
// nothing, and fetch took the redirect for a successful delete.
//
// Bug state: remove r.Use(m.refuseWritesInDemoMode) from RegisterAdminRoutes,
// or swap it for middleware.BlockWriteInDemoMode, and every write route is
// named.
func TestSentinelWritesBlockedInDemoMode(t *testing.T) {
	if !runInDemoMode(t) {
		return
	}
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	router := adminRouter(t, db)
	for _, seed := range []string{
		`INSERT INTO sentinel_banned_ips (id, ip_pattern, created_by) VALUES (1, '198.51.100.9', 1)`,
		`INSERT INTO sentinel_whitelist (id, ip_pattern, created_by) VALUES (1, '203.0.113.5', 1)`,
	} {
		if _, err := db.Exec(seed); err != nil {
			t.Fatalf("%s: %v", seed, err)
		}
	}
	before := sentinelRows(t, db)
	message := middleware.DemoModeMessageDetailed(middleware.RestrictionSentinel)

	writes := 0
	err := chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodGet || method == http.MethodHead {
			return nil
		}
		writes++
		// Valid values, so a write that got through would change the tables.
		body := strings.NewReader("ip_pattern=203.0.113.*&path_pattern=/*&notes=demo")
		req := httptest.NewRequest(method, strings.ReplaceAll(route, "{id}", "1"), body)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		if method != http.MethodPost {
			if w.Code != http.StatusForbidden || jsonError(w) != message {
				t.Errorf("%s %s = %d %q, want a JSON 403 with %q", method, route, w.Code, w.Body.String(), message)
			}
			return nil
		}
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin/sentinel" {
			t.Errorf("%s %s = %d to %q, want 303 to /admin/sentinel", method, route, w.Code, w.Header().Get("Location"))
			return nil
		}
		flash := httptest.NewRequest(http.MethodGet, "/flash", nil)
		for _, cookie := range w.Result().Cookies() {
			flash.AddCookie(cookie)
		}
		shown := httptest.NewRecorder()
		router.ServeHTTP(shown, flash)
		if shown.Body.String() != message {
			t.Errorf("%s %s left flash %q, want %q", method, route, shown.Body.String(), message)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking routes: %v", err)
	}
	// Ban, AJAX ban, delete ban, path create/delete, whitelist create/delete,
	// settings.
	if writes < 8 {
		t.Fatalf("walked %d write routes, want at least 8", writes)
	}

	// The event log's Ban button posts JSON and shows the error as a toast.
	req := httptest.NewRequest(http.MethodPost, "/sentinel/ban", strings.NewReader(`{"ip":"198.51.100.7","url":""}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || jsonError(w) != message {
		t.Errorf("JSON POST /sentinel/ban = %d %q, want a JSON 403 with %q", w.Code, w.Body.String(), message)
	}

	if after := sentinelRows(t, db); after != before {
		t.Fatalf("demo-mode writes changed Sentinel data:\nbefore %s\nafter  %s", before, after)
	}
}

// TestSentinelWritesReachHandlersOutsideDemoMode fails when the demo-mode
// refusal leaks into a normal site: every write route must still reach its
// handler, which answers 401 without a signed-in user, or 404 for a missing
// entry.
func TestSentinelWritesReachHandlersOutsideDemoMode(t *testing.T) {
	if middleware.IsDemoMode() {
		t.Skip("OCMS_DEMO_MODE is set for this test process")
	}
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	m := testModule(t, db)
	router := chi.NewRouter()
	m.RegisterAdminRoutes(router)

	writes := 0
	err := chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodGet || method == http.MethodHead {
			return nil
		}
		writes++
		req := httptest.NewRequest(method, strings.ReplaceAll(route, "{id}", "999999"), strings.NewReader("ip_pattern=198.51.100.7"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		want := http.StatusUnauthorized
		if method == http.MethodDelete {
			want = http.StatusNotFound
		}
		if w.Code != want {
			t.Errorf("%s %s = %d %q, want %d from its handler", method, route, w.Code, w.Body.String(), want)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking routes: %v", err)
	}
	if writes < 8 {
		t.Fatalf("walked %d write routes, want at least 8", writes)
	}
}
