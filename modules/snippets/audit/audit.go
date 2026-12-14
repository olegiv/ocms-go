// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

// Package audit records snippet changes in the caller's transaction, including
// cascades from pagewrite without depending on the module's HTTP handlers.
package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/provenance"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/internal/util"
)

// BeforePageDelete covers content deletes even when the module is inactive.
// Older databases and installations without module migrations have no settings.
func BeforePageDelete(ctx context.Context, q *store.Queries, actor provenance.Principal, id int64) error {
	db := q.DBHandle()
	var installed bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='page_snippets')`).Scan(&installed)
	if err != nil || !installed {
		return err
	}
	var head, footer bool
	var version int64
	err = db.QueryRowContext(ctx, `SELECT head <> '', footer <> '', version FROM page_snippets WHERE page_id=?`, id).Scan(&head, &footer, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return Record(ctx, q, actor, id, version, head, footer, true)
}

// Record only accepts field flags, never the executable text.
func Record(ctx context.Context, q *store.Queries, actor provenance.Principal, pageID, version int64, head, footer, deleted bool) error {
	var fields []string
	if head {
		fields = append(fields, "head")
	}
	if footer {
		fields = append(fields, "footer")
	}
	message := "Header and footer snippets updated"
	if deleted {
		message = "Header and footer snippets deleted"
	}
	meta := map[string]any{"source": actor.Source, "scope": "site", "fields": fields, "version": version}
	if actor.APIKeyID != 0 {
		meta["api_key_id"] = actor.APIKeyID
	}
	if pageID != 0 {
		meta["scope"], meta["page_id"] = "page", pageID
	}
	encoded, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	ip, path := provenance.AuditRequest(ctx)
	_, err = q.CreateEvent(ctx, store.CreateEventParams{
		IpAddress: ip, RequestUrl: util.BoundedLogField(path),
		Category: model.EventCategorySecurity, Level: model.EventLevelInfo, Message: message,
		Metadata: string(encoded), UserID: sql.NullInt64{Int64: actor.UserID, Valid: actor.UserID > 0}, CreatedAt: time.Now().UTC(),
	})
	return err
}
