// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"mime"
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
	"github.com/olegiv/ocms-go/internal/review"
	"github.com/olegiv/ocms-go/internal/security"
	"github.com/olegiv/ocms-go/internal/service"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/internal/util"
	"github.com/olegiv/ocms-go/internal/video"
	adminviews "github.com/olegiv/ocms-go/internal/views/admin"
	"github.com/olegiv/ocms-go/internal/webhook"
	"github.com/olegiv/ocms-go/modules/snippets"
)

// Page statuses
const (
	PageStatusDraft     = "draft"
	PageStatusPublished = "published"
)

// ValidPageStatuses contains all valid page statuses.
var ValidPageStatuses = []string{PageStatusDraft, PageStatusPublished}

// Page types
const (
	PageTypePost = "post"
	PageTypePage = "page"
)

// ValidPageTypes contains all valid page types.
var ValidPageTypes = []string{PageTypePost, PageTypePage}

// PagesPerPage is the number of pages to display per page.
const PagesPerPage = 10

// minPageDate is the earliest acceptable date for editable date fields.
var minPageDate = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// isPageDateInBounds checks whether a date is within acceptable bounds (2000-01-01 to 2 years from now).
func isPageDateInBounds(t time.Time) bool {
	return !t.Before(minPageDate) && !t.After(time.Now().AddDate(2, 0, 0))
}

// suspiciousPageHTMLTokens and javascriptURIPattern are in internal/security.

var pagesSortableFields = map[string]SortConfig{
	"title":         {DefaultDir: sortDirAsc},
	"page_type":     {DefaultDir: sortDirAsc},
	"language_code": {DefaultDir: sortDirAsc},
	"status":        {DefaultDir: sortDirAsc},
	"updated_at":    {DefaultDir: sortDirDesc},
	"created_at":    {DefaultDir: sortDirDesc},
	"scheduled_at":  {DefaultDir: sortDirAsc},
}

func defaultPagesSort(_, _ string) (string, string) {
	return "updated_at", sortDirDesc
}

// PagesHandler handles page management routes.
type PagesHandler struct {
	previewTTL            time.Duration
	db                    *sql.DB
	queries               *store.Queries
	renderer              *render.Renderer
	sessionManager        *scs.SessionManager
	dispatcher            *webhook.Dispatcher
	eventService          *service.EventService
	cacheManager          *cache.Manager
	snippetsActive        func() bool
	snippetDenials        snippets.DenialLog
	blockSuspiciousMarkup bool
	sanitizePageHTML      bool
	videoRegistry         *video.Registry
}

// NewPagesHandler creates a new PagesHandler.
func NewPagesHandler(db *sql.DB, renderer *render.Renderer, sm *scs.SessionManager) *PagesHandler {
	return &PagesHandler{
		db:             db,
		queries:        store.New(db),
		renderer:       renderer,
		sessionManager: sm,
		eventService:   service.NewEventService(db),
		videoRegistry:  video.NewRegistry(),
	}
}

// SetDispatcher sets the webhook dispatcher for event dispatching.
func (h *PagesHandler) SetDispatcher(d *webhook.Dispatcher) {
	h.dispatcher = d
}

// SetCacheManager sets the cache manager for cache invalidation.
func (h *PagesHandler) SetCacheManager(cm *cache.Manager) {
	h.cacheManager = cm
}

// SetBlockSuspiciousMarkup configures whether page writes should be blocked
// when suspicious HTML tokens are detected in body content.
func (h *PagesHandler) SetBlockSuspiciousMarkup(block bool) {
	h.blockSuspiciousMarkup = block
}

// SetSanitizePageHTML configures whether page HTML is sanitized before write.
func (h *PagesHandler) SetSanitizePageHTML(sanitize bool) {
	h.sanitizePageHTML = sanitize
}

// invalidatePageCache invalidates the page cache after a page is modified.
func (h *PagesHandler) invalidatePageCache(pageID int64) {
	if h.cacheManager != nil {
		h.cacheManager.InvalidatePage(pageID)
	}
}

// dispatchPageEvent dispatches a page-related webhook event.
func (h *PagesHandler) dispatchPageEvent(ctx context.Context, eventType string, page store.Page, authorEmail string) {
	// Shared demo drafts are local to the demo. A retained subscription must
	// not receive events from the draft editor.
	if h.dispatcher == nil || (middleware.IsDemoMode() && page.Status == PageStatusDraft) {
		return
	}
	webhook.DispatchPageEvent(ctx, h.dispatcher, eventType, page, authorEmail)
}

// PagesListData holds data for the pages list template.
type PagesListData struct {
	ReviewStates       map[int64]store.GetPageReviewStateRow
	Pages              []store.Page
	PagePublicURLs     map[int64]string             // Canonical public URL by page ID; empty means not routable
	PageTags           map[int64][]store.Tag        // Map of page ID to tags
	PageCategories     map[int64][]store.Category   // Map of page ID to categories
	PageFeaturedImages map[int64]*FeaturedImageData // Map of page ID to featured image
	PageLanguages      map[int64]*store.Language    // Map of page ID to language
	TotalCount         int64
	StatusFilter       string
	PageTypeFilter     string
	CategoryFilter     int64
	LanguageFilter     string             // Language code filter
	SearchFilter       string             // Search query filter
	AllCategories      []PageCategoryNode // For category filter dropdown
	AllLanguages       []store.Language   // All active languages for filter dropdown
	Statuses           []string
	PageTypes          []string
	Pagination         AdminPagination
}

