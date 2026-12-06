// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sentinel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/testutil"
)

// TestSentinelWritesBlockedInDemoMode fails when a Sentinel admin route that
// changes state is reachable in demo mode. The demo publishes its admin
// credentials, so one visitor adding the auto-ban path "/*" or a wide ban
// would lock every other visitor out until the nightly reset: the same 403
// outage the banned Fly proxy address caused on 6 December 2026. Every
// non-GET route is walked, so a new write route is covered without editing
// this test.
//
// IsDemoMode reads OCMS_DEMO_MODE once per process, so the checks run in a
// child process started with it set.
//
// Bug state: remove the BlockWriteInDemoMode line from RegisterAdminRoutes
// and every write route is named.
func TestSentinelWritesBlockedInDemoMode(t *testing.T) {
	if os.Getenv("OCMS_SENTINEL_DEMO_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSentinelWritesBlockedInDemoMode$", "-test.count=1") // #nosec G204 -- re-runs this test binary
		cmd.Env = append(os.Environ(), "OCMS_DEMO_MODE=true", "OCMS_SENTINEL_DEMO_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("demo-mode run failed: %v\n%s", err, out)
		}
		return
	}
	if !middleware.IsDemoMode() {
		t.Fatal("the child run must be in demo mode")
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
		body := strings.NewReader("ip_pattern=*&path_pattern=/*&notes=demo")
		req := httptest.NewRequest(method, strings.ReplaceAll(route, "{id}", "1"), body)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if !refusedForDemo(w) {
			t.Errorf("%s %s reached its handler in demo mode (status %d)", method, route, w.Code)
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

	var bans, paths, whitelisted int
	if err := db.QueryRow(`SELECT
		(SELECT COUNT(*) FROM sentinel_banned_ips),
		(SELECT COUNT(*) FROM sentinel_autoban_paths WHERE created_by != 0),
		(SELECT COUNT(*) FROM sentinel_whitelist)`).Scan(&bans, &paths, &whitelisted); err != nil {
		t.Fatalf("counting rows: %v", err)
	}
	if bans+paths+whitelisted != 0 {
		t.Fatalf("demo-mode writes stored bans=%d paths=%d whitelist=%d", bans, paths, whitelisted)
	}

	// The event log's Ban button reads JSON and treats a redirect as an
	// inactive module, so its endpoint must answer with the demo message.
	req := httptest.NewRequest(http.MethodPost, "/sentinel/ban", strings.NewReader(`{"ip":"198.51.100.7","url":""}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	var reply struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatalf("POST /sentinel/ban answered %d %q, not JSON: %v", w.Code, w.Body.String(), err)
	}
	want := middleware.DemoModeMessageDetailed(middleware.RestrictionSentinel)
	if w.Code != http.StatusForbidden || w.Header().Get("Location") != "" || reply.Success || reply.Error != want {
		t.Fatalf("POST /sentinel/ban = %d location=%q %+v, want 403 with error %q",
			w.Code, w.Header().Get("Location"), reply, want)
	}
}

// refusedForDemo reports whether a response is a demo-mode refusal: the
// BlockWriteInDemoMode redirect, or the JSON error of an endpoint that
// answers fetch calls.
func refusedForDemo(w *httptest.ResponseRecorder) bool {
	if strings.Contains(w.Header().Get("Set-Cookie"), "demo_blocked=") {
		return true
	}
	var reply struct {
		Error string `json:"error"`
	}
	return w.Code == http.StatusForbidden &&
		json.Unmarshal(w.Body.Bytes(), &reply) == nil &&
		reply.Error == middleware.DemoModeMessageDetailed(middleware.RestrictionSentinel)
}
