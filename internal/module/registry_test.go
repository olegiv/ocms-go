// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package module

import (
	"database/sql"
	"embed"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/olegiv/ocms-go/internal/testutil"

	"github.com/go-chi/chi/v5"
	_ "github.com/mattn/go-sqlite3"
)

// mockModule is a mock implementation of the Module interface for testing.
type mockModule struct {
	name         string
	version      string
	description  string
	dependencies []string
	migrations   []Migration
	initCalled   bool
	initErr      error
	shutdownErr  error
	shutdownFn   func() error
	routesCalled bool
	routeCalls   int
	adminCalled  bool
	funcMap      template.FuncMap
}

func newMockModule(name, version string) *mockModule {
	return &mockModule{
		name:    name,
		version: version,
		funcMap: make(template.FuncMap),
	}
}

func (m *mockModule) Name() string            { return m.name }
func (m *mockModule) Version() string         { return m.version }
func (m *mockModule) Description() string     { return m.description }
func (m *mockModule) Dependencies() []string  { return m.dependencies }
func (m *mockModule) Migrations() []Migration { return m.migrations }
func (m *mockModule) Init(_ *Context) error   { m.initCalled = true; return m.initErr }
func (m *mockModule) Shutdown() error {
	if m.shutdownFn != nil {
		return m.shutdownFn()
	}
	return m.shutdownErr
}
func (m *mockModule) RegisterRoutes(r chi.Router) {
	m.routesCalled = true
	m.routeCalls++
	r.Get("/"+m.name, http.NotFound)
}
func (m *mockModule) RegisterAdminRoutes(_ chi.Router) { m.adminCalled = true }
func (m *mockModule) TemplateFuncs() template.FuncMap  { return m.funcMap }
func (m *mockModule) AdminURL() string                 { return "" }
func (m *mockModule) SidebarLabel() string             { return "" }
func (m *mockModule) TranslationsFS() embed.FS         { return embed.FS{} }

func createTestDB(t *testing.T) *sql.DB {
	t.Helper()
	return testutil.TestMemoryDB(t)
}

func TestNewRegistry(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	// Verify registry is properly initialized by checking expected behavior
	if r.Count() != 0 {
		t.Errorf("expected empty registry to have count 0, got %d", r.Count())
	}

	// Verify List returns empty slice (not nil)
	list := r.List()
	if list == nil {
		t.Error("expected List to return non-nil slice")
	}
	if len(list) != 0 {
		t.Errorf("expected empty list, got %d items", len(list))
	}
}

func TestRegister(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m := newMockModule("test", "1.0.0")

	err := r.Register(m)
	if err != nil {
		t.Errorf("expected no error, got %v", err)
	}

	if r.Count() != 1 {
		t.Errorf("expected 1 module, got %d", r.Count())
	}
}

func TestRegisterDuplicate(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m1 := newMockModule("test", "1.0.0")
	m2 := newMockModule("test", "2.0.0") // same name

	if err := r.Register(m1); err != nil {
		t.Fatalf("failed to register first module: %v", err)
	}

	err := r.Register(m2)
	if err == nil {
		t.Error("expected error for duplicate module")
	}
}

func TestGet(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m := newMockModule("gettest", "1.0.0")
	_ = r.Register(m)

	// Get existing module
	found, ok := r.Get("gettest")
	if !ok || found == nil {
		t.Fatal("expected to find module")
	}
	if found.Name() != "gettest" {
		t.Errorf("expected name 'gettest', got %s", found.Name())
	}

	// Get nonexistent module
	_, ok = r.Get("nonexistent")
	if ok {
		t.Error("expected not to find nonexistent module")
	}
}

func TestList(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m1 := newMockModule("mod1", "1.0.0")
	m2 := newMockModule("mod2", "1.0.0")
	m3 := newMockModule("mod3", "1.0.0")

	_ = r.Register(m1)
	_ = r.Register(m2)
	_ = r.Register(m3)

	list := r.List()
	if len(list) != 3 {
		t.Errorf("expected 3 modules, got %d", len(list))
	}

	// Verify order is preserved
	if list[0].Name() != "mod1" || list[1].Name() != "mod2" || list[2].Name() != "mod3" {
		t.Error("expected modules in registration order")
	}
}

