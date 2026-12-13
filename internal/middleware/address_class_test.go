// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package middleware

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

// TestNonPublicAddressReason checks each class and the edges of the CGNAT
// range. Sentinel's guard and the untrusted-proxy warning both classify
// through this function.
func TestNonPublicAddressReason(t *testing.T) {
	for _, tt := range []struct {
		ip, want string
	}{
		{"198.51.100.9", ""},
		{"2606:4700::1111", ""},
		{"100.63.255.255", ""},
		{"100.128.0.0", ""},
		{"100.64.0.0", AddressReasonCGNAT},
		{"100.127.255.255", AddressReasonCGNAT},
		{"::ffff:100.64.0.1", AddressReasonCGNAT},
		{"0.0.0.0", AddressReasonUnspecified},
		{"::", AddressReasonUnspecified},
		{"127.0.0.1", AddressReasonLoopback},
		{"::1", AddressReasonLoopback},
		{"10.1.2.3", AddressReasonPrivate},
		{"172.16.6.106", AddressReasonPrivate},
		{"fdaa:45:8a9a:a7b::2", AddressReasonPrivate},
		{"169.254.0.1", AddressReasonLinkLocal},
		{"fe80::1", AddressReasonLinkLocal},
	} {
		if got := NonPublicAddressReason(netip.MustParseAddr(tt.ip)); got != tt.want {
			t.Errorf("NonPublicAddressReason(%s) = %q, want %q", tt.ip, got, tt.want)
		}
	}
}

// TestSetTrustedProxiesNormalisesMappedIPv4 fails when a trusted proxy
// written in IPv4-mapped IPv6 form is stored as IPv6. Peers are compared
// unmapped, so such an entry never matched: the proxy stayed untrusted, every
// visitor resolved to its address, and a public proxy could then be banned
// for all of them.
//
// Bug state: drop the Unmap in SetTrustedProxies and this fails.
func TestSetTrustedProxiesNormalisesMappedIPv4(t *testing.T) {
	setTrustedProxiesForTest(t, "::ffff:203.0.113.5", "::ffff:198.51.100.0/120")

	for _, ip := range []string{"203.0.113.5", "198.51.100.77", "::ffff:198.51.100.77"} {
		if !IsTrustedProxyAddress(ip) {
			t.Errorf("IsTrustedProxyAddress(%s) = false, want true", ip)
		}
	}
	// Just outside the entries: a widened range must not pass.
	for _, ip := range []string{"203.0.113.4", "203.0.113.6", "198.51.101.1", "198.51.99.255"} {
		if IsTrustedProxyAddress(ip) {
			t.Errorf("IsTrustedProxyAddress(%s) = true, want false", ip)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.5:4000"
	req.Header.Set("X-Forwarded-For", "198.51.100.200")
	if got := GetClientIP(req); got != "198.51.100.200" {
		t.Errorf("GetClientIP behind a mapped-form proxy = %q, want 198.51.100.200", got)
	}

	if err := SetTrustedProxies([]string{"::ffff:0.0.0.0/64"}); err == nil {
		t.Error("a mapped CIDR shorter than /96 was accepted")
	}
}

// TestGetClientIPIgnoresZonedRealIP fails when X-Real-IP can set a zoned
// IPv6 value as the client address. A zone is local to the forwarding host,
// and the value would become a per-IP key of any length.
func TestGetClientIPIgnoresZonedRealIP(t *testing.T) {
	setTrustedProxiesForTest(t, "127.0.0.1")
	// Zoned values, and malformed brackets that parseIP rejects, fall back to the peer.
	for _, value := range []string{"fe80::1%eth0", "::ffff:198.51.100.7%eth0", "[::ffff:198.51.100.7%eth0]", "[[198.51.100.7]]"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "127.0.0.1:4000"
		req.Header.Set("X-Real-IP", value)
		if got := GetClientIP(req); got != "127.0.0.1" {
			t.Errorf("GetClientIP with X-Real-IP %q = %q, want the peer 127.0.0.1", value, got)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:4000"
	req.Header.Set("X-Real-IP", "::ffff:198.51.100.7")
	if got := GetClientIP(req); got != "198.51.100.7" {
		t.Errorf("GetClientIP with an unzoned mapped X-Real-IP = %q, want 198.51.100.7", got)
	}
}

// TestMaskIPInDemoMode checks the shared masking of visitor addresses in
// demo mode, and that a normal site shows them unchanged.
func TestMaskIPInDemoMode(t *testing.T) {
	t.Cleanup(resetDemoMode)

	resetDemoMode()
	t.Setenv("OCMS_DEMO_MODE", "")
	if got := MaskIPInDemoMode("198.51.100.7"); got != "198.51.100.7" {
		t.Errorf("outside demo mode = %q, want the address unchanged", got)
	}

	resetDemoMode()
	t.Setenv("OCMS_DEMO_MODE", "true")
	for _, tt := range []struct{ ip, want string }{
		{"198.51.100.7", "198.*.*.*"},
		{"198.51.100.7:443", "198.*.*.*"},
		{"2001:db8::1", "****:****:****:****"},
		{"198.51.100.*", "198.*.*.*"},
		{"unknown", "***"},
	} {
		if got := MaskIPInDemoMode(tt.ip); got != tt.want {
			t.Errorf("MaskIPInDemoMode(%q) = %q, want %q", tt.ip, got, tt.want)
		}
	}
}
