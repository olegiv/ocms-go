// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package module

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/olegiv/ocms-go/internal/i18n"
	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/render"
	"github.com/olegiv/ocms-go/internal/store"
)

// errModuleNotFound is the format string for module not found errors.
const errModuleNotFoundFmt = "module %q not found in registry"

// Registry manages module registration and lifecycle.
type Registry struct {
	modules       map[string]Module
	order         []string // initialization order
	activeStatus  map[string]bool
	sidebarStatus map[string]bool // show in sidebar status
	initStatus    map[string]bool // tracks which modules have been initialized
	ctx           *Context
	logger        *slog.Logger
	mu            sync.RWMutex
	// activationMu serializes SetActive. A late Init runs outside mu, so two
	// concurrent activations of a never-initialized module (a double-click,
	// two admins) would otherwise both run Init. Opt-in modules
	// (ActivationDefaulter) always take that late-Init path.
	activationMu sync.Mutex
	// publicRoutes records route shapes as modules register them on the real
	// application router. RegisterRoutes is not replayed: implementations may
	// allocate middleware or have other side effects. All registered modules,
	// including inactive ones, pass through RouteAll, so later activation cannot
	// expose a route shadowed by an imported database redirect.
	publicRoutes        map[string]map[string]struct{}
	publicRouteSegments map[string]struct{}
	// cspProblems remembers the CSPSources panics and rejected sources
	// already logged, so each is logged once instead of on every response.
	cspProblems sync.Map
}

// NewRegistry creates a new module registry.
func NewRegistry(logger *slog.Logger) *Registry {
	return &Registry{
		modules:       make(map[string]Module),
		order:         make([]string, 0),
		activeStatus:  make(map[string]bool),
		sidebarStatus: make(map[string]bool),
		initStatus:    make(map[string]bool),
		publicRoutes:  make(map[string]map[string]struct{}),
		logger:        logger,
	}
}

// Register adds a module to the registry.
// Modules are registered in the order they are added.
func (r *Registry) Register(m Module) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	name := m.Name()
	if _, exists := r.modules[name]; exists {
		return fmt.Errorf("module %q already registered", name)
	}

	r.modules[name] = m
	r.order = append(r.order, name)
	r.logger.Info("module registered", "name", name, "version", m.Version())

	return nil
}

// Get returns a module by name.
func (r *Registry) Get(name string) (Module, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	m, ok := r.modules[name]
	return m, ok
}

// List returns all registered modules in registration order.
func (r *Registry) List() []Module {
	r.mu.RLock()
	defer r.mu.RUnlock()

	modules := make([]Module, 0, len(r.order))
	for _, name := range r.order {
		if m, ok := r.modules[name]; ok {
			modules = append(modules, m)
		}
	}
	return modules
}

// InitAll initializes all registered modules.
// Modules are initialized in registration order.
// Dependencies are checked before initialization.
func (r *Registry) InitAll(ctx *Context) error {
	r.mu.Lock()
	r.ctx = ctx
	// Expose the registry through a narrow capability rather than making
	// modules depend on its concrete type. Imports happen only after startup,
	// when all public route declarations are available.
	ctx.PublicRouteChecker = r
	r.mu.Unlock()

	// First, verify all dependencies are met
	if err := r.checkDependencies(); err != nil {
		return err
	}

	// Then, run migrations for all modules
	if err := r.runAllMigrations(ctx.DB); err != nil {
		return err
	}

	// Load active status for all modules from database
	if err := r.loadActiveStatus(ctx.DB); err != nil {
		return fmt.Errorf("loading module active status: %w", err)
	}

	// Finally, initialize active modules in order
	for _, name := range r.order {
		m, ok := r.modules[name]
		if !ok || m == nil {
			return fmt.Errorf(errModuleNotFoundFmt, name)
		}

		// Skip initialization of inactive modules
		if !r.activeStatus[name] {
			r.logger.Info("skipping inactive module", "name", name)
			continue
		}

		r.logger.Info("initializing module", "name", name)

		if err := m.Init(ctx); err != nil {
			return fmt.Errorf("initializing module %q: %w", name, err)
		}

		// Load module translations
		if err := r.loadModuleTranslations(m); err != nil {
			r.logger.Warn("failed to load module translations", "module", name, "error", err)
		}

		r.mu.Lock()
		r.initStatus[name] = true
		r.mu.Unlock()

		r.logger.Info("module initialized", "name", name)
	}

	return nil
}