func TestCount(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	if r.Count() != 0 {
		t.Errorf("expected 0 modules initially, got %d", r.Count())
	}

	_ = r.Register(newMockModule("m1", "1.0.0"))
	_ = r.Register(newMockModule("m2", "1.0.0"))

	if r.Count() != 2 {
		t.Errorf("expected 2 modules, got %d", r.Count())
	}
}

func TestInitAll(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m1 := newMockModule("init1", "1.0.0")
	m2 := newMockModule("init2", "1.0.0")

	_ = r.Register(m1)
	_ = r.Register(m2)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}
	err := r.InitAll(ctx)
	if err != nil {
		t.Errorf("expected no error, got %v", err)
	}

	if !m1.initCalled {
		t.Error("expected m1 Init to be called")
	}
	if !m2.initCalled {
		t.Error("expected m2 Init to be called")
	}
}

func TestInitAllWithDependencies(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m1 := newMockModule("base", "1.0.0")
	m2 := newMockModule("dependent", "1.0.0")
	m2.dependencies = []string{"base"}

	_ = r.Register(m1)
	_ = r.Register(m2)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}
	err := r.InitAll(ctx)
	if err != nil {
		t.Errorf("expected no error, got %v", err)
	}
}

func TestInitAllMissingDependency(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m := newMockModule("dependent", "1.0.0")
	m.dependencies = []string{"nonexistent"}

	_ = r.Register(m)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}
	err := r.InitAll(ctx)
	if err == nil {
		t.Error("expected error for missing dependency")
	}
}

func TestShutdownAll(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m1 := newMockModule("shut1", "1.0.0")
	m2 := newMockModule("shut2", "1.0.0")

	_ = r.Register(m1)
	_ = r.Register(m2)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	// Initialize first
	ctx := &Context{DB: db, Logger: logger}
	_ = r.InitAll(ctx)

	// Shutdown
	err := r.ShutdownAll()
	if err != nil {
		t.Errorf("expected no error, got %v", err)
	}
}

// TestShutdownAllWithinTheLimit checks that ShutdownAll gives the modules'
// Shutdowns ShutdownTimeout together: a stuck one is reported and left
// behind, one that panics is reported, and the modules after them still shut
// down. Shutdowns ran one after another without a limit, so a module waiting
// for a stuck goroutine held the module step, and the server's other
// shutdown steps lost their time (review of the 2026-10-17 audit fixes).
//
// Bug state: call m.Shutdown() directly in ShutdownAll and this fails.
func TestShutdownAllWithinTheLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := NewRegistry(testutil.TestLoggerSilent())
		release := make(chan struct{})
		defer close(release)
		var lastRan atomic.Bool
		last := newMockModule("last", "1.0.0") // registered first, shut down last
		last.shutdownFn = func() error { lastRan.Store(true); return nil }
		stuck := newMockModule("stuck", "1.0.0")
		stuck.shutdownFn = func() error { <-release; return nil }
		panics := newMockModule("panics", "1.0.0")
		panics.shutdownFn = func() error { panic("boom") }
		for _, m := range []*mockModule{last, stuck, panics} {
			if err := r.Register(m); err != nil {
				t.Fatal(err)
			}
		}

		start := time.Now()
		err := r.ShutdownAll()
		if elapsed := time.Since(start); elapsed > ShutdownTimeout+minShutdownWait {
			t.Errorf("ShutdownAll took %v, want at most ShutdownTimeout (%v) and one shortest wait", elapsed, ShutdownTimeout)
		}
		if !lastRan.Load() {
			t.Error("the module after the stuck one was not shut down")
		}
		for _, want := range []string{`"stuck"`, "left behind", `"panics"`, "shutdown panicked: boom"} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("ShutdownAll returned %v, want it to mention %s", err, want)
			}
		}
	})
}

