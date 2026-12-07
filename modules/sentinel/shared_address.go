// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sentinel

import (
	"context"
	"database/sql"
	"fmt"
	"net/netip"

	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/service"
	"github.com/olegiv/ocms-go/internal/util"
)

// cgnatPrefix is the RFC 6598 shared address space. Carrier-grade NAT and
// overlay networks hand it out, so one address can stand for many users.
var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// maxSharedWarnings bounds how many distinct shared addresses get their own
// warning; any further ones are logged at debug level only.
const maxSharedWarnings = 256

// Reasons sharedAddressReason gives for refusing an automatic ban.
const (
	sharedReasonInvalid      = "not a single IP address"
	sharedReasonUnspecified  = "unspecified address"
	sharedReasonLoopback     = "loopback address"
	sharedReasonPrivate      = "private network address"
	sharedReasonLinkLocal    = "link-local address"
	sharedReasonCGNAT        = "shared (CGNAT) address"
	sharedReasonTrustedProxy = "trusted proxy address"
)

// sharedAddressReason reports why ip must not be banned automatically, or ""
// when it may be.
//
// Sentinel bans the address middleware.GetClientIP resolves. Behind a reverse
// proxy whose forwarding headers are not trusted (OCMS_TRUSTED_PROXIES unset
// or wrong), that is the proxy's own address, shared by every visitor, and one
// scanner request to an auto-ban path would lock the whole site out. Local
// proxies, containers and the host use the address classes refused here; a
// proxy on a public address (a CDN, a cloud load balancer) is refused only
// once it is listed in OCMS_TRUSTED_PROXIES. Manual bans are not affected.
func sharedAddressReason(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.Zone() != "" {
		return sharedReasonInvalid
	}
	addr = addr.Unmap()
	switch {
	case addr.IsUnspecified():
		return sharedReasonUnspecified
	case addr.IsLoopback():
		return sharedReasonLoopback
	case addr.IsPrivate():
		return sharedReasonPrivate
	case addr.IsLinkLocalUnicast():
		return sharedReasonLinkLocal
	case cgnatPrefix.Contains(addr):
		return sharedReasonCGNAT
	case middleware.IsTrustedProxyAddress(addr.String()):
		return sharedReasonTrustedProxy
	}
	return ""
}

// refuseSharedAutoBan reports whether ip must not be banned automatically.
// When it must not, it logs why: a warning the first time for each address,
// then debug messages, so a scanner repeating its requests stays quiet.
func (m *Module) refuseSharedAutoBan(ip, triggeredPath string) bool {
	reason := sharedAddressReason(ip)
	if reason == "" {
		return false
	}

	m.sharedWarnedMu.Lock()
	_, seen := m.sharedWarned[ip]
	if !seen && len(m.sharedWarned) < maxSharedWarnings {
		if m.sharedWarned == nil {
			m.sharedWarned = make(map[string]struct{})
		}
		m.sharedWarned[ip] = struct{}{}
	} else {
		seen = true
	}
	m.sharedWarnedMu.Unlock()

	attrs := []any{"ip", ip, "reason", reason, "path", util.BoundedLogField(triggeredPath)}
	if seen {
		m.ctx.Logger.Debug("sentinel skipped auto-ban of a shared address", attrs...)
	} else {
		if hint := sharedAddressHint(reason); hint != "" {
			attrs = append(attrs, "hint", hint)
		}
		m.ctx.Logger.Warn("sentinel will not auto-ban a shared address", attrs...)
	}
	return true
}

// sharedAddressHint returns what an operator can do about a refused address,
// or "" when there is nothing to configure.
func sharedAddressHint(reason string) string {
	switch reason {
	case sharedReasonInvalid:
		return ""
	case sharedReasonTrustedProxy:
		// GetClientIP falls back to a trusted peer when it sends no usable
		// X-Forwarded-For or X-Real-IP, or when every forwarded hop is trusted.
		return "the proxy is trusted but sent no usable client address; " +
			"make it set X-Forwarded-For"
	default:
		return "if a reverse proxy fronts oCMS, list it in OCMS_TRUSTED_PROXIES " +
			"so bans reach the real client"
	}
}

// purgeSharedAddressAutoBans deletes automatic bans (created_by = 0) stored on
// an address sharedAddressReason refuses. Versions before the guard could
// store the address of an untrusted reverse proxy, which locks every visitor
// out; removing the row at start-up lifts that lockout without an operator
// editing the database. Manual bans are kept, whatever their address. The
// removed ban's URL, note and time go to the log and the Event Log, since the
// row was the only record of what triggered it.
func (m *Module) purgeSharedAddressAutoBans() error {
	type sharedBan struct {
		id       int64
		ip       string
		url      sql.NullString
		notes    sql.NullString
		bannedAt sql.NullString
		reason   string
	}

	rows, err := m.ctx.DB.Query(`SELECT id, ip_pattern, url, notes, banned_at
		FROM sentinel_banned_ips WHERE created_by = 0`)
	if err != nil {
		return fmt.Errorf("listing automatic bans: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var purge []sharedBan
	for rows.Next() {
		var ban sharedBan
		if err := rows.Scan(&ban.id, &ban.ip, &ban.url, &ban.notes, &ban.bannedAt); err != nil {
			return fmt.Errorf("reading automatic ban: %w", err)
		}
		// Automatic bans hold one address; leave any wildcard pattern alone.
		if _, err := netip.ParseAddr(ban.ip); err != nil {
			continue
		}
		if ban.reason = sharedAddressReason(ban.ip); ban.reason != "" {
			purge = append(purge, ban)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("listing automatic bans: %w", err)
	}
	// Release the read before writing: SQLite may run on one connection.
	if err := rows.Close(); err != nil {
		return fmt.Errorf("listing automatic bans: %w", err)
	}

	for _, ban := range purge {
		if _, err := m.ctx.DB.Exec(`DELETE FROM sentinel_banned_ips WHERE id = ?`, ban.id); err != nil {
			return fmt.Errorf("removing automatic ban on %s: %w", ban.ip, err)
		}
		// Info, not Warn: a Warn record would reach the Event Log a second
		// time beside the security event written below.
		m.ctx.Logger.Info("sentinel removed an auto-ban on a shared address",
			"ip", ban.ip, "reason", ban.reason, "ban_id", ban.id,
			"url", util.BoundedLogField(ban.url.String),
			"notes", util.BoundedLogField(ban.notes.String),
			"banned_at", ban.bannedAt.String)
		if m.eventLogger == nil {
			continue
		}
		ctx := context.Background()
		if err := m.eventLogger.LogEvent(ctx, model.EventLevelWarning, model.EventCategorySecurity,
			"Sentinel removed an auto-ban on a shared address", nil, ban.ip, ban.url.String, map[string]any{
				"reason":    ban.reason,
				"ban_id":    ban.id,
				"notes":     ban.notes.String,
				"banned_at": ban.bannedAt.String,
			}); err != nil {
			m.ctx.Logger.WarnContext(service.WithoutEventLog(ctx), "failed to record removed sentinel auto-ban",
				"error", err, "ip", ban.ip)
		}
	}
	return nil
}
