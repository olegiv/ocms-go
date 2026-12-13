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
// peer, when a request from a non-public peer (NonPublicAddressReason) that is
// not a trusted proxy carries X-Forwarded-For or X-Real-IP.
//
// Such a peer is a reverse proxy oCMS does not trust, so every visitor behind
// it resolves to the proxy's own address: per-IP rate limits and login
// lockouts count them all together, and Sentinel stops auto-banning, because
// it refuses shared addresses. It usually means OCMS_TRUSTED_PROXIES is unset
// or names an old proxy address, as when a Fly.io machine is replaced. Public
// peers are not reported, because any client can send these headers.
//
// The message names the peer: the Event Log keeps one Warn record per
// message text every 30 seconds, so a fixed message would drop a second
// peer's warning. In demo mode the name is masked, because the Event Log
// shows messages to whoever holds the published admin login.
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
				if peer.IsValid() && NonPublicAddressReason(peer) != "" && !isTrustedProxy(peer) {
					mu.Lock()
					_, seen := warned[peer]
					if !seen && len(warned) < maxUntrustedForwardingPeers {
						warned[peer] = struct{}{}
					} else {
						seen = true
					}
					mu.Unlock()
					if !seen {
						// The Event Log shows the message as written, so it
						// names the peer masked in demo mode; the peer field
						// keeps the full address for the operator's logs.
						logger.Warn("request forwarded by untrusted proxy "+MaskIPInDemoMode(peer.String())+
							"; every visitor behind it shares its address",
							"peer", peer.String(),
							"hint", "if this proxy is yours, list it in OCMS_TRUSTED_PROXIES")
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
