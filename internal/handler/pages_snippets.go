// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"errors"
	"net/http"

	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/store"
	adminviews "github.com/olegiv/ocms-go/internal/views/admin"
	"github.com/olegiv/ocms-go/modules/snippets"
)

// SetSnippetsActive supplies the live module switch, including after startup.
func (h *PagesHandler) SetSnippetsActive(active func() bool) { h.snippetsActive = active }

func (h *PagesHandler) canEditSnippets(r *http.Request) bool {
	user := middleware.GetUser(r)
	return user != nil && user.Role == model.RoleAdmin && !middleware.IsDemoMode() && h.snippetsActive != nil && h.snippetsActive()
}

func (h *PagesHandler) readPageFormInput(w http.ResponseWriter, r *http.Request, page *store.Page) (pageFormInput, bool) {
	input := parsePageFormInput(r)
	input.FormValues["base_revision"] = r.FormValue("base_revision")
	v, err := snippets.Parse(r.PostForm)
	switch {
	case v != nil && !h.canEditSnippets(r):
		h.logSnippetDenial(r, page, snippets.EditUnavailable)
		h.renderPageFormErrors(w, r, page, input, nil, http.StatusForbidden)
	case err != nil:
		http.Error(w, "Invalid snippet form", http.StatusBadRequest)
	default:
		input.snippets = v
		return input, true
	}
	return pageFormInput{}, false
}

func (h *PagesHandler) snippetWriteError(w http.ResponseWriter, r *http.Request, err error, page *store.Page, input pageFormInput) bool {
	switch {
	case errors.Is(err, snippets.ErrForbidden):
		h.logSnippetDenial(r, page, snippets.SaveForbidden)
		h.renderPageFormErrors(w, r, page, input, nil, http.StatusForbidden)
	case errors.Is(err, snippets.ErrConflict):
		h.renderPageFormErrors(w, r, page, input, nil, http.StatusConflict)
	case snippets.IsFieldError(err):
		input.snippetValidationErr = err
		h.renderPageFormErrors(w, r, page, input, nil, http.StatusBadRequest)
	default:
		return false
	}
	return true
}

func (h *PagesHandler) logSnippetDenial(r *http.Request, page *store.Page, reason snippets.DenialReason) {
	var pageID int64
	if page != nil {
		pageID = page.ID
	}
	h.snippetDenials.Log(r, h.eventService, pageID, reason)
}

func (h *PagesHandler) populateSnippetFields(w http.ResponseWriter, r *http.Request, view *adminviews.PageFormViewData, conflict bool, validationErr error) bool {
	if !h.canEditSnippets(r) {
		return true
	}
	w.Header().Set("Cache-Control", "no-store")
	submitted, err := snippets.Parse(r.PostForm)
	if err != nil {
		http.Error(w, "Invalid snippet form", http.StatusBadRequest)
		return false
	}
	var saved snippets.Values
	if view.PageID > 0 && (submitted == nil || conflict) {
		saved, err = snippets.Load(r.Context(), h.queries, view.PageID)
		if err != nil {
			if r.Method == http.MethodGet {
				logAndInternalError(w, "loading page snippets", "error", err)
			} else {
				h.preservePageEdits(w, r, view.PageID, err)
			}
			return false
		}
	}
	if submitted == nil {
		submitted = &saved
	}
	var current *snippets.Values
	if conflict {
		current = &saved
	}
	view.Snippets = submitted.Fields(h.renderer.GetAdminLang(r), h.sanitizePageHTML, current, validationErr)
	return true
}
