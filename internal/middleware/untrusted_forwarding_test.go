// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package middleware

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// warnRecorder is a slog handler that keeps the peer of every Warn record.
type warnRecorder struct {
	mu       sync.Mutex
	peers    []string
	messages []string
}

func (h *warnRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (h *warnRecorder) Handle(_ context.Context, r slog.Record) error {
	if r.Level != slog.LevelWarn {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.messages = append(h.messages, r.Message)
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "peer" {
			h.peers = append(h.peers, a.Value.String())
		}
		return true
	})
	return nil
}

func (h *warnRecorder) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *warnRecorder) WithGroup(string) slog.Handler      { return h }

// TestWarnUntrustedForwarding fails when a non-public proxy that is not
// trusted (a stale OCMS_TRUSTED_PROXIES entry) goes unreported, when it is
// reported for every request, when trusted, public or header-less peers are
// reported, or when the message does not name the peer: the Event Log keeps
// one Warn record per message text every 30 seconds. After a Fly.io machine
// is replaced, this warning is the clearest sign that every visitor shares
// one address.
func TestWarnUntrustedForwarding(t *testing.T) {
	// Other tests in this package leave demo mode cached; this one needs it off.
	t.Cleanup(resetDemoMode)
	resetDemoMode()
	t.Setenv("OCMS_DEMO_MODE", "")
	setTrustedProxiesForTest(t, "172.16.6.106")
	recorder := &warnRecorder{}
	handler := WarnUntrustedForwarding(slog.New(recorder))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	send := func(peer, header, value string) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = peer
		if header != "" {
			req.Header.Set(header, value)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("request from %s = %d, want 200", peer, w.Code)
		}
	}

	send("172.16.9.9:4000", "X-Forwarded-For", "198.51.100.7")   // stale peer: warn
	send("172.16.9.9:4001", "X-Forwarded-For", "203.0.113.9")    // same peer: once only
	send("[::1]:4000", "X-Real-IP", "198.51.100.7")              // loopback proxy: warn
	send("172.16.6.106:4000", "X-Forwarded-For", "198.51.100.7") // trusted: quiet
	send("198.51.100.20:4000", "X-Forwarded-For", "10.0.0.1")    // public client: quiet
	send("10.0.0.5:4000", "", "")                                // no forwarding headers: quiet
	send("100.64.7.7:4000", "X-Forwarded-For", "198.51.100.7")   // CGNAT proxy: warn
	send("169.254.7.7:4000", "X-Forwarded-For", "198.51.100.7")  // link-local proxy: warn

	want := []string{"172.16.9.9", "::1", "100.64.7.7", "169.254.7.7"}
	if fmt.Sprint(recorder.peers) != fmt.Sprint(want) {
		t.Fatalf("warned about %v, want %v", recorder.peers, want)
	}
	for i, peer := range want {
		if !strings.Contains(recorder.messages[i], peer) {
			t.Errorf("warning %q does not name its peer %s", recorder.messages[i], peer)
		}
	}

	for i := range maxUntrustedForwardingPeers + 10 {
		send(fmt.Sprintf("10.1.%d.%d:4000", i/250, i%250), "X-Forwarded-For", "198.51.100.7")
	}
	if got := len(recorder.peers); got != maxUntrustedForwardingPeers {
		t.Fatalf("warned about %d peers, want the cap of %d", got, maxUntrustedForwardingPeers)
	}
}

// TestWarnUntrustedForwardingMasksTheMessageInDemoMode fails when the warning
// message shows the full peer address in demo mode. The Event Log shows the
// message as written to whoever holds the demo's published admin login, and
// a LAN or overlay visitor can be the peer.
func TestWarnUntrustedForwardingMasksTheMessageInDemoMode(t *testing.T) {
	t.Cleanup(resetDemoMode)
	resetDemoMode()
	t.Setenv("OCMS_DEMO_MODE", "true")
	setTrustedProxiesForTest(t)
	recorder := &warnRecorder{}
	handler := WarnUntrustedForwarding(slog.New(recorder))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.20.30.40:4000"
	req.Header.Set("X-Forwarded-For", "198.51.100.7")
	handler.ServeHTTP(httptest.NewRecorder(), req)

	if len(recorder.messages) != 1 || strings.Contains(recorder.messages[0], "10.20.30.40") ||
		!strings.Contains(recorder.messages[0], "10.*.*.*") {
		t.Fatalf("demo-mode warning messages = %q, want one naming the peer masked", recorder.messages)
	}
	if len(recorder.peers) != 1 || recorder.peers[0] != "10.20.30.40" {
		t.Fatalf("peer field = %q, want the full address for the operator's logs", recorder.peers)
	}
}
