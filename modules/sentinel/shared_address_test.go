// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sentinel

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

// seedBans stores bans directly, as an older version would have left them.
func seedBans(t *testing.T, db *sql.DB, bans []seededBan) {
	t.Helper()
	for _, ban := range bans {
		if _, err := db.Exec(`INSERT INTO sentinel_banned_ips (ip_pattern, notes, url, banned_at, created_by)
			VALUES (?, ?, ?, CURRENT_TIMESTAMP, ?)`, ban.pattern, "Auto-banned for accessing: "+ban.url, ban.url, ban.createdBy); err != nil {
			t.Fatalf("seeding %s: %v", ban.pattern, err)
		}
	}
}

// seededBan is one row for seedBans.
type seededBan struct {
	pattern   string
	url       string
	createdBy int64
}

// TestInitPurgesSharedAddressAutoBans fails when a start-up leaves an
// automatic ban on a shared address in force, or drops what triggered it.
// Sites that already hold one, like ocms-demo did, are locked out until it is
// removed, and the admin UI is behind the same ban. Manual bans and public
// auto-bans must survive.
func TestInitPurgesSharedAddressAutoBans(t *testing.T) {
	const trustedPublicProxy = "66.241.124.107"
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	useTrustedProxies(t, []string{trustedPublicProxy})
	testModule(t, db)

	seedBans(t, db, []seededBan{
		{flyProxyPeer, "/.env/.env", 0},  // removed: automatic, private
		{"127.0.0.1", "/wp-admin", 0},    // removed: automatic, loopback
		{trustedPublicProxy, "/.env", 0}, // removed: automatic, trusted proxy
		{"198.51.100.9", "/.env", 0},     // kept: automatic, public
		{"10.*", "", 0},                  // kept: a pattern, not an address
		{"10.0.0.1", "/admin/events", 1}, // kept: manual
	})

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
	// The removed row may be the only remaining record of what triggered the ban.
	var requestURL, metadata string
	if err := db.QueryRow(`SELECT request_url, metadata FROM events
		WHERE message = 'Sentinel removed an auto-ban on a shared address' AND ip_address = ?`, flyProxyPeer).
		Scan(&requestURL, &metadata); err != nil {
		t.Fatalf("reading the removal event: %v", err)
	}
	if requestURL != "/.env/.env" || !strings.Contains(metadata, "banned_at") || !strings.Contains(metadata, "Auto-banned for accessing") {
		t.Fatalf("removal event kept url %q, metadata %s; want the triggering URL, note and ban time", requestURL, metadata)
	}
}