// testRouteRegistration tests that route registration methods call the expected module methods.
func testRouteRegistration(t *testing.T, namePrefix string, routeFn func(*Registry, chi.Router), checkFn func(*mockModule) bool) {
	t.Helper()
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m1 := newMockModule(namePrefix+"1", "1.0.0")
	m2 := newMockModule(namePrefix+"2", "1.0.0")

	_ = r.Register(m1)
	_ = r.Register(m2)

	router := chi.NewRouter()
	routeFn(r, router)

	if !checkFn(m1) {
		t.Errorf("expected m1 %s to be called", namePrefix)
	}
	if !checkFn(m2) {
		t.Errorf("expected m2 %s to be called", namePrefix)
	}
}

func TestRouteAll(t *testing.T) {
	testRouteRegistration(t, "route", func(r *Registry, router chi.Router) { r.RouteAll(router) }, func(m *mockModule) bool { return m.routesCalled })
}

func TestOwnsPublicPathDoesNotReplayRouteRegistration(t *testing.T) {
	r := NewRegistry(testutil.TestLoggerSilent())
	m := newMockModule("side-effect", "1.0.0")
	if err := r.Register(m); err != nil {
		t.Fatal(err)
	}
	r.RouteAll(chi.NewRouter())

	if !r.OwnsPublicPath("/side-effect") {
		t.Fatal("captured module route was not recognized")
	}
	if !r.HasPublicRouteSegment("side-effect") || r.HasPublicRouteSegment("ordinary") {
		t.Fatal("unexpected module namespace classification")
	}
	if m.routeCalls != 1 {
		t.Fatalf("RegisterRoutes calls = %d, want exactly one", m.routeCalls)
	}
}

func TestAdminRouteAll(t *testing.T) {
	testRouteRegistration(t, "admin", func(r *Registry, router chi.Router) { r.AdminRouteAll(router) }, func(m *mockModule) bool { return m.adminCalled })
}

func TestAllTemplateFuncs(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m1 := newMockModule("func1", "1.0.0")
	m1.funcMap = template.FuncMap{"func1": func() string { return "1" }}

	m2 := newMockModule("func2", "1.0.0")
	m2.funcMap = template.FuncMap{"func2": func() string { return "2" }}

	_ = r.Register(m1)
	_ = r.Register(m2)

	funcs := r.AllTemplateFuncs()

	if _, ok := funcs["func1"]; !ok {
		t.Error("expected func1 to be in combined funcs")
	}
	if _, ok := funcs["func2"]; !ok {
		t.Error("expected func2 to be in combined funcs")
	}
}

func TestListInfo(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m := newMockModule("info", "1.0.0")
	m.description = "Test description"

	_ = r.Register(m)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}
	_ = r.InitAll(ctx)

	infos := r.ListInfo()
	if len(infos) != 1 {
		t.Fatalf("expected 1 info, got %d", len(infos))
	}

	info := infos[0]
	if info.Name != "info" {
		t.Errorf("expected name 'info', got %s", info.Name)
	}
	if info.Version != "1.0.0" {
		t.Errorf("expected version '1.0.0', got %s", info.Version)
	}
	if info.Description != "Test description" {
		t.Errorf("expected description 'Test description', got %s", info.Description)
	}
	if !info.Initialized {
		t.Error("expected initialized to be true")
	}
}

func TestMigrations(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m := newMockModule("migrate", "1.0.0")
	m.migrations = []Migration{
		{
			Version:     1,
			Description: "Create test table",
			Up: func(db *sql.DB) error {
				_, err := db.Exec("CREATE TABLE test_table (id INTEGER PRIMARY KEY)")
				return err
			},
			Down: func(db *sql.DB) error {
				_, err := db.Exec("DROP TABLE test_table")
				return err
			},
		},
	}

	_ = r.Register(m)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}
	err := r.InitAll(ctx)
	if err != nil {
		t.Fatalf("failed to init: %v", err)
	}

	// Verify table was created (implicitly confirms migration was called)
	var name string
	err = db.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name='test_table'").Scan(&name)
	if err != nil {
		t.Errorf("expected test_table to exist: %v", err)
	}
}