// OwnsPublicPath reports whether any registered module owns path for at least
// one HTTP method. Redirect middleware runs before method routing, so a GET
// redirect must not steal a POST-only endpoint such as /analytics/read.
func (r *Registry) OwnsPublicPath(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, method := range []string{
		http.MethodConnect,
		http.MethodDelete,
		http.MethodGet,
		http.MethodHead,
		http.MethodOptions,
		http.MethodPatch,
		http.MethodPost,
		http.MethodPut,
		http.MethodTrace,
	} {
		if patterns := r.publicRoutes[method]; routePatternsOwnPath(patterns, method, path) {
			return true
		}
	}
	return false
}

// HasPublicRouteSegment reports whether a module registered a public route
// with this literal first segment, even when the module is currently inactive.
func (r *Registry) HasPublicRouteSegment(segment string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.publicRouteSegments[segment]
	return ok
}

func routePatternsOwnPath(patterns map[string]struct{}, method, path string) bool {
	for pattern := range patterns {
		matcher := chi.NewRouter()
		matcher.Method(method, pattern, http.NotFoundHandler())
		if matcher.Match(chi.NewRouteContext(), method, path) {
			return true
		}
	}
	return false
}

func routePatternSnapshot(routes chi.Routes) map[string]map[string]struct{} {
	snapshot := make(map[string]map[string]struct{})
	_ = chi.Walk(routes, func(method, pattern string, _ http.Handler,
		_ ...func(http.Handler) http.Handler) error {
		if snapshot[method] == nil {
			snapshot[method] = make(map[string]struct{})
		}
		snapshot[method][pattern] = struct{}{}
		return nil
	})
	return snapshot
}

// checkDependencies verifies that all module dependencies are registered.
func (r *Registry) checkDependencies() error {
	for _, name := range r.order {
		m, ok := r.modules[name]
		if !ok || m == nil {
			return fmt.Errorf(errModuleNotFoundFmt, name)
		}
		for _, dep := range m.Dependencies() {
			if _, ok := r.modules[dep]; !ok {
				return fmt.Errorf("module %q depends on %q which is not registered", name, dep)
			}
		}
	}
	return nil
}

// runAllMigrations runs migrations for all modules.
func (r *Registry) runAllMigrations(db *sql.DB) error {
	// First, ensure the module_migrations table exists
	if err := r.ensureMigrationsTable(db); err != nil {
		return fmt.Errorf("ensuring migrations table: %w", err)
	}

	// Run migrations for each module
	for _, name := range r.order {
		m, ok := r.modules[name]
		if !ok || m == nil {
			return fmt.Errorf(errModuleNotFoundFmt, name)
		}
		migrations := m.Migrations()
		if len(migrations) == 0 {
			continue
		}

		r.logger.Info("running module migrations", "module", name, "count", len(migrations))

		for _, mig := range migrations {
			applied, err := r.isMigrationApplied(db, name, mig.Version)
			if err != nil {
				return fmt.Errorf("checking migration status for %s v%d: %w", name, mig.Version, err)
			}

			if applied {
				continue
			}

			r.logger.Info("applying migration", "module", name, "version", mig.Version, "description", mig.Description)

			if err := mig.Up(db); err != nil {
				return fmt.Errorf("running migration %s v%d: %w", name, mig.Version, err)
			}

			if err := r.recordMigration(db, name, mig.Version); err != nil {
				return fmt.Errorf("recording migration %s v%d: %w", name, mig.Version, err)
			}
		}
	}

	return nil
}

// ensureMigrationsTable creates the module_migrations table if it doesn't exist.
// SEC-005: DDL statements must remain as direct SQL — SQLC cannot generate DDL.
// These are safety nets for startup before goose migrations run.
func (r *Registry) ensureMigrationsTable(db *sql.DB) error {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS module_migrations (
			module TEXT NOT NULL,
			version INTEGER NOT NULL,
			applied_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (module, version)
		)
	`)
	if err != nil {
		return err
	}

	// Also ensure modules table exists for active status tracking
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS modules (
			name TEXT PRIMARY KEY,
			is_active BOOLEAN NOT NULL DEFAULT 1,
			show_in_sidebar BOOLEAN NOT NULL DEFAULT 0,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)
	`)
	return err
}

