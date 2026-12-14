// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package snippets

import (
	"net/http"
	"sync"
	"time"

	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/provenance"
	"github.com/olegiv/ocms-go/internal/service"
)

const (
	denialWindow = 30 * time.Second
	maxDenials   = 256
)

// DenialReason identifies a snippet permission check without including form data.
type DenialReason string

const (
	EditUnavailable DenialReason = "snippet_edit_unavailable"
	SaveForbidden   DenialReason = "snippet_save_forbidden"
	adminRequired   DenialReason = "admin_role_required"
)

type denialKey struct {
	userID, pageID int64
	reason         DenialReason
}

// DenialLog limits repeated permission warnings. Successful changes have
// their own transactional audit and never pass through this limiter.
type DenialLog struct {
	mu    sync.Mutex
	until time.Time
	seen  map[denialKey]struct{}
}

// Log records refused access through the Event Log without form contents.
func (d *DenialLog) Log(r *http.Request, events *service.EventService, pageID int64, reason DenialReason) {
	user := middleware.GetUser(r)
	if events == nil || user == nil || !d.allow(denialKey{user.ID, pageID, reason}, time.Now()) {
		return
	}
	ctx := r.Context()
	ip, path := provenance.AuditRequest(ctx)
	if path == "" {
		ip, path = middleware.GetClientIP(r), middleware.GetRequestURL(r)
	}
	meta := map[string]any{"user_role": user.Role, "reason": string(reason)}
	if pageID > 0 {
		meta["page_id"] = pageID
	}
	// The EventService logs any failure outside the Event Log.
	_ = events.LogSecurityEvent(ctx, model.EventLevelWarning, "Header and footer snippets access denied", &user.ID, ip, path, meta)
}

func (d *DenialLog) allow(key denialKey, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !now.Before(d.until) {
		d.until = now.Add(denialWindow)
		clear(d.seen)
	}
	if _, seen := d.seen[key]; seen || len(d.seen) >= maxDenials {
		return false
	}
	if d.seen == nil {
		d.seen = make(map[denialKey]struct{})
	}
	d.seen[key] = struct{}{}
	return true
}