func TestMigrationNotRerun(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	var runCount int
	m := newMockModule("rerun", "1.0.0")
	m.migrations = []Migration{
		{
			Version:     1,
			Description: "Test migration",
			Up: func(db *sql.DB) error {
				runCount++
				return nil
			},
		},
	}

	_ = r.Register(m)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}

	// First init - should run migration
	_ = r.InitAll(ctx)
	if want := 1; runCount != want {
		t.Errorf("expected migration to run once, ran %d times", runCount)
	}

	// Create new registry and init again - should not rerun
	r2 := NewRegistry(logger)
	m2 := newMockModule("rerun", "1.0.0")
	m2.migrations = []Migration{
		{
			Version:     1,
			Description: "Test migration",
			Up: func(db *sql.DB) error {
				runCount++
				return nil
			},
		},
	}
	_ = r2.Register(m2)
	_ = r2.InitAll(ctx)

	if want := 1; runCount != want {
		t.Errorf("expected migration not to rerun, ran %d times", runCount)
	}
}

func TestGetMigrationInfo(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m := newMockModule("miginfo", "1.0.0")
	m.migrations = []Migration{
		{
			Version:     1,
			Description: "First migration",
			Up:          func(db *sql.DB) error { return nil },
		},
		{
			Version:     2,
			Description: "Second migration",
			Up:          func(db *sql.DB) error { return nil },
		},
	}

	_ = r.Register(m)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}
	_ = r.InitAll(ctx)

	infos, err := r.GetMigrationInfo("miginfo")
	if err != nil {
		t.Fatalf("failed to get migration info: %v", err)
	}

	if len(infos) != 2 {
		t.Errorf("expected 2 migrations, got %d", len(infos))
	}

	if !infos[0].Applied || !infos[1].Applied {
		t.Error("expected both migrations to be marked as applied")
	}
}

func TestGetMigrationInfoNotFound(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	_, err := r.GetMigrationInfo("nonexistent")
	if err == nil {
		t.Error("expected error for nonexistent module")
	}
}

func TestBaseModule(t *testing.T) {
	base := NewBaseModule("test", "1.0.0", "Test module")

	if base.Name() != "test" {
		t.Errorf("expected name 'test', got %s", base.Name())
	}
	if base.Version() != "1.0.0" {
		t.Errorf("expected version '1.0.0', got %s", base.Version())
	}
	if base.Description() != "Test module" {
		t.Errorf("expected description 'Test module', got %s", base.Description())
	}
	if deps := base.Dependencies(); len(deps) != 0 {
		t.Errorf("expected no dependencies, got %d", len(deps))
	}
	if migs := base.Migrations(); len(migs) != 0 {
		t.Errorf("expected no migrations, got %d", len(migs))
	}
	if funcs := base.TemplateFuncs(); len(funcs) != 0 {
		t.Errorf("expected no template funcs, got %d", len(funcs))
	}

	// Init should work
	logger := testutil.TestLoggerSilent()
	ctx := &Context{Logger: logger}
	if err := base.Init(ctx); err != nil {
		t.Errorf("expected no error from Init, got %v", err)
	}

	if base.Context() != ctx {
		t.Error("expected context to be stored")
	}

	// Shutdown should work
	if err := base.Shutdown(); err != nil {
		t.Errorf("expected no error from Shutdown, got %v", err)
	}

	// Route registration should not panic
	router := chi.NewRouter()
	base.RegisterRoutes(router)
	base.RegisterAdminRoutes(router)
}

func TestMultipleMigrations(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	var order []int
	m := newMockModule("multi", "1.0.0")
	m.migrations = []Migration{
		{
			Version:     1,
			Description: "First",
			Up:          func(db *sql.DB) error { order = append(order, 1); return nil },
		},
		{
			Version:     2,
			Description: "Second",
			Up:          func(db *sql.DB) error { order = append(order, 2); return nil },
		},
		{
			Version:     3,
			Description: "Third",
			Up:          func(db *sql.DB) error { order = append(order, 3); return nil },
		},
	}

	_ = r.Register(m)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}
	_ = r.InitAll(ctx)

	if len(order) != 3 {
		t.Errorf("expected 3 migrations, got %d", len(order))
	}

	// Verify order
	for i, v := range order {
		if v != i+1 {
			t.Errorf("expected migration %d at position %d, got %d", i+1, i, v)
		}
	}
}

