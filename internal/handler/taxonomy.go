// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/go-chi/chi/v5"

	"github.com/olegiv/ocms-go/internal/cache"
	"github.com/olegiv/ocms-go/internal/i18n"
	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/pagewrite"
	"github.com/olegiv/ocms-go/internal/provenance"
	"github.com/olegiv/ocms-go/internal/render"
	"github.com/olegiv/ocms-go/internal/service"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/internal/util"
	adminviews "github.com/olegiv/ocms-go/internal/views/admin"
)

// TagsPerPage is the number of tags to display per page.
const TagsPerPage = 20

var tagsSortableFields = map[string]SortConfig{
	"name":          {DefaultDir: sortDirAsc},
	"language_code": {DefaultDir: sortDirAsc},
	"usage_count":   {DefaultDir: sortDirDesc},
	"created_at":    {DefaultDir: sortDirDesc},
}

// TaxonomyHandler handles tag and category management routes.
type TaxonomyHandler struct {
	db             *sql.DB
	queries        *store.Queries
	renderer       *render.Renderer
	sessionManager *scs.SessionManager
	eventService   *service.EventService
	cacheManager   *cache.Manager
}

// SetCacheManager enables cache invalidation after taxonomy writes.
func (h *TaxonomyHandler) SetCacheManager(cm *cache.Manager) {
	h.cacheManager = cm
}

// NewTaxonomyHandler creates a new TaxonomyHandler.
func NewTaxonomyHandler(db *sql.DB, renderer *render.Renderer, sm *scs.SessionManager) *TaxonomyHandler {
	return &TaxonomyHandler{
		db:             db,
		queries:        store.New(db),
		renderer:       renderer,
		sessionManager: sm,
		eventService:   service.NewEventService(db),
	}
}

// TagsListData holds data for the tags list template.
type TagsListData struct {
	Tags       []store.GetTagUsageCountsRow
	TotalCount int64
	Pagination AdminPagination
}