// isMigrationApplied checks if a migration has already been applied.
func (r *Registry) isMigrationApplied(db *sql.DB, module string, version int64) (bool, error) {
	count, err := store.New(db).IsModuleMigrationApplied(context.Background(), store.IsModuleMigrationAppliedParams{
		Module:  module,
		Version: version,
	})
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// recordMigration records that a migration has been applied.
func (r *Registry) recordMigration(db *sql.DB, module string, version int64) error {
	return store.New(db).RecordModuleMigration(context.Background(), store.RecordModuleMigrationParams{
		Module:    module,
		Version:   version,
		AppliedAt: time.Now(),
	})
}

// loadActiveStatus loads the active and sidebar status for all registered modules from the database.
// Modules not in the database are considered active by default (sidebar=false) and will be inserted;
// opt-in, password-gated and environment-restricted modules are inserted inactive.
func (r *Registry) loadActiveStatus(db *sql.DB) error {
	queries := store.New(db)
	ctx := context.Background()

	for _, name := range r.order {
		mod, err := queries.GetModule(ctx, name)
		if errors.Is(err, sql.ErrNoRows) {
			// Module not in database — check if it is opt-in or restricts
			// environments.
			defaultActive := true
			if defaulter, ok := r.modules[name].(ActivationDefaulter); ok && !defaulter.ActiveByDefault() {
				defaultActive = false
				r.logger.Info("opt-in module registered inactive", "module", name)
			}
			// Switching a password-gated module on must go through
			// ActivateConfirmed, so it never starts active either.
			if activationNeedsPassword(r.modules[name]) {
				defaultActive = false
			}
			if checker, ok := r.modules[name].(EnvironmentChecker); ok && r.ctx != nil {
				allowed := false
				for _, env := range checker.AllowedEnvs() {
					if env == r.ctx.Config.Env {
						allowed = true
						break
					}
				}
				if !allowed {
					defaultActive = false
					r.logger.Info("module not allowed in current environment",
						"module", name, "env", r.ctx.Config.Env)
				}
			}

			_, err = queries.UpsertModule(ctx, store.UpsertModuleParams{
				Name:          name,
				IsActive:      defaultActive,
				ShowInSidebar: false,
			})
			if err != nil {
				return fmt.Errorf("inserting module %s: %w", name, err)
			}
			r.activeStatus[name] = defaultActive
			r.sidebarStatus[name] = false
			r.logger.Debug("module registered in database", "module", name, "active", defaultActive, "sidebar", false)
			continue
		}
		if err != nil {
			return fmt.Errorf("loading active status for module %s: %w", name, err)
		}
		r.activeStatus[name] = mod.IsActive
		r.sidebarStatus[name] = mod.ShowInSidebar
		r.logger.Debug("loaded module status", "module", name, "active", mod.IsActive, "sidebar", mod.ShowInSidebar)
	}
	return nil
}

// getStatus returns a boolean status from the given map with the specified default.
func (r *Registry) getStatus(statusMap map[string]bool, name string, defaultValue bool) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	value, exists := statusMap[name]
	if !exists {
		return defaultValue
	}
	return value
}

// IsActive returns whether a module is active.
func (r *Registry) IsActive(name string) bool {
	return r.getStatus(r.activeStatus, name, true)
}

// ActiveCSPSources returns the Content-Security-Policy sources of the active
// modules that implement CSPSourcer, keyed by directive, each source once and
// in registration order. The security headers middleware calls it for every
// response, so toggling a module changes the policy without a restart.
//
// Modules are called outside the registry lock, so a CSPSources that reaches
// back into the registry cannot deadlock against SetActive, and a module that
// panics is logged and left out instead of failing every response.
func (r *Registry) ActiveCSPSources() map[string][]string {
	type namedSourcer struct {
		name    string
		sourcer CSPSourcer
	}
	var active []namedSourcer
	r.mu.RLock()
	for _, name := range r.order {
		sourcer, ok := r.modules[name].(CSPSourcer)
		if !ok {
			continue
		}
		// A module without a stored status counts as active, as in IsActive.
		if isActive, exists := r.activeStatus[name]; exists && !isActive {
			continue
		}
		active = append(active, namedSourcer{name, sourcer})
	}
	r.mu.RUnlock()

	sources := map[string][]string{}
	for _, entry := range active {
		for directive, values := range r.moduleCSPSources(entry.name, entry.sourcer) {
			for _, value := range values {
				if !slices.Contains(sources[directive], value) {
					sources[directive] = append(sources[directive], value)
				}
			}
		}
	}
	return sources
}

