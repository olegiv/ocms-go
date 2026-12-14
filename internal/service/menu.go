// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

// Package service provides business logic and service layer functionality.
package service

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sort"

	"github.com/olegiv/ocms-go/internal/cache"
	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/internal/util"
)

// MenuItem represents a menu item for frontend rendering.
type MenuItem struct {
	ID       int64
	Title    string
	URL      string
	Target   string
	PageID   *int64
	PageSlug string
	CSSClass string
	IsActive bool
	Position int
	Children []MenuItem
}

// MenuService provides menu loading with tree building.
// It uses cache.MenuCache for data storage and statistics tracking.
type MenuService struct {
	db        *sql.DB
	queries   *store.Queries
	menuCache *cache.MenuCache
}

// NewMenuService creates a new MenuService.
// If menuCache is nil, a standalone service without caching is created.
func NewMenuService(db *sql.DB, menuCache *cache.MenuCache) *MenuService {
	return &MenuService{
		db:        db,
		queries:   store.New(db),
		menuCache: menuCache,
	}
}

// GetMenu fetches a menu by slug.
// Uses MenuCache for data storage if available, otherwise fetches directly from database.
func (s *MenuService) GetMenu(slug string) []MenuItem {
	ctx := context.Background()

	// Try to get from cache first
	if s.menuCache != nil {
		cached, err := s.menuCache.Get(ctx, slug)
		if err == nil && cached != nil {
			// Re-read page-backed menus so a published link disappears as soon
			// as its target is unpublished, even with a warm menu cache.
			if slices.ContainsFunc(cached.Items, func(item store.ListMenuItemsWithPublishedPageRow) bool {
				return item.PageID.Valid
			}) {
				return s.loadMenuItems(ctx, cached.Menu.ID)
			}
			return s.buildMenuTree(cached.Items)
		}
	}

	// Cache miss or no cache - fetch directly from database
	menu, err := s.queries.GetMenuBySlug(ctx, slug)
	if err != nil {
		return nil
	}

	return s.loadMenuItems(ctx, menu.ID)
}

// GetMenuForLanguage fetches a menu by slug for a specific language.
// It first tries to find a menu with the given slug and language,
// then falls back to the default language menu if not found.
// Note: Language-specific menus are fetched directly from database since
// MenuCache only caches by slug (not by slug+language).
func (s *MenuService) GetMenuForLanguage(slug string, langCode string) []MenuItem {
	ctx := context.Background()
	// Public routing has no canonical language namespace unless there is
	// exactly one configured default. GetDefaultLanguage enforces that
	// cardinality, so fail closed before returning menu links in an ambiguous
	// state even when a requested-language menu happens to exist.
	defaultLang, err := s.queries.GetDefaultLanguage(ctx)
	if err != nil {
		return nil
	}

	// A menu namespace is usable only when its language owns a public route.
	// Inactive/malformed/reserved legacy rows must not leak their raw URL items
	// through fallback even if the database still marks one as default.
	requestedLanguage, err := s.queries.GetLanguageByCode(ctx, langCode)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		// Unknown language: fall back only to the configured default.
		if !routableMenuLanguage(defaultLang) {
			return nil
		}
		langCode = defaultLang.Code
	} else if !routableMenuLanguage(requestedLanguage) {
		return nil
	}

	// Try to get menu for specific language first
	menu, err := s.queries.GetMenuBySlugAndLanguage(ctx, store.GetMenuBySlugAndLanguageParams{
		Slug:         slug,
		LanguageCode: langCode,
	})
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		// Menu not found for this language, try default language
		if !routableMenuLanguage(defaultLang) {
			return nil
		}

		if defaultLang.Code != langCode {
			// Try with default language
			menu, err = s.queries.GetMenuBySlugAndLanguage(ctx, store.GetMenuBySlugAndLanguageParams{
				Slug:         slug,
				LanguageCode: defaultLang.Code,
			})
			if err != nil {
				return nil
			}
		} else {
			return nil
		}
	}

	return s.loadMenuItems(ctx, menu.ID)
}

func (s *MenuService) loadMenuItems(ctx context.Context, menuID int64) []MenuItem {
	items, err := s.queries.ListMenuItemsWithPublishedPage(ctx, menuID)
	if err != nil {
		return nil
	}
	return s.buildMenuTree(items)
}

func routableMenuLanguage(language store.Language) bool {
	return language.IsActive && util.IsValidLangCode(language.Code) &&
		!util.IsReservedLanguageCode(language.Code)
}

// GetMenuForLanguageCode fetches a menu by slug for a specific language code.
// This is the preferred method when you have the language code (e.g., from a page).
func (s *MenuService) GetMenuForLanguageCode(slug string, langCode string) []MenuItem {
	// Delegate to GetMenuForLanguage which already handles language code
	return s.GetMenuForLanguage(slug, langCode)
}