func TestIsActive(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m := newMockModule("active-test", "1.0.0")
	_ = r.Register(m)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}
	_ = r.InitAll(ctx)

	// Modules should be active by default after init
	if !r.IsActive("active-test") {
		t.Error("expected module to be active by default")
	}
}

func TestIsActiveDefault(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m := newMockModule("untracked", "1.0.0")
	_ = r.Register(m)

	// Without calling InitAll, the module should still default to active
	if !r.IsActive("untracked") {
		t.Error("expected untracked module to default to active")
	}
}

func TestSetActive(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m := newMockModule("toggle", "1.0.0")
	_ = r.Register(m)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}
	_ = r.InitAll(ctx)

	// Should be active by default
	if !r.IsActive("toggle") {
		t.Error("expected module to be active initially")
	}

	// Deactivate
	err := r.SetActive("toggle", false)
	if err != nil {
		t.Errorf("unexpected error setting active to false: %v", err)
	}

	if r.IsActive("toggle") {
		t.Error("expected module to be inactive after SetActive(false)")
	}

	// Reactivate
	err = r.SetActive("toggle", true)
	if err != nil {
		t.Errorf("unexpected error setting active to true: %v", err)
	}

	if !r.IsActive("toggle") {
		t.Error("expected module to be active after SetActive(true)")
	}
}

func TestSetActiveNotRegistered(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	// Initialize with no modules
	ctx := &Context{DB: db, Logger: logger}
	r.mu.Lock()
	r.ctx = ctx
	r.mu.Unlock()

	err := r.SetActive("nonexistent", false)
	if err == nil {
		t.Error("expected error for unregistered module")
	}
}

func TestSetActiveNotInitialized(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m := newMockModule("uninit", "1.0.0")
	_ = r.Register(m)

	// Don't call InitAll - registry has no context
	err := r.SetActive("uninit", false)
	if err == nil {
		t.Error("expected error when registry not initialized")
	}
}

func TestActiveStatusPersistence(t *testing.T) {
	logger := testutil.TestLoggerSilent()

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	// First registry: register, init, and deactivate
	r1 := NewRegistry(logger)
	m1 := newMockModule("persist", "1.0.0")
	_ = r1.Register(m1)

	ctx := &Context{DB: db, Logger: logger}
	_ = r1.InitAll(ctx)
	_ = r1.SetActive("persist", false)

	// Second registry: should load inactive status from DB
	r2 := NewRegistry(logger)
	m2 := newMockModule("persist", "1.0.0")
	_ = r2.Register(m2)
	_ = r2.InitAll(ctx)

	if r2.IsActive("persist") {
		t.Error("expected module to remain inactive after reload")
	}
}

func TestAllTemplateFuncsSkipsInactive(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m1 := newMockModule("active-mod", "1.0.0")
	m1.funcMap = template.FuncMap{"activeFunc": func() string { return "active" }}

	m2 := newMockModule("inactive-mod", "1.0.0")
	m2.funcMap = template.FuncMap{"inactiveFunc": func() string { return "inactive" }}

	_ = r.Register(m1)
	_ = r.Register(m2)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}
	_ = r.InitAll(ctx)

	// Deactivate second module
	_ = r.SetActive("inactive-mod", false)

	funcs := r.AllTemplateFuncs()

	if _, ok := funcs["activeFunc"]; !ok {
		t.Error("expected activeFunc from active module")
	}
	if _, ok := funcs["inactiveFunc"]; ok {
		t.Error("expected inactiveFunc to be excluded from inactive module")
	}
}

