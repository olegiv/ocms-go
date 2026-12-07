// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package middleware

import "net/netip"

// Reasons NonPublicAddressReason gives for an address that cannot be a single
// visitor on the public internet.
const (
	AddressReasonUnspecified = "unspecified address"
	AddressReasonLoopback    = "loopback address"
	AddressReasonPrivate     = "private network address"
	AddressReasonLinkLocal   = "link-local address"
	AddressReasonCGNAT       = "shared (CGNAT) address"
)

// cgnatPrefix is the RFC 6598 shared address space. Carrier-grade NAT and
// overlay networks hand it out, so one address can stand for many users.
var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// NonPublicAddressReason reports why addr cannot be one visitor on the public
// internet, or "" when it can. These are the addresses of the host itself,
// containers, private networks and overlay or carrier NAT. When oCMS resolves
// such an address as the client, it is usually a proxy that is not trusted,
// standing for every visitor behind it.
//
// Sentinel's shared-address guard and WarnUntrustedForwarding both classify
// through this one function, so they cannot disagree about which addresses
// are shared.
func NonPublicAddressReason(addr netip.Addr) string {
	addr = addr.Unmap()
	switch {
	case addr.IsUnspecified():
		return AddressReasonUnspecified
	case addr.IsLoopback():
		return AddressReasonLoopback
	case addr.IsPrivate():
		return AddressReasonPrivate
	case addr.IsLinkLocalUnicast():
		return AddressReasonLinkLocal
	case cgnatPrefix.Contains(addr):
		return AddressReasonCGNAT
	}
	return ""
}
