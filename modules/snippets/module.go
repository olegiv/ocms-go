// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

// Package snippets manages administrator-authored head and footer HTML.
package snippets

import (
	"database/sql"
	"embed"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/olegiv/ocms-go/internal/module"
	"github.com/olegiv/ocms-go/internal/service"
)

// Name is the identifier used by the module registry.
const Name = "snippets"

//go:embed locales
var locales embed.FS

// Module provides the site settings page. Page settings share the editor transaction.
type Module struct {
	module.BaseModule
	denials DenialLog
}

// New constructs the opt-in module.
func New() *Module {
	return &Module{BaseModule: module.NewBaseModule(Name, "1.0.0", "Add trusted HTML, scripts and styles to public pages.")}
}

// ActiveByDefault keeps upgrades and new installations inert.
func (*Module) ActiveByDefault() bool { return false }

// ActivationNeedsPassword protects the ability to run same-origin code.
func (*Module) ActivationNeedsPassword() bool { return true }

// AdminURL returns the site settings route.
func (*Module) AdminURL() string { return "/admin/snippets" }

// SidebarLabel returns the sidebar fallback.
func (*Module) SidebarLabel() string { return "snippets.title" }

// TranslationsFS provides the English and Russian catalogs.
func (*Module) TranslationsFS() embed.FS { return locales }

// LogAdminDenial records access refused by the registry's admin or active-module gate.
func (m *Module) LogAdminDenial(r *http.Request, events *service.EventService, denial module.AdminDenial) {
	reason := adminRequired
	if denial == module.AdminDenialModuleInactive {
		reason = SaveForbidden
	}
	m.denials.Log(r, events, 0, reason)
}

// RegisterAdminRoutes uses the registry's admin and active-module gates.
func (m *Module) RegisterAdminRoutes(r chi.Router) {
	r.Get("/snippets", m.settings)
	r.Post("/snippets", m.settings)
}

// Migrations keeps executable settings outside page snapshots and content transfers.
func (*Module) Migrations() []module.Migration {
	return []module.Migration{{
		Version: 1, Description: "Create site and per-page snippet settings",
		Up: func(db *sql.DB) error {
			_, err := db.Exec(`
				CREATE TABLE IF NOT EXISTS site_snippets (
					id INTEGER PRIMARY KEY CHECK (id = 1),
					head TEXT NOT NULL,
					footer TEXT NOT NULL,
					version INTEGER NOT NULL
				);
				CREATE TABLE IF NOT EXISTS page_snippets (
					page_id INTEGER PRIMARY KEY REFERENCES pages(id) ON DELETE CASCADE,
					head TEXT NOT NULL,
					footer TEXT NOT NULL,
					version INTEGER NOT NULL
				);`)
			return err
		},
		Down: func(db *sql.DB) error {
			_, err := db.Exec("DROP TABLE IF EXISTS page_snippets; DROP TABLE IF EXISTS site_snippets;")
			return err
		},
	}}
}
