// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package provenance

import "context"

type auditRequestKey struct{}
type auditRequest struct{ clientIP, path string }

// WithAuditRequest carries the resolved client and path through transactions.
// Keep request details out of the principal and content revision snapshots.
func WithAuditRequest(ctx context.Context, clientIP, path string) context.Context {
	return context.WithValue(ctx, auditRequestKey{}, auditRequest{clientIP, path})
}

// AuditRequest returns empty fields for writes with no HTTP request.
func AuditRequest(ctx context.Context) (clientIP, path string) {
	req, _ := ctx.Value(auditRequestKey{}).(auditRequest)
	return req.clientIP, req.path
}