func TestSetShowInSidebar(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m := newMockModule("sidebar", "1.0.0")
	_ = r.Register(m)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}
	_ = r.InitAll(ctx)

	// Should not be in sidebar by default
	if r.ShowInSidebar("sidebar") {
		t.Error("expected module not to show in sidebar by default")
	}

	// Enable sidebar
	err := r.SetShowInSidebar("sidebar", true)
	if err != nil {
		t.Errorf("unexpected error setting show_in_sidebar to true: %v", err)
	}

	if !r.ShowInSidebar("sidebar") {
		t.Error("expected module to show in sidebar after SetShowInSidebar(true)")
	}

	// Disable sidebar
	err = r.SetShowInSidebar("sidebar", false)
	if err != nil {
		t.Errorf("unexpected error setting show_in_sidebar to false: %v", err)
	}

	if r.ShowInSidebar("sidebar") {
		t.Error("expected module not to show in sidebar after SetShowInSidebar(false)")
	}
}

func TestSetShowInSidebarNotRegistered(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}
	r.mu.Lock()
	r.ctx = ctx
	r.mu.Unlock()

	err := r.SetShowInSidebar("nonexistent", true)
	if err == nil {
		t.Error("expected error for unregistered module")
	}
}

func TestSetShowInSidebarNotInitialized(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m := newMockModule("uninit-sidebar", "1.0.0")
	_ = r.Register(m)

	err := r.SetShowInSidebar("uninit-sidebar", true)
	if err == nil {
		t.Error("expected error when registry not initialized")
	}
}

func TestShowInSidebarPersistence(t *testing.T) {
	logger := testutil.TestLoggerSilent()

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	// First registry: register, init, and enable sidebar
	r1 := NewRegistry(logger)
	m1 := newMockModule("sidebar-persist", "1.0.0")
	_ = r1.Register(m1)

	ctx := &Context{DB: db, Logger: logger}
	_ = r1.InitAll(ctx)
	_ = r1.SetShowInSidebar("sidebar-persist", true)

	// Second registry: should load sidebar status from DB
	r2 := NewRegistry(logger)
	m2 := newMockModule("sidebar-persist", "1.0.0")
	_ = r2.Register(m2)
	_ = r2.InitAll(ctx)

	if !r2.ShowInSidebar("sidebar-persist") {
		t.Error("expected sidebar status to persist after reload")
	}
}

func TestListInfoShowsActiveStatus(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m1 := newMockModule("status-active", "1.0.0")
	m2 := newMockModule("status-inactive", "1.0.0")

	_ = r.Register(m1)
	_ = r.Register(m2)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}
	_ = r.InitAll(ctx)

	// Deactivate second module
	_ = r.SetActive("status-inactive", false)

	infos := r.ListInfo()
	if len(infos) != 2 {
		t.Fatalf("expected 2 infos, got %d", len(infos))
	}

	// Find modules by name and check active status
	for _, info := range infos {
		switch info.Name {
		case "status-active":
			if !info.Active {
				t.Error("expected status-active to be active")
			}
		case "status-inactive":
			if info.Active {
				t.Error("expected status-inactive to be inactive")
			}
		}
	}
}