// List handles GET /admin/pages - displays a paginated list of pages.
func (h *PagesHandler) List(w http.ResponseWriter, r *http.Request) {
	lang := h.renderer.GetAdminLang(r)

	page := ParsePageParam(r)
	perPage := ParsePerPageParam(r, PagesPerPage, maxPerPageSelectionValue)

	// Get status filter from query string
	statusFilter := r.URL.Query().Get("status")
	// Allow "scheduled" as a special filter in addition to regular statuses
	if statusFilter != "" && statusFilter != "all" && statusFilter != "scheduled" && statusFilter != "ai_review" && !isValidPageStatus(statusFilter) {
		statusFilter = ""
	}

	// Get page type filter from query string
	pageTypeFilter := r.URL.Query().Get("page_type")
	if pageTypeFilter != "" && !isValidPageType(pageTypeFilter) {
		pageTypeFilter = ""
	}

	// Get category filter from query string
	categoryFilter := ParseQueryInt64(r, "category")

	// Get search filter from query string
	searchFilter := strings.TrimSpace(r.URL.Query().Get("search"))

	// Get language filter from query string (accepts language code)
	languageFilter := strings.TrimSpace(r.URL.Query().Get("language"))
	defaultSortField, defaultSortDir := defaultPagesSort(statusFilter, searchFilter)
	sortField, sortDir := parseSortParams(r, defaultSortField, defaultSortDir, pagesSortableFields)

	// Build filter params used for both count and list
	listParams := store.ListPagesSortedParams{
		SortField: sortField,
		SortDir:   sortDir,
		AIReview:  statusFilter == "ai_review",
	}

	if pageTypeFilter != "" {
		listParams.PageType = util.NullStringFromValue(pageTypeFilter)
	}

	switch {
	case searchFilter != "":
		listParams.SearchPattern = util.NullStringFromValue("%" + searchFilter + "%")
		if languageFilter != "" {
			listParams.LanguageCode = util.NullStringFromValue(languageFilter)
		}
		if statusFilter != "" && statusFilter != "all" && statusFilter != "scheduled" && statusFilter != "ai_review" {
			listParams.Status = util.NullStringFromValue(statusFilter)
		}
	case languageFilter != "":
		listParams.LanguageCode = util.NullStringFromValue(languageFilter)
		if statusFilter != "" && statusFilter != "all" && statusFilter != "scheduled" && statusFilter != "ai_review" {
			listParams.Status = util.NullStringFromValue(statusFilter)
		}
	case categoryFilter > 0:
		listParams.CategoryID = sql.NullInt64{Int64: categoryFilter, Valid: true}
	case statusFilter == "scheduled":
		listParams.ScheduledOnly = true
	case statusFilter != "" && statusFilter != "all" && statusFilter != "ai_review":
		listParams.Status = util.NullStringFromValue(statusFilter)
	}

	totalCount, err := h.queries.CountPagesSorted(r.Context(), listParams)
	if err != nil {
		slog.Error("failed to count pages", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	// Normalize page to valid range
	page, _ = NormalizePagination(page, int(totalCount), perPage)
	offset := int64((page - 1) * perPage)

	listParams.Limit = int64(perPage)
	listParams.Offset = offset

	var pages []store.Page
	pages, err = h.queries.ListPagesSorted(r.Context(), listParams)
	if err != nil {
		slog.Error("failed to list pages", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	reviewStates := make(map[int64]store.GetPageReviewStateRow, len(pages))
	for _, listed := range pages {
		state, e := h.queries.GetPageReviewState(r.Context(), listed.ID)
		if e != nil {
			http.Error(w, "Cannot load review counts", 500)
			return
		}
		reviewStates[listed.ID] = state
	}
	// Fetch tags for all displayed pages
	pageTags := batchFetchRelated(r.Context(), pages,
		func(p store.Page) int64 { return p.ID },
		func(ctx context.Context, id int64) ([]store.Tag, error) { return h.queries.GetTagsForPage(ctx, id) },
		"page_tags",
	)

	// Fetch categories for all displayed pages
	pageCategories := batchFetchRelated(r.Context(), pages,
		func(p store.Page) int64 { return p.ID },
		func(ctx context.Context, id int64) ([]store.Category, error) {
			return h.queries.GetCategoriesForPage(ctx, id)
		},
		"page_categories",
	)

	// Fetch featured images for all displayed pages
	pageFeaturedImages := make(map[int64]*FeaturedImageData)
	for _, p := range pages {
		if p.FeaturedImageID.Valid {
			media, err := h.queries.GetMediaByID(r.Context(), p.FeaturedImageID.Int64)
			if err != nil {
				slog.Error("failed to get featured image for page", "error", err, "page_id", p.ID, "media_id", p.FeaturedImageID.Int64)
				continue
			}
			pageFeaturedImages[p.ID] = &FeaturedImageData{
				ID:        media.ID,
				Filename:  media.Filename,
				Filepath:  model.MediaURL(model.VariantOriginal, media.Uuid, media.Filename),
				Thumbnail: model.MediaURL("thumbnail", media.Uuid, media.Filename),
				Mimetype:  media.MimeType,
			}
		}
	}

	// Fetch languages for all displayed pages
	pageLanguages := make(map[int64]*store.Language, len(pages))
	for _, p := range pages {
		if p.LanguageCode != "" {
			language, err := h.queries.GetLanguageByCode(r.Context(), p.LanguageCode)
			if err != nil {
				if !errors.Is(err, sql.ErrNoRows) {
					slog.Error("failed to fetch language for page", "error", err, "page_id", p.ID, "language_code", p.LanguageCode)
				}
				continue
			}
			pageLanguages[p.ID] = &language
		}
	}
	pagePublicURLs := make(map[int64]string, len(pages))
	defaultLanguage, defaultErr := h.queries.GetDefaultLanguage(r.Context())
	if defaultErr == nil {
		for _, p := range pages {
			if language := pageLanguages[p.ID]; language != nil {
				pagePublicURLs[p.ID] = publicPagePathWithLanguages(p, *language, defaultLanguage)
			}
		}
	}

	// Load all categories for filter dropdown
	allCategories, err := h.queries.ListCategories(r.Context())
	if err != nil {
		slog.Error("failed to list categories for filter", "error", err)
		allCategories = []store.Category{}
	}
	categoryTree := buildPageCategoryTree(allCategories, nil, 0)

	// Load all active languages for filter dropdown
	allLanguages := ListActiveLanguagesWithFallback(r.Context(), h.queries)

	pagination := BuildAdminPagination(page, int(totalCount), perPage, redirectAdminPages, r.URL.Query())
	pagination.SortField = sortField
	pagination.SortDir = sortDir

	data := PagesListData{
		ReviewStates:       reviewStates,
		Pages:              pages,
		PageTags:           pageTags,
		PageCategories:     pageCategories,
		PageFeaturedImages: pageFeaturedImages,
		PageLanguages:      pageLanguages,
		PagePublicURLs:     pagePublicURLs,
		TotalCount:         totalCount,
		StatusFilter:       statusFilter,
		PageTypeFilter:     pageTypeFilter,
		CategoryFilter:     categoryFilter,
		LanguageFilter:     languageFilter,
		SearchFilter:       searchFilter,
		AllCategories:      categoryTree,
		AllLanguages:       allLanguages,
		Statuses:           ValidPageStatuses,
		PageTypes:          ValidPageTypes,
		Pagination:         pagination,
	}

	pc := buildPageContext(r, h.sessionManager, h.renderer, i18n.T(lang, "pages.title"), pagesBreadcrumbs(lang))
	for _, listed := range pages {
		if listed.Status == "draft" {
			data.PagePublicURLs[listed.ID] = sessionPreviewPath(listed)
		}
	}
	viewData := convertPagesListViewData(data, h.renderer, lang)
	renderTempl(w, r, adminviews.PagesListPage(pc, viewData))
}

// PageCategoryNode represents a category with depth for tree display.
type PageCategoryNode struct {
	Category store.Category
	Depth    int
}

// FeaturedImageData holds featured image data for the template.
type FeaturedImageData struct {
	ID        int64
	Filename  string
	Alt       string
	Filepath  string
	Thumbnail string
	Mimetype  string
}

// PageFormData holds data for the page form template.
type PageFormData struct {
	AIEditable       bool
	CanManageAI      bool
	BaseRevision     int64
	ConflictRevision int64
	Page             *store.Page
	PublicURL        string
	Tags             []store.Tag
	Categories       []store.Category   // Selected categories for the page
	AllCategories    []PageCategoryNode // All categories for selection (with tree structure)
	FeaturedImage    *FeaturedImageData
	OgImage          *FeaturedImageData
	Aliases          []store.PageAlias // URL aliases for the page
	Statuses         []string
	PageTypes        []string
	Errors           map[string]string
	FormValues       map[string]string
	IsEdit           bool
	// Language and translation support
	Language         *store.Language       // Current page language
	AllLanguages     []store.Language      // All active languages for selection
	Translations     []PageTranslationInfo // Existing translations
	MissingLanguages []store.Language      // Languages without translations
}

// PageTranslationInfo holds information about a page translation.
type PageTranslationInfo struct {
	Language store.Language
	Page     store.Page
}

// pageLanguageInfo is an alias for entityLanguageInfo with PageTranslationInfo.
type pageLanguageInfo = entityLanguageInfo[PageTranslationInfo]

// loadPageLanguageInfo loads language and translation info for a page.
func (h *PagesHandler) loadPageLanguageInfo(ctx context.Context, page store.Page) pageLanguageInfo {
	fetcher := func(id int64) (store.Page, error) { return h.queries.GetPageByID(ctx, id) }
	maker := func(lang store.Language, p store.Page) PageTranslationInfo {
		return PageTranslationInfo{Language: lang, Page: p}
	}
	return loadLanguageInfo(ctx, h.queries, model.EntityTypePage, page.ID, page.LanguageCode, fetcher, maker)
}

func publicPagePath(ctx context.Context, queries *store.Queries, page store.Page) string {
	defaultLanguage, err := queries.GetDefaultLanguage(ctx)
	if err != nil {
		return ""
	}
	language, err := queries.GetLanguageByCode(ctx, page.LanguageCode)
	if err != nil {
		return ""
	}
	return publicPagePathWithLanguages(page, language, defaultLanguage)
}

func publicPagePathWithLanguages(page store.Page, language, defaultLanguage store.Language) string {
	if !util.IsValidSlug(page.Slug) ||
		!language.IsActive || language.Code != page.LanguageCode ||
		!util.IsValidLangCode(language.Code) || util.IsReservedLanguageCode(language.Code) {
		return ""
	}
	prefix := ""
	if language.ID != defaultLanguage.ID || language.Code != defaultLanguage.Code {
		prefix = "/" + language.Code
	}
	return prefix + "/" + page.Slug
}

// buildPageCategoryTree builds a flat list with depth for display.
func buildPageCategoryTree(categories []store.Category, parentID *int64, depth int) []PageCategoryNode {
	var nodes []PageCategoryNode

	for _, cat := range categories {
		var catParentID *int64
		if cat.ParentID.Valid {
			catParentID = &cat.ParentID.Int64
		}

		parentMatch := (parentID == nil && catParentID == nil) ||
			(parentID != nil && catParentID != nil && *parentID == *catParentID)

		if parentMatch {
			nodes = append(nodes, PageCategoryNode{
				Category: cat,
				Depth:    depth,
			})
			// Recursively add children
			children := buildPageCategoryTree(categories, &cat.ID, depth+1)
			nodes = append(nodes, children...)
		}
	}

	return nodes
}

// selectedPageCategoriesFromForm builds selected categories from submitted category IDs.
func selectedPageCategoriesFromForm(categoryIDStrs []string) []store.Category {
	selected := make([]store.Category, 0, len(categoryIDStrs))
	seen := make(map[int64]struct{}, len(categoryIDStrs))
	for _, categoryIDStr := range categoryIDStrs {
		categoryIDStr = strings.TrimSpace(categoryIDStr)
		if categoryIDStr == "" {
			continue
		}
		categoryID, err := strconv.ParseInt(categoryIDStr, 10, 64)
		if err != nil {
			continue
		}
		if _, exists := seen[categoryID]; exists {
			continue
		}
		seen[categoryID] = struct{}{}
		selected = append(selected, store.Category{ID: categoryID})
	}
	return selected
}

// NewForm handles GET /admin/pages/new - displays the new page form.
func (h *PagesHandler) NewForm(w http.ResponseWriter, r *http.Request) {
	lang := h.renderer.GetAdminLang(r)

	// Load all categories for the selector
	allCategories, err := h.queries.ListCategories(r.Context())
	if err != nil {
		slog.Error("failed to list categories", "error", err)
		allCategories = []store.Category{}
	}
	categoryTree := buildPageCategoryTree(allCategories, nil, 0)

	// Load all active languages for selection
	allLanguages := ListActiveLanguagesWithFallback(r.Context(), h.queries)

	// Get default language from loaded languages
	defaultLanguage := FindDefaultLanguage(allLanguages)

	data := PageFormData{
		AllCategories: categoryTree,
		AllLanguages:  allLanguages,
		Language:      defaultLanguage,
		Statuses:      ValidPageStatuses,
		PageTypes:     ValidPageTypes,
		Errors:        make(map[string]string),
		FormValues:    make(map[string]string),
		IsEdit:        false,
	}

	pc := buildPageContext(r, h.sessionManager, h.renderer, i18n.T(lang, "pages.new"), pagesNewBreadcrumbs(lang))
	viewData := convertPageFormViewData(data, h.renderer, lang, h.sanitizePageHTML)
	if !h.populateSnippetFields(w, r, &viewData, false, nil) {
		return
	}
	renderTempl(w, r, adminviews.PageFormPage(pc, viewData))
}

// Create handles POST /admin/pages - creates a new page.
func (h *PagesHandler) Create(w http.ResponseWriter, r *http.Request) {
	lang := h.renderer.GetAdminLang(r)

	if !h.parsePageForm(w, r, lang, redirectAdminPagesNew) {
		return
	}

	if demoPageFormBlocked(r) {
		demoDraftWriteForbidden(w, lang)
		return
	}

	// Parse form input
	input, ok := h.readPageFormInput(w, r, nil)
	if !ok {
		return
	}

	// Default to the default language if not specified
	if input.LanguageCode == "" {
		defaultLang, err := h.queries.GetDefaultLanguage(r.Context())
		if err == nil {
			input.LanguageCode = defaultLang.Code
		}
	}

	// Validate
	validationErrors := make(map[string]string)
	if _, err := getRoutableContentLanguage(r.Context(), h.queries, input.LanguageCode); err != nil {
		validationErrors["language_code"] = "Select an active, routable language"
	}

	// Title validation
	if err := validatePageTitle(input.Title); err != "" {
		validationErrors["title"] = err
	}

	// Slug validation - auto-generate if empty
	if input.Slug == "" {
		input.Slug = util.Slugify(input.Title)
		input.FormValues["slug"] = input.Slug
	}

	if errMsg := h.validatePageSlugCreate(r.Context(), input.Slug); errMsg != "" {
		validationErrors["slug"] = errMsg
	}
	if errMsg := h.validatePageAliases(r.Context(), r.Form["aliases[]"], 0); errMsg != "" {
		validationErrors["aliases"] = errMsg
	}

	// Status validation
	if input.Status == "" {
		input.Status = PageStatusDraft
		input.FormValues["status"] = input.Status
	} else if !isValidPageStatus(input.Status) {
		validationErrors["status"] = "Invalid status"
	}

	// Page type validation (already defaulted in parsePageFormInput)
	if !isValidPageType(input.PageType) {
		validationErrors["page_type"] = "Invalid page type"
	}

	// Featured image size validation
	if errMsg := h.validateFeaturedImageSize(r.Context(), input.FeaturedImageID, lang); errMsg != "" {
		validationErrors["featured_image_id"] = errMsg
	}
	rawBody := input.Body
	if bodyErr := validatePageBodySecurityPolicy(rawBody, h.blockSuspiciousMarkup); bodyErr != "" {
		validationErrors["body"] = bodyErr
	}
	if errMsg := h.videoRegistry.ValidateURL(input.VideoURL); errMsg != "" {
		validationErrors["video_url"] = errMsg
	}
	if len(input.VideoTitle) > 255 {
		validationErrors["video_title"] = "Video title must be at most 255 characters"
	}

	// If there are validation errors, re-render the form.
	if len(validationErrors) > 0 {
		h.renderPageFormErrors(w, r, nil, input, validationErrors, http.StatusOK)
		return
	}

	// Create page
	now := time.Now()
	userID := middleware.GetUserID(r)

	// Set published_at if status is published
	var publishedAt sql.NullTime
	if input.Status == PageStatusPublished {
		publishedAt = sql.NullTime{Time: now, Valid: true}
	}
	normalizedBody, removedMarkup := h.normalizePageBodyForStorage(rawBody)

	newPage, err := h.createPageGuarded(r.Context(), store.CreatePageParams{
		Title:             input.Title,
		Slug:              input.Slug,
		Body:              normalizedBody,
		Summary:           input.Summary,
		Status:            input.Status,
		AuthorID:          userID,
		FeaturedImageID:   input.FeaturedImageID,
		MetaTitle:         input.MetaTitle,
		MetaDescription:   input.MetaDescription,
		MetaKeywords:      input.MetaKeywords,
		OgImageID:         input.OgImageID,
		NoIndex:           input.NoIndex,
		NoFollow:          input.NoFollow,
		CanonicalUrl:      input.CanonicalURL,
		ScheduledAt:       input.ScheduledAt,
		LanguageCode:      input.LanguageCode,
		HideFeaturedImage: input.HideFeaturedImage,
		PageType:          input.PageType,
		ExcludeFromLists:  input.ExcludeFromLists,
		PublishedAt:       publishedAt,
		CreatedAt:         now,
		UpdatedAt:         now,
		VideoUrl:          input.VideoURL,
		VideoTitle:        input.VideoTitle,
	}, h.formWrite(r, input, nil))
	if h.snippetWriteError(w, r, err, nil, input) {
		return
	}
	if demoPageSaveBudgetExceeded(w, lang, err) {
		return
	}
	if errs := pageWriteFormErrors(lang, err); errs != nil {
		h.renderPageFormErrors(w, r, nil, input, errs, http.StatusUnprocessableEntity)
		return
	}
	if err != nil {
		h.preservePageEdits(w, r, 0, fmt.Errorf("create page: %w", err))
		return
	}

	slog.Info("page created", "page_id", newPage.ID, "slug", newPage.Slug, "created_by", middleware.GetUserID(r))
	_ = h.eventService.LogPageEvent(r.Context(), model.EventLevelInfo, "Page created", middleware.GetUserIDPtr(r), middleware.GetClientIP(r), middleware.GetRequestURL(r), map[string]any{"page_id": newPage.ID, "slug": newPage.Slug})
	h.logSuspiciousPageContentEvent(r, newPage.ID, newPage.Slug, rawBody, "created")

	// Dispatch page.created webhook event
	h.dispatchPageEvent(r.Context(), model.EventPageCreated, newPage, middleware.GetUserEmail(r))

	// Invalidate page cache (for sitemap regeneration on next request)
	h.invalidatePageCache(newPage.ID)

	h.pageSaved(w, r, newPage.ID, redirectAdminPages, "Page created", removedMarkup)
}

// isValidPageStatus checks if a status is valid.
func isValidPageStatus(status string) bool {
	for _, s := range ValidPageStatuses {
		if s == status {
			return true
		}
	}
	return false
}

// isValidPageType checks if a page type is valid.
func isValidPageType(pageType string) bool {
	for _, t := range ValidPageTypes {
		if t == pageType {
			return true
		}
	}
	return false
}

const maxDemoPageFormBytes = 64 << 10

func (h *PagesHandler) parsePageForm(w http.ResponseWriter, r *http.Request, lang, redirectURL string) bool {
	if !middleware.IsDemoMode() {
		return parseFormOrRedirect(w, r, h.renderer, redirectURL)
	}

	remaining := int64(maxDemoPageFormBytes - len(r.URL.RawQuery))
	if remaining < 0 || r.ContentLength > remaining {
		http.Error(w, i18n.T(lang, "pages.demo_form_too_large"), http.StatusRequestEntityTooLarge)
		return false
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" {
		http.Error(w, http.StatusText(http.StatusUnsupportedMediaType), http.StatusUnsupportedMediaType)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, remaining)
	if err = r.ParseForm(); err != nil {
		var limitErr *http.MaxBytesError
		if errors.As(err, &limitErr) {
			http.Error(w, i18n.T(lang, "pages.demo_form_too_large"), http.StatusRequestEntityTooLarge)
		} else {
			flashError(w, r, h.renderer, redirectURL, "Invalid form data")
		}
		return false
	}
	return true
}

var errDemoPageSaveBudget = errors.New("shared demo draft save limit reached")

func demoPageSaveBudgetExceeded(w http.ResponseWriter, lang string, err error) bool {
	if !errors.Is(err, errDemoPageSaveBudget) {
		return false
	}
	http.Error(w, i18n.T(lang, "pages.demo_save_budget"), http.StatusTooManyRequests)
	return true
}

// Only the admin page form can save drafts on the shared demo.
func demoPageFormBlocked(r *http.Request) bool {
	if !middleware.IsDemoMode() {
		return false
	}
	status := r.FormValue("status")
	return (status != "" && status != PageStatusDraft) ||
		r.FormValue("scheduled_at") != "" || r.FormValue("published_at") != "" ||
		r.FormValue("ai_access_present") != ""
}

func protectedDemoPage(page store.Page) bool {
	return middleware.IsDemoMode() && (page.Status != PageStatusDraft || page.ScheduledAt.Valid)
}

// demoDraftWriteForbidden is the same policy response for a disallowed status,
// a protected page, or a draft that became protected while it was open.
func demoDraftWriteForbidden(w http.ResponseWriter, lang string) {
	http.Error(w, i18n.T(lang, "pages.demo_drafts_only"), http.StatusForbidden)
}

// EditForm handles GET /admin/pages/{id} - displays the edit page form.
func (h *PagesHandler) EditForm(w http.ResponseWriter, r *http.Request) {
	adminLang := h.renderer.GetAdminLang(r)

	id, err := ParseIDParam(r)
	if err != nil {
		flashError(w, r, h.renderer, redirectAdminPages, "Invalid page ID")
		return
	}

	page, ok := h.requirePageWithRedirect(w, r, id)
	if !ok {
		return
	}

	if protectedDemoPage(page) {
		data := adminviews.DemoProtectedPageViewData{Title: page.Title, Summary: page.Summary, Body: page.Body, StatusKey: "status.scheduled"}
		if page.Status == PageStatusPublished {
			data.StatusKey = "status.published"
			data.PublicURL = publicPagePath(r.Context(), h.queries, page)
		}
		if image := h.loadImageData(r.Context(), page.FeaturedImageID); image != nil {
			data.ImageURL, data.ImageAlt = image.Filepath, image.Alt
		}
		pc := buildPageContext(r, h.sessionManager, h.renderer, page.Title, pagesEditBreadcrumbs(adminLang, page.Title, page.ID))
		renderTempl(w, r, adminviews.DemoProtectedPage(pc, data))
		return
	}

	// Get tags for this page
	tags, err := h.queries.GetTagsForPage(r.Context(), id)
	if err != nil {
		slog.Error("failed to get tags for page", "error", err, "page_id", id)
		tags = []store.Tag{} // Continue with empty tags on error
	}

	// Get categories for this page
	categories, err := h.queries.GetCategoriesForPage(r.Context(), id)
	if err != nil {
		slog.Error("failed to get categories for page", "error", err, "page_id", id)
		categories = []store.Category{}
	}

	// Load all categories for the selector
	allCategories, err := h.queries.ListCategories(r.Context())
	if err != nil {
		slog.Error("failed to list categories", "error", err)
		allCategories = []store.Category{}
	}
	categoryTree := buildPageCategoryTree(allCategories, nil, 0)

	// Load featured image and OG image if set
	featuredImage := h.loadImageData(r.Context(), page.FeaturedImageID)
	ogImage := h.loadImageData(r.Context(), page.OgImageID)

	// Load aliases for this page
	aliases, err := h.queries.GetAliasesForPage(r.Context(), id)
	if err != nil {
		slog.Error("failed to get aliases for page", "error", err, "page_id", id)
		aliases = []store.PageAlias{} // Continue with empty aliases on error
	}

	// Load language and translation info
	langInfo := h.loadPageLanguageInfo(r.Context(), page)

	access, accessErr := h.queries.GetPageAIAccess(r.Context(), id)
	if accessErr != nil && !errors.Is(accessErr, sql.ErrNoRows) {
		logAndHTTPError(w, "Cannot load AI access", http.StatusInternalServerError, "failed to load page AI access", "error", accessErr, "page_id", id)
		return
	}
	user, userErr := h.queries.GetUserByID(r.Context(), middleware.GetUserID(r))
	if errors.Is(userErr, sql.ErrNoRows) {
		http.Error(w, "Account unavailable", http.StatusUnauthorized)
		return
	}
	if userErr != nil {
		logAndInternalError(w, "failed to load page editor account", "error", userErr, "page_id", id, "user_id", middleware.GetUserID(r))
		return
	}

	data := PageFormData{
		AIEditable: access.AiEditable, CanManageAI: page.AuthorID == user.ID || user.Role == model.RoleAdmin, BaseRevision: page.Revision,
		Page:             &page,
		PublicURL:        publicPagePath(r.Context(), h.queries, page),
		Tags:             tags,
		Categories:       categories,
		AllCategories:    categoryTree,
		FeaturedImage:    featuredImage,
		OgImage:          ogImage,
		Aliases:          aliases,
		AllLanguages:     langInfo.AllLanguages,
		Language:         langInfo.EntityLanguage,
		Translations:     langInfo.Translations,
		MissingLanguages: langInfo.MissingLanguages,
		Statuses:         ValidPageStatuses,
		PageTypes:        ValidPageTypes,
		Errors:           make(map[string]string),
		FormValues:       make(map[string]string),
		IsEdit:           true,
	}

	pc := buildPageContext(r, h.sessionManager, h.renderer, i18n.T(adminLang, "pages.edit"), pagesEditBreadcrumbs(adminLang, page.Title, page.ID))
	viewData := convertPageFormViewData(data, h.renderer, adminLang, h.sanitizePageHTML)
	if !h.populateSnippetFields(w, r, &viewData, false, nil) {
		return
	}
	viewData.PublicURL = sessionPreviewPath(page)
	viewData.Review, err = h.reviewPanel(r, page, page.Revision)
	if err != nil {
		logAndHTTPError(w, "Cannot load editorial review", http.StatusInternalServerError, "failed to load editorial review", "error", err, "page_id", id, "revision", page.Revision)
		return
	}
	renderTempl(w, r, adminviews.PageFormPage(pc, viewData))
}

// Update handles PUT /admin/pages/{id} - updates an existing page.
func (h *PagesHandler) Update(w http.ResponseWriter, r *http.Request) {
	lang := h.renderer.GetAdminLang(r)

	id, err := ParseIDParam(r)
	if err != nil {
		flashError(w, r, h.renderer, redirectAdminPages, "Invalid page ID")
		return
	}

	if !h.parsePageForm(w, r, lang, fmt.Sprintf(redirectAdminPagesID, id)) {
		return
	}
	existingPage, err := h.queries.GetPageByID(r.Context(), id)
	if err != nil {
		h.preservePageEdits(w, r, id, fmt.Errorf("load page before editing: %w", err))
		return
	}

	if protectedDemoPage(existingPage) || demoPageFormBlocked(r) {
		demoDraftWriteForbidden(w, lang)
		return
	}

	input, ok := h.readPageFormInput(w, r, &existingPage)
	if !ok {
		return
	}

	// Auto-generate slug if empty
	if input.Slug == "" {
		input.Slug = util.Slugify(input.Title)
		input.FormValues["slug"] = input.Slug
	}

	// Validate
	validationErrors := make(map[string]string)

	if err := validatePageTitle(input.Title); err != "" {
		validationErrors["title"] = err
	}

	// Slug validation
	if slugErr := h.validatePageSlugUpdate(r.Context(), input.Slug, existingPage.Slug, id); slugErr != "" {
		validationErrors["slug"] = slugErr
	}
	if errMsg := h.validatePageAliases(r.Context(), r.Form["aliases[]"], id); errMsg != "" {
		validationErrors["aliases"] = errMsg
	}

	// Status validation
	status := input.Status
	if status == "" {
		status = existingPage.Status
		input.FormValues["status"] = status
	} else if !isValidPageStatus(status) {
		validationErrors["status"] = "Invalid status"
	}

	// Page type validation (already defaulted in parsePageFormInput)
	if !isValidPageType(input.PageType) {
		validationErrors["page_type"] = "Invalid page type"
	}

	// Featured image size validation (skip if image unchanged to grandfather existing data)
	if input.FeaturedImageID != existingPage.FeaturedImageID {
		if errMsg := h.validateFeaturedImageSize(r.Context(), input.FeaturedImageID, lang); errMsg != "" {
			validationErrors["featured_image_id"] = errMsg
		}
	}
	rawBody := input.Body
	if bodyErr := validatePageBodySecurityPolicy(rawBody, h.blockSuspiciousMarkup); bodyErr != "" {
		validationErrors["body"] = bodyErr
	}
	if errMsg := h.videoRegistry.ValidateURL(input.VideoURL); errMsg != "" {
		validationErrors["video_url"] = errMsg
	}
	if len(input.VideoTitle) > 255 {
		validationErrors["video_title"] = "Video title must be at most 255 characters"
	}

	// If there are validation errors, re-render the form
	if len(validationErrors) > 0 {
		h.renderPageFormErrors(w, r, &existingPage, input, validationErrors, http.StatusOK)
		return
	}

	// Update page
	now := time.Now()

	// The date controls only display minutes. Keep exact timestamps on a
	// snippet-only edit so it cannot accidentally create a content revision.
	const editorMinute = "2006-01-02T15:04"
	if input.FormValues["created_at"] == "" || input.FormValues["created_at"] == existingPage.CreatedAt.Format(editorMinute) {
		input.CreatedAt = existingPage.CreatedAt
	}
	if existingPage.PublishedAt.Valid && input.FormValues["published_at"] == existingPage.PublishedAt.Time.Format(editorMinute) {
		input.HasPublishedAt = false
	}
	if existingPage.ScheduledAt.Valid && input.FormValues["scheduled_at"] == existingPage.ScheduledAt.Time.Format(editorMinute) {
		input.ScheduledAt = existingPage.ScheduledAt
	}

	// Determine published_at: unpublishing always clears it, then respect user input
	var publishedAt sql.NullTime
	switch {
	case status != PageStatusPublished:
		// Unpublishing or staying draft - always clear published_at
		publishedAt = sql.NullTime{Valid: false}
	case input.HasPublishedAt:
		// User explicitly set a published_at value
		publishedAt = input.PublishedAt
	case existingPage.Status != PageStatusPublished:
		// Transitioning to published without explicit date - set now
		publishedAt = sql.NullTime{Time: now, Valid: true}
	default:
		// Preserve existing
		publishedAt = existingPage.PublishedAt
	}
	normalizedBody, removedMarkup := h.normalizePageBodyForStorage(rawBody)

	// Forms and the sanitizer normalize textarea newlines. Preserve existing
	// bytes if line endings are the only difference after the normal body
	// policy, so unchanged saves retain their translation fingerprints.
	if strings.ReplaceAll(normalizedBody, "\r\n", "\n") == strings.ReplaceAll(existingPage.Body, "\r\n", "\n") {
		normalizedBody = existingPage.Body
	}

	updatedPage, err := h.updatePageGuarded(r.Context(), store.UpdatePageParams{
		ID:                id,
		Title:             input.Title,
		Slug:              input.Slug,
		Body:              normalizedBody,
		Summary:           input.Summary,
		Status:            status,
		FeaturedImageID:   input.FeaturedImageID,
		MetaTitle:         input.MetaTitle,
		MetaDescription:   input.MetaDescription,
		MetaKeywords:      input.MetaKeywords,
		OgImageID:         input.OgImageID,
		NoIndex:           input.NoIndex,
		NoFollow:          input.NoFollow,
		CanonicalUrl:      input.CanonicalURL,
		ScheduledAt:       input.ScheduledAt,
		LanguageCode:      existingPage.LanguageCode,
		HideFeaturedImage: input.HideFeaturedImage,
		PageType:          input.PageType,
		ExcludeFromLists:  input.ExcludeFromLists,
		PublishedAt:       publishedAt,
		UpdatedAt:         now,
		VideoUrl:          input.VideoURL,
		VideoTitle:        input.VideoTitle,
	}, existingPage.Slug, h.formWrite(r, input, submittedPageRevision(r)))
	if errors.Is(err, errProtectedDemoPage) {
		demoDraftWriteForbidden(w, lang)
		return
	}
	if h.snippetWriteError(w, r, err, &existingPage, input) {
		return
	}
	if demoPageSaveBudgetExceeded(w, lang, err) {
		return
	}
	if h.pageConflict(w, r, err, existingPage, input) {
		return
	}
	if errs := pageWriteFormErrors(lang, err); errs != nil {
		h.renderPageFormErrors(w, r, &existingPage, input, errs, http.StatusUnprocessableEntity)
		return
	}
	if err != nil {
		h.preservePageEdits(w, r, id, fmt.Errorf("update page: %w", err))
		return
	}

	slog.Info("page updated", "page_id", updatedPage.ID, "slug", updatedPage.Slug, "updated_by", middleware.GetUserID(r))
	_ = h.eventService.LogPageEvent(r.Context(), model.EventLevelInfo, "Page updated", middleware.GetUserIDPtr(r), middleware.GetClientIP(r), middleware.GetRequestURL(r), map[string]any{"page_id": updatedPage.ID, "slug": updatedPage.Slug})

	// Log audit event when published_at was manually overridden
	if input.HasPublishedAt && publishedAt.Valid {
		oldPub := ""
		if existingPage.PublishedAt.Valid {
			oldPub = existingPage.PublishedAt.Time.Format(time.RFC3339)
		}
		newPub := publishedAt.Time.Format(time.RFC3339)
		if oldPub != newPub {
			slog.Info("page published_at manually changed",
				"page_id", updatedPage.ID, "slug", updatedPage.Slug,
				"old_published_at", oldPub, "new_published_at", newPub,
				"changed_by", middleware.GetUserID(r))
			_ = h.eventService.LogPageEvent(r.Context(), model.EventLevelInfo, "Page published_at changed",
				middleware.GetUserIDPtr(r), middleware.GetClientIP(r), middleware.GetRequestURL(r),
				map[string]any{"page_id": updatedPage.ID, "slug": updatedPage.Slug, "old_published_at": oldPub, "new_published_at": newPub})
		}
	}

	h.logSuspiciousPageContentEvent(r, updatedPage.ID, updatedPage.Slug, rawBody, "updated")

	// Dispatch page.updated webhook event
	h.dispatchPageEvent(r.Context(), model.EventPageUpdated, updatedPage, middleware.GetUserEmail(r))

	// Invalidate page cache
	h.invalidatePageCache(updatedPage.ID)

	h.pageSaved(w, r, updatedPage.ID, redirectAdminPages, "Page updated", removedMarkup)
}

// Delete handles DELETE /admin/pages/{id} - deletes a page.
func (h *PagesHandler) Delete(w http.ResponseWriter, r *http.Request) {
	// Block in demo mode
	if middleware.IsDemoMode() {
		http.Error(w, middleware.DemoModeMessageDetailed(middleware.RestrictionDeletePage), http.StatusForbidden)
		return
	}

	id, err := ParseIDParam(r)
	if err != nil {
		http.Error(w, "Invalid page ID", http.StatusBadRequest)
		return
	}

	page, ok := h.requirePageWithError(w, r, id)
	if !ok {
		return
	}

	// Delete the page (versions are cascade deleted by FK constraint)
	err = h.deletePageAtomic(r, id)
	if err != nil {
		slog.Error("failed to delete page", "error", err, "page_id", id)
		http.Error(w, "Error deleting page", http.StatusInternalServerError)
		return
	}

	slog.Info("page deleted", "page_id", id, "slug", page.Slug, "deleted_by", middleware.GetUserID(r))
	_ = h.eventService.LogPageEvent(r.Context(), model.EventLevelInfo, "Page deleted", middleware.GetUserIDPtr(r), middleware.GetClientIP(r), middleware.GetRequestURL(r), map[string]any{"page_id": id, "slug": page.Slug})

	// Dispatch page.deleted webhook event
	h.dispatchPageEvent(r.Context(), model.EventPageDeleted, page, middleware.GetUserEmail(r))

	// Invalidate page cache
	h.invalidatePageCache(id)

	// For HTMX requests, return empty response (row removed)
	if r.Header.Get("HX-Request") == "true" {
		w.WriteHeader(http.StatusOK)
		return
	}

	// For regular requests, redirect
	flashSuccess(w, r, h.renderer, redirectAdminPages, "Page deleted successfully")
}

// BulkDelete handles POST /admin/pages/bulk-delete - deletes multiple pages.
func (h *PagesHandler) BulkDelete(w http.ResponseWriter, r *http.Request) {
	if middleware.IsDemoMode() {
		writeJSONError(w, http.StatusForbidden, middleware.DemoModeMessageDetailed(middleware.RestrictionDeletePage))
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
		if _, err := h.deletePageForBulk(r, id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				failed = append(failed, bulkActionFailedItem{ID: id, Reason: "Page not found"})
				continue
			}
			slog.Error("failed to bulk delete page", "error", err, "page_id", id)
			failed = append(failed, bulkActionFailedItem{ID: id, Reason: "Error deleting page"})
			continue
		}
		deleted++
	}

	writeBulkActionSuccess(w, deleted, failed)
}

func (h *PagesHandler) deletePageForBulk(r *http.Request, id int64) (store.Page, error) {
	page, err := h.queries.GetPageByID(r.Context(), id)
	if err != nil {
		return store.Page{}, err
	}

	if err = h.deletePageAtomic(r, id); err != nil {
		return store.Page{}, err
	}

	slog.Info("page deleted", "page_id", id, "slug", page.Slug, "deleted_by", middleware.GetUserID(r))
	_ = h.eventService.LogPageEvent(r.Context(), model.EventLevelInfo, "Page deleted", middleware.GetUserIDPtr(r), middleware.GetClientIP(r), middleware.GetRequestURL(r), map[string]any{"page_id": id, "slug": page.Slug})

	// Dispatch page.deleted webhook event
	h.dispatchPageEvent(r.Context(), model.EventPageDeleted, page, middleware.GetUserEmail(r))

	// Invalidate page cache
	h.invalidatePageCache(id)

	return page, nil
}

// renderPageFormErrors keeps submitted fields visible after a refused save.
func (h *PagesHandler) renderPageFormErrors(w http.ResponseWriter, r *http.Request, existingPage *store.Page, input pageFormInput, errs map[string]string, status int) {
	lang := h.renderer.GetAdminLang(r)
	ctx := r.Context()
	var pageID int64
	if existingPage != nil {
		pageID = existingPage.ID
	}
	allCategories, err := h.queries.ListCategories(ctx)
	if err != nil {
		h.preservePageEdits(w, r, pageID, fmt.Errorf("load categories for page form: %w", err))
		return
	}
	tags, err := h.submittedPageTags(ctx, r.Form["tags[]"], lang)
	if err != nil {
		h.preservePageEdits(w, r, pageID, err)
		return
	}
	featured, err := h.queryImageData(ctx, input.FeaturedImageID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		h.preservePageEdits(w, r, pageID, fmt.Errorf("load featured image for page form: %w", err))
		return
	}
	ogImage, err := h.queryImageData(ctx, input.OgImageID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		h.preservePageEdits(w, r, pageID, fmt.Errorf("load Open Graph image for page form: %w", err))
		return
	}
	data := PageFormData{
		Page: existingPage, Tags: tags, Categories: selectedPageCategoriesFromForm(r.Form["categories[]"]),
		Aliases: pageAliasesFromForm(r.Form["aliases[]"]), AllCategories: buildPageCategoryTree(allCategories, nil, 0),
		FeaturedImage: featured, OgImage: ogImage, Statuses: ValidPageStatuses, PageTypes: ValidPageTypes,
		Errors: errs, FormValues: input.FormValues, IsEdit: existingPage != nil,
	}
	titleKey, breadcrumbs := "pages.new", pagesNewBreadcrumbs(lang)
	if existingPage == nil {
		data.AllLanguages = ListActiveLanguagesWithFallback(ctx, h.queries)
	} else {
		titleKey, breadcrumbs = "pages.edit", pagesEditBreadcrumbs(lang, existingPage.Title, pageID)
		data.PublicURL = sessionPreviewPath(*existingPage)
		// Keep the submitted revision, including an explicit conflict confirmation.
		if revision := submittedPageRevision(r); revision != nil {
			data.FormValues["base_revision"] = strconv.FormatInt(*revision, 10)
		}
		if user := middleware.GetUser(r); user != nil {
			data.CanManageAI = existingPage.AuthorID == user.ID || user.Role == model.RoleAdmin
		}
		access, accessErr := h.queries.GetPageAIAccess(ctx, pageID)
		if accessErr != nil && !errors.Is(accessErr, sql.ErrNoRows) {
			h.preservePageEdits(w, r, pageID, fmt.Errorf("load page AI access: %w", accessErr))
			return
		}
		data.AIEditable = access.AiEditable
		if data.CanManageAI && r.FormValue("ai_access_present") != "" {
			data.AIEditable = r.FormValue("allow_ai_edits") == "on"
		}
	}
	viewData := convertPageFormViewData(data, h.renderer, lang, h.sanitizePageHTML)
	if status == http.StatusForbidden {
		w.Header().Set("Cache-Control", "no-store")
		viewData.SnippetEditingUnavailable = true
	} else if !h.populateSnippetFields(w, r, &viewData, status == http.StatusConflict, input.snippetValidationErr) {
		return
	}
	pc := buildPageContext(r, h.sessionManager, h.renderer, i18n.T(lang, titleKey), breadcrumbs)
	if status != http.StatusOK {
		w.Header().Set(HeaderContentType, "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	renderTempl(w, r, adminviews.PageFormPage(pc, viewData))
}

// TogglePublish handles POST /admin/pages/{id}/publish - toggles publish status.
func (h *PagesHandler) TogglePublish(w http.ResponseWriter, r *http.Request) {
	id, err := ParseIDParam(r)
	if err != nil {
		flashError(w, r, h.renderer, redirectAdminPages, "Invalid page ID")
		return
	}

	page, ok := h.requirePageWithRedirect(w, r, id)
	if !ok {
		return
	}

	// In demo mode: block unpublishing with specific message, block publishing with generic read-only message
	if middleware.IsDemoMode() {
		if page.Status == PageStatusPublished {
			demoGuard(w, r, h.renderer, middleware.RestrictionUnpublishContent, redirectAdminPages)
		} else {
			demoGuard(w, r, h.renderer, middleware.RestrictionContentReadOnly, redirectAdminPages)
		}
		return
	}

	now := time.Now()
	var updatedPage store.Page
	action, eventType := "published", model.EventPagePublished

	base, err := revisionForAction(r)
	if err != nil {
		flashError(w, r, h.renderer, redirectAdminPages, "Page revision required; reload and try again")
		return
	}
	work, err := pagewrite.InTx(r.Context(), h.db, provenance.Principal{UserID: middleware.GetUserID(r), Source: "human", Transport: "admin"}, func(work *pagewrite.Tx) error {
		if editorErr := pagewrite.RequireEditor(r.Context(), work.Q, middleware.GetUserID(r)); editorErr != nil {
			return editorErr
		}
		if _, trackErr := work.Track(r.Context(), id, base, true); trackErr != nil {
			return trackErr
		}
		// Both updates apply only while the page still has the status read
		// above, so a toggle racing the scheduler cannot publish it twice.
		if page.Status == PageStatusPublished {
			action, eventType = "unpublished", model.EventPageUnpublished
			updatedPage, err = work.Q.UnpublishPage(r.Context(), store.UnpublishPageParams{
				ID:        id,
				UpdatedAt: now,
			})
		} else {
			if validateErr := review.ValidatePublication(r.Context(), work.Q, page); validateErr != nil {
				return validateErr
			}
			updatedPage, err = work.Q.PublishUnpublishedPage(r.Context(), store.PublishUnpublishedPageParams{
				ID:          id,
				UpdatedAt:   now,
				PublishedAt: sql.NullTime{Time: now, Valid: true},
			})
		}

		return err
	})
	if err == nil {
		updatedPage = work.Pages[id]
	}

	// Explained refusals first: a deleted account's ErrEditorRequired also
	// matches sql.ErrNoRows.
	if message, ok := pageWriteMessage(h.renderer.GetAdminLang(r), err); ok {
		flashError(w, r, h.renderer, redirectAdminPages, message)
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		flashError(w, r, h.renderer, redirectAdminPages, "The page status changed meanwhile; check it and try again")
		return
	}
	if err != nil {
		slog.Error("failed to toggle publish status", "error", err, "page_id", id)
		flashError(w, r, h.renderer, redirectAdminPages, "Error updating page status")
		return
	}

	slog.Info("page "+action, "page_id", id, "slug", page.Slug, action+"_by", middleware.GetUserID(r))
	_ = h.eventService.LogPageEvent(r.Context(), model.EventLevelInfo, "Page "+action, middleware.GetUserIDPtr(r), middleware.GetClientIP(r), middleware.GetRequestURL(r), map[string]any{"page_id": id, "slug": page.Slug})

	// Invalidate page cache after visibility changes.
	h.invalidatePageCache(id)

	h.dispatchPageEvent(r.Context(), eventType, updatedPage, middleware.GetUserEmail(r))

	flashSuccess(w, r, h.renderer, redirectAdminPages, "Page "+action+" successfully")
}

// VersionsPerPage is the number of versions to display per page.
const VersionsPerPage = 20

// PageVersionsData holds data for the page versions template.
type PageVersionsData struct {
	Page       store.Page
	Versions   []store.ListPageVersionsWithUserRow
	TotalCount int64
	Pagination AdminPagination
}

// Versions handles GET /admin/pages/{id}/versions - displays version history.
func (h *PagesHandler) Versions(w http.ResponseWriter, r *http.Request) {
	lang := h.renderer.GetAdminLang(r)

	id, err := ParseIDParam(r)
	if err != nil {
		flashError(w, r, h.renderer, redirectAdminPages, "Invalid page ID")
		return
	}

	page, ok := h.requirePageWithRedirect(w, r, id)
	if !ok {
		return
	}

	pageNum := ParsePageParam(r)

	// Get total count
	totalCount, err := h.queries.CountPageVersions(r.Context(), id)
	if err != nil {
		slog.Error("failed to count page versions", "error", err, "page_id", id)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	// Normalize page to valid range
	pageNum, _ = NormalizePagination(pageNum, int(totalCount), VersionsPerPage)
	offset := int64((pageNum - 1) * VersionsPerPage)

	// Fetch versions for current page
	versions, err := h.queries.ListPageVersionsWithUser(r.Context(), store.ListPageVersionsWithUserParams{
		PageID: id,
		Limit:  VersionsPerPage,
		Offset: offset,
	})
	if err != nil {
		slog.Error("failed to list page versions", "error", err, "page_id", id)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	data := PageVersionsData{
		Page:       page,
		Versions:   versions,
		TotalCount: totalCount,
		Pagination: BuildAdminPagination(pageNum, int(totalCount), VersionsPerPage, fmt.Sprintf(redirectAdminPagesIDVersions, id), r.URL.Query()),
	}

	pc := buildPageContext(r, h.sessionManager, h.renderer, fmt.Sprintf("%s - %s", i18n.T(lang, "versions.title"), page.Title), pagesVersionsBreadcrumbs(lang, page.Title, page.ID))
	viewData := convertPageVersionsViewData(data, h.renderer, lang)
	for i, version := range versions {
		if version.Revision.Valid {
			fact, e := h.queries.GetContentProvenance(r.Context(), store.GetContentProvenanceParams{PageID: page.ID, Revision: version.Revision.Int64})
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				http.Error(w, "Cannot load revision attribution", 500)
				return
			}
			viewData.Versions[i].VerifiedSource = fact.Source
			viewData.Versions[i].RegisteredClient = fact.OauthClientID
			if fact.ApiKeyID.Valid {
				viewData.Versions[i].RegisteredClient = fmt.Sprintf("API key #%d", fact.ApiKeyID.Int64)
			}
		}
	}

	renderTempl(w, r, adminviews.PageVersionsPage(pc, viewData))
}

// RestoreVersion handles POST /admin/pages/{id}/versions/{versionId}/restore - restores a version.
func (h *PagesHandler) RestoreVersion(w http.ResponseWriter, r *http.Request) {
	if demoGuard(w, r, h.renderer, middleware.RestrictionContentReadOnly, redirectAdminPages) {
		return
	}

	id, err := ParseIDParam(r)
	if err != nil {
		flashError(w, r, h.renderer, redirectAdminPages, "Invalid page ID")
		return
	}

	// Get version ID from URL
	versionsURL := fmt.Sprintf(redirectAdminPagesIDVersions, id)
	versionIdStr := chi.URLParam(r, "versionId")
	versionId, err := strconv.ParseInt(versionIdStr, 10, 64)
	if err != nil {
		flashError(w, r, h.renderer, versionsURL, "Invalid version ID")
		return
	}

	page, ok := h.requirePageWithRedirect(w, r, id)
	if !ok {
		return
	}

	// Get version to restore
	version, err := h.queries.GetPageVersionWithUser(r.Context(), versionId)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			flashError(w, r, h.renderer, versionsURL, "Version not found")
		} else {
			slog.Error("failed to get page version", "error", err, "version_id", versionId)
			flashError(w, r, h.renderer, versionsURL, "Error loading version")
		}
		return
	}

	// Verify version belongs to this page
	if version.PageID != id {
		flashError(w, r, h.renderer, versionsURL, "Version does not belong to this page")
		return
	}
	rawVersionBody := version.Body
	if bodyErr := validatePageBodySecurityPolicy(rawVersionBody, h.blockSuspiciousMarkup); bodyErr != "" {
		flashError(w, r, h.renderer, versionsURL, bodyErr)
		return
	}
	normalizedBody, removedMarkup := h.normalizePageBodyForStorage(rawVersionBody)

	base, err := revisionForAction(r)
	if err != nil {
		flashError(w, r, h.renderer, versionsURL, "Page revision required; reopen version history")
		return
	}
	work, err := pagewrite.InTx(r.Context(), h.db, provenance.Principal{UserID: middleware.GetUserID(r), Source: "human", Transport: "admin"}, func(work *pagewrite.Tx) error {
		if editorErr := pagewrite.RequireEditor(r.Context(), work.Q, middleware.GetUserID(r)); editorErr != nil {
			return editorErr
		}
		current, workErr := work.Track(r.Context(), id, base, true)
		if workErr != nil {
			return workErr
		}
		recorded, workErr := work.Q.GetPageVersion(r.Context(), versionId)
		if workErr != nil {
			return workErr
		}
		if workErr = work.Restore(r.Context(), current, recorded, normalizedBody); workErr != nil {
			return workErr
		}
		if current.Status == "published" || current.ScheduledAt.Valid {
			restored, restoredErr := work.Q.GetPageByID(r.Context(), id)
			if restoredErr != nil {
				return restoredErr
			}
			return review.ValidatePublication(r.Context(), work.Q, restored)
		}
		return nil
	})
	if err != nil {
		lang := h.renderer.GetAdminLang(r)
		message := i18n.T(lang, "pages.error_version_not_restored")
		if reason, ok := pageWriteMessage(lang, err); ok {
			message += " " + reason
		} else {
			slog.Error("failed to restore page version", "error", err, "page_id", id, "version_id", versionId)
		}
		flashError(w, r, h.renderer, versionsURL, message)
		return
	}
	for changedID := range work.Pages {
		h.invalidatePageCache(changedID)
	}
	h.dispatchPageEvent(r.Context(), model.EventPageUpdated, work.Pages[id], middleware.GetUserEmail(r))

	slog.Info("page version restored", "page_id", id, "version_id", versionId, "restored_by", middleware.GetUserID(r))
	_ = h.eventService.LogPageEvent(r.Context(), model.EventLevelInfo, "Page version restored", middleware.GetUserIDPtr(r), middleware.GetClientIP(r), middleware.GetRequestURL(r), map[string]any{"page_id": id, "version_id": versionId})
	h.logSuspiciousPageContentEvent(r, page.ID, page.Slug, rawVersionBody, "restored")
	h.pageSaved(w, r, id, fmt.Sprintf(redirectAdminPagesID, id), "Version restored", removedMarkup)
}

// Translate handles POST /admin/pages/{id}/translate/{langCode} - creates a translation.
func (h *PagesHandler) Translate(w http.ResponseWriter, r *http.Request) {
	if demoGuard(w, r, h.renderer, middleware.RestrictionContentReadOnly, redirectAdminPages) {
		return
	}

	id, err := ParseIDParam(r)
	if err != nil {
		flashError(w, r, h.renderer, redirectAdminPages, "Invalid page ID")
		return
	}

	langCode := chi.URLParam(r, "langCode")
	redirectURL := fmt.Sprintf(redirectAdminPagesID, id)
	if langCode == "" {
		flashError(w, r, h.renderer, redirectURL, "Language code is required")
		return
	}

	sourcePage, ok := h.requirePageWithRedirect(w, r, id)
	if !ok {
		return
	}

	// Validate language and check for existing translation
	tc, ok := getTargetLanguageForTranslation(w, r, h.queries, h.renderer, langCode, redirectURL, model.EntityTypePage, id)
	if !ok {
		return
	}

	// Generate a unique slug for the translated page
	translatedSlug, err := generateUniqueSlug(sourcePage.Slug, langCode, func(slug string) (int64, error) {
		return h.queries.SlugExists(r.Context(), slug)
	})
	if err != nil {
		slog.Error("database error checking slug", "error", err)
		flashError(w, r, h.renderer, redirectURL, "Error creating translation")
		return
	}

	// Create the translated page with same title but empty body
	now := time.Now()
	userID := middleware.GetUserID(r)
	base, err := revisionForAction(r)
	if err != nil {
		flashError(w, r, h.renderer, redirectURL, "Page revision required; reopen the editor")
		return
	}
	var translatedPage store.Page
	work, err := pagewrite.InTx(r.Context(), h.db, provenance.Principal{UserID: userID, Source: "human", Transport: "admin"}, func(work *pagewrite.Tx) error {
		if editorErr := pagewrite.RequireEditor(r.Context(), work.Q, userID); editorErr != nil {
			return editorErr
		}
		if _, trackErr := work.Track(r.Context(), id, base, true); trackErr != nil {
			return trackErr
		}
		if slugErr := pagewrite.SlugAvailable(r.Context(), work.Q, translatedSlug, 0); slugErr != nil {
			return slugErr
		}
		var createErr error
		translatedPage, createErr = work.Q.CreatePage(r.Context(), store.CreatePageParams{
			Title:             sourcePage.Title, // Keep same title (user will translate)
			Slug:              translatedSlug,
			Body:              "",              // Empty body for translation
			Summary:           "",              // Empty summary for translation
			Status:            PageStatusDraft, // Always start as draft
			AuthorID:          userID,
			FeaturedImageID:   sourcePage.FeaturedImageID,
			MetaTitle:         "",
			MetaDescription:   "",
			MetaKeywords:      "",
			OgImageID:         sql.NullInt64{},
			NoIndex:           0,
			NoFollow:          0,
			CanonicalUrl:      "",
			ScheduledAt:       sql.NullTime{},
			LanguageCode:      tc.TargetLang.Code,
			HideFeaturedImage: sourcePage.HideFeaturedImage,
			PageType:          sourcePage.PageType,         // Inherit page type from source
			ExcludeFromLists:  sourcePage.ExcludeFromLists, // Inherit exclude flag from source
			PublishedAt:       sql.NullTime{},              // Not published yet
			CreatedAt:         now,
			UpdatedAt:         now,
			VideoUrl:          sourcePage.VideoUrl,   // Inherit video from source
			VideoTitle:        sourcePage.VideoTitle, // Inherit video title from source
		})
		if createErr != nil {
			return createErr
		}
		work.Created(translatedPage)
		return work.LinkTranslation(r.Context(), id, tc.TargetLang.Code, translatedPage.ID)
	})
	if err != nil {
		lang := h.renderer.GetAdminLang(r)
		message := i18n.T(lang, "pages.error_translation_not_created")
		if reason, ok := pageWriteMessage(lang, err); ok {
			message += " " + reason
		} else {
			slog.Error("failed to create page translation", "error", err, "page_id", id, "language", langCode)
		}
		flashError(w, r, h.renderer, redirectURL, message)
		return
	}
	translatedPage = work.Pages[translatedPage.ID]
	for changedID := range work.Pages {
		h.invalidatePageCache(changedID)
	}
	if h.cacheManager != nil {
		h.cacheManager.Translation.InvalidateType(model.EntityTypePage)
	}
	h.dispatchPageEvent(r.Context(), model.EventPageCreated, translatedPage, middleware.GetUserEmail(r))

	slog.Info("page translation created",
		"source_page_id", id,
		"translated_page_id", translatedPage.ID,
		"language", langCode,
		"created_by", userID)
	_ = h.eventService.LogPageEvent(r.Context(), model.EventLevelInfo, "Page translation created", middleware.GetUserIDPtr(r), middleware.GetClientIP(r), middleware.GetRequestURL(r), map[string]any{"source_id": id, "translation_id": translatedPage.ID, "language": langCode})

	flashSuccess(w, r, h.renderer, fmt.Sprintf(redirectAdminPagesID, translatedPage.ID), fmt.Sprintf("Translation created for %s. Please translate the content.", tc.TargetLang.Name))
}

// Helper functions

// requirePageWithRedirect fetches page by ID and handles errors with flash messages and redirect.
func (h *PagesHandler) requirePageWithRedirect(w http.ResponseWriter, r *http.Request, id int64) (store.Page, bool) {
	return requireEntityWithRedirect(w, r, h.renderer, redirectAdminPages, "Page", id,
		func(id int64) (store.Page, error) { return h.queries.GetPageByID(r.Context(), id) })
}

// requirePageWithError fetches page by ID and handles errors with http.Error.
func (h *PagesHandler) requirePageWithError(w http.ResponseWriter, r *http.Request, id int64) (store.Page, bool) {
	return requireEntityWithError(w, "Page", id,
		func(id int64) (store.Page, error) { return h.queries.GetPageByID(r.Context(), id) })
}

// pageFormInput holds parsed page form input values.
type pageFormInput struct {
	snippets             *snippets.Values
	snippetValidationErr error
	Title                string
	Slug                 string
	Body                 string
	Summary              string
	Status               string
	FeaturedImageID      sql.NullInt64
	MetaTitle            string
	MetaDescription      string
	MetaKeywords         string
	OgImageID            sql.NullInt64
	NoIndex              int64
	NoFollow             int64
	CanonicalURL         string
	ScheduledAt          sql.NullTime
	LanguageCode         string
	HideFeaturedImage    int64
	PageType             string
	ExcludeFromLists     int64
	VideoURL             string
	VideoTitle           string
	CreatedAt            time.Time
	PublishedAt          sql.NullTime
	HasPublishedAt       bool
	FormValues           map[string]string
}

// parsePageFormInput parses common page form values from request.
func parsePageFormInput(r *http.Request) pageFormInput {
	title := strings.TrimSpace(r.FormValue("title"))
	slug := strings.TrimSpace(r.FormValue("slug"))
	body := r.FormValue("body")
	summary := strings.TrimSpace(r.FormValue("summary"))
	status := r.FormValue("status")
	featuredImageIDStr := r.FormValue("featured_image_id")

	// SEO fields
	metaTitle := strings.TrimSpace(r.FormValue("meta_title"))
	metaDescription := strings.TrimSpace(r.FormValue("meta_description"))
	metaKeywords := strings.TrimSpace(r.FormValue("meta_keywords"))
	ogImageIDStr := r.FormValue("og_image_id")
	noIndexStr := r.FormValue("no_index")
	noFollowStr := r.FormValue("no_follow")
	canonicalURL := strings.TrimSpace(r.FormValue("canonical_url"))
	scheduledAtStr := strings.TrimSpace(r.FormValue("scheduled_at"))
	createdAtStr := strings.TrimSpace(r.FormValue("created_at"))
	publishedAtStr := strings.TrimSpace(r.FormValue("published_at"))
	languageCode := strings.TrimSpace(r.FormValue("language_code"))
	hideFeaturedImageStr := r.FormValue("hide_featured_image")
	pageType := strings.TrimSpace(r.FormValue("page_type"))
	excludeFromListsStr := r.FormValue("exclude_from_lists")
	videoURL := strings.TrimSpace(r.FormValue("video_url"))
	videoTitle := strings.TrimSpace(r.FormValue("video_title"))

	// Default page_type to "post" if empty
	if pageType == "" {
		pageType = PageTypePost
	}

	// Parse featured image ID
	featuredImageID := util.ParseNullInt64Positive(featuredImageIDStr)

	// Parse OG image ID
	ogImageID := util.ParseNullInt64Positive(ogImageIDStr)

	// Parse boolean SEO fields
	var noIndex int64
	if noIndexStr == "1" || noIndexStr == "on" {
		noIndex = 1
	}
	var noFollow int64
	if noFollowStr == "1" || noFollowStr == "on" {
		noFollow = 1
	}
	var hideFeaturedImage int64
	if hideFeaturedImageStr == "1" || hideFeaturedImageStr == "on" {
		hideFeaturedImage = 1
	}
	var excludeFromLists int64
	if excludeFromListsStr == "1" || excludeFromListsStr == "on" {
		excludeFromLists = 1
	}

	// Parse scheduled_at
	var scheduledAt sql.NullTime
	if scheduledAtStr != "" {
		if t, err := time.Parse("2006-01-02T15:04", scheduledAtStr); err == nil {
			scheduledAt = sql.NullTime{Time: t, Valid: true}
		}
	}

	// Parse created_at (required field, fall back to now)
	createdAt := time.Now()
	if createdAtStr != "" {
		if t, err := time.Parse("2006-01-02T15:04", createdAtStr); err == nil {
			if isPageDateInBounds(t) {
				createdAt = t
			}
			// Out-of-bounds dates silently fall back to now
		}
	}

	// Parse published_at (optional, only present for published pages)
	var parsedPublishedAt sql.NullTime
	hasPublishedAt := false
	if publishedAtStr != "" {
		if t, err := time.Parse("2006-01-02T15:04", publishedAtStr); err == nil {
			if isPageDateInBounds(t) {
				parsedPublishedAt = sql.NullTime{Time: t, Valid: true}
				hasPublishedAt = true
			}
			// Out-of-bounds dates are ignored (treated as not provided)
		}
	}

	formValues := map[string]string{
		"title":               title,
		"slug":                slug,
		"slug_edited":         r.PostFormValue("slug_edited"),
		"body":                body,
		"summary":             summary,
		"status":              status,
		"featured_image_id":   featuredImageIDStr,
		"meta_title":          metaTitle,
		"meta_description":    metaDescription,
		"meta_keywords":       metaKeywords,
		"og_image_id":         ogImageIDStr,
		"no_index":            noIndexStr,
		"no_follow":           noFollowStr,
		"canonical_url":       canonicalURL,
		"scheduled_at":        scheduledAtStr,
		"created_at":          createdAtStr,
		"published_at":        publishedAtStr,
		"language_code":       languageCode,
		"hide_featured_image": hideFeaturedImageStr,
		"page_type":           pageType,
		"exclude_from_lists":  excludeFromListsStr,
		"video_url":           videoURL,
		"video_title":         videoTitle,
	}
	for field := range formValues {
		switch field {
		case "no_index", "no_follow", "hide_featured_image", "exclude_from_lists":
			// A submitted form omits unchecked checkboxes.
		default:
			if !r.PostForm.Has(field) {
				delete(formValues, field)
			}
		}
	}

	return pageFormInput{
		Title:             title,
		Slug:              slug,
		Body:              body,
		Summary:           summary,
		Status:            status,
		FeaturedImageID:   featuredImageID,
		MetaTitle:         metaTitle,
		MetaDescription:   metaDescription,
		MetaKeywords:      metaKeywords,
		OgImageID:         ogImageID,
		NoIndex:           noIndex,
		NoFollow:          noFollow,
		CanonicalURL:      canonicalURL,
		ScheduledAt:       scheduledAt,
		LanguageCode:      languageCode,
		HideFeaturedImage: hideFeaturedImage,
		PageType:          pageType,
		ExcludeFromLists:  excludeFromLists,
		VideoURL:          videoURL,
		VideoTitle:        videoTitle,
		CreatedAt:         createdAt,
		PublishedAt:       parsedPublishedAt,
		HasPublishedAt:    hasPublishedAt,
		FormValues:        formValues,
	}
}

// validatePageTitle validates the page title and returns error message if invalid.
func validatePageTitle(title string) string {
	if title == "" {
		return "Title is required"
	}
	if len(title) < 2 {
		return "Title must be at least 2 characters"
	}
	return ""
}

// validatePageSlugCreate validates a page slug for creation.
// Checks against both existing page slugs and page aliases.
func (h *PagesHandler) validatePageSlugCreate(ctx context.Context, slug string) string {
	if conflict := h.pageRouteConflict(ctx, slug); conflict != "" {
		return conflict
	}
	return ValidateSlugWithChecker(slug, func() (int64, error) {
		return h.queries.SlugOrAliasExists(ctx, store.SlugOrAliasExistsParams{
			Slug:  slug,
			Alias: slug,
		})
	})
}

// validatePageSlugUpdate validates the page slug for update (checks uniqueness excluding current page).
// Checks against both existing page slugs and page aliases.
func (h *PagesHandler) validatePageSlugUpdate(ctx context.Context, slug string, currentSlug string, pageID int64) string {
	if slug != currentSlug {
		if conflict := h.pageRouteConflict(ctx, slug); conflict != "" {
			return conflict
		}
	}
	return ValidateSlugForUpdate(slug, currentSlug, func() (int64, error) {
		return h.queries.SlugOrAliasExistsExcluding(ctx, store.SlugOrAliasExistsExcludingParams{
			Slug:   slug,
			ID:     pageID,
			Alias:  slug,
			PageID: pageID,
		})
	})
}

// errPageRouteTaken reports that an active language claimed this page's first
// path segment, discovered inside the write's own transaction.
var errPageRouteTaken = errors.New("page route is taken by a language prefix")

var errProtectedDemoPage = errors.New("page is read-only in demo mode")

// pageFormWrite carries the editor, displayed revision and form-related work.
type pageFormWrite struct {
	UserID       int64
	BaseRevision *int64
	Related      func(*pagewrite.Tx, store.Page) error
}

// createPageGuarded writes a page only if no active language owns its slug,
// deciding both inside one transaction.
//
// Form validation checks the same thing beforehand, but a check outside the
// write is advisory: an administrator activating the language "eng" while
// another saves a page at "eng" leaves both requests looking at a clear
// namespace, and both writes land. Reading the languages through this
// transaction ties the answer to the write, so SQLite refuses the second
// writer rather than interleaving them.
func (h *PagesHandler) createPageGuarded(ctx context.Context, params store.CreatePageParams, option pageFormWrite) (store.Page, error) {
	return h.writePageGuarded(ctx, params.Slug, "", option, func(work *pagewrite.Tx) (store.Page, error) {
		if err := pagewrite.FeaturedImageSize(ctx, work.Q, params.FeaturedImageID); err != nil {
			return store.Page{}, err
		}
		page, err := work.Q.CreatePage(ctx, params)
		if err != nil {
			return store.Page{}, err
		}
		work.Created(page)
		return page, nil
	})
}

func (h *PagesHandler) updatePageGuarded(ctx context.Context, params store.UpdatePageParams, currentSlug string, option pageFormWrite) (store.Page, error) {
	return h.writePageGuarded(ctx, params.Slug, currentSlug, option, func(work *pagewrite.Tx) (store.Page, error) {
		current, err := work.Track(ctx, params.ID, option.BaseRevision, true)
		if err != nil {
			return store.Page{}, err
		}
		// The scheduler can publish a page after the form was opened.
		if protectedDemoPage(current) {
			return store.Page{}, errProtectedDemoPage
		}
		if params.FeaturedImageID != current.FeaturedImageID {
			if err := pagewrite.FeaturedImageSize(ctx, work.Q, params.FeaturedImageID); err != nil {
				return store.Page{}, err
			}
		}
		return work.Q.UpdatePage(ctx, params)
	})
}

func (h *PagesHandler) writePageGuarded(ctx context.Context, slug, currentSlug string, option pageFormWrite, write func(*pagewrite.Tx) (store.Page, error)) (store.Page, error) {
	if option.UserID <= 0 {
		return store.Page{}, pagewrite.ErrEditorRequired
	}
	var page store.Page
	work, err := pagewrite.InTx(ctx, h.db, provenance.Principal{UserID: option.UserID, Source: "human", Transport: "admin"}, func(work *pagewrite.Tx) error {
		if err := pagewrite.RequireEditor(ctx, work.Q, option.UserID); err != nil {
			return err
		}
		if middleware.IsDemoMode() {
			// The daily reset replaces the database. Charge every successful save,
			// including no-ops, and roll back the charge with any failed write.
			rows, err := work.Q.ChargeDemoPageSave(ctx)
			if err != nil {
				return err
			}
			if rows == 0 {
				return errDemoPageSaveBudget
			}
		}
		if slug != currentSlug {
			if err := pagewrite.SlugAvailable(ctx, work.Q, slug, 0); err != nil {
				conflict, conflictErr := pagewrite.RouteConflict(ctx, work.Q, slug)
				if conflictErr != nil {
					return conflictErr
				}
				if conflict != "" {
					return errPageRouteTaken
				}
				// Edits may keep their own alias. The caller checks that namespace below.
				if currentSlug == "" {
					return err
				}
			}
		}
		var err error
		page, err = write(work)
		if err != nil {
			return err
		}
		if slug != currentSlug {
			if err = pagewrite.SlugAvailable(ctx, work.Q, slug, page.ID); err != nil {
				return err
			}
		}
		if option.Related != nil {
			return option.Related(work, page)
		}
		return nil
	})
	if err != nil {
		return store.Page{}, err
	}
	return work.Pages[page.ID], nil
}

// PageRouteConflict reports the message for a page slug or alias path that an
// application route or an active language would swallow, or an empty string
// when the path is free.
//
// chi matches an exact application route such as /login or /account before
// the page catch-all, so a page or single-segment alias at that URL is never
// served (util.IsReservedPageSlug). The language middleware treats a leading
// segment that matches an active language code as a prefix: the bare code
// serves the language homepage, and a longer path such as "eng/team" is
// routed without it, so the page is never reached. Slug uniqueness is checked
// only against pages and aliases and would let both through silently, so the
// namespaces are compared here. A multi-segment alias is reserved only where a
// route answers it (util.ReservedRoutePath: "blog/tag/news", anything below
// "uploads/"); other paths ("blog/post/55", or "tag/news" while no such tag
// exists) reach the page through the not-found alias lookup.
//
// Exported because every path that writes a page slug owes callers the same
// answer: the admin form, the v2 API, and anything added later. A path that
// skips it stores a URL that resolves to something else.
func PageRouteConflict(ctx context.Context, queries *store.Queries, path string) (string, error) {
	return pagewrite.RouteConflict(ctx, queries, path)
}

func (h *PagesHandler) pageRouteConflict(ctx context.Context, path string) string {
	conflict, err := PageRouteConflict(ctx, h.queries, path)
	if err != nil {
		slog.Error("database error checking page route conflicts", "error", err, "path", path)
		return "Error checking for route conflicts"
	}
	return conflict
}

// validatePageAliases returns the form error for the first submitted alias
// that is malformed, listed twice, already used by another page (as its slug
// or an alias) or answered by an application route or active language instead
// of the page, or "" when every alias can be stored. pageID is the page being
// edited, or 0 for a new one. It runs before any write, so an update never
// clears aliases it cannot save again.
func (h *PagesHandler) validatePageAliases(ctx context.Context, aliases []string, pageID int64) string {
	err := checkPageAliases(ctx, h.queries, aliases, pageID)
	if err == nil {
		return ""
	}
	var refusal *pagewrite.Refusal
	if errors.As(err, &refusal) {
		return refusal.Reason
	}
	slog.ErrorContext(ctx, "failed to validate page aliases", "error", err, "page_id", pageID)
	return "Error checking for alias conflicts"
}

func checkPageAliases(ctx context.Context, queries *store.Queries, aliases []string, pageID int64) error {
	seen := make(map[string]bool, len(aliases))
	for _, alias := range aliases {
		alias = strings.TrimSpace(alias)
		if alias == "" {
			continue
		}
		if !util.IsValidAlias(alias) {
			return &pagewrite.Refusal{Reason: fmt.Sprintf("Alias /%s: use lowercase letters, numbers and hyphens, with / between segments", alias)}
		}
		if seen[alias] {
			return &pagewrite.Refusal{Reason: fmt.Sprintf("Alias /%s is listed twice", alias)}
		}
		seen[alias] = true
		conflict, err := pagewrite.AliasRouteConflict(ctx, queries, alias, pageID)
		if err != nil {
			return fmt.Errorf("check page alias route: %w", err)
		}
		if conflict != "" {
			return &pagewrite.Refusal{Reason: fmt.Sprintf("Alias /%s: %s", alias, conflict)}
		}
		taken, err := queries.SlugOrAliasExistsExcluding(ctx, store.SlugOrAliasExistsExcludingParams{
			Slug: alias, ID: pageID, Alias: alias, PageID: pageID,
		})
		if err != nil {
			return fmt.Errorf("check page alias availability: %w", err)
		}
		if taken != 0 {
			return &pagewrite.Refusal{Reason: fmt.Sprintf("Alias /%s is already used by another page", alias)}
		}
	}
	return nil
}

// pageAliasesFromForm returns the submitted aliases, so a form re-rendered
// after a validation error keeps them.
func pageAliasesFromForm(values []string) []store.PageAlias {
	var aliases []store.PageAlias
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			aliases = append(aliases, store.PageAlias{Alias: value})
		}
	}
	return aliases
}

// loadImageData loads FeaturedImageData for a media ID. Returns nil if the ID is
// not valid or the media record cannot be found.
func (h *PagesHandler) loadImageData(ctx context.Context, id sql.NullInt64) *FeaturedImageData {
	data, err := h.queryImageData(ctx, id)
	if err != nil {
		return nil
	}
	return data
}

func (h *PagesHandler) queryImageData(ctx context.Context, id sql.NullInt64) (*FeaturedImageData, error) {
	if !id.Valid {
		return nil, nil
	}
	media, err := h.queries.GetMediaByID(ctx, id.Int64)
	if err != nil {
		return nil, err
	}
	return &FeaturedImageData{
		ID:        media.ID,
		Filename:  media.Filename,
		Alt:       media.Alt.String,
		Filepath:  model.MediaURL(model.VariantOriginal, media.Uuid, media.Filename),
		Thumbnail: model.MediaURL("thumbnail", media.Uuid, media.Filename),
		Mimetype:  media.MimeType,
	}, nil
}

// validateFeaturedImageSize returns translated format or dimension refusals.
func (h *PagesHandler) validateFeaturedImageSize(ctx context.Context, id sql.NullInt64, lang string) string {
	err := pagewrite.FeaturedImageSize(ctx, h.queries, id)
	var refusal *pagewrite.Refusal
	if errors.As(err, &refusal) && refusal.MessageKey != "" {
		return i18n.T(lang, refusal.MessageKey, refusal.MessageArgs...)
	}
	var dimensions *pagewrite.FeaturedImageSizeError
	if !errors.As(err, &dimensions) {
		return ""
	} // Missing assignments fail in the transaction.
	return i18n.T(lang, "pages.error.featured_image_too_small", model.MinFeaturedImageWidth, model.MinFeaturedImageHeight, dimensions.Width, dimensions.Height)
}

func (h *PagesHandler) logSuspiciousPageContentEvent(r *http.Request, pageID int64, slug, body, action string) {
	if h == nil || h.eventService == nil || r == nil {
		return
	}

	tokens := detectSuspiciousPageHTMLTokens(body)
	if len(tokens) == 0 {
		return
	}

	_ = h.eventService.LogSecurityEvent(
		r.Context(),
		model.EventLevelWarning,
		"Suspicious page HTML content detected",
		middleware.GetUserIDPtr(r),
		middleware.GetClientIP(r),
		middleware.GetRequestURL(r),
		map[string]any{
			"page_id": pageID,
			"slug":    slug,
			"action":  action,
			"tokens":  tokens,
		},
	)
}

func detectSuspiciousPageHTMLTokens(body string) []string {
	if strings.TrimSpace(body) == "" {
		return nil
	}

	return security.DetectSuspiciousHTMLTokens(body)
}

func validatePageBodySecurityPolicy(body string, blockSuspicious bool) string {
	if !blockSuspicious {
		return ""
	}
	tokens := detectSuspiciousPageHTMLTokens(body)
	if len(tokens) == 0 {
		return ""
	}
	return "Body contains suspicious HTML markup that is blocked by policy"
}

// normalizePageBodyForStorage returns the body to store. With
// OCMS_SANITIZE_PAGE_HTML on it is the sanitized body, together with what the
// page HTML policy removed (security.RemovedMarkup) for the save message.
func (h *PagesHandler) normalizePageBodyForStorage(raw string) (body string, removed []string) {
	if h == nil {
		return raw, nil
	}
	return security.NormalizePageHTMLForStorage(raw, h.sanitizePageHTML)
}

// removedMarkupShown caps how many removed items a save warning lists, and
// removedMarkupItemLen how many characters of each: an item quotes a tag or
// attribute name from the submitted HTML, which can be arbitrarily long.
const (
	removedMarkupShown   = 5
	removedMarkupItemLen = 60
)

// pageSaved reports a successful page save ("Page updated" and so on). When
// sanitizing removed markup it does not say "successfully": it records the
// loss (log and event log), then opens the page's editor with a warning that
// names what was removed. The editor shows only allowed formatting, but a
// pasted embed or a value outside the allowed range would otherwise vanish
// without a word.
func (h *PagesHandler) pageSaved(w http.ResponseWriter, r *http.Request, pageID int64, successURL, action string, removed []string) {
	if middleware.IsDemoMode() {
		successURL = fmt.Sprintf(redirectAdminPagesID, pageID)
	}
	if len(removed) == 0 {
		flashSuccess(w, r, h.renderer, successURL, action+" successfully")
		return
	}
	// slog.Info, as for other page actions: the warning-level Event Log entry
	// below is the record (a slog warning would be copied there again).
	shown := capRemovedMarkup(removed)
	slog.Info("page HTML policy removed markup on save", "page_id", pageID, "removed", shown, "removed_count", len(removed), "user_id", middleware.GetUserID(r))
	_ = h.eventService.LogPageEvent(r.Context(), model.EventLevelWarning, "Page HTML policy removed markup on save", middleware.GetUserIDPtr(r), middleware.GetClientIP(r), middleware.GetRequestURL(r), map[string]any{"page_id": pageID, "removed": shown, "removed_count": len(removed)})
	flashAndRedirect(w, r, h.renderer, fmt.Sprintf(redirectAdminPagesID, pageID), removedMarkupWarning(action, removed), "warning")
}

// capRemovedMarkup returns at most removedMarkupShown removed items, each cut
// to removedMarkupItemLen characters, for the warning, the log and the event
// log alike: an item quotes names from the submitted HTML.
func capRemovedMarkup(removed []string) []string {
	shown := make([]string, 0, min(len(removed), removedMarkupShown))
	for _, item := range removed[:min(len(removed), removedMarkupShown)] {
		if runes := []rune(item); len(runes) > removedMarkupItemLen {
			item = string(runes[:removedMarkupItemLen]) + "…"
		}
		shown = append(shown, item)
	}
	return shown
}

// removedMarkupWarning words the save warning from the capped removed items.
func removedMarkupWarning(action string, removed []string) string {
	shown := capRemovedMarkup(removed)
	more := ""
	if len(removed) > removedMarkupShown {
		more = fmt.Sprintf(" and %d more", len(removed)-removedMarkupShown)
	}
	return fmt.Sprintf("%s, but markup the site does not allow was removed: %s%s. Check the page.", action, strings.Join(shown, ", "), more)
}