// TestInitPurgeWorksOnOneConnection fails when the purge writes while its own
// read is still open. An in-memory database runs on a single connection, where
// that DELETE would wait for the open read forever and start-up would hang.
func TestInitPurgeWorksOnOneConnection(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	useTrustedProxies(t, nil)
	testModule(t, db)
	seedBans(t, db, []seededBan{{flyProxyPeer, "/.env", 0}, {"127.0.0.1", "/.env", 0}})
	db.SetMaxOpenConns(1)

	ctx, _ := moduleutil.TestModuleContext(t, db)
	done := make(chan error, 1)
	go func() { done <- New().Init(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Init: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Init did not finish on a single-connection database")
	}
	if rows := bannedRows(t, db); len(rows) != 0 {
		t.Fatalf("bans after Init = %v, want none", rows)
	}
}

// TestInitFailsWhenPurgeFails pins the policy for a failed clean-up: Init
// fails, which stops the server when Sentinel is active. Carrying on would load
// the very ban that locks every visitor out, as a failed cache load already
// would.
func TestInitFailsWhenPurgeFails(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	useTrustedProxies(t, nil)
	testModule(t, db)
	seedBans(t, db, []seededBan{{flyProxyPeer, "/.env", 0}})
	if _, err := db.Exec(`CREATE TRIGGER refuse_ban_delete BEFORE DELETE ON sentinel_banned_ips
		BEGIN SELECT RAISE(ABORT, 'database is locked'); END`); err != nil {
		t.Fatal(err)
	}

	ctx, _ := moduleutil.TestModuleContext(t, db)
	err := New().Init(ctx)
	if err == nil || !strings.Contains(err.Error(), "removing automatic ban on "+flyProxyPeer) {
		t.Fatalf("Init error = %v, want the failed removal of %s", err, flyProxyPeer)
	}
}

// TestInitPurgeRecordsOnlyItsOwnRemovals fails when the purge records a
// removal its DELETE did not make, as when another process sharing the
// database removed the row first. A trigger that silently skips the DELETE
// stands in for that process.
func TestInitPurgeRecordsOnlyItsOwnRemovals(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	useTrustedProxies(t, nil)
	testModule(t, db)
	seedBans(t, db, []seededBan{{flyProxyPeer, "/.env", 0}})
	if _, err := db.Exec(`CREATE TRIGGER skip_ban_delete BEFORE DELETE ON sentinel_banned_ips
		BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}

	m := New()
	m.SetEventLogger(service.NewEventService(db))
	ctx, _ := moduleutil.TestModuleContext(t, db)
	if err := m.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	var events int
	if err := db.QueryRow(`SELECT COUNT(*) FROM events WHERE message = 'Sentinel removed an auto-ban on a shared address'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 0 {
		t.Fatalf("recorded %d removal events for a row it did not remove, want 0", events)
	}
}

// failingEventLogger is an EventLogger whose every write fails.
type failingEventLogger struct{}

func (failingEventLogger) LogEvent(context.Context, string, string, string, *int64, string, string, map[string]any) error {
	return errors.New("event log unavailable")
}

// TestInitPurgeSurvivesEventLogFailure fails when a failed Event Log write
// stops start-up or keeps the ban. Returning that error would turn an Event
// Log problem into a server that refuses to start with the lockout in place.
func TestInitPurgeSurvivesEventLogFailure(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	useTrustedProxies(t, nil)
	testModule(t, db)
	seedBans(t, db, []seededBan{{flyProxyPeer, "/.env", 0}})

	m := New()
	m.SetEventLogger(failingEventLogger{})
	ctx, _ := moduleutil.TestModuleContext(t, db)
	if err := m.Init(ctx); err != nil {
		t.Fatalf("Init with a failing Event Log: %v", err)
	}
	if rows := bannedRows(t, db); len(rows) != 0 {
		t.Fatalf("bans after Init = %v, want none", rows)
	}
}

// TestInitPurgeKeepsTheBanTime fails when the removal event loses the time an
// older version stored the ban at. The row is written with the statement
// autoBanIP uses, so it has the shape older versions left behind.
func TestInitPurgeKeepsTheBanTime(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	useTrustedProxies(t, nil)
	testModule(t, db)
	bannedAt := time.Date(2026, time.December, 6, 21, 35, 31, 0, time.UTC)
	if _, err := db.Exec(`INSERT OR IGNORE INTO sentinel_banned_ips (ip_pattern, country_code, notes, url, banned_at, created_by)
		VALUES (?, ?, ?, ?, ?, 0)`, flyProxyPeer, "", "Auto-banned for accessing: /.env/.env", "/.env/.env", bannedAt); err != nil {
		t.Fatal(err)
	}

	m := New()
	m.SetEventLogger(service.NewEventService(db))
	ctx, _ := moduleutil.TestModuleContext(t, db)
	if err := m.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	var metadata string
	if err := db.QueryRow(`SELECT metadata FROM events WHERE message = 'Sentinel removed an auto-ban on a shared address'`).Scan(&metadata); err != nil {
		t.Fatalf("reading the removal event: %v", err)
	}
	if !strings.Contains(metadata, "2026-12-06") || !strings.Contains(metadata, "21:35:31") {
		t.Fatalf("removal event metadata %s lacks the ban time %s", metadata, bannedAt)
	}
}

// TestSharedAddressReason checks the address classification directly: both
// CGNAT edges, IPv4-mapped forms (which GetClientIP unmaps), zoned addresses
// (which a link-local IPv6 peer can produce), and a trusted proxy on a
// private address, which must count as a trusted proxy so it gets the right
// hint.
func TestSharedAddressReason(t *testing.T) {
	useTrustedProxies(t, []string{"2a09:8280:1::/48", flyProxyPeer})
	for _, tt := range []struct {
		ip, want string
	}{
		{"198.51.100.9", ""},
		{"2606:4700::1111", ""},
		{"100.63.255.255", ""}, // just below CGNAT
		{"100.128.0.0", ""},    // just above CGNAT
		{"100.64.0.1", sharedReasonCGNAT},
		{"100.127.255.255", sharedReasonCGNAT},
		{flyProxyPeer, sharedReasonTrustedProxy},
		{"172.16.6.107", sharedReasonPrivate},
		{"::ffff:100.64.0.1", sharedReasonCGNAT},
		{"0.0.0.0", sharedReasonUnspecified},
		{"::", sharedReasonUnspecified},
		{"::ffff:0.0.0.0", sharedReasonUnspecified},
		{"127.0.0.1", sharedReasonLoopback},
		{"::1", sharedReasonLoopback},
		{"10.1.2.3", sharedReasonPrivate},
		{"::ffff:172.16.6.107", sharedReasonPrivate},
		{"fd00::1", sharedReasonPrivate},
		{"169.254.0.1", sharedReasonLinkLocal},
		{"fe80::1", sharedReasonLinkLocal},
		{"2a09:8280:1::cf:f0e6:0", sharedReasonTrustedProxy},
		{"fe80::1%eth0", sharedReasonInvalid},
		{"", sharedReasonInvalid},
		{"unknown", sharedReasonInvalid},
		{"198.51.100.9:80", sharedReasonInvalid},
	} {
		if got := sharedAddressReason(tt.ip); got != tt.want {
			t.Errorf("sharedAddressReason(%q) = %q, want %q", tt.ip, got, tt.want)
		}
	}
}

// levelRecorder is a slog handler that counts Warn records and their hints.
type levelRecorder struct {
	mu    sync.Mutex
	warns int
	hints []string
}

func (h *levelRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (h *levelRecorder) Handle(_ context.Context, r slog.Record) error {
	if r.Level != slog.LevelWarn {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.warns++
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "hint" {
			h.hints = append(h.hints, a.Value.String())
		}
		return true
	})
	return nil
}

func (h *levelRecorder) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *levelRecorder) WithGroup(string) slog.Handler      { return h }

// recordingModule returns an initialised module whose logger is a recorder.
func recordingModule(t *testing.T) (*Module, *levelRecorder, *sql.DB) {
	t.Helper()
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	m := testModule(t, db)
	recorder := &levelRecorder{}
	m.ctx.Logger = slog.New(recorder)
	return m, recorder, db
}

// TestSharedAddressWarnings fails when an address past the warning cap is no
// longer refused, when an address is warned about more than once, or when
// invalid strings each take a slot in the warn-once set.
func TestSharedAddressWarnings(t *testing.T) {
	useTrustedProxies(t, nil)
	m, recorder, db := recordingModule(t)

	for i := range maxSharedWarnings + 44 {
		ip := fmt.Sprintf("10.0.%d.%d", i/250, i%250)
		if !m.refuseSharedAutoBan(ip, "/.env") {
			t.Fatalf("address %d (%s) was not refused", i, ip)
		}
		if !m.refuseSharedAutoBan(ip, "/.env") {
			t.Fatalf("repeated address %s was not refused", ip)
		}
	}
	if recorder.warns != maxSharedWarnings || len(m.sharedWarned) != maxSharedWarnings {
		t.Fatalf("%d warnings for %d remembered addresses, want %d of each",
			recorder.warns, len(m.sharedWarned), maxSharedWarnings)
	}
	if rows := bannedRows(t, db); len(rows) != 0 {
		t.Fatalf("stored bans %v, want none", rows)
	}

	invalid, invalidRecorder, _ := recordingModule(t)
	for i := range 300 {
		if !invalid.refuseSharedAutoBan(fmt.Sprintf("fe80::1%%%s", strings.Repeat("x", i+1)), "/.env") {
			t.Fatalf("invalid address %d was not refused", i)
		}
	}
	if invalidRecorder.warns != 1 || len(invalid.sharedWarned) != 1 {
		t.Fatalf("%d warnings and %d remembered keys for invalid addresses, want 1 of each",
			invalidRecorder.warns, len(invalid.sharedWarned))
	}
}

// TestSharedAddressHints fails when the warning gives a trusted proxy,
// private or public, the advice to trust it, or gives an untrusted address
// the advice meant for a trusted proxy. Fly's trusted proxy peer is private.
func TestSharedAddressHints(t *testing.T) {
	useTrustedProxies(t, []string{flyProxyPeer, "66.241.124.107"})
	m, recorder, _ := recordingModule(t)
	m.refuseSharedAutoBan(flyProxyPeer, "/.env")
	m.refuseSharedAutoBan("66.241.124.107", "/.env")
	m.refuseSharedAutoBan("10.9.9.9", "/.env")
	if len(recorder.hints) != 3 {
		t.Fatalf("hints = %q, want three", recorder.hints)
	}
	for i, ip := range []string{flyProxyPeer, "66.241.124.107"} {
		if !strings.Contains(recorder.hints[i], "make it set X-Forwarded-For") {
			t.Errorf("trusted proxy %s got hint %q, want the forwarding fix", ip, recorder.hints[i])
		}
	}
	if !strings.Contains(recorder.hints[2], "list it in") || strings.Contains(recorder.hints[2], "make it set") {
		t.Errorf("untrusted private address got hint %q, want the trust fix", recorder.hints[2])
	}
}

// TestSharedAddressRefusalsReachTheEventLog fails when a refused address does
// not leave its own security event. The Event Log keeps one Warn log record
// per message text every 30 seconds, so a second shared address within that
// window was lost when refusals were only logged.
func TestSharedAddressRefusalsReachTheEventLog(t *testing.T) {
	useTrustedProxies(t, nil)
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	m := testModule(t, db)
	m.SetEventLogger(service.NewEventService(db))
	for range 2 {
		for _, ip := range []string{flyProxyPeer, "10.9.9.9"} {
			if !m.refuseSharedAutoBan(ip, "/.env") {
				t.Fatalf("%s was not refused", ip)
			}
		}
	}
	rows, err := db.Query(`SELECT ip_address FROM events
		WHERE message = 'Sentinel did not auto-ban a shared address' AND category = 'security' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var recorded []string
	for rows.Next() {
		var ip string
		if err := rows.Scan(&ip); err != nil {
			t.Fatal(err)
		}
		recorded = append(recorded, ip)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{flyProxyPeer, "10.9.9.9"}; !slices.Equal(recorded, want) {
		t.Fatalf("security events for %v, want one each for %v", recorded, want)
	}
}

// flakyEventLogger fails its first write and records the IP of every write
// after that.
type flakyEventLogger struct {
	calls    int
	recorded []string
}

func (l *flakyEventLogger) LogEvent(_ context.Context, _, _, _ string, _ *int64, ip, _ string, _ map[string]any) error {
	l.calls++
	if l.calls == 1 {
		return errors.New("database is locked")
	}
	l.recorded = append(l.recorded, ip)
	return nil
}

// useEventRetryCooldown sets sharedEventRetryCooldown for one test.
func useEventRetryCooldown(t *testing.T, cooldown time.Duration) {
	t.Helper()
	previous := sharedEventRetryCooldown
	sharedEventRetryCooldown = cooldown
	t.Cleanup(func() { sharedEventRetryCooldown = previous })
}

// TestSharedAddressRefusalRetriesAFailedEvent fails when one failed Event Log
// write silences an address for the life of the process: once the cooldown
// has passed the next refusal must try again, and once recorded the address
// must stay quiet.
func TestSharedAddressRefusalRetriesAFailedEvent(t *testing.T) {
	useTrustedProxies(t, nil)
	useEventRetryCooldown(t, 0)
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	m := testModule(t, db)
	logger := &flakyEventLogger{}
	m.SetEventLogger(logger)
	for range 3 {
		m.refuseSharedAutoBan(flyProxyPeer, "/.env")
	}
	if logger.calls != 2 || !slices.Equal(logger.recorded, []string{flyProxyPeer}) {
		t.Fatalf("%d event writes recording %v, want a retry after the failure and then silence", logger.calls, logger.recorded)
	}
}

// TestSharedAddressRefusalWaitsOutTheCooldown fails when a failing Event Log
// write is retried on every refusal. While the database stays unavailable,
// each scanner request would otherwise add a write and an error line.
func TestSharedAddressRefusalWaitsOutTheCooldown(t *testing.T) {
	useTrustedProxies(t, nil)
	useEventRetryCooldown(t, time.Hour)
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	m := testModule(t, db)
	m.SetEventLogger(&failingCountingLogger{})
	for range 5 {
		m.refuseSharedAutoBan(flyProxyPeer, "/.env")
	}
	if calls := m.eventLogger.(*failingCountingLogger).calls; calls != 1 {
		t.Fatalf("%d event writes during the cooldown, want 1", calls)
	}
}

// failingCountingLogger is an EventLogger whose writes always fail.
type failingCountingLogger struct{ calls int }

func (l *failingCountingLogger) LogEvent(context.Context, string, string, string, *int64, string, string, map[string]any) error {
	l.calls++
	return errors.New("database is locked")
}

// TestFetchMetadataNeverPreventsAutoBan fails when a trap hit escapes the ban
// because of its Fetch metadata. Sec-Fetch-Site is set by the client, so a
// scanner can send any value: every value, and none, must be banned, through
// the path trigger and the honeypot hook alike. Before the hit the address's
// ordinary requests pass; after it they are refused, whatever header they
// carry.
//
// Bug state: skip or defer the ban for any Sec-Fetch-Site value, or let the
// header lift a stored ban, and this fails.
func TestFetchMetadataNeverPreventsAutoBan(t *testing.T) {
	useTrustedProxies(t, nil)
	for _, site := range []string{"cross-site", "same-site", "same-origin", "none", ""} {
		t.Run("path Sec-Fetch-Site="+site, func(t *testing.T) {
			db, cleanup := testutil.TestDB(t)
			t.Cleanup(cleanup)
			m := testModule(t, db)
			handler := m.GetMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			for _, step := range []struct {
				path string
				want int
			}{
				{"/", http.StatusOK},
				{"/.env", http.StatusForbidden},
				{"/", http.StatusForbidden},
			} {
				req := httptest.NewRequest(http.MethodGet, step.path, nil)
				req.RemoteAddr = "198.51.100.7:4000"
				if site != "" {
					req.Header.Set("Sec-Fetch-Site", site)
				}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				if w.Code != step.want {
					t.Fatalf("%s = %d, want %d", step.path, w.Code, step.want)
				}
			}
			if rows := bannedRows(t, db); !slices.Equal(rows, []string{"198.51.100.7"}) {
				t.Fatalf("stored bans %v, want the address banned", rows)
			}
		})
		t.Run("honeypot Sec-Fetch-Site="+site, func(t *testing.T) {
			db, cleanup := testutil.TestDB(t)
			t.Cleanup(cleanup)
			m := testModule(t, db)
			if err := m.ctx.Hooks.CallNoResult(context.Background(), module.HookSecurityHoneypotTriggered, map[string]any{
				"ip":             "198.51.100.7",
				"form_slug":      "contact",
				"request_url":    "/forms/contact",
				"sec_fetch_site": site,
			}); err != nil {
				t.Fatalf("honeypot hook: %v", err)
			}
			if rows := bannedRows(t, db); !slices.Equal(rows, []string{"198.51.100.7"}) {
				t.Fatalf("stored bans %v, want the address banned", rows)
			}
		})
	}
}

// TestSentinelIgnoresFetchMetadata fails when Sentinel's code reads Fetch
// metadata: a Sec-Fetch-* header or a sec_fetch_* hook key. Those values are
// set by the client, so no ban decision may depend on them. The behaviour test
// above covers today's triggers; this one covers new code paths.
//
// Bug state: read r.Header.Get("Sec-Fetch-Site") or params["sec_fetch_site"]
// anywhere in the package and this names it.
func TestSentinelIgnoresFetchMetadata(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			if value := strings.ToLower(lit.Value); strings.Contains(value, "sec-fetch") || strings.Contains(value, "sec_fetch") {
				t.Errorf("%s: Sentinel reads Fetch metadata (%s); the client sets it, so bans must not depend on it",
					fset.Position(lit.Pos()), lit.Value)
			}
			return true
		})
	}
}

// TestBanListMasksAddressesInDemoMode fails when the Sentinel ban list shows
// a banned address unmasked: in demo mode every holder of the published admin
// login can open it, and automatic bans hold visitors' addresses.
func TestBanListMasksAddressesInDemoMode(t *testing.T) {
	// Both the template and the generated Go that is compiled: a stale
	// regeneration would ship the old raw cell.
	for _, name := range []string{"views.templ", "views_templ.go"} {
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		uses := strings.Count(string(source), "ban.IPPattern")
		masked := strings.Count(string(source), "middleware.MaskIPInDemoMode(ban.IPPattern)")
		if uses == 0 || masked != uses {
			t.Errorf("%s shows ban.IPPattern %d times, %d of them through middleware.MaskIPInDemoMode", name, uses, masked)
		}
	}
}

// TestBannedIPInsertsGoThroughGuard fails when module code can store a ban
// without the shared-address guard. Only autoBanIP, which starts with the
// guard, and createBan, which records the admin who asked, may insert or
// update rows of sentinel_banned_ips, from SQL inside their own bodies; a
// package-level
// constant or variable holding such SQL is refused too. createBan is never
// called with a literal creator 0, the automatic creator.
//
// Bug state: add a second INSERT into sentinel_banned_ips in a new helper or
// a package-level constant, or move the refuseSharedAutoBan check below the
// insert, and this names it.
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
			if gen, ok := decl.(*ast.GenDecl); ok {
				ast.Inspect(gen, func(n ast.Node) bool {
					if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && writesBannedIPs(lit.Value) {
						t.Errorf("%s: package-level SQL writes sentinel_banned_ips; keep it inside autoBanIP or createBan",
							fset.Position(lit.Pos()))
					}
					return true
				})
				continue
			}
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
