// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sentinel

import (
	"context"
	"database/sql"
	"fmt"
	"net/netip"
	"time"

	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/service"
	"github.com/olegiv/ocms-go/internal/util"
)

// maxSharedWarnings bounds how many distinct shared addresses get their own
// warning; any further ones are logged at debug level only.
const maxSharedWarnings = 256

// Reasons sharedAddressReason gives for refusing an automatic ban. The
// address classes come from middleware.NonPublicAddressReason, which the
// untrusted-proxy warning uses too.
const (
	sharedReasonInvalid      = "not a single IP address"
	sharedReasonTrustedProxy = "trusted proxy address"
	sharedReasonUnspecified  = middleware.AddressReasonUnspecified
	sharedReasonLoopback     = middleware.AddressReasonLoopback
	sharedReasonPrivate      = middleware.AddressReasonPrivate
	sharedReasonLinkLocal    = middleware.AddressReasonLinkLocal
	sharedReasonCGNAT        = middleware.AddressReasonCGNAT
)

// invalidWarningKey stands in for every invalid address in the warn-once set,
// so attacker-sized strings are neither kept nor counted per value.
const invalidWarningKey = "invalid address"

// sharedEventRetryCooldown is how long a refused address waits before its
// security event is written again after a failed write. Tests change it.
var sharedEventRetryCooldown = time.Minute

// sharedAddressReason reports why ip must not be banned automatically, or ""
// when it may be.
//
// Sentinel bans the address middleware.GetClientIP resolves. Behind a reverse
// proxy whose forwarding headers are not trusted (OCMS_TRUSTED_PROXIES unset
// or wrong), that is the proxy's own address, shared by every visitor, and one
// scanner request to an auto-ban path would lock the whole site out. Local
// proxies, containers and the host use the non-public address classes refused
// here; a proxy on a public address (a CDN, a cloud load balancer) is refused
// only once it is listed in OCMS_TRUSTED_PROXIES. Trust is checked first, so
// a trusted proxy on a private address gets the trusted-proxy hint. Manual
// bans are not affected.
func sharedAddressReason(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.Zone() != "" {
		return sharedReasonInvalid
	}
	addr = addr.Unmap()
	if middleware.IsTrustedProxyAddress(addr.String()) {
		return sharedReasonTrustedProxy
	}
	return middleware.NonPublicAddressReason(addr)
}

// refuseSharedAutoBan reports whether ip must not be banned automatically.
// When it must not, it records why, once for each address: a security event
// in the Event Log (whose Warn records are limited to one per message text
// every 30 seconds, so a second address would be lost there) and an Info log
// line, then debug messages, so a scanner repeating its requests stays quiet.
// A failed event write is tried again after sharedEventRetryCooldown.
func (m *Module) refuseSharedAutoBan(ip, triggeredPath string) bool {
	reason := sharedAddressReason(ip)
	if reason == "" {
		return false
	}

	key := ip
	if reason == sharedReasonInvalid {
		key = invalidWarningKey
	}
	// The set maps a recorded address to the zero time, and an address whose
	// event write failed to the time it may be tried again.
	now := time.Now()
	m.sharedWarnedMu.Lock()
	retryAfter, known := m.sharedWarned[key]
	record := known && !retryAfter.IsZero() && !now.Before(retryAfter) ||
		!known && len(m.sharedWarned) < maxSharedWarnings
	if record {
		if m.sharedWarned == nil {
			m.sharedWarned = make(map[string]time.Time)
		}
		m.sharedWarned[key] = time.Time{}
	}
	m.sharedWarnedMu.Unlock()
	seen := !record

	attrs := []any{"ip", util.BoundedLogField(ip), "reason", reason, "path", util.BoundedLogField(triggeredPath)}
	if seen {
		m.ctx.Logger.Debug("sentinel skipped auto-ban of a shared address", attrs...)
		return true
	}
	hint := sharedAddressHint(reason)
	if hint != "" {
		attrs = append(attrs, "hint", hint)
	}
	const message = "Sentinel did not auto-ban a shared address"
	if m.eventLogger == nil {
		m.ctx.Logger.Warn(message, attrs...)
		return true
	}
	// Info, not Warn: a Warn record would reach the Event Log a second time.
	m.ctx.Logger.Info(message, attrs...)
	ctx := context.Background()
	if err := m.eventLogger.LogEvent(ctx, model.EventLevelWarning, model.EventCategorySecurity,
		message, nil, util.BoundedLogField(ip), util.BoundedLogField(triggeredPath), map[string]any{
			"reason": reason,
			"hint":   hint,
		}); err != nil {
		m.ctx.Logger.WarnContext(service.WithoutEventLog(ctx), "failed to record skipped sentinel auto-ban",
			"error", err, "ip", util.BoundedLogField(ip))
		// Allow another try after the cooldown, so the address neither stays
		// debug-only for the life of the process nor retries on every request.
		m.sharedWarnedMu.Lock()
		m.sharedWarned[key] = now.Add(sharedEventRetryCooldown)
		m.sharedWarnedMu.Unlock()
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
		// GetClientIP returns a trusted peer itself when it sends no usable
		// X-Forwarded-For or X-Real-IP. It returns the leftmost hop when every
		// forwarded hop is trusted, which points at a trust list that also
		// covers clients.
		return "the proxy is trusted but no client address came through; make " +
			"it set X-Forwarded-For, and keep OCMS_TRUSTED_PROXIES to proxies only"
	default:
		return "if a reverse proxy you run fronts oCMS, list it in " +
			"OCMS_TRUSTED_PROXIES so bans reach the real client"
	}
}

// purgeSharedAddressAutoBans deletes automatic bans (created_by = 0) stored on
// an address sharedAddressReason refuses. Versions before the guard could
// store the address of an untrusted reverse proxy, which locks every visitor
// out; removing the row at start-up lifts that lockout without an operator
// editing the database. Manual bans are kept, whatever their address. The
// removed ban's URL, note and time go to the log and the Event Log, since the
// row may be the only remaining record of what triggered it.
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
		result, err := m.ctx.DB.Exec(`DELETE FROM sentinel_banned_ips WHERE id = ?`, ban.id)
		if err != nil {
			return fmt.Errorf("removing automatic ban on %s: %w", ban.ip, err)
		}
		removed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("removing automatic ban on %s: %w", ban.ip, err)
		}
		// Another process sharing the database may have removed it first;
		// only the one that did records the removal.
		if removed == 0 {
			continue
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