// InvalidateCache clears the menu cache.
// When a slug is provided, it invalidates that specific menu.
// When empty, it invalidates all menus.
func (s *MenuService) InvalidateCache(slug string) {
	if s.menuCache == nil {
		return
	}
	if slug == "" {
		s.menuCache.Invalidate()
	} else {
		s.menuCache.InvalidateBySlug(slug)
	}
}

// buildMenuTree converts flat list to nested tree structure.
func (s *MenuService) buildMenuTree(items []store.ListMenuItemsWithPublishedPageRow) []MenuItem {
	// Create a map of ID to MenuItem for quick lookup
	itemMap := make(map[int64]*MenuItem)
	parentMap := make(map[int64]int64) // child ID -> parent ID
	var rootIDs []int64

	// First pass: create all menu items and record parent relationships
	for _, item := range items {
		if !item.IsActive {
			continue
		}

		mi := MenuItem{
			ID:       item.ID,
			Title:    item.Title,
			Target:   "_self",
			IsActive: item.IsActive,
			Position: int(item.Position),
			Children: []MenuItem{},
		}

		// Page-backed items must use the linked page's canonical language, not
		// the requested menu language. This matters when a language-specific
		// menu falls back to the default menu.
		if item.PageID.Valid {
			pageURL, ok := canonicalMenuPageURL(item)
			if !ok {
				// Never fall back to a raw URL for an unpublished, broken, or
				// unroutable page reference.
				continue
			}
			mi.PageID = &item.PageID.Int64
			mi.PageSlug = item.PageSlug.String
			mi.URL = pageURL
		} else if item.Url.Valid && item.Url.String != "" {
			// External URL. Templates mark menu links trusted, so never render
			// one the menu policy rejects, such as a javascript: URL written by
			// an older import.
			if !model.IsRenderableMenuURL(item.Url.String) {
				continue
			}
			mi.URL = item.Url.String
		}

		if item.Target.Valid && item.Target.String != "" {
			mi.Target = item.Target.String
		}

		if item.CssClass.Valid {
			mi.CSSClass = item.CssClass.String
		}

		itemMap[item.ID] = &mi

		if item.ParentID.Valid {
			parentMap[item.ID] = item.ParentID.Int64
		} else {
			rootIDs = append(rootIDs, item.ID)
		}
	}

	// Second pass: build tree using pointers (children reference the map items)
	for childID, parentID := range parentMap {
		child := itemMap[childID]
		parent := itemMap[parentID]
		if child != nil && parent != nil {
			parent.Children = append(parent.Children, *child)
		}
	}

	// Sort children by position for deterministic ordering
	for _, item := range itemMap {
		sort.Slice(item.Children, func(i, j int) bool {
			return item.Children[i].Position < item.Children[j].Position
		})
	}

	// Third pass: recursively copy children to ensure deep nesting works
	// This is needed because when we appended children above, grandchildren weren't populated yet
	var copyWithChildren func(id int64) MenuItem
	copyWithChildren = func(id int64) MenuItem {
		item := itemMap[id]
		if item == nil {
			return MenuItem{}
		}
		result := *item
		result.Children = make([]MenuItem, 0, len(item.Children))
		for _, child := range item.Children {
			result.Children = append(result.Children, copyWithChildren(child.ID))
		}
		return result
	}

	// Build roots with fully populated children
	roots := make([]MenuItem, 0, len(rootIDs))
	for _, id := range rootIDs {
		roots = append(roots, copyWithChildren(id))
	}

	// Sort roots by position for deterministic ordering
	sort.Slice(roots, func(i, j int) bool {
		return roots[i].Position < roots[j].Position
	})

	return roots
}

// canonicalMenuPageURL returns the public canonical path for a page-backed
// menu item. Active default-language pages are unprefixed. Active routable
// non-default languages own their validated prefix. Invalid and reserved
// legacy languages fail closed, including a misconfigured default.
func canonicalMenuPageURL(item store.ListMenuItemsWithPublishedPageRow) (string, bool) {
	if !item.PageSlug.Valid || !util.IsValidSlug(item.PageSlug.String) ||
		!item.PageLanguageCode.Valid ||
		!item.PageLanguageIsActive.Valid || !item.PageLanguageIsActive.Bool ||
		!item.PageLanguageIsDefault.Valid {
		return "", false
	}

	languageCode := item.PageLanguageCode.String
	if !util.IsValidLangCode(languageCode) || util.IsReservedLanguageCode(languageCode) {
		return "", false
	}
	if item.PageLanguageIsDefault.Bool {
		return "/" + item.PageSlug.String, true
	}

	return "/" + languageCode + "/" + item.PageSlug.String, true
}
