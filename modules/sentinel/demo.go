// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sentinel

import (
	"mime"
	"net/http"

	"github.com/olegiv/ocms-go/internal/middleware"
)

// refuseWritesInDemoMode refuses every Sentinel write in demo mode, in a form
// the caller shows. A demo publishes its admin credentials, and each ban,
// auto-ban path or whitelist entry one visitor adds applies to all the others:
// an auto-ban path of "/*" bans everyone who loads a page.
//
// middleware.BlockWriteInDemoMode does not fit here: it answers with a redirect
// and a cookie nothing reads, which fetch follows as a success. So fetch
// callers (DELETE, and the event log's JSON Ban button) get a JSON 403 whose
// error they display, and form posts get a flash on the Sentinel page.
func (m *Module) refuseWritesInDemoMode(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !middleware.IsDemoMode() || r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		message := middleware.DemoModeMessageDetailed(middleware.RestrictionSentinel)
		if r.Method != http.MethodPost || isJSONRequest(r) {
			writeJSONError(w, message, http.StatusForbidden)
			return
		}
		m.ctx.Render.SetFlash(r, message, "error")
		http.Redirect(w, r, m.AdminURL(), http.StatusSeeOther)
	})
}

// isJSONRequest reports whether the request body is declared as JSON.
func isJSONRequest(r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mediaType == "application/json"
}
