// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package snippets

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/olegiv/ocms-go/internal/i18n"
	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/render"
	"github.com/olegiv/ocms-go/internal/security"
	"github.com/olegiv/ocms-go/internal/service"
	"github.com/olegiv/ocms-go/internal/store"
	adminviews "github.com/olegiv/ocms-go/internal/views/admin"
)

// Fields builds the editor state from the submitted text, retaining the
// original version until the administrator actually sees a conflict.
func (v Values) Fields(lang string, sanitize bool, current *Values, validationErr error) *adminviews.SnippetFields {
	fields := &adminviews.SnippetFields{
		Head:           v.Head,
		Footer:         v.Footer,
		Version:        v.Version,
		Unsanitized:    !sanitize,
		LimitKiB:       maxFieldBytes / 1024,
		InlineHandlers: security.HasEventHandlerAttr(v.Head) || security.HasEventHandlerAttr(v.Footer),
	}
	if validationErr == nil {
		validationErr = v.validate(Values{}, Values{})
	}
	var invalid *fieldErrors
	if errors.As(validationErr, &invalid) {
		fields.HeadError = fieldError(lang, invalid.head)
		fields.FooterError = fieldError(lang, invalid.footer)
	}
	if current != nil {
		fields.Current = &adminviews.SnippetFields{Head: current.Head, Footer: current.Footer}
		fields.Version = current.Version
	}
	return fields
}

func fieldError(lang string, err error) string {
	switch {
	case errors.Is(err, ErrTooLarge):
		return i18n.T(lang, "snippets.too_large", maxFieldBytes/1024)
	case errors.Is(err, errFragment):
		return i18n.T(lang, "snippets.invalid_fragment")
	case errors.Is(err, errStylesheetOrigins):
		return i18n.T(lang, "snippets.too_many_origins", maxStylesheetOrigins, maxStylesheetBytes)
	default:
		return ""
	}
}

func (m *Module) saveSite(ctx context.Context, userID int64, values Values) error {
	tx, err := m.Context().DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = Save(ctx, store.New(tx), userID, 0, values); err != nil {
		return err
	}
	return tx.Commit()
}

func (m *Module) settings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user := middleware.GetUser(r)
	if user == nil || user.Role != model.RoleAdmin || middleware.IsDemoMode() {
		if app := m.Context(); app != nil {
			m.denials.Log(r, app.Events, 0, EditUnavailable)
		}
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	ctx := r.Context()
	app := m.Context()
	lang := app.Render.GetAdminLang(r)
	status := http.StatusOK
	var values, current *Values
	var validationErr error
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		submitted, err := Parse(r.PostForm)
		if err != nil || submitted == nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		values = submitted
		err = m.saveSite(ctx, user.ID, *values)
		switch {
		case err == nil:
			app.Render.SetFlash(r, i18n.T(lang, "snippets.saved"), "success")
			http.Redirect(w, r, m.AdminURL(), http.StatusSeeOther)
			return
		case IsFieldError(err):
			status = http.StatusBadRequest
			validationErr = err
		case errors.Is(err, ErrConflict):
			status = http.StatusConflict
		case errors.Is(err, ErrForbidden):
			m.denials.Log(r, app.Events, 0, SaveForbidden)
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		default:
			slog.ErrorContext(service.WithoutEventLog(ctx), "failed to save site snippets", "error", err)
			status = http.StatusServiceUnavailable
		}
	}
	if values == nil || status == http.StatusConflict {
		saved, err := Load(ctx, app.Store, 0)
		switch {
		case err != nil:
			if values == nil {
				http.Error(w, i18n.T(lang, "snippets.error"), http.StatusServiceUnavailable)
				return
			}
			status = http.StatusServiceUnavailable
		case values == nil:
			values = &saved
		default:
			current = &saved
		}
	}
	title := i18n.T(lang, "snippets.title")
	pc := app.Render.BuildPageContext(r, title, []render.Breadcrumb{
		{Label: i18n.T(lang, "nav.dashboard"), URL: "/admin"},
		{Label: i18n.T(lang, "nav.modules"), URL: "/admin/modules"},
		{Label: title, URL: m.AdminURL(), Active: true},
	})
	if status == http.StatusServiceUnavailable {
		pc.Flash, pc.FlashType = i18n.T(lang, "snippets.error"), "error"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	render.Templ(w, r, adminviews.SnippetSettings(pc, values.Fields(lang, app.Config.SanitizePageHTML, current, validationErr)))
}