func TestSetActiveInitializesInactiveModule(t *testing.T) {
	logger := testutil.TestLoggerSilent()

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	// First registry: register and init, then deactivate
	r1 := NewRegistry(logger)
	m1 := newMockModule("lazy", "1.0.0")
	_ = r1.Register(m1)
	ctx := &Context{DB: db, Logger: logger}
	_ = r1.InitAll(ctx)
	_ = r1.SetActive("lazy", false)

	// Second registry: module starts as inactive, Init should be skipped
	r2 := NewRegistry(logger)
	m2 := newMockModule("lazy", "1.0.0")
	_ = r2.Register(m2)
	_ = r2.InitAll(ctx)

	if m2.initCalled {
		t.Fatal("expected Init NOT to be called for inactive module at startup")
	}

	// Now activate — SetActive should call Init
	err := r2.SetActive("lazy", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !m2.initCalled {
		t.Error("expected Init to be called when activating an uninitialized module")
	}
	if !r2.IsActive("lazy") {
		t.Error("expected module to be active after SetActive(true)")
	}
}

func TestSetActiveAlreadyInitializedModule(t *testing.T) {
	logger := testutil.TestLoggerSilent()
	r := NewRegistry(logger)

	m := newMockModule("already", "1.0.0")
	_ = r.Register(m)

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	ctx := &Context{DB: db, Logger: logger}
	_ = r.InitAll(ctx)

	if !m.initCalled {
		t.Fatal("expected Init to be called during InitAll")
	}

	// Reset flag
	m.initCalled = false

	// Deactivate and reactivate — should NOT call Init again
	_ = r.SetActive("already", false)
	err := r.SetActive("already", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if m.initCalled {
		t.Error("expected Init NOT to be called again for already-initialized module")
	}
}

func TestSetActiveInitErrorPreventsActivation(t *testing.T) {
	logger := testutil.TestLoggerSilent()

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	// First registry: register and deactivate
	r1 := NewRegistry(logger)
	m1 := newMockModule("failing", "1.0.0")
	_ = r1.Register(m1)
	ctx := &Context{DB: db, Logger: logger}
	_ = r1.InitAll(ctx)
	_ = r1.SetActive("failing", false)

	// Second registry: module inactive, Init will fail
	r2 := NewRegistry(logger)
	m2 := newMockModule("failing", "1.0.0")
	m2.initErr = fmt.Errorf("init failed")
	_ = r2.Register(m2)
	_ = r2.InitAll(ctx)

	err := r2.SetActive("failing", true)
	if err == nil {
		t.Fatal("expected error when Init fails during activation")
	}

	if r2.IsActive("failing") {
		t.Error("expected module to remain inactive when Init fails")
	}
}

func TestListInfoShowsInitializedStatus(t *testing.T) {
	logger := testutil.TestLoggerSilent()

	db := createTestDB(t)
	defer func() { _ = db.Close() }()

	// First registry: set up one module as inactive
	r1 := NewRegistry(logger)
	_ = r1.Register(newMockModule("mod-a", "1.0.0"))
	_ = r1.Register(newMockModule("mod-b", "1.0.0"))
	ctx := &Context{DB: db, Logger: logger}
	_ = r1.InitAll(ctx)
	_ = r1.SetActive("mod-b", false)

	// Second registry: mod-a active (initialized), mod-b inactive (not initialized)
	r2 := NewRegistry(logger)
	_ = r2.Register(newMockModule("mod-a", "1.0.0"))
	_ = r2.Register(newMockModule("mod-b", "1.0.0"))
	_ = r2.InitAll(ctx)

	infos := r2.ListInfo()
	for _, info := range infos {
		switch info.Name {
		case "mod-a":
			if !info.Initialized {
				t.Error("expected mod-a to show as initialized")
			}
		case "mod-b":
			if info.Initialized {
				t.Error("expected mod-b to show as NOT initialized")
			}
		}
	}
}

// cspModule is a mockModule that declares Content-Security-Policy sources.
type cspModule struct {
	*mockModule
	sources map[string][]string
}

func (m cspModule) CSPSources() map[string][]string { return m.sources }

// TestActiveCSPSources checks that only active modules contribute CSP
// sources, that a module without a stored status counts as active, and that
// a source shared by two modules is listed once.
func TestActiveCSPSources(t *testing.T) {
	r := NewRegistry(testutil.TestLoggerSilent())
	modules := []Module{
		cspModule{newMockModule("captcha", "1.0.0"), map[string][]string{
			"script-src": {"https://captcha.example"}, "frame-src": {"https://captcha.example"},
		}},
		cspModule{newMockModule("tracker", "1.0.0"), map[string][]string{
			"script-src": {"https://tracker.example", "https://captcha.example"},
		}},
		cspModule{newMockModule("inactive", "1.0.0"), map[string][]string{
			"script-src": {"https://inactive.example"},
		}},
		newMockModule("plain", "1.0.0"),
	}
	for _, m := range modules {
		if err := r.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	r.activeStatus["captcha"] = true
	r.activeStatus["inactive"] = false // "tracker" has no stored status

	got := r.ActiveCSPSources()
	want := map[string][]string{
		"script-src": {"https://captcha.example", "https://tracker.example"},
		"frame-src":  {"https://captcha.example"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ActiveCSPSources() = %v, want %v", got, want)
	}
}

// panickingCSPModule is a mockModule whose CSPSources panics.
// reentrantCSPModule calls a registry method that takes the write lock from
// CSPSources, as a module that checks or changes its own status might.
type reentrantCSPModule struct {
	*mockModule
	registry *Registry
}

func (m reentrantCSPModule) CSPSources() map[string][]string {
	_ = m.registry.Register(newMockModule("late", "1.0.0"))
	return map[string][]string{"script-src": {"https://reentrant.example"}}
}

// TestActiveCSPSourcesCallsModulesOutsideTheLock fails when ActiveCSPSources
// calls a module's CSPSources while holding the registry lock. A module that
// calls back into the registry would then deadlock, and since the security
// headers middleware runs this on every response, every request would hang.
//
// Bug state: call r.moduleCSPSources inside the r.mu.RLock section of
// ActiveCSPSources and this times out.
func TestActiveCSPSourcesCallsModulesOutsideTheLock(t *testing.T) {
	r := NewRegistry(testutil.TestLoggerSilent())
	if err := r.Register(reentrantCSPModule{newMockModule("reentrant", "1.0.0"), r}); err != nil {
		t.Fatal(err)
	}
	done := make(chan map[string][]string, 1)
	go func() { done <- r.ActiveCSPSources() }()
	select {
	case got := <-done:
		if want := []string{"https://reentrant.example"}; !reflect.DeepEqual(got["script-src"], want) {
			t.Errorf("script-src = %v, want %v", got["script-src"], want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ActiveCSPSources deadlocked: it called CSPSources under the registry lock")
	}
}

type panickingCSPModule struct{ *mockModule }

func (panickingCSPModule) CSPSources() map[string][]string { panic("broken module") }

// TestActiveCSPSourcesSurvivesAPanickingModule checks that a module whose
// CSPSources panics is left out instead of failing the response: the security
// headers middleware calls this for every request, ahead of most of the chain.
func TestActiveCSPSourcesSurvivesAPanickingModule(t *testing.T) {
	var logs strings.Builder
	r := NewRegistry(slog.New(slog.NewTextHandler(&logs, nil)))
	for _, m := range []Module{
		panickingCSPModule{newMockModule("broken", "1.0.0")},
		cspModule{newMockModule("captcha", "1.0.0"), map[string][]string{"script-src": {"https://captcha.example"}}},
	} {
		if err := r.Register(m); err != nil {
			t.Fatal(err)
		}
	}
	got := r.ActiveCSPSources()
	if want := map[string][]string{"script-src": {"https://captcha.example"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("ActiveCSPSources() = %v, want %v", got, want)
	}
	// Called for every response: one log entry, with the stack to find it.
	r.ActiveCSPSources()
	if n := strings.Count(logs.String(), "panicked"); n != 1 || !strings.Contains(logs.String(), "stack=") {
		t.Errorf("panic logged %d times (want once, with a stack):\n%s", n, logs.String())
	}
}

// TestActiveCSPSourcesDropsNonHostSources checks that a module's value that
// is not a host source is dropped and logged once with the module's name, so
// an operator can tell which module to fix.
func TestActiveCSPSourcesDropsNonHostSources(t *testing.T) {
	var logs strings.Builder
	r := NewRegistry(slog.New(slog.NewTextHandler(&logs, nil)))
	m := cspModule{newMockModule("tracker", "1.0.0"), map[string][]string{
		"script-src": {"https://stats.example", "https://*", "'unsafe-inline'"},
	}}
	if err := r.Register(m); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		got := r.ActiveCSPSources()
		if want := map[string][]string{"script-src": {"https://stats.example"}}; !reflect.DeepEqual(got, want) {
			t.Fatalf("ActiveCSPSources() = %v, want %v", got, want)
		}
	}
	if n := strings.Count(logs.String(), "module=tracker"); n != 2 {
		t.Errorf("rejected sources logged %d times, want once each (2) with the module name:\n%s", n, logs.String())
	}
}
