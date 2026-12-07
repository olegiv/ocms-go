// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package middleware

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// warnRecorder is a slog handler that keeps the peer of every Warn record.
type warnRecorder struct {
	mu    sync.Mutex
	peers []string
}

func (h *warnRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (h *warnRecorder) Handle(_ context.Context, r slog.Record) error {
	if r.Level != slog.LevelWarn {
		return nil
	}
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "peer" {
			h.mu.Lock()
			h.peers = append(h.peers, a.Value.String())
			h.mu.Unlock()
		}
		return true
	})
	return nil
}

func (h *warnRecorder) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *warnRecorder) WithGroup(string) slog.Handler      { return h }

// TestWarnUntrustedForwarding fails when a private proxy that is not trusted
// (a stale OCMS_TRUSTED_PROXIES entry) goes unreported, when it is reported
// for every request, or when trusted, public or header-less peers are
// reported. After a Fly.io machine is replaced, this warning is the only sign
// that every visitor shares one address.
func TestWarnUntrustedForwarding(t *testing.T) {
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

	want := []string{"172.16.9.9", "::1"}
	if fmt.Sprint(recorder.peers) != fmt.Sprint(want) {
		t.Fatalf("warned about %v, want %v", recorder.peers, want)
	}

	for i := range maxUntrustedForwardingPeers + 10 {
		send(fmt.Sprintf("10.1.%d.%d:4000", i/250, i%250), "X-Forwarded-For", "198.51.100.7")
	}
	if got := len(recorder.peers); got != maxUntrustedForwardingPeers {
		t.Fatalf("warned about %d peers, want the cap of %d", got, maxUntrustedForwardingPeers)
	}
}
