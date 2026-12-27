// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package util

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// MaxWebhookURLLength is the maximum allowed length for a webhook URL.
const MaxWebhookURLLength = 2048

// privateIPBlocks contains CIDR ranges for private/reserved IP addresses
// per RFC 1918, RFC 4193, RFC 3927, and RFC 5737.
var privateIPBlocks []*net.IPNet
var requireHTTPSOutbound atomic.Bool

// LookupFunc resolves a host name to its IP addresses.
type LookupFunc func(ctx context.Context, host string) ([]net.IPAddr, error)

var lookupIPAddr atomic.Pointer[LookupFunc]

// LookupIPAddr resolves host with the process resolver. Every SSRF check in
// the repository resolves names through it (TestSSRFChecksUseSharedResolver),
// so tests can replace the resolver in one place instead of reaching the
// network.
func LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	if fn := lookupIPAddr.Load(); fn != nil {
		return (*fn)(ctx, host)
	}
	return net.DefaultResolver.LookupIPAddr(ctx, host)
}

// ReplaceLookupIPAddrForTest installs fn as the resolver used by
// LookupIPAddr and returns a function that restores the previous one. It is
// for test code only (TestSSRFChecksUseSharedResolver rejects other callers).
func ReplaceLookupIPAddrForTest(fn LookupFunc) (restore func()) {
	prev := lookupIPAddr.Swap(&fn)
	return func() { lookupIPAddr.Store(prev) }
}

func init() {
	cidrs := []string{
		"10.0.0.0/8",      // RFC 1918 - private
		"172.16.0.0/12",   // RFC 1918 - private
		"192.168.0.0/16",  // RFC 1918 - private
		"127.0.0.0/8",     // RFC 1122 - loopback
		"169.254.0.0/16",  // RFC 3927 - link-local
		"0.0.0.0/8",       // RFC 1122 - "this" network
		"100.64.0.0/10",   // RFC 6598 - shared address (CGNAT)
		"192.0.0.0/24",    // RFC 6890 - IETF protocol assignments
		"192.0.2.0/24",    // RFC 5737 - documentation
		"198.18.0.0/15",   // RFC 2544 - benchmarking
		"198.51.100.0/24", // RFC 5737 - documentation
		"203.0.113.0/24",  // RFC 5737 - documentation
		"224.0.0.0/4",     // RFC 5771 - multicast
		"240.0.0.0/4",     // RFC 1112 - reserved
		"::1/128",         // IPv6 loopback
		"fe80::/10",       // IPv6 link-local
		"fc00::/7",        // RFC 4193 - IPv6 unique local
		"100::/64",        // RFC 6666 - discard-only
		"2001:db8::/32",   // RFC 3849 - IPv6 documentation
		"ff00::/8",        // RFC 4291 - IPv6 multicast
		"::/128",          // IPv6 unspecified
		// RFC 8215 local-use NAT64. The translator may use any prefix length
		// from /48 to /96 inside this range (RFC 6052 section 2.2), so the
		// position of the embedded IPv4 address is unknowable here and a
		// private address could hide behind a decode that assumes /96. The
		// whole range is refused instead.
		"64:ff9b:1::/48",
	}
	for _, cidr := range cidrs {
		_, block, err := net.ParseCIDR(cidr)
		if err == nil {
			privateIPBlocks = append(privateIPBlocks, block)
		}
	}
}

// SetRequireHTTPSOutbound configures whether outbound URL validation must
// reject non-HTTPS schemes.
func SetRequireHTTPSOutbound(required bool) {
	requireHTTPSOutbound.Store(required)
}

func isHTTPSOutboundRequired() bool {
	return requireHTTPSOutbound.Load()
}

// IPv6 prefixes that carry an IPv4 address at a fixed position. The
// embedded address decides whether the destination is private: blocking the
// whole prefix would cut IPv6-only hosts behind DNS64/NAT64 off from every
// IPv4 destination, while letting it through would reach 127.0.0.1 or
// 10.0.0.1 through a translator. The local-use NAT64 range 64:ff9b:1::/48
// has no fixed position and is refused outright in privateIPBlocks.
var (
	nat64WellKnownPrefix = mustParseCIDR("64:ff9b::/96") // RFC 6052, IPv4 in the last 32 bits
	sixToFourPrefix      = mustParseCIDR("2002::/16")    // RFC 3056, IPv4 in bits 16-47
)

func mustParseCIDR(cidr string) *net.IPNet {
	_, block, err := net.ParseCIDR(cidr)
	if err != nil {
		panic(err)
	}
	return block
}

// embeddedIPv4 returns the IPv4 address carried by a NAT64 or 6to4 address,
// or nil when ip is not one of those.
func embeddedIPv4(ip net.IP) net.IP {
	if ip.To4() != nil {
		return nil
	}
	ip16 := ip.To16()
	if ip16 == nil {
		return nil
	}
	switch {
	case nat64WellKnownPrefix.Contains(ip16):
		return net.IPv4(ip16[12], ip16[13], ip16[14], ip16[15])
	case sixToFourPrefix.Contains(ip16):
		return net.IPv4(ip16[2], ip16[3], ip16[4], ip16[5])
	}
	return nil
}