// moduleCSPSources calls one module's CSPSources and returns its host
// sources. A panic leaves the module out, so the policy falls back to the base
// for that module only, and a value that is not a host source
// (middleware.IsCSPHostSource) is dropped here, where the module is known.
// Each problem is logged once.
func (r *Registry) moduleCSPSources(name string, sourcer CSPSourcer) (sources map[string][]string) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if _, seen := r.cspProblems.LoadOrStore(name, true); !seen {
				r.logger.Error("module CSPSources panicked; its hosts are left out of the CSP",
					"module", name, "panic", recovered, "stack", string(debug.Stack()))
			}
			sources = nil
		}
	}()
	sources = map[string][]string{}
	for directive, values := range sourcer.CSPSources() {
		for _, value := range values {
			if middleware.IsCSPHostSource(value) {
				sources[directive] = append(sources[directive], value)
				continue
			}
			if _, seen := r.cspProblems.LoadOrStore(name+" "+directive+" "+value, true); !seen {
				r.logger.Warn("ignoring module CSP source that is not a host source",
					"module", name, "directive", directive, "source", value)
			}
		}
	}
	return sources
}

// SetActive sets a module's active status and persists it to the database.
// When activating a module that was never initialized (e.g., it was inactive
// at server startup), Init() and translation loading are performed first.
// Activating a module whose activation needs a password fails with
// ErrActivationNeedsPassword; use ActivateConfirmed.
func (r *Registry) SetActive(name string, active bool) error {
	return r.setActive(name, active, false)
}

// ActivateConfirmed activates name, including a module whose activation
// needs a password. Call it only once the acting administrator's current
// password has been checked (TestActivateConfirmedOnlyAfterPassword).
func (r *Registry) ActivateConfirmed(name string) error {
	return r.setActive(name, true, true)
}

// ActivationNeedsPassword reports whether activating name needs the acting
// administrator's current password.
func (r *Registry) ActivationNeedsPassword(name string) bool {
	r.mu.RLock()
	m, ok := r.modules[name]
	r.mu.RUnlock()
	return ok && activationNeedsPassword(m)
}

func activationNeedsPassword(m Module) bool {
	gated, ok := m.(PasswordGatedActivation)
	return ok && gated.ActivationNeedsPassword()
}

