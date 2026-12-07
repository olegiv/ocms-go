// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package middleware

import (
	"log/slog"
	"net/http"
	"net/netip"
	"sync"
)

// maxUntrustedForwardingPeers bounds how many peers get their own warning.
const maxUntrustedForwardingPeers = 64

// WarnUntrustedForwarding returns middleware that logs a warning, once per
// peer, when a request from a loopback or private peer that is not a trusted
// proxy carries X-Forwarded-For or X-Real-IP.
//
// Such a peer is a reverse proxy oCMS does not trust, so every visitor behind
// it resolves to the proxy's own address: per-IP rate limits and login
// lockouts count them all together, and Sentinel stops auto-banning, because
// it refuses shared addresses. It usually means OCMS_TRUSTED_PROXIES is unset
// or names an old proxy address, as when a Fly.io machine is replaced. Public
// peers are not reported, because any client can send these headers.
//
// It must run before the RemoteAddr rewrite, while RemoteAddr is still the
// peer (TestUntrustedForwardingWarningSeesThePeer).
func WarnUntrustedForwarding(logger *slog.Logger) func(http.Handler) http.Handler {
	var (
		mu     sync.Mutex
		warned = make(map[netip.Addr]struct{})
	)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Real-IP") != "" {
				peer, _ := parseRemoteAddrIP(r.RemoteAddr)
				if (peer.IsLoopback() || peer.IsPrivate()) && !isTrustedProxy(peer) {
					mu.Lock()
					_, seen := warned[peer]
					if !seen && len(warned) < maxUntrustedForwardingPeers {
						warned[peer] = struct{}{}
					} else {
						seen = true
					}
					mu.Unlock()
					if !seen {
						logger.Warn("request forwarded by a proxy that is not trusted; "+
							"every visitor behind it shares its address",
							"peer", peer.String(),
							"hint", "list the proxy in OCMS_TRUSTED_PROXIES")
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