// IsPrivateIP checks if an IP address falls within a private or reserved range.
// NAT64 and 6to4 addresses are judged by the IPv4 address they embed.
func IsPrivateIP(ip net.IP) bool {
	if ip == nil {
		return true // Treat nil IP as private (deny by default)
	}
	if inner := embeddedIPv4(ip); inner != nil {
		return IsPrivateIP(inner)
	}
	for _, block := range privateIPBlocks {
		if block.Contains(ip) {
			return true
		}
	}
	return false
}

// ValidateWebhookURL validates a webhook URL for SSRF protection.
// It checks the URL scheme, resolves the hostname via DNS, and verifies
// that none of the resolved IPs are in private/reserved ranges.
func ValidateWebhookURL(rawURL string) error {
	return ValidateWebhookURLContext(context.Background(), rawURL)
}

// ValidateWebhookURLContext lets the caller stop DNS resolution before the
// usual five-second lookup timeout. All URL and address checks still apply.
func ValidateWebhookURLContext(ctx context.Context, rawURL string) error {
	if len(rawURL) > MaxWebhookURLLength {
		return fmt.Errorf("URL exceeds maximum length of %d characters", MaxWebhookURLLength)
	}

	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL format: %w", err)
	}

	if isHTTPSOutboundRequired() {
		if parsedURL.Scheme != "https" {
			return fmt.Errorf("URL must use https scheme")
		}
	} else if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return fmt.Errorf("URL must use http or https scheme")
	}

	hostname := parsedURL.Hostname()
	if hostname == "" {
		return fmt.Errorf("URL must have a hostname")
	}

	// Block localhost variants
	lower := strings.ToLower(hostname)
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return fmt.Errorf("localhost URLs are not allowed")
	}

	// Check if hostname is a raw IP address
	if ip := net.ParseIP(hostname); ip != nil {
		if IsPrivateIP(ip) {
			return fmt.Errorf("private or reserved IP addresses are not allowed")
		}
		return nil
	}

	// Resolve hostname and check all IPs
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	ips, err := LookupIPAddr(ctx, hostname)
	if err != nil {
		return fmt.Errorf("failed to resolve hostname %q: %w", hostname, err)
	}

	if len(ips) == 0 {
		return fmt.Errorf("hostname %q did not resolve to any IP addresses", hostname)
	}

	for _, ipAddr := range ips {
		if IsPrivateIP(ipAddr.IP) {
			return fmt.Errorf("hostname %q resolves to private IP address %s", hostname, ipAddr.IP)
		}
	}

	return nil
}

// MatchesIPList checks if clientIP matches any entry in a list of IPs or CIDRs.
// Entries can be exact IPs (e.g., "192.168.1.100") or CIDR ranges (e.g., "10.0.0.0/8").
// Invalid entries are silently skipped.
func MatchesIPList(clientIP string, list []string) bool {
	if len(list) == 0 {
		return false
	}

	ip := net.ParseIP(clientIP)
	if ip == nil {
		return false
	}

	for _, entry := range list {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}

		// Try as CIDR
		if strings.Contains(entry, "/") {
			_, network, err := net.ParseCIDR(entry)
			if err == nil && network.Contains(ip) {
				return true
			}
			continue
		}

		// Try as exact IP
		if entryIP := net.ParseIP(entry); entryIP != nil && entryIP.Equal(ip) {
			return true
		}
	}

	return false
}

// SSRFSafeDialContext returns a DialContext function that prevents connections
// to private/reserved IP addresses. Use this in http.Transport to protect
// against DNS rebinding and redirect-based SSRF at connection time.
func SSRFSafeDialContext(dialer *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid address %q: %w", addr, err)
		}

		// Resolve hostname to IPs
		ips, err := LookupIPAddr(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve %q: %w", host, err)
		}

		// Check all resolved IPs before connecting
		for _, ipAddr := range ips {
			if IsPrivateIP(ipAddr.IP) {
				return nil, fmt.Errorf("connection to private IP %s (resolved from %q) is blocked", ipAddr.IP, host)
			}
		}

		// Connect to the first valid IP
		// Use the resolved IP directly to prevent TOCTOU from DNS rebinding
		for _, ipAddr := range ips {
			ipStr := ipAddr.IP.String()
			if ipAddr.IP.To4() == nil {
				// IPv6 addresses need brackets
				ipStr = "[" + ipStr + "]"
			}
			conn, dialErr := dialer.DialContext(ctx, network, ipStr+":"+port)
			if dialErr == nil {
				return conn, nil
			}
			err = dialErr
		}

		return nil, fmt.Errorf("failed to connect to %q: %w", host, err)
	}
}
