// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sentinel

import (
	"context"
	"database/sql"
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/module"
	"github.com/olegiv/ocms-go/internal/service"
	"github.com/olegiv/ocms-go/internal/testutil"
	"github.com/olegiv/ocms-go/internal/testutil/moduleutil"
)

// flyProxyPeer is the address Fly's proxy used towards ocms-demo when a
// scanner's /.env/.env request banned it on 6 December 2026, locking every
// visitor out of the demo.
const flyProxyPeer = "172.16.6.106"

// useTrustedProxies sets the trusted-proxy list for one test.
func useTrustedProxies(t *testing.T, entries []string) {
	t.Helper()
	if err := middleware.SetTrustedProxies(entries); err != nil {
		t.Fatalf("SetTrustedProxies(%v): %v", entries, err)
	}
	t.Cleanup(func() {
		if err := middleware.SetTrustedProxies(nil); err != nil {
			t.Errorf("reset SetTrustedProxies: %v", err)
		}
	})
}

// sentinelRequest sends one request through the Sentinel middleware from
// peer, with an optional X-Forwarded-For, and returns the status code.
func sentinelRequest(m *Module, path, peer, forwardedFor string) int {
	handler := m.GetMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = net.JoinHostPort(peer, "41234")
	if forwardedFor != "" {
		req.Header.Set("X-Forwarded-For", forwardedFor)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w.Code
}

// bannedRows returns the ip_pattern of every stored ban.
func bannedRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT ip_pattern FROM sentinel_banned_ips ORDER BY ip_pattern`)
	if err != nil {
		t.Fatalf("listing bans: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var patterns []string
	for rows.Next() {
		var pattern string
		if err := rows.Scan(&pattern); err != nil {
			t.Fatalf("reading ban: %v", err)
		}
		patterns = append(patterns, pattern)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("listing bans: %v", err)
	}
	return patterns
}

// TestFlyProxyScanDoesNotLockOutVisitors reproduces the ocms-demo outage.
// Fly's proxy was not in OCMS_TRUSTED_PROXIES, so every visitor resolved to
// the proxy's own address; one scanner request to /.env/.env auto-banned it
// and every later visitor got 403.
//
// Bug state: drop the refuseSharedAutoBan call from autoBanIP and the second
// visitor is refused.
func TestFlyProxyScanDoesNotLockOutVisitors(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	useTrustedProxies(t, nil)
	m := testModule(t, db)

	if got := sentinelRequest(m, "/.env/.env", flyProxyPeer, "198.51.100.7"); got != http.StatusForbidden {
		t.Fatalf("scanner request = %d, want 403", got)
	}
	if got := sentinelRequest(m, "/", flyProxyPeer, "203.0.113.9"); got != http.StatusOK {
		t.Fatalf("next visitor behind the same proxy = %d, want 200", got)
	}
	if rows := bannedRows(t, db); len(rows) != 0 {
		t.Fatalf("stored bans %v, want none", rows)
	}
}

// TestAutoBanRefusesSharedAddresses fails when either automatic trigger (an
// auto-ban path or a honeypot) stores a ban on an address that can stand for
// many visitors: the host, a container or private network, or a configured
// trusted proxy.
func TestAutoBanRefusesSharedAddresses(t *testing.T) {
	const trustedPublicProxy = "66.241.124.107"
	addresses := []string{
		"127.0.0.1",
		"::1",
		"10.1.2.3",
		flyProxyPeer,
		"192.168.1.5",
		"fd00::1",
		"fe80::1",
		"100.64.0.1",
		"::ffff:172.16.6.106",
		trustedPublicProxy,
	}
	for _, ip := range addresses {
		t.Run(ip+"/path", func(t *testing.T) {
			db, cleanup := testutil.TestDB(t)
			t.Cleanup(cleanup)
			useTrustedProxies(t, []string{trustedPublicProxy})
			m := testModule(t, db)

			if got := sentinelRequest(m, "/wp-admin/setup.php", ip, ""); got != http.StatusForbidden {
				t.Fatalf("auto-ban path = %d, want 403", got)
			}
			if rows := bannedRows(t, db); len(rows) != 0 {
				t.Fatalf("stored bans %v, want none", rows)
			}
			if got := sentinelRequest(m, "/", ip, ""); got != http.StatusOK {
				t.Fatalf("next request = %d, want 200", got)
			}
		})
		t.Run(ip+"/honeypot", func(t *testing.T) {
			db, cleanup := testutil.TestDB(t)
			t.Cleanup(cleanup)
			useTrustedProxies(t, []string{trustedPublicProxy})
			m := testModule(t, db)

			if err := m.ctx.Hooks.CallNoResult(context.Background(), module.HookSecurityHoneypotTriggered, map[string]any{
				"ip":          ip,
				"form_slug":   "contact",
				"request_url": "/forms/contact",
			}); err != nil {
				t.Fatalf("honeypot hook: %v", err)
			}
			if rows := bannedRows(t, db); len(rows) != 0 {
				t.Fatalf("stored bans %v, want none", rows)
			}
		})
	}
}

// TestAutoBanStillBansPublicClients keeps the guard from swallowing the
// normal case: a single public address is still banned and then refused.
func TestAutoBanStillBansPublicClients(t *testing.T) {
	for _, ip := range []string{"198.51.100.9", "2606:4700::1111"} {
		t.Run(ip, func(t *testing.T) {
			db, cleanup := testutil.TestDB(t)
			t.Cleanup(cleanup)
			useTrustedProxies(t, nil)
			m := testModule(t, db)

			if got := sentinelRequest(m, "/.env", ip, ""); got != http.StatusForbidden {
				t.Fatalf("auto-ban path = %d, want 403", got)
			}
			if rows := bannedRows(t, db); !slices.Equal(rows, []string{ip}) {
				t.Fatalf("stored bans %v, want [%s]", rows, ip)
			}
			if got := sentinelRequest(m, "/", ip, ""); got != http.StatusForbidden {
				t.Fatalf("banned client = %d, want 403", got)
			}
		})
	}
}

// TestBehindTrustedProxyBansTheClient checks the configured case: with the
// proxy trusted, the ban lands on the visitor's own address and the next
// visitor behind the same proxy is served.
func TestBehindTrustedProxyBansTheClient(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	useTrustedProxies(t, []string{flyProxyPeer})
	m := testModule(t, db)

	if got := sentinelRequest(m, "/.env", flyProxyPeer, "198.51.100.7"); got != http.StatusForbidden {
		t.Fatalf("scanner request = %d, want 403", got)
	}
	if rows := bannedRows(t, db); !slices.Equal(rows, []string{"198.51.100.7"}) {
		t.Fatalf("stored bans %v, want [198.51.100.7]", rows)
	}
	if got := sentinelRequest(m, "/", flyProxyPeer, "198.51.100.7"); got != http.StatusForbidden {
		t.Fatalf("banned client = %d, want 403", got)
	}
	if got := sentinelRequest(m, "/", flyProxyPeer, "203.0.113.9"); got != http.StatusOK {
		t.Fatalf("other visitor = %d, want 200", got)
	}
}

// TestInitPurgesSharedAddressAutoBans fails when a start-up leaves an
// automatic ban on a shared address in force. Sites that already hold one,
// like ocms-demo did, are locked out until it is removed, and the admin UI is
// behind the same ban. Manual bans and public auto-bans must survive.
func TestInitPurgesSharedAddressAutoBans(t *testing.T) {
	const trustedPublicProxy = "66.241.124.107"
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	useTrustedProxies(t, []string{trustedPublicProxy})
	testModule(t, db)

	seed := []struct {
		pattern   string
		createdBy int64
	}{
		{flyProxyPeer, 0},       // removed: automatic, private
		{"127.0.0.1", 0},        // removed: automatic, loopback
		{trustedPublicProxy, 0}, // removed: automatic, trusted proxy
		{"198.51.100.9", 0},     // kept: automatic, public
		{"10.*", 0},             // kept: a pattern, not an address
		{"10.0.0.1", 1},         // kept: manual
	}
	for _, s := range seed {
		if _, err := db.Exec(`INSERT INTO sentinel_banned_ips (ip_pattern, notes, url, banned_at, created_by)
			VALUES (?, '', '', CURRENT_TIMESTAMP, ?)`, s.pattern, s.createdBy); err != nil {
			t.Fatalf("seeding %s: %v", s.pattern, err)
		}
	}

	m := New()
	m.SetEventLogger(service.NewEventService(db))
	ctx, _ := moduleutil.TestModuleContext(t, db)
	if err := m.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	want := []string{"10.*", "10.0.0.1", "198.51.100.9"}
	if rows := bannedRows(t, db); !slices.Equal(rows, want) {
		t.Fatalf("bans after Init = %v, want %v", rows, want)
	}
	if m.IsIPBanned(flyProxyPeer) {
		t.Fatalf("%s still banned in the cache", flyProxyPeer)
	}
	var events int
	if err := db.QueryRow(`SELECT COUNT(*) FROM events WHERE message = 'Sentinel removed an auto-ban on a shared address'`).Scan(&events); err != nil {
		t.Fatalf("counting events: %v", err)
	}
	if events != 3 {
		t.Fatalf("recorded %d removal events, want 3", events)
	}
}

// TestBannedIPInsertsGoThroughGuard fails when module code can store a ban
// without the shared-address guard. Only autoBanIP, which starts with the
// guard, and createBan, which records the admin who asked, may write to
// sentinel_banned_ips, and createBan is never called with the automatic
// creator 0.
//
// Bug state: add a second INSERT into sentinel_banned_ips in a new helper, or
// move the refuseSharedAutoBan check below the insert, and this names it.
func TestBannedIPInsertsGoThroughGuard(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	allowed := []string{"autoBanIP", "createBan"}
	fset := token.NewFileSet()
	var sawGuard bool
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if fn.Name.Name == "autoBanIP" {
				sawGuard = startsWithSharedGuard(fn.Body)
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.BasicLit:
					if node.Kind == token.STRING && writesBannedIPs(node.Value) && !slices.Contains(allowed, fn.Name.Name) {
						t.Errorf("%s: %s writes sentinel_banned_ips; store automatic bans through autoBanIP",
							fset.Position(node.Pos()), fn.Name.Name)
					}
				case *ast.CallExpr:
					if isCreateBanWithCreatorZero(node) {
						t.Errorf("%s: %s calls createBan with creator 0, an automatic ban that skips the guard",
							fset.Position(node.Pos()), fn.Name.Name)
					}
				}
				return true
			})
		}
	}
	if !sawGuard {
		t.Error("autoBanIP must start with `if m.refuseSharedAutoBan(...) { return nil }`")
	}
}

// writesBannedIPs reports whether a SQL literal inserts or updates rows of
// sentinel_banned_ips.
func writesBannedIPs(literal string) bool {
	upper := strings.ToUpper(literal)
	if !strings.Contains(upper, "SENTINEL_BANNED_IPS") {
		return false
	}
	return strings.Contains(upper, "INSERT") || strings.Contains(upper, "REPLACE") || strings.Contains(upper, "UPDATE")
}

// startsWithSharedGuard reports whether body opens with an if statement on
// m.refuseSharedAutoBan(...).
func startsWithSharedGuard(body *ast.BlockStmt) bool {
	if len(body.List) == 0 {
		return false
	}
	stmt, ok := body.List[0].(*ast.IfStmt)
	if !ok {
		return false
	}
	call, ok := stmt.Cond.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "refuseSharedAutoBan"
}

// isCreateBanWithCreatorZero reports whether call is m.createBan(..., 0).
func isCreateBanWithCreatorZero(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "createBan" || len(call.Args) == 0 {
		return false
	}
	lit, ok := call.Args[len(call.Args)-1].(*ast.BasicLit)
	return ok && lit.Kind == token.INT && lit.Value == "0"
}