func (r *Registry) setActive(name string, active, passwordConfirmed bool) error {
	r.activationMu.Lock()
	defer r.activationMu.Unlock()

	r.mu.Lock()

	m, exists := r.modules[name]
	if !exists {
		r.mu.Unlock()
		return fmt.Errorf("module %q not registered", name)
	}

	if r.ctx == nil || r.ctx.DB == nil {
		r.mu.Unlock()
		return fmt.Errorf("registry not initialized")
	}

	needsInit := active && !r.initStatus[name]
	ctx := r.ctx
	r.mu.Unlock()

	if active && !passwordConfirmed && activationNeedsPassword(m) {
		return fmt.Errorf("activating module %q: %w", name, ErrActivationNeedsPassword)
	}

	// A module may veto its own activation. Startup posture audits cannot cover
	// this path: they ran before the operator flipped the switch.
	if active {
		if guard, ok := m.(ActivationGuard); ok {
			if err := guard.CheckActivation(ctx); err != nil {
				return fmt.Errorf("refusing to activate module %q: %w", name, err)
			}
		}
	}

	// Initialize the module if needed (outside lock, matching InitAll pattern)
	if needsInit {
		r.logger.Info("initializing module on activation", "name", name)

		if err := m.Init(ctx); err != nil {
			return fmt.Errorf("initializing module %q on activation: %w", name, err)
		}
		// Record the Init now, not after the status update below: if that
		// update fails, a retry must not initialize the module a second time.
		r.mu.Lock()
		r.initStatus[name] = true
		r.mu.Unlock()

		if err := r.loadModuleTranslations(m); err != nil {
			r.logger.Warn("failed to load module translations", "module", name, "error", err)
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	_, err := r.ctx.DB.Exec(
		"UPDATE modules SET is_active = ?, updated_at = CURRENT_TIMESTAMP WHERE name = ?",
		active, name,
	)
	if err != nil {
		return fmt.Errorf("updating module active status: %w", err)
	}

	r.activeStatus[name] = active
	r.logger.Info("module status changed", "module", name, "active", active)
	return nil
}

// ShowInSidebar returns whether a module should be shown in the admin sidebar.
func (r *Registry) ShowInSidebar(name string) bool {
	return r.getStatus(r.sidebarStatus, name, false)
}

// SetShowInSidebar sets whether a module should appear in the admin sidebar.
func (r *Registry) SetShowInSidebar(name string, show bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.modules[name]; !exists {
		return fmt.Errorf("module %q not registered", name)
	}

	if r.ctx == nil || r.ctx.DB == nil {
		return fmt.Errorf("registry not initialized")
	}

	_, err := r.ctx.DB.Exec(
		"UPDATE modules SET show_in_sidebar = ?, updated_at = CURRENT_TIMESTAMP WHERE name = ?",
		show, name,
	)
	if err != nil {
		return fmt.Errorf("updating module sidebar status: %w", err)
	}

	r.sidebarStatus[name] = show
	r.logger.Info("module status changed", "module", name, "show", show)
	return nil
}

// ListSidebarModules returns modules that should appear in the admin sidebar.
// Implements render.SidebarModuleProvider interface.
func (r *Registry) ListSidebarModules() []render.SidebarModule {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var modules []render.SidebarModule
	for _, name := range r.order {
		// Only include active modules with show_in_sidebar=true and non-empty AdminURL
		if !r.activeStatus[name] || !r.sidebarStatus[name] {
			continue
		}
		m, ok := r.modules[name]
		if !ok || m == nil {
			continue
		}
		if m.AdminURL() == "" {
			continue
		}
		// Use SidebarLabel if provided, otherwise fall back to Name
		label := m.SidebarLabel()
		if label == "" {
			label = m.Name()
		}
		modules = append(modules, render.SidebarModule{
			Name:     m.Name(),
			Label:    label,
			AdminURL: m.AdminURL(),
		})
	}
	return modules
}

// loadModuleTranslations loads translations from a module's embedded filesystem.
func (r *Registry) loadModuleTranslations(m Module) error {
	transFS := m.TranslationsFS()

	// Check if the module has translations by trying to read the locales directory
	_, err := fs.ReadDir(transFS, "locales")
	if err != nil {
		// No translations for this module
		return nil
	}

	if err := i18n.LoadTranslationsFromFS(transFS, ""); err != nil {
		return fmt.Errorf("loading translations for module %s: %w", m.Name(), err)
	}

	r.logger.Debug("loaded module translations", "module", m.Name())
	return nil
}

// minShutdownWait is the least ShutdownAll waits for a module's Shutdown
// once ShutdownTimeout is spent, so quick ones after a slow one still run.
const minShutdownWait = 100 * time.Millisecond

// ShutdownAll shuts down all modules in reverse order, within ShutdownTimeout
// together: each Shutdown is waited for only what is left of it (at least
// minShutdownWait). One still running then, or one that panics, is reported
// as an error and left behind, and the next module goes ahead.
func (r *Registry) ShutdownAll() error {
	r.mu.RLock()
	defer r.mu.RUnlock()

	deadline := time.Now().Add(ShutdownTimeout)
	var errs []error

	// Shutdown in reverse order
	for i := len(r.order) - 1; i >= 0; i-- {
		name := r.order[i]
		m, ok := r.modules[name]
		if !ok || m == nil {
			r.logger.Warn("module not found during shutdown", "name", name)
			continue
		}

		r.logger.Info("shutting down module", "name", name)

		if err := shutdownWithin(m, max(time.Until(deadline), minShutdownWait)); err != nil {
			errs = append(errs, fmt.Errorf("shutting down module %q: %w", name, err))
			r.logger.Error("module shutdown error", "name", name, "error", err)
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("%d module(s) failed to shutdown: %v", len(errs), errs)
	}

	return nil
}

// shutdownWithin runs m's Shutdown and waits for it for at most d, turning a
// panic into an error.
func shutdownWithin(m Module, d time.Duration) error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- fmt.Errorf("shutdown panicked: %v\n%s", p, debug.Stack())
			}
		}()
		done <- m.Shutdown()
	}()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return fmt.Errorf("still shutting down after %s; left behind", d.Round(time.Millisecond))
	}
}