// ListTags handles GET /admin/tags - displays a paginated list of tags.
func (h *TaxonomyHandler) ListTags(w http.ResponseWriter, r *http.Request) {
	lang := middleware.GetAdminLang(r)
	page := ParsePageParam(r)
	perPage := ParsePerPageParam(r, TagsPerPage, maxPerPageSelectionValue)
	sortField, sortDir := parseSortParams(r, "usage_count", sortDirDesc, tagsSortableFields)

	// Parse filters
	searchFilter := strings.TrimSpace(r.URL.Query().Get("search"))
	languageFilter := strings.TrimSpace(r.URL.Query().Get("language"))

	searchPattern := util.NullStringFromValue("")
	if searchFilter != "" {
		searchPattern = util.NullStringFromValue("%" + searchFilter + "%")
	}
	langParam := util.NullStringFromValue("")
	if languageFilter != "" {
		langParam = util.NullStringFromValue(languageFilter)
	}

	// Get total count with filters
	totalCount, err := h.queries.CountTagsFiltered(r.Context(), searchPattern, langParam)
	if err != nil {
		slog.Error("failed to count tags", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	// Normalize page to valid range
	page, _ = NormalizePagination(page, int(totalCount), perPage)
	offset := int64((page - 1) * perPage)

	// Fetch tags with usage counts
	tags, err := h.queries.GetTagUsageCountsSorted(r.Context(), store.GetTagUsageCountsSortedParams{
		Limit:         int64(perPage),
		Offset:        offset,
		SortField:     sortField,
		SortDir:       sortDir,
		SearchPattern: searchPattern,
		LanguageCode:  langParam,
	})
	if err != nil {
		slog.Error("failed to list tags", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	// Convert to view types
	var viewTags []adminviews.TagListItem
	for _, t := range tags {
		viewTags = append(viewTags, adminviews.TagListItem{
			ID:           t.ID,
			Name:         t.Name,
			Slug:         t.Slug,
			LanguageCode: t.LanguageCode,
			UsageCount:   t.UsageCount,
			CreatedAt:    t.CreatedAt,
		})
	}

	// Load all active languages for filter dropdown
	allLanguages := ListActiveLanguagesWithFallback(r.Context(), h.queries)

	handlerPagination := BuildAdminPagination(page, int(totalCount), perPage, redirectAdminTags, r.URL.Query())
	handlerPagination.SortField = sortField
	handlerPagination.SortDir = sortDir
	pagination := convertPagination(handlerPagination)
	pagination.BulkAction = bulkPaginationAction(bulkScopeTags, redirectAdminTags+RouteSuffixBulkDelete)
	pagination.PerPageSelector = perPageSelector(perPage, perPageOptionsStandard)

	viewData := adminviews.TagsListData{
		Tags:           viewTags,
		TotalCount:     totalCount,
		Pagination:     pagination,
		LanguageFilter: languageFilter,
		SearchFilter:   searchFilter,
		AllLanguages:   convertLanguageOptions(allLanguages),
	}

	pc := buildPageContext(r, h.sessionManager, h.renderer, i18n.T(lang, "nav.tags"), tagsBreadcrumbs(lang))
	renderTempl(w, r, adminviews.TagsListPage(pc, viewData))
}

// TagTranslationInfo holds information about a tag translation.
type TagTranslationInfo struct {
	Language store.Language
	Tag      store.Tag
}

// TagFormData holds data for the tag form template.
type TagFormData struct {
	Tag              *store.Tag
	Errors           map[string]string
	FormValues       map[string]string
	IsEdit           bool
	Language         *store.Language      // Current tag language
	AllLanguages     []store.Language     // All active languages for selection
	Translations     []TagTranslationInfo // Existing translations
	MissingLanguages []store.Language     // Languages without translations
}

// NewTagForm handles GET /admin/tags/new - displays the new tag form.
func (h *TaxonomyHandler) NewTagForm(w http.ResponseWriter, r *http.Request) {
	lang := middleware.GetAdminLang(r)

	// Load all active languages
	allLanguages := ListActiveLanguagesWithFallback(r.Context(), h.queries)
	defaultLanguage := FindDefaultLanguage(allLanguages)

	viewData := adminviews.TagFormData{
		Errors:       make(map[string]string),
		FormValues:   make(map[string]string),
		IsEdit:       false,
		AllLanguages: convertLanguageOptions(allLanguages),
		Language:     convertLanguageOptionPtr(defaultLanguage),
	}

	pc := buildPageContext(r, h.sessionManager, h.renderer, i18n.T(lang, "tags.new"), tagFormBreadcrumbs(lang, false))
	renderTempl(w, r, adminviews.TagFormPage(pc, viewData))
}

// CreateTag handles POST /admin/tags - creates a new tag.
func (h *TaxonomyHandler) CreateTag(w http.ResponseWriter, r *http.Request) {
	if demoGuard(w, r, h.renderer, middleware.RestrictionContentReadOnly, redirectAdminTagsNew) {
		return
	}

	lang := middleware.GetAdminLang(r)

	if !parseFormOrRedirect(w, r, h.renderer, redirectAdminTagsNew) {
		return
	}

	// Get form values
	name := strings.TrimSpace(r.FormValue("name"))
	slug := strings.TrimSpace(r.FormValue("slug"))
	languageCode := strings.TrimSpace(r.FormValue("language_code"))

	languageCode = h.parseLanguageCodeWithDefault(r.Context(), languageCode)

	// Store form values for re-rendering on error
	formValues := map[string]string{
		"name":          name,
		"slug":          slug,
		"slug_edited":   r.PostFormValue("slug_edited"),
		"language_code": languageCode,
	}

	slug = autoGenerateSlug(name, slug, formValues)

	// Validate
	validationErrors := make(map[string]string)
	if _, err := getRoutableContentLanguage(r.Context(), h.queries, languageCode); err != nil {
		validationErrors["language_code"] = "Select an active, routable language"
	}
	if errMsg := validateTaxonomyName(name); errMsg != "" {
		validationErrors["name"] = errMsg
	}
	if errMsg := h.validateTagSlugCreate(r.Context(), slug); errMsg != "" {
		validationErrors["slug"] = errMsg
	}

	// If there are validation errors, re-render the form
	if len(validationErrors) > 0 {
		allLanguages := ListActiveLanguagesWithFallback(r.Context(), h.queries)
		var currentLanguage *store.Language
		if languageCode != "" {
			langObj, err := h.queries.GetLanguageByCode(r.Context(), languageCode)
			if err == nil {
				currentLanguage = &langObj
			}
		}

		viewData := adminviews.TagFormData{
			Errors:       validationErrors,
			FormValues:   formValues,
			IsEdit:       false,
			AllLanguages: convertLanguageOptions(allLanguages),
			Language:     convertLanguageOptionPtr(currentLanguage),
		}

		pc := buildPageContext(r, h.sessionManager, h.renderer, i18n.T(lang, "tags.new"), tagFormBreadcrumbs(lang, false))
		renderTempl(w, r, adminviews.TagFormPage(pc, viewData))
		return
	}

	// Create tag
	now := time.Now()
	newTag, err := h.queries.CreateTag(r.Context(), store.CreateTagParams{
		Name:         name,
		Slug:         slug,
		LanguageCode: languageCode,
		CreatedAt:    now,
		UpdatedAt:    now,
	})
	if err != nil {
		slog.Error("failed to create tag", "error", err)
		flashError(w, r, h.renderer, redirectAdminTagsNew, "Error creating tag")
		return
	}

	h.cacheManager.InvalidateSitemap()
	slog.Info("tag created", "tag_id", newTag.ID, "slug", newTag.Slug, "created_by", middleware.GetUserID(r))
	_ = h.eventService.LogTagEvent(r.Context(), model.EventLevelInfo, "Tag created", middleware.GetUserIDPtr(r), middleware.GetClientIP(r), middleware.GetRequestURL(r), map[string]any{"tag_id": newTag.ID, "name": newTag.Name, "slug": newTag.Slug})
	flashSuccess(w, r, h.renderer, redirectAdminTags, "Tag created successfully")
}

// EditTagForm handles GET /admin/tags/{id} - displays the edit tag form.
func (h *TaxonomyHandler) EditTagForm(w http.ResponseWriter, r *http.Request) {
	lang := middleware.GetAdminLang(r)

	id, err := ParseIDParam(r)
	if err != nil {
		flashError(w, r, h.renderer, redirectAdminTags, "Invalid tag ID")
		return
	}

	tag, ok := h.requireTagWithRedirect(w, r, id)
	if !ok {
		return
	}

	langInfo := h.loadTagLanguageInfo(r.Context(), tag)

	viewData := adminviews.TagFormData{
		Tag:              new(convertTagItem(tag)),
		Errors:           make(map[string]string),
		FormValues:       make(map[string]string),
		IsEdit:           true,
		AllLanguages:     convertLanguageOptions(langInfo.AllLanguages),
		Language:         convertLanguageOptionPtr(langInfo.EntityLanguage),
		Translations:     convertTagTranslations(langInfo.Translations),
		MissingLanguages: convertLanguageOptions(langInfo.MissingLanguages),
	}

	pc := buildPageContext(r, h.sessionManager, h.renderer, tag.Name, tagEditBreadcrumbs(lang, tag.Name, tag.ID))
	renderTempl(w, r, adminviews.TagFormPage(pc, viewData))
}

// UpdateTag handles PUT /admin/tags/{id} - updates an existing tag.
func (h *TaxonomyHandler) UpdateTag(w http.ResponseWriter, r *http.Request) {
	if demoGuard(w, r, h.renderer, middleware.RestrictionContentReadOnly, redirectAdminTags) {
		return
	}

	lang := middleware.GetAdminLang(r)

	id, err := ParseIDParam(r)
	if err != nil {
		flashError(w, r, h.renderer, redirectAdminTags, "Invalid tag ID")
		return
	}

	existingTag, ok := h.requireTagWithRedirect(w, r, id)
	if !ok {
		return
	}

	if !parseFormOrRedirect(w, r, h.renderer, fmt.Sprintf(redirectAdminTagsID, id)) {
		return
	}

	// Get form values
	name := strings.TrimSpace(r.FormValue("name"))
	slug := strings.TrimSpace(r.FormValue("slug"))

	// Store form values for re-rendering on error
	formValues := map[string]string{
		"name": name,
		"slug": slug,
	}

	slug = autoGenerateSlug(name, slug, formValues)

	// Validate
	validationErrors := make(map[string]string)
	if errMsg := validateTaxonomyName(name); errMsg != "" {
		validationErrors["name"] = errMsg
	}
	if errMsg := h.validateTagSlugUpdate(r.Context(), slug, existingTag.Slug, id); errMsg != "" {
		validationErrors["slug"] = errMsg
	}

	// If there are validation errors, re-render the form
	if len(validationErrors) > 0 {
		langInfo := h.loadTagLanguageInfo(r.Context(), existingTag)

		viewData := adminviews.TagFormData{
			Tag:          new(convertTagItem(existingTag)),
			Errors:       validationErrors,
			FormValues:   formValues,
			IsEdit:       true,
			AllLanguages: convertLanguageOptions(langInfo.AllLanguages),
			Language:     convertLanguageOptionPtr(langInfo.EntityLanguage),
		}

		pc := buildPageContext(r, h.sessionManager, h.renderer, existingTag.Name, tagEditBreadcrumbs(lang, existingTag.Name, id))
		renderTempl(w, r, adminviews.TagFormPage(pc, viewData))
		return
	}

	// Update tag (keep existing language_code - language cannot be changed after creation)
	now := time.Now()
	updatedTag, err := h.queries.UpdateTag(r.Context(), store.UpdateTagParams{
		ID:           id,
		Name:         name,
		Slug:         slug,
		LanguageCode: existingTag.LanguageCode,
		UpdatedAt:    now,
	})
	if err != nil {
		slog.Error("failed to update tag", "error", err, "tag_id", id)
		flashError(w, r, h.renderer, fmt.Sprintf(redirectAdminTagsID, id), "Error updating tag")
		return
	}

	h.cacheManager.InvalidateSitemap()
	slog.Info("tag updated", "tag_id", updatedTag.ID, "slug", updatedTag.Slug, "updated_by", middleware.GetUserID(r))
	_ = h.eventService.LogTagEvent(r.Context(), model.EventLevelInfo, "Tag updated", middleware.GetUserIDPtr(r), middleware.GetClientIP(r), middleware.GetRequestURL(r), map[string]any{"tag_id": updatedTag.ID, "name": updatedTag.Name, "slug": updatedTag.Slug})
	flashSuccess(w, r, h.renderer, redirectAdminTags, "Tag updated successfully")
}

// DeleteTag handles DELETE /admin/tags/{id} - deletes a tag.
func (h *TaxonomyHandler) DeleteTag(w http.ResponseWriter, r *http.Request) {
	// Block in demo mode
	if middleware.IsDemoMode() {
		http.Error(w, middleware.DemoModeMessageDetailed(middleware.RestrictionDeleteTag), http.StatusForbidden)
		return
	}

	params := deleteEntityParams[store.Tag]{EntityName: "tag", IDField: "tag_id", RedirectURL: redirectAdminTags, SuccessMessage: "Tag deleted successfully"}
	params.RequireFn = func(id int64) (store.Tag, bool) { return h.requireTagWithError(w, r, id) }
	params.DeleteFn = func(ctx context.Context, id int64) error {
		return h.deleteTermAtomic(ctx, middleware.GetUserID(r), "tag", id)
	}
	params.GetSlug = func(t store.Tag) string { return t.Slug }
	handleDeleteEntity(w, r, h.renderer, params)
}

// BulkDeleteTags handles POST /admin/tags/bulk-delete - deletes multiple tags.
func (h *TaxonomyHandler) BulkDeleteTags(w http.ResponseWriter, r *http.Request) {
	if middleware.IsDemoMode() {
		writeJSONError(w, http.StatusForbidden, middleware.DemoModeMessageDetailed(middleware.RestrictionDeleteTag))
		return
	}

	ids, err := parseBulkActionIDs(w, r, defaultBulkActionMaxBatch)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	failed := make([]bulkActionFailedItem, 0)
	deleted := 0

	for _, id := range ids {
		if _, err := h.queries.GetTagByID(r.Context(), id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				failed = append(failed, bulkActionFailedItem{ID: id, Reason: "Tag not found"})
				continue
			}
			slog.Error("failed to load tag for bulk delete", "error", err, "tag_id", id)
			failed = append(failed, bulkActionFailedItem{ID: id, Reason: "Error loading tag"})
			continue
		}

		if err := h.deleteTermAtomic(r.Context(), middleware.GetUserID(r), "tag", id); err != nil {
			slog.Error("failed to bulk delete tag", "error", err, "tag_id", id)
			failed = append(failed, bulkActionFailedItem{ID: id, Reason: "Error deleting tag"})
			continue
		}

		deleted++
	}

	writeBulkActionSuccess(w, deleted, failed)
}

// SearchTags handles GET /admin/tags/search - AJAX search for autocomplete.
func (h *TaxonomyHandler) SearchTags(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))

	var tags []store.Tag
	var err error

	if query == "" {
		// Return all tags if no query
		tags, err = h.queries.ListAllTags(r.Context())
	} else {
		// Search tags by name
		tags, err = h.queries.SearchTags(r.Context(), store.SearchTagsParams{
			Name:  "%" + query + "%",
			Limit: 20,
		})
	}

	if err != nil {
		slog.Error("failed to search tags", "error", err, "query", util.BoundedLogField(query))
		writeJSONError(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}

	// Return JSON response
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(tags); err != nil {
		slog.Error("failed to encode tags response", "error", err)
	}
}

// TranslateTag handles POST /admin/tags/{id}/translate/{langCode} - creates a translation.
func (h *TaxonomyHandler) TranslateTag(w http.ResponseWriter, r *http.Request) {
	if demoGuard(w, r, h.renderer, middleware.RestrictionContentReadOnly, redirectAdminTags) {
		return
	}

	id, err := ParseIDParam(r)
	if err != nil {
		flashError(w, r, h.renderer, redirectAdminTags, "Invalid tag ID")
		return
	}

	target, targetID, err := writeTranslation(r.Context(), h.db, model.EntityTypeTag, id, chi.URLParam(r, "langCode"),
		(*store.Queries).GetTagByID, createTranslatedTag)
	if !translationReady(w, r, h.renderer, model.EntityTypeTag, fmt.Sprintf(redirectAdminTagsID, id), target, err) {
		return
	}
	if h.cacheManager != nil {
		h.cacheManager.Translation.InvalidateType(model.EntityTypeTag)
	}
	h.cacheManager.InvalidateSitemap()

	slog.Info("tag translation created",
		"source_tag_id", id,
		"translated_tag_id", targetID,
		"language", target.TargetLang.Code,
		"created_by", middleware.GetUserID(r))

	flashSuccess(w, r, h.renderer, fmt.Sprintf(redirectAdminTagsID, targetID), fmt.Sprintf("Translation created for %s. Please translate the name.", target.TargetLang.Name))
}

func createTranslatedTag(ctx context.Context, q *store.Queries, source store.Tag, lang store.Language) (int64, error) {
	slug, err := generateUniqueSlug(source.Slug, lang.Code, func(slug string) (int64, error) {
		return q.TagSlugExists(ctx, slug)
	})
	if err != nil {
		return 0, fmt.Errorf("generate tag slug: %w", err)
	}
	now := time.Now()
	translatedTag, err := q.CreateTag(ctx, store.CreateTagParams{
		Name:         source.Name,
		Slug:         slug,
		LanguageCode: lang.Code,
		CreatedAt:    now,
		UpdatedAt:    now,
	})
	if err != nil {
		return 0, fmt.Errorf("create translated tag: %w", err)
	}

	_, err = q.CreateTranslation(ctx, store.CreateTranslationParams{
		EntityType:    model.EntityTypeTag,
		EntityID:      source.ID,
		LanguageID:    lang.ID,
		TranslationID: translatedTag.ID,
		CreatedAt:     now,
	})
	if err != nil {
		return 0, fmt.Errorf("link tag translation: %w", err)
	}
	return translatedTag.ID, nil
}

// =============================================================================
// CATEGORY HANDLERS
// =============================================================================

// CategoryTreeNode represents a category with its children for tree display.
type CategoryTreeNode struct {
	Category     store.Category
	Children     []CategoryTreeNode
	Depth        int
	UsageCount   int64
	LanguageCode string
	LanguageName string
}

// CategoriesListData holds data for the categories list template.
type CategoriesListData struct {
	Categories []CategoryTreeNode
	TotalCount int64
}

// buildCategoryTree builds a tree structure from flat category list.
func buildCategoryTree(categories []store.Category, parentID *int64, depth int) []CategoryTreeNode {
	var nodes []CategoryTreeNode

	for _, cat := range categories {
		// Check if this category belongs to the current parent
		var catParentID *int64
		if cat.ParentID.Valid {
			catParentID = &cat.ParentID.Int64
		}

		parentMatch := (parentID == nil && catParentID == nil) ||
			(parentID != nil && catParentID != nil && *parentID == *catParentID)

		if parentMatch {
			node := CategoryTreeNode{
				Category: cat,
				Depth:    depth,
				Children: buildCategoryTree(categories, &cat.ID, depth+1),
			}
			nodes = append(nodes, node)
		}
	}

	return nodes
}

// flattenCategoryTree flattens tree for display with indentation.
func flattenCategoryTree(nodes []CategoryTreeNode) []CategoryTreeNode {
	var result []CategoryTreeNode
	for _, node := range nodes {
		result = append(result, node)
		result = append(result, flattenCategoryTree(node.Children)...)
	}
	return result
}

// buildFilteredCategoryTree builds a flat category tree excluding a category and its descendants.
// Used for parent selectors where the category cannot be its own parent or ancestor.
func (h *TaxonomyHandler) buildFilteredCategoryTree(ctx context.Context, excludeID int64) []CategoryTreeNode {
	categories, err := h.queries.ListCategories(ctx)
	if err != nil {
		slog.Error("failed to list categories", "error", err)
		categories = []store.Category{}
	}

	// Get descendant IDs to exclude
	descendantIDs, _ := h.queries.GetDescendantIDs(ctx, util.NullInt64FromValue(excludeID))
	excludeIDs := make(map[int64]bool)
	excludeIDs[excludeID] = true
	for _, did := range descendantIDs {
		excludeIDs[did] = true
	}

	// Filter out excluded categories
	var filteredCategories []store.Category
	for _, cat := range categories {
		if !excludeIDs[cat.ID] {
			filteredCategories = append(filteredCategories, cat)
		}
	}

	tree := buildCategoryTree(filteredCategories, nil, 0)
	return flattenCategoryTree(tree)
}

// buildCategoryTreeWithUsage builds a tree structure from categories with usage counts.
func buildCategoryTreeWithUsage(categories []store.GetCategoryUsageCountsRow, parentID *int64, depth int) []CategoryTreeNode {
	var nodes []CategoryTreeNode

	for _, cat := range categories {
		// Check if this category belongs to the current parent
		var catParentID *int64
		if cat.ParentID.Valid {
			catParentID = &cat.ParentID.Int64
		}

		parentMatch := (parentID == nil && catParentID == nil) ||
			(parentID != nil && catParentID != nil && *parentID == *catParentID)

		if parentMatch {
			// Convert to store.Category for compatibility
			storeCat := store.Category{
				ID:           cat.ID,
				Name:         cat.Name,
				Slug:         cat.Slug,
				Description:  cat.Description,
				ParentID:     cat.ParentID,
				Position:     cat.Position,
				LanguageCode: cat.LanguageCode,
				CreatedAt:    cat.CreatedAt,
				UpdatedAt:    cat.UpdatedAt,
			}
			node := CategoryTreeNode{
				Category:     storeCat,
				Depth:        depth,
				UsageCount:   cat.UsageCount,
				LanguageCode: cat.LanguageCode,
				LanguageName: "", // Language name not included in new query
				Children:     buildCategoryTreeWithUsage(categories, &cat.ID, depth+1),
			}
			nodes = append(nodes, node)
		}
	}

	return nodes
}

// ListCategories handles GET /admin/categories - displays category tree.
func (h *TaxonomyHandler) ListCategories(w http.ResponseWriter, r *http.Request) {
	lang := middleware.GetAdminLang(r)

	// Get all categories with usage counts
	categories, err := h.queries.GetCategoryUsageCounts(r.Context())
	if err != nil {
		slog.Error("failed to list categories", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	// Get total count
	totalCount, err := h.queries.CountCategories(r.Context())
	if err != nil {
		slog.Error("failed to count categories", "error", err)
		totalCount = int64(len(categories))
	}

	// Build tree structure with usage counts
	tree := buildCategoryTreeWithUsage(categories, nil, 0)
	flatTree := flattenCategoryTree(tree)

	viewData := adminviews.CategoriesListData{
		Categories: convertCategoryListItems(flatTree),
		TotalCount: totalCount,
	}

	pc := buildPageContext(r, h.sessionManager, h.renderer, i18n.T(lang, "nav.categories"), categoriesBreadcrumbs(lang))
	renderTempl(w, r, adminviews.CategoriesListPage(pc, viewData))
}

// CategoryTranslationInfo holds information about a category translation.
type CategoryTranslationInfo struct {
	Language store.Language
	Category store.Category
}

// CategoryFormData holds data for the category form template.
type CategoryFormData struct {
	Category         *store.Category
	AllCategories    []CategoryTreeNode // For parent selector
	Errors           map[string]string
	FormValues       map[string]string
	IsEdit           bool
	Language         *store.Language           // Current category language
	AllLanguages     []store.Language          // All active languages for selection
	Translations     []CategoryTranslationInfo // Existing translations
	MissingLanguages []store.Language          // Languages without translations
}

// NewCategoryForm handles GET /admin/categories/new - displays the new category form.
func (h *TaxonomyHandler) NewCategoryForm(w http.ResponseWriter, r *http.Request) {
	lang := middleware.GetAdminLang(r)

	// Get all categories for parent selector
	categories, err := h.queries.ListCategories(r.Context())
	if err != nil {
		slog.Error("failed to list categories", "error", err)
		categories = []store.Category{}
	}

	tree := buildCategoryTree(categories, nil, 0)
	flatTree := flattenCategoryTree(tree)

	// Load all active languages
	allLanguages := ListActiveLanguagesWithFallback(r.Context(), h.queries)
	defaultLanguage := FindDefaultLanguage(allLanguages)

	viewData := adminviews.CategoryFormData{
		AllCategories: convertCategoryListItems(flatTree),
		Errors:        make(map[string]string),
		FormValues:    make(map[string]string),
		IsEdit:        false,
		AllLanguages:  convertLanguageOptions(allLanguages),
		Language:      convertLanguageOptionPtr(defaultLanguage),
	}

	pc := buildPageContext(r, h.sessionManager, h.renderer, i18n.T(lang, "categories.new"), categoryFormBreadcrumbs(lang, false))
	renderTempl(w, r, adminviews.CategoryFormPage(pc, viewData))
}

// parseCategoryPosition parses the category form's position: blank keeps
// fallback, anything else must be a whole number of 0 or more. It returns the
// position and an error message, empty when the value is valid.
func parseCategoryPosition(value string, fallback int64) (int64, string) {
	if value == "" {
		return fallback, ""
	}
	position, err := strconv.ParseInt(value, 10, 64)
	if err != nil || position < 0 {
		return fallback, "Position must be a whole number of 0 or more"
	}
	return position, ""
}

// CreateCategory handles POST /admin/categories - creates a new category.
func (h *TaxonomyHandler) CreateCategory(w http.ResponseWriter, r *http.Request) {
	if demoGuard(w, r, h.renderer, middleware.RestrictionContentReadOnly, redirectAdminCategoriesNew) {
		return
	}

	lang := middleware.GetAdminLang(r)

	if !parseFormOrRedirect(w, r, h.renderer, redirectAdminCategoriesNew) {
		return
	}

	// Get form values
	name := strings.TrimSpace(r.FormValue("name"))
	slug := strings.TrimSpace(r.FormValue("slug"))
	description := strings.TrimSpace(r.FormValue("description"))
	parentIDStr := r.FormValue("parent_id")
	positionStr := strings.TrimSpace(r.FormValue("position"))
	languageCode := strings.TrimSpace(r.FormValue("language_code"))

	// Parse parent ID
	parentID := util.ParseNullInt64(parentIDStr)

	languageCode = h.parseLanguageCodeWithDefault(r.Context(), languageCode)

	// Store form values for re-rendering on error
	formValues := map[string]string{
		"name":          name,
		"slug":          slug,
		"slug_edited":   r.PostFormValue("slug_edited"),
		"description":   description,
		"parent_id":     parentIDStr,
		"position":      positionStr,
		"language_code": languageCode,
	}

	slug = autoGenerateSlug(name, slug, formValues)

	// Validate
	validationErrors := make(map[string]string)
	if _, err := getRoutableContentLanguage(r.Context(), h.queries, languageCode); err != nil {
		validationErrors["language_code"] = "Select an active, routable language"
	}
	if errMsg := validateTaxonomyName(name); errMsg != "" {
		validationErrors["name"] = errMsg
	}
	if errMsg := h.validateCategorySlugCreate(r.Context(), slug); errMsg != "" {
		validationErrors["slug"] = errMsg
	}
	position, errMsg := parseCategoryPosition(positionStr, 0)
	if errMsg != "" {
		validationErrors["position"] = errMsg
	}

	// If there are validation errors, re-render the form
	if len(validationErrors) > 0 {
		categories, _ := h.queries.ListCategories(r.Context())
		tree := buildCategoryTree(categories, nil, 0)
		flatTree := flattenCategoryTree(tree)

		allLanguages := ListActiveLanguagesWithFallback(r.Context(), h.queries)
		var currentLanguage *store.Language
		if languageCode != "" {
			langObj, err := h.queries.GetLanguageByCode(r.Context(), languageCode)
			if err == nil {
				currentLanguage = &langObj
			}
		}

		viewData := adminviews.CategoryFormData{
			AllCategories: convertCategoryListItems(flatTree),
			Errors:        validationErrors,
			FormValues:    formValues,
			IsEdit:        false,
			AllLanguages:  convertLanguageOptions(allLanguages),
			Language:      convertLanguageOptionPtr(currentLanguage),
		}

		pc := buildPageContext(r, h.sessionManager, h.renderer, i18n.T(lang, "categories.new"), categoryFormBreadcrumbs(lang, false))
		renderTempl(w, r, adminviews.CategoryFormPage(pc, viewData))
		return
	}

	// Create category
	now := time.Now()
	newCategory, err := h.queries.CreateCategory(r.Context(), store.CreateCategoryParams{
		Name:         name,
		Slug:         slug,
		Description:  util.NullStringFromValue(description),
		ParentID:     parentID,
		Position:     position,
		LanguageCode: languageCode,
		CreatedAt:    now,
		UpdatedAt:    now,
	})
	if err != nil {
		slog.Error("failed to create category", "error", err)
		flashError(w, r, h.renderer, redirectAdminCategoriesNew, "Error creating category")
		return
	}

	h.cacheManager.InvalidateSitemap()
	slog.Info("category created", "category_id", newCategory.ID, "slug", newCategory.Slug, "created_by", middleware.GetUserID(r))
	_ = h.eventService.LogCategoryEvent(r.Context(), model.EventLevelInfo, "Category created", middleware.GetUserIDPtr(r), middleware.GetClientIP(r), middleware.GetRequestURL(r), map[string]any{"category_id": newCategory.ID, "name": newCategory.Name, "slug": newCategory.Slug})
	flashSuccess(w, r, h.renderer, redirectAdminCategories, "Category created successfully")
}

// EditCategoryForm handles GET /admin/categories/{id} - displays the edit category form.
func (h *TaxonomyHandler) EditCategoryForm(w http.ResponseWriter, r *http.Request) {
	lang := middleware.GetAdminLang(r)

	id, err := ParseIDParam(r)
	if err != nil {
		flashError(w, r, h.renderer, redirectAdminCategories, "Invalid category ID")
		return
	}

	category, ok := h.requireCategoryWithRedirect(w, r, id)
	if !ok {
		return
	}

	// Get all categories for parent selector (excluding self and descendants)
	flatTree := h.buildFilteredCategoryTree(r.Context(), id)
	langInfo := h.loadCategoryLanguageInfo(r.Context(), category)

	viewData := adminviews.CategoryFormData{
		Category:         new(convertCategoryItem(category)),
		AllCategories:    convertCategoryListItems(flatTree),
		Errors:           make(map[string]string),
		FormValues:       make(map[string]string),
		IsEdit:           true,
		AllLanguages:     convertLanguageOptions(langInfo.AllLanguages),
		Language:         convertLanguageOptionPtr(langInfo.EntityLanguage),
		Translations:     convertCategoryTranslations(langInfo.Translations),
		MissingLanguages: convertLanguageOptions(langInfo.MissingLanguages),
	}

	pc := buildPageContext(r, h.sessionManager, h.renderer, category.Name, categoryEditBreadcrumbs(lang, category.Name, category.ID))
	renderTempl(w, r, adminviews.CategoryFormPage(pc, viewData))
}

// UpdateCategory handles PUT /admin/categories/{id} - updates an existing category.
func (h *TaxonomyHandler) UpdateCategory(w http.ResponseWriter, r *http.Request) {
	if demoGuard(w, r, h.renderer, middleware.RestrictionContentReadOnly, redirectAdminCategories) {
		return
	}

	lang := middleware.GetAdminLang(r)

	id, err := ParseIDParam(r)
	if err != nil {
		flashError(w, r, h.renderer, redirectAdminCategories, "Invalid category ID")
		return
	}

	existingCategory, ok := h.requireCategoryWithRedirect(w, r, id)
	if !ok {
		return
	}

	if !parseFormOrRedirect(w, r, h.renderer, fmt.Sprintf(redirectAdminCategoriesID, id)) {
		return
	}

	// Get form values
	name := strings.TrimSpace(r.FormValue("name"))
	slug := strings.TrimSpace(r.FormValue("slug"))
	description := strings.TrimSpace(r.FormValue("description"))
	parentIDStr := r.FormValue("parent_id")
	positionStr := strings.TrimSpace(r.FormValue("position"))

	// Parse parent ID
	parentID := util.ParseNullInt64(parentIDStr)

	// Store form values for re-rendering on error
	formValues := map[string]string{
		"name":        name,
		"slug":        slug,
		"description": description,
		"parent_id":   parentIDStr,
		"position":    positionStr,
	}

	slug = autoGenerateSlug(name, slug, formValues)

	// Validate
	validationErrors := make(map[string]string)
	if errMsg := validateTaxonomyName(name); errMsg != "" {
		validationErrors["name"] = errMsg
	}
	if errMsg := h.validateCategorySlugUpdate(r.Context(), slug, existingCategory.Slug, id); errMsg != "" {
		validationErrors["slug"] = errMsg
	}
	position, errMsg := parseCategoryPosition(positionStr, existingCategory.Position)
	if errMsg != "" {
		validationErrors["position"] = errMsg
	}

	// Prevent setting parent to self or descendant
	if parentID.Valid {
		if parentID.Int64 == id {
			validationErrors["parent_id"] = "Category cannot be its own parent"
		} else {
			// Check if parent is a descendant
			descendantIDs, _ := h.queries.GetDescendantIDs(r.Context(), util.NullInt64FromValue(id))
			for _, did := range descendantIDs {
				if did == parentID.Int64 {
					validationErrors["parent_id"] = "Cannot set a descendant as parent (circular reference)"
					break
				}
			}
		}
	}

	// If there are validation errors, re-render the form
	if len(validationErrors) > 0 {
		flatTree := h.buildFilteredCategoryTree(r.Context(), id)
		langInfo := h.loadCategoryLanguageInfo(r.Context(), existingCategory)

		viewData := adminviews.CategoryFormData{
			Category:      new(convertCategoryItem(existingCategory)),
			AllCategories: convertCategoryListItems(flatTree),
			Errors:        validationErrors,
			FormValues:    formValues,
			IsEdit:        true,
			AllLanguages:  convertLanguageOptions(langInfo.AllLanguages),
			Language:      convertLanguageOptionPtr(langInfo.EntityLanguage),
		}

		pc := buildPageContext(r, h.sessionManager, h.renderer, existingCategory.Name, categoryEditBreadcrumbs(lang, existingCategory.Name, id))
		renderTempl(w, r, adminviews.CategoryFormPage(pc, viewData))
		return
	}

	// Update category (keep existing language_code - language cannot be changed after creation)
	now := time.Now()
	updatedCategory, err := h.queries.UpdateCategory(r.Context(), store.UpdateCategoryParams{
		ID:           id,
		Name:         name,
		Slug:         slug,
		Description:  util.NullStringFromValue(description),
		ParentID:     parentID,
		Position:     position,
		LanguageCode: existingCategory.LanguageCode,
		UpdatedAt:    now,
	})
	if err != nil {
		slog.Error("failed to update category", "error", err, "category_id", id)
		flashError(w, r, h.renderer, fmt.Sprintf(redirectAdminCategoriesID, id), "Error updating category")
		return
	}

	h.cacheManager.InvalidateSitemap()
	slog.Info("category updated", "category_id", updatedCategory.ID, "slug", updatedCategory.Slug, "updated_by", middleware.GetUserID(r))
	_ = h.eventService.LogCategoryEvent(r.Context(), model.EventLevelInfo, "Category updated", middleware.GetUserIDPtr(r), middleware.GetClientIP(r), middleware.GetRequestURL(r), map[string]any{"category_id": updatedCategory.ID, "name": updatedCategory.Name, "slug": updatedCategory.Slug})
	flashSuccess(w, r, h.renderer, redirectAdminCategories, "Category updated successfully")
}

// DeleteCategory handles DELETE /admin/categories/{id} - deletes a category.
func (h *TaxonomyHandler) DeleteCategory(w http.ResponseWriter, r *http.Request) {
	// Block in demo mode
	if middleware.IsDemoMode() {
		http.Error(w, middleware.DemoModeMessageDetailed(middleware.RestrictionDeleteCategory), http.StatusForbidden)
		return
	}

	handleDeleteEntity(w, r, h.renderer, deleteEntityParams[store.Category]{
		EntityName:     "category",
		IDField:        "category_id",
		RedirectURL:    redirectAdminCategories,
		SuccessMessage: "Category deleted successfully",
		RequireFn:      func(id int64) (store.Category, bool) { return h.requireCategoryWithError(w, r, id) },
		DeleteFn: func(ctx context.Context, id int64) error {
			return h.deleteTermAtomic(ctx, middleware.GetUserID(r), "category", id)
		},
		GetSlug: func(c store.Category) string { return c.Slug },
	})
}

// TranslateCategory handles POST /admin/categories/{id}/translate/{langCode} - creates a translation.
func (h *TaxonomyHandler) TranslateCategory(w http.ResponseWriter, r *http.Request) {
	if demoGuard(w, r, h.renderer, middleware.RestrictionContentReadOnly, redirectAdminCategories) {
		return
	}

	id, err := ParseIDParam(r)
	if err != nil {
		flashError(w, r, h.renderer, redirectAdminCategories, "Invalid category ID")
		return
	}

	target, targetID, err := writeTranslation(r.Context(), h.db, model.EntityTypeCategory, id, chi.URLParam(r, "langCode"),
		(*store.Queries).GetCategoryByID, createTranslatedCategory)
	if !translationReady(w, r, h.renderer, model.EntityTypeCategory, fmt.Sprintf(redirectAdminCategoriesID, id), target, err) {
		return
	}
	if h.cacheManager != nil {
		h.cacheManager.Translation.InvalidateType(model.EntityTypeCategory)
	}
	h.cacheManager.InvalidateSitemap()

	slog.Info("category translation created",
		"source_category_id", id,
		"translated_category_id", targetID,
		"language", target.TargetLang.Code,
		"created_by", middleware.GetUserID(r))

	flashSuccess(w, r, h.renderer, fmt.Sprintf(redirectAdminCategoriesID, targetID), fmt.Sprintf("Translation created for %s. Please translate the name.", target.TargetLang.Name))
}

func createTranslatedCategory(ctx context.Context, q *store.Queries, source store.Category, lang store.Language) (int64, error) {
	slug, err := generateUniqueSlug(source.Slug, lang.Code, func(slug string) (int64, error) {
		return q.CategorySlugExists(ctx, slug)
	})
	if err != nil {
		return 0, fmt.Errorf("generate category slug: %w", err)
	}
	now := time.Now()
	translatedCategory, err := q.CreateCategory(ctx, store.CreateCategoryParams{
		Name:         source.Name,
		Slug:         slug,
		Description:  source.Description,
		ParentID:     sql.NullInt64{}, // No parent by default for translations
		Position:     0,
		LanguageCode: lang.Code,
		CreatedAt:    now,
		UpdatedAt:    now,
	})
	if err != nil {
		return 0, fmt.Errorf("create translated category: %w", err)
	}

	_, err = q.CreateTranslation(ctx, store.CreateTranslationParams{
		EntityType:    model.EntityTypeCategory,
		EntityID:      source.ID,
		LanguageID:    lang.ID,
		TranslationID: translatedCategory.ID,
		CreatedAt:     now,
	})
	if err != nil {
		return 0, fmt.Errorf("link category translation: %w", err)
	}
	return translatedCategory.ID, nil
}

// =============================================================================
// HELPER FUNCTIONS
// =============================================================================

// requireTagWithRedirect fetches a tag by ID and redirects with flash on error.
func (h *TaxonomyHandler) requireTagWithRedirect(w http.ResponseWriter, r *http.Request, id int64) (store.Tag, bool) {
	return requireEntityWithRedirect(w, r, h.renderer, redirectAdminTags, "Tag", id,
		func(id int64) (store.Tag, error) { return h.queries.GetTagByID(r.Context(), id) })
}

// requireTagWithError fetches a tag by ID and returns http.Error on error.
func (h *TaxonomyHandler) requireTagWithError(w http.ResponseWriter, r *http.Request, id int64) (store.Tag, bool) {
	return requireEntityWithError(w, "Tag", id,
		func(id int64) (store.Tag, error) { return h.queries.GetTagByID(r.Context(), id) })
}

// requireCategoryWithRedirect fetches a category by ID and redirects with flash on error.
func (h *TaxonomyHandler) requireCategoryWithRedirect(w http.ResponseWriter, r *http.Request, id int64) (store.Category, bool) {
	return requireEntityWithRedirect(w, r, h.renderer, redirectAdminCategories, "Category", id,
		func(id int64) (store.Category, error) { return h.queries.GetCategoryByID(r.Context(), id) })
}

// requireCategoryWithError fetches a category by ID and returns http.Error on error.
func (h *TaxonomyHandler) requireCategoryWithError(w http.ResponseWriter, r *http.Request, id int64) (store.Category, bool) {
	return requireEntityWithError(w, "Category", id,
		func(id int64) (store.Category, error) { return h.queries.GetCategoryByID(r.Context(), id) })
}

// parseLanguageCodeWithDefault parses language code from string and falls back to default language.
func (h *TaxonomyHandler) parseLanguageCodeWithDefault(ctx context.Context, languageCode string) string {
	// If no language specified, use default
	if languageCode == "" {
		defaultLang, err := h.queries.GetDefaultLanguage(ctx)
		if err == nil {
			languageCode = defaultLang.Code
		}
	}

	return languageCode
}

// autoGenerateSlug generates a slug from name if slug is empty, updating formValues.
func autoGenerateSlug(name, slug string, formValues map[string]string) string {
	if slug == "" {
		slug = util.Slugify(name)
		formValues["slug"] = slug
	}
	return slug
}

// validateTaxonomyName validates a taxonomy name (tag or category).
func validateTaxonomyName(name string) string {
	if name == "" {
		return "Name is required"
	}
	if len(name) < 2 {
		return "Name must be at least 2 characters"
	}
	return ""
}

// validateTagSlugCreate validates a tag slug for creation.
func (h *TaxonomyHandler) validateTagSlugCreate(ctx context.Context, slug string) string {
	return ValidateSlugWithChecker(slug, func() (int64, error) {
		return h.queries.TagSlugExists(ctx, slug)
	})
}

// validateTagSlugUpdate validates a tag slug for update.
func (h *TaxonomyHandler) validateTagSlugUpdate(ctx context.Context, slug, currentSlug string, tagID int64) string {
	return ValidateSlugForUpdate(slug, currentSlug, func() (int64, error) {
		return h.queries.TagSlugExistsExcluding(ctx, store.TagSlugExistsExcludingParams{
			Slug: slug,
			ID:   tagID,
		})
	})
}

// validateCategorySlugCreate validates a category slug for creation.
func (h *TaxonomyHandler) validateCategorySlugCreate(ctx context.Context, slug string) string {
	return ValidateSlugWithChecker(slug, func() (int64, error) {
		return h.queries.CategorySlugExists(ctx, slug)
	})
}

// validateCategorySlugUpdate validates a category slug for update.
func (h *TaxonomyHandler) validateCategorySlugUpdate(ctx context.Context, slug, currentSlug string, categoryID int64) string {
	return ValidateSlugForUpdate(slug, currentSlug, func() (int64, error) {
		return h.queries.CategorySlugExistsExcluding(ctx, store.CategorySlugExistsExcludingParams{
			Slug: slug,
			ID:   categoryID,
		})
	})
}

// SlugExistsChecker is a function that checks if a slug exists (returns count).
type SlugExistsChecker func(slug string) (int64, error)

// generateUniqueSlug generates a unique slug by appending langCode and incrementing counter if needed.
func generateUniqueSlug(baseSlug, langCode string, slugExists SlugExistsChecker) (string, error) {
	translatedSlug := baseSlug + "-" + langCode
	counter := 1
	for {
		exists, err := slugExists(translatedSlug)
		if err != nil {
			return "", err
		}
		if exists == 0 {
			return translatedSlug, nil
		}
		counter++
		translatedSlug = fmt.Sprintf("%s-%s-%d", baseSlug, langCode, counter)
	}
}

// The session middleware writes to SQLite when a redirect is sent. Return
// after commit or rollback, including when a translation already exists.
func writeTranslation[T any](
	ctx context.Context, db *sql.DB, kind string, id int64, code string,
	load func(*store.Queries, context.Context, int64) (T, error),
	create func(context.Context, *store.Queries, T, store.Language) (int64, error),
) (translationContext, int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return translationContext{}, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	q := store.New(tx)
	source, err := load(q, ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return translationContext{}, 0, errTranslationSourceMissing
	}
	if err != nil {
		return translationContext{}, 0, err
	}
	target, err := lookupTranslationTarget(ctx, q, code, kind, id)
	if err != nil || target.existingID != 0 {
		return target, 0, err
	}
	// A stale direct link still occupies the source/language pair even
	// though the component lookup cannot find a live target.
	_, err = q.GetTranslation(ctx, store.GetTranslationParams{
		EntityType: kind, EntityID: id, LanguageID: target.TargetLang.ID,
	})
	if err == nil {
		return target, 0, errTranslationLinkOccupied
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return target, 0, err
	}
	targetID, err := create(ctx, q, source, target.TargetLang)
	if err != nil {
		return target, 0, err
	}
	return target, targetID, tx.Commit()
}

var (
	errTranslationSourceMissing    = errors.New("translation source not found")
	errTranslationLinkOccupied     = errors.New("translation link has no matching target")
	errTranslationLanguageMissing  = errors.New("translation language not found")
	errTranslationLanguageInactive = errors.New("translation language is not routable")
	errTranslationCodeMissing      = errors.New("translation language code is required")
)

type translationContext struct {
	TargetLang store.Language
	existingID int64
}

func adminEntityPath(entityType string) string {
	switch entityType {
	case model.EntityTypeCategory:
		return "categories"
	default:
		return entityType + "s"
	}
}

// getTargetLanguageForTranslation validates and returns the target language for translation.
// A false result means the caller has already been redirected.
func getTargetLanguageForTranslation(
	w http.ResponseWriter,
	r *http.Request,
	queries *store.Queries,
	renderer *render.Renderer,
	langCode, redirectURL string,
	entityType string,
	entityID int64,
) (translationContext, bool) {
	target, err := lookupTranslationTarget(r.Context(), queries, langCode, entityType, entityID)
	return target, translationReady(w, r, renderer, entityType, redirectURL, target, err)
}

func lookupTranslationTarget(ctx context.Context, q *store.Queries, code, kind string, id int64) (translationContext, error) {
	if code == "" {
		return translationContext{}, errTranslationCodeMissing
	}
	lang, err := q.GetLanguageByCode(ctx, code)
	if errors.Is(err, sql.ErrNoRows) {
		return translationContext{}, errTranslationLanguageMissing
	}
	if err != nil {
		return translationContext{}, err
	}
	if !isRoutableContentLanguage(lang) {
		return translationContext{}, errTranslationLanguageInactive
	}
	// The target may be connected through a sibling or an incoming link.
	existing, err := q.GetTranslationComponentEntityByLanguage(ctx, store.GetTranslationComponentEntityByLanguageParams{
		EntityType: kind, LanguageCode: lang.Code, EntityID: id,
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return translationContext{}, err
	}
	return translationContext{TargetLang: lang, existingID: existing}, nil
}

func translationReady(w http.ResponseWriter, r *http.Request, renderer *render.Renderer, kind, redirect string, target translationContext, err error) bool {
	list := "/admin/" + adminEntityPath(kind)
	if err != nil {
		var message string
		switch {
		case errors.Is(err, errTranslationSourceMissing):
			redirect = list
			message = "Translation source not found"
		case errors.Is(err, errTranslationLanguageMissing):
			message = "Language not found"
		case errors.Is(err, errTranslationLanguageInactive):
			message = "Language is not active and routable"
		case errors.Is(err, errTranslationCodeMissing):
			message = "Language code is required"
		case errors.Is(err, errTranslationLinkOccupied):
			message = "This language already has a translation link, but its target is unavailable"
		default:
			slog.Error("translation failed", "error", err, "entity_type", kind)
			message = "Error creating translation"
		}
		flashError(w, r, renderer, redirect, message)
		return false
	}
	if target.existingID != 0 {
		flashAndRedirect(w, r, renderer, fmt.Sprintf("%s/%d", list, target.existingID), "Translation already exists", "info")
		return false
	}
	return true
}

// tagLanguageInfo is an alias for entityLanguageInfo with TagTranslationInfo.
type tagLanguageInfo = entityLanguageInfo[TagTranslationInfo]

// loadTagLanguageInfo loads language and translation info for a tag.
func (h *TaxonomyHandler) loadTagLanguageInfo(ctx context.Context, tag store.Tag) tagLanguageInfo {
	return loadLanguageInfo(
		ctx, h.queries, model.EntityTypeTag, tag.ID, tag.LanguageCode,
		func(id int64) (store.Tag, error) { return h.queries.GetTagByID(ctx, id) },
		func(lang store.Language, t store.Tag) TagTranslationInfo {
			return TagTranslationInfo{Language: lang, Tag: t}
		},
	)
}

// categoryLanguageInfo is an alias for entityLanguageInfo with CategoryTranslationInfo.
type categoryLanguageInfo = entityLanguageInfo[CategoryTranslationInfo]

// loadCategoryLanguageInfo loads language and translation info for a category.
func (h *TaxonomyHandler) loadCategoryLanguageInfo(ctx context.Context, category store.Category) categoryLanguageInfo {
	info := loadLanguageInfo(ctx, h.queries, model.EntityTypeCategory, category.ID, category.LanguageCode,
		func(id int64) (store.Category, error) { return h.queries.GetCategoryByID(ctx, id) },
		func(lang store.Language, c store.Category) CategoryTranslationInfo {
			return CategoryTranslationInfo{Language: lang, Category: c}
		})
	return info
}

// SearchCategories handles GET /admin/categories/search - AJAX search.
func (h *TaxonomyHandler) SearchCategories(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))

	var categories []store.Category
	var err error

	if query == "" {
		// Return all categories if no query
		categories, err = h.queries.ListCategories(r.Context())
	} else {
		// Search categories by name
		categories, err = h.queries.SearchCategories(r.Context(), util.NullStringFromValue(query))
	}

	if err != nil {
		slog.Error("failed to search categories", "error", err, "query", util.BoundedLogField(query))
		writeJSONError(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}

	// Return JSON response
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(categories); err != nil {
		slog.Error("failed to encode categories response", "error", err)
	}
}

func (h *TaxonomyHandler) deleteTermAtomic(ctx context.Context, userID int64, kind string, id int64) error {
	work, err := pagewrite.InTx(ctx, h.db, provenance.Principal{UserID: userID, Source: "human", Transport: "admin"}, func(work *pagewrite.Tx) error {
		if err := pagewrite.RequireEditor(ctx, work.Q, userID); err != nil {
			return err
		}
		return work.DeleteTerm(ctx, kind, id)
	})
	if err != nil {
		return err
	}
	if h.cacheManager != nil {
		h.cacheManager.Translation.InvalidateType(kind)
		if len(work.Pages) == 0 {
			h.cacheManager.InvalidateSitemap()
		}
		for pageID := range work.Pages {
			h.cacheManager.InvalidatePage(pageID)
		}
	}
	return nil
}