// routeAllWithFunc registers all module routes using the provided registration function.
func (r *Registry) routeAllWithFunc(router chi.Router, isAdmin bool, registerFunc func(Module, chi.Router)) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	for _, name := range r.order {
		m, ok := r.modules[name]
		if !ok || m == nil {
			continue
		}
		moduleName := name // capture for closure

		// Create a sub-router with middleware that checks active status
		router.Group(func(subRouter chi.Router) {
			var logDenial func(*http.Request, AdminDenial)
			if denialLogger, ok := m.(AdminDenialLogger); isAdmin && ok {
				app := r.ctx
				logDenial = func(req *http.Request, reason AdminDenial) {
					if app != nil && app.Events != nil {
						denialLogger.LogAdminDenial(req, app.Events, reason)
					}
				}
				if !AllowsEditors(m) {
					subRouter.Use(middleware.RequireAdminWithDenialLog(func(req *http.Request) {
						logDenial(req, AdminDenialRoleRequired)
					}))
				}
			}
			subRouter.Use(r.moduleActiveMiddleware(moduleName, isAdmin, logDenial))
			registerFunc(m, subRouter)
		})
	}
}

// RouteAll registers all module public routes with active status middleware.
func (r *Registry) RouteAll(router chi.Router) {
	// Diff the real router before and after this single registration pass.
	// Calling RegisterRoutes again on a scratch router is unsafe: modules may
	// allocate rate limiters, start goroutines, or perform other setup there.
	before := routePatternSnapshot(router)
	r.routeAllWithFunc(router, false, func(m Module, subRouter chi.Router) {
		m.RegisterRoutes(subRouter)
	})

	after := routePatternSnapshot(router)
	segments := make(map[string]struct{})
	for method, patterns := range after {
		for pattern := range before[method] {
			delete(patterns, pattern)
		}
		for pattern := range patterns {
			segment, _, _ := strings.Cut(strings.TrimPrefix(pattern, "/"), "/")
			if segment != "" && !strings.ContainsAny(segment, "{*") {
				segments[segment] = struct{}{}
			}
		}
	}
	r.mu.Lock()
	r.publicRoutes = after
	r.publicRouteSegments = segments
	r.mu.Unlock()
}

// AdminRouteAll registers all module admin routes with active status middleware.
//
// Module admin routes are admin-only unless the module implements
// EditorAccessible and returns true. The gate lives here, not in each module,
// so that a module which forgets its own middleware is closed rather than open:
// the router mounts these routes in the editor-level admin group, and the
// sidebar already hides module pages from editors. Modules that implement
// AdminDenialLogger record role refusals before the active-module check and
// unsafe requests refused by that check.
func (r *Registry) AdminRouteAll(router chi.Router) {
	r.routeAllWithFunc(router, true, func(m Module, subRouter chi.Router) {
		if _, logsDenial := m.(AdminDenialLogger); !logsDenial && !AllowsEditors(m) {
			subRouter.Use(middleware.RequireAdmin())
		}
		m.RegisterAdminRoutes(subRouter)
	})
}

// AllowsEditors reports whether a module has opted its admin routes in for
// editors through the EditorAccessible interface.
func AllowsEditors(m Module) bool {
	editorAccessible, ok := m.(EditorAccessible)
	return ok && editorAccessible.EditorAdminRoutes()
}

type publicRouteContextKey struct{}

// IsPublicRouteRequest reports whether a request reached an active module's
// public routing middleware, including misses within a mounted router.
func IsPublicRouteRequest(req *http.Request) bool {
	public, _ := req.Context().Value(publicRouteContextKey{}).(bool)
	return public
}

// moduleActiveMiddleware returns middleware that checks if a module is active.
// If not active, returns 404 for public routes or redirects to /admin/modules for admin routes.
func (r *Registry) moduleActiveMiddleware(moduleName string, isAdmin bool, logDenial func(*http.Request, AdminDenial)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if !r.IsActive(moduleName) {
				r.logger.Debug("blocked request to inactive module",
					"module", moduleName,
					"path", req.URL.Path,
					"isAdmin", isAdmin,
				)
				if isAdmin {
					if logDenial != nil && req.Method != http.MethodGet && req.Method != http.MethodHead && req.Method != http.MethodOptions {
						logDenial(req, AdminDenialModuleInactive)
					}
					http.Redirect(w, req, "/admin/modules", http.StatusSeeOther)
					return
				}
				w.Header().Set("Cache-Control", "no-store")
				http.NotFound(w, req)
				return
			}
			if !isAdmin {
				req = req.WithContext(context.WithValue(req.Context(), publicRouteContextKey{}, true))
			}
			next.ServeHTTP(w, req)
		})
	}
}

// AllTemplateFuncs returns combined template functions from all active modules.
func (r *Registry) AllTemplateFuncs() template.FuncMap {
	r.mu.RLock()
	defer r.mu.RUnlock()

	funcs := make(template.FuncMap)
	for _, name := range r.order {
		// Default to active if not tracked (for testing or before InitAll)
		active, exists := r.activeStatus[name]
		if exists && !active {
			continue
		}
		m, ok := r.modules[name]
		if !ok || m == nil {
			continue
		}
		for k, v := range m.TemplateFuncs() {
			funcs[k] = v
		}
	}
	return funcs
}

// Info contains information about a registered module.
type Info struct {
	Name              string
	Version           string
	Description       string
	Initialized       bool
	Active            bool   // Whether the module is active (routes/hooks enabled)
	ShowInSidebar     bool   // Whether the module appears in admin sidebar
	MigrationCount    int    // Total number of migrations defined
	MigrationsApplied int    // Number of migrations applied
	MigrationsPending int    // Number of pending migrations
	HasMigrations     bool   // Whether the module has any migrations
	AdminURL          string // URL to module's admin dashboard (empty if none)
	// ActivationNeedsPassword reports that activating the module asks for
	// the administrator's current password (PasswordGatedActivation).
	ActivationNeedsPassword bool
}

// MigrationInfo contains information about a module migration.
type MigrationInfo struct {
	Version     int64
	Description string
	Applied     bool
}

// ListInfo returns information about all registered modules.
func (r *Registry) ListInfo() []Info {
	r.mu.RLock()
	defer r.mu.RUnlock()

	infos := make([]Info, 0, len(r.order))
	for _, name := range r.order {
		m, ok := r.modules[name]
		if !ok || m == nil {
			continue
		}
		migrations := m.Migrations()
		migrationCount := len(migrations)
		appliedCount := 0

		// Count applied migrations if we have a context with DB
		if r.ctx != nil && r.ctx.DB != nil {
			for _, mig := range migrations {
				applied, err := r.isMigrationApplied(r.ctx.DB, name, mig.Version)
				if err == nil && applied {
					appliedCount++
				}
			}
		}

		// Default to active if not tracked
		active, exists := r.activeStatus[name]
		if !exists {
			active = true
		}

		// Default to not showing in sidebar if not tracked
		showInSidebar := r.sidebarStatus[name]

		infos = append(infos, Info{
			Name:              m.Name(),
			Version:           m.Version(),
			Description:       m.Description(),
			Initialized:       r.initStatus[name],
			Active:            active,
			ShowInSidebar:     showInSidebar,
			MigrationCount:    migrationCount,
			MigrationsApplied: appliedCount,
			MigrationsPending: migrationCount - appliedCount,
			HasMigrations:     migrationCount > 0,
			AdminURL:          m.AdminURL(),

			ActivationNeedsPassword: activationNeedsPassword(m),
		})
	}
	return infos
}

// GetMigrationInfo returns detailed migration information for a specific module.
func (r *Registry) GetMigrationInfo(moduleName string) ([]MigrationInfo, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	m, ok := r.modules[moduleName]
	if !ok {
		return nil, fmt.Errorf("module %q not found", moduleName)
	}

	migrations := m.Migrations()
	infos := make([]MigrationInfo, len(migrations))

	for i, mig := range migrations {
		applied := false
		if r.ctx != nil && r.ctx.DB != nil {
			var err error
			applied, err = r.isMigrationApplied(r.ctx.DB, moduleName, mig.Version)
			if err != nil {
				r.logger.Warn("failed to check migration status", "module", moduleName, "version", mig.Version, "error", err)
			}
		}

		infos[i] = MigrationInfo{
			Version:     mig.Version,
			Description: mig.Description,
			Applied:     applied,
		}
	}

	return infos, nil
}

// Count returns the number of registered modules.
func (r *Registry) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.modules)
}
