// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package analytics_ext

import (
	"database/sql"
	"html/template"
	"os"
	"strings"
	"testing"

	"github.com/olegiv/ocms-go/internal/testutil"
	"github.com/olegiv/ocms-go/internal/testutil/moduleutil"
)

// testModule creates a test Module with database access.
func testModule(t *testing.T, db *sql.DB) *Module {
	t.Helper()
	m := New()
	moduleutil.RunMigrations(t, db, m.Migrations())
	ctx, _ := moduleutil.TestModuleContext(t, db)
	if err := m.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return m
}

func TestModuleNew(t *testing.T) {
	m := New()

	if m.Name() != "analytics_ext" {
		t.Errorf("Name() = %q, want analytics_ext", m.Name())
	}
	if m.Version() != "1.0.0" {
		t.Errorf("Version() = %q, want 1.0.0", m.Version())
	}
	if m.Description() == "" {
		t.Error("Description() should not be empty")
	}
}

func TestModuleAdminURL(t *testing.T) {
	m := New()

	if m.AdminURL() != "/admin/external-analytics" {
		t.Errorf("AdminURL() = %q, want /admin/external-analytics", m.AdminURL())
	}
}

func TestModuleMigrations(t *testing.T) {
	m := New()
	moduleutil.AssertMigrations(t, m.Migrations(), 1)
}

func TestModuleTemplateFuncs(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	defer cleanup()

	m := testModule(t, db)

	funcs := m.TemplateFuncs()
	if funcs == nil {
		t.Fatal("TemplateFuncs() returned nil")
	}

	// Check analyticsExtHead function exists
	if _, ok := funcs["analyticsExtHead"]; !ok {
		t.Error("analyticsExtHead function not found")
	}

	// Check analyticsExtBody function exists
	if _, ok := funcs["analyticsExtBody"]; !ok {
		t.Error("analyticsExtBody function not found")
	}
}

func TestLoadSettings(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	defer cleanup()

	m := New()
	moduleutil.RunMigrations(t, db, m.Migrations())

	// Load default settings
	settings, err := loadSettings(db)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}

	// Default values should be false/empty
	if settings.GA4Enabled {
		t.Error("GA4Enabled should be false by default")
	}
	if settings.GTMEnabled {
		t.Error("GTMEnabled should be false by default")
	}
	if settings.MatomoEnabled {
		t.Error("MatomoEnabled should be false by default")
	}
}

func TestSaveAndLoadSettings(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	defer cleanup()

	m := New()
	moduleutil.RunMigrations(t, db, m.Migrations())

	// Create settings
	settings := &Settings{
		GA4Enabled:       true,
		GA4MeasurementID: "G-TESTTEST01",
		GTMEnabled:       true,
		GTMContainerID:   "GTM-TEST001",
		MatomoEnabled:    true,
		MatomoURL:        "https://matomo.example.com",
		MatomoSiteID:     "42",
	}

	// Save settings
	if err := saveSettings(db, settings); err != nil {
		t.Fatalf("saveSettings: %v", err)
	}

	// Load settings back
	loaded, err := loadSettings(db)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}

	// Verify all fields
	if loaded.GA4Enabled != settings.GA4Enabled {
		t.Errorf("GA4Enabled = %v, want %v", loaded.GA4Enabled, settings.GA4Enabled)
	}
	if loaded.GA4MeasurementID != settings.GA4MeasurementID {
		t.Errorf("GA4MeasurementID = %q, want %q", loaded.GA4MeasurementID, settings.GA4MeasurementID)
	}
	if loaded.GTMEnabled != settings.GTMEnabled {
		t.Errorf("GTMEnabled = %v, want %v", loaded.GTMEnabled, settings.GTMEnabled)
	}
	if loaded.GTMContainerID != settings.GTMContainerID {
		t.Errorf("GTMContainerID = %q, want %q", loaded.GTMContainerID, settings.GTMContainerID)
	}
	if loaded.MatomoEnabled != settings.MatomoEnabled {
		t.Errorf("MatomoEnabled = %v, want %v", loaded.MatomoEnabled, settings.MatomoEnabled)
	}
	if loaded.MatomoURL != settings.MatomoURL {
		t.Errorf("MatomoURL = %q, want %q", loaded.MatomoURL, settings.MatomoURL)
	}
	if loaded.MatomoSiteID != settings.MatomoSiteID {
		t.Errorf("MatomoSiteID = %q, want %q", loaded.MatomoSiteID, settings.MatomoSiteID)
	}
}

func TestRenderHeadScripts_NilSettings(t *testing.T) {
	m := New()
	m.settings = nil

	result := m.renderHeadScripts("")
	if result != "" {
		t.Errorf("renderHeadScripts with nil settings should return empty, got %q", result)
	}
}

func TestRenderHeadScripts_GA4Only(t *testing.T) {
	t.Setenv("OCMS_GA4_OPT_IN", "")
	if err := os.Unsetenv("OCMS_GA4_OPT_IN"); err != nil {
		t.Fatal(err)
	}
	m := New()
	m.settings = &Settings{
		GA4Enabled:       true,
		GA4MeasurementID: "G-TESTID123",
		GTMEnabled:       false,
		MatomoEnabled:    false,
	}

	result := string(m.renderHeadScripts(""))

	// Should contain GA4 script
	if !strings.Contains(result, "G-TESTID123") {
		t.Error("GA4 measurement ID not found in output")
	}
	if !strings.Contains(result, "/static/dist/js/ga4-consent.js?v=") || strings.Contains(result, "data-opt-in") {
		t.Error("expected the versioned GA4 loader in normal Consent Mode")
	}
	if !strings.Contains(result, "Google Analytics 4") {
		t.Error("GA4 comment not found")
	}

	// Should NOT contain GTM
	if strings.Contains(result, "gtm.js") {
		t.Error("GTM script should not be present when GA4 only")
	}
}

func TestGA4SiteOptIn(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"true", true},
		{"1", true},
		{"false", false},
		{"0", false},
		{"invalid", true},
		{"", true},
	} {
		t.Run("value="+tc.value, func(t *testing.T) {
			t.Setenv("OCMS_GA4_OPT_IN", tc.value)
			m := New()
			m.storeSettings(&Settings{GA4Enabled: true, GA4MeasurementID: "G-TESTID123"})
			head := m.TemplateFuncs()["analyticsExtHead"].(func(...any) template.HTML)
			html := string(head("abc"))
			if strings.Contains(html, "data-opt-in") != tc.want ||
				strings.Count(html, "ga4-consent.js") != 1 || !strings.Contains(html, `nonce="abc"`) {
				t.Errorf("unexpected site GA4 loader: %s", html)
			}
			if !strings.Contains(string(head("abc", "opt-in")), "data-opt-in") {
				t.Error("a site setting must never weaken explicit template opt-in")
			}
			m.storeSettings(&Settings{GA4Enabled: true, GA4MeasurementID: "G-TESTID123",
				GTMEnabled: true, GTMContainerID: "GTM-TESTID1"})
			if html := string(head("abc")); !strings.Contains(html, "gtm.js") || strings.Contains(html, "data-ga4") {
				t.Errorf("site opt-in changed GTM behavior: %s", html)
			}
		})
	}
}

func TestGA4OptInTemplate(t *testing.T) {
	m := New()
	m.settings = &Settings{GA4Enabled: true, GA4MeasurementID: "G-TESTID123"}
	head := m.TemplateFuncs()["analyticsExtHead"].(func(...any) template.HTML)
	html := string(head("abc", "opt-in"))
	for _, want := range []string{`nonce="abc"`, `data-ga4="G-TESTID123" data-opt-in`, "/static/dist/js/ga4-consent.js?v="} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q in %s", want, html)
		}
	}
	if strings.Count(html, "<script") != 1 || strings.Contains(html, "googletagmanager.com") {
		t.Error("opt-in must not include a second, unconditional loader")
	}
}

func TestRenderHeadScripts_GTMOnly(t *testing.T) {
	m := New()
	m.settings = &Settings{
		GA4Enabled:     false,
		GTMEnabled:     true,
		GTMContainerID: "GTM-TESTID1",
		MatomoEnabled:  false,
	}

	result := string(m.renderHeadScripts(""))

	// Should contain GTM script
	if !strings.Contains(result, "GTM-TESTID1") {
		t.Error("GTM container ID not found in output")
	}
	if !strings.Contains(result, "googletagmanager.com/gtm.js") {
		t.Error("GTM script URL not found")
	}
	if !strings.Contains(result, "Google Tag Manager") {
		t.Error("GTM comment not found")
	}
}

func TestRenderHeadScripts_GTMOverridesGA4(t *testing.T) {
	m := New()
	m.settings = &Settings{
		GA4Enabled:       true,
		GA4MeasurementID: "G-TESTID123",
		GTMEnabled:       true,
		GTMContainerID:   "GTM-TESTID1",
		MatomoEnabled:    false,
	}

	result := string(m.renderHeadScripts(""))

	// Should contain GTM
	if !strings.Contains(result, "GTM-TESTID1") {
		t.Error("GTM container ID not found")
	}

	// Should NOT contain standalone GA4 (since GTM is enabled)
	if strings.Contains(result, "G-TESTID123") {
		t.Error("GA4 should not render when GTM is enabled")
	}
}

func TestRenderHeadScripts_MatomoOnly(t *testing.T) {
	m := New()
	m.settings = &Settings{
		GA4Enabled:    false,
		GTMEnabled:    false,
		MatomoEnabled: true,
		MatomoURL:     "https://analytics.example.com/",
		MatomoSiteID:  "123",
	}

	result := string(m.renderHeadScripts(""))

	// Should contain Matomo script
	if !strings.Contains(result, "analytics.example.com") {
		t.Error("Matomo URL not found in output")
	}
	if !strings.Contains(result, "setSiteId") {
		t.Error("Matomo setSiteId not found")
	}
	if !strings.Contains(result, "'123'") {
		t.Error("Matomo site ID not found")
	}
	if !strings.Contains(result, "Matomo") {
		t.Error("Matomo comment not found")
	}
}

func TestRenderHeadScripts_MatomoURLTrailingSlash(t *testing.T) {
	m := New()
	m.settings = &Settings{
		MatomoEnabled: true,
		MatomoURL:     "https://analytics.example.com/",
		MatomoSiteID:  "1",
	}

	result := string(m.renderHeadScripts(""))

	// Trailing slash should be removed and not doubled
	if strings.Contains(result, "example.com//") {
		t.Error("Double slashes found - trailing slash not properly handled")
	}
}

func TestRenderBodyScripts_NilSettings(t *testing.T) {
	m := New()
	m.settings = nil

	result := m.renderBodyScripts("")
	if result != "" {
		t.Errorf("renderBodyScripts with nil settings should return empty, got %q", result)
	}
}

func TestRenderBodyScripts_GTMNoscript(t *testing.T) {
	m := New()
	m.settings = &Settings{
		GTMEnabled:     true,
		GTMContainerID: "GTM-BODYTEST",
	}

	result := string(m.renderBodyScripts(""))

	// Should contain GTM noscript fallback
	if !strings.Contains(result, "GTM-BODYTEST") {
		t.Error("GTM container ID not found in body scripts")
	}
	if !strings.Contains(result, "<noscript>") {
		t.Error("noscript tag not found")
	}
	if !strings.Contains(result, "ns.html") {
		t.Error("GTM noscript URL not found")
	}
}

func TestRenderBodyScripts_MatomoNoscript(t *testing.T) {
	m := New()
	m.settings = &Settings{
		MatomoEnabled: true,
		MatomoURL:     "https://matomo.test.com",
		MatomoSiteID:  "99",
	}

	result := string(m.renderBodyScripts(""))

	// Should contain Matomo noscript image tracker
	if !strings.Contains(result, "matomo.test.com") {
		t.Error("Matomo URL not found in body scripts")
	}
	if !strings.Contains(result, "<noscript>") {
		t.Error("noscript tag not found")
	}
	if !strings.Contains(result, "matomo.php") {
		t.Error("Matomo tracker URL not found")
	}
	if !strings.Contains(result, "idsite=99") {
		t.Error("Matomo site ID not found in tracker URL")
	}
}

func TestRenderHeadScripts_DisabledTrackers(t *testing.T) {
	m := New()
	m.settings = &Settings{
		GA4Enabled:       false,
		GA4MeasurementID: "G-SHOULDNOTAPPEAR",
		GTMEnabled:       false,
		GTMContainerID:   "GTM-SHOULDNOTAPPEAR",
		MatomoEnabled:    false,
		MatomoURL:        "https://shouldnotappear.com",
		MatomoSiteID:     "999",
	}

	result := string(m.renderHeadScripts(""))

	// Nothing should appear
	if result != "" {
		t.Errorf("Expected empty output when all trackers disabled, got: %s", result)
	}
}

func TestRenderHeadScripts_EnabledWithoutID(t *testing.T) {
	m := New()
	m.settings = &Settings{
		GA4Enabled:       true,
		GA4MeasurementID: "", // Empty ID
		GTMEnabled:       true,
		GTMContainerID:   "", // Empty ID
	}

	result := string(m.renderHeadScripts(""))

	// Should be empty since IDs are not set
	if result != "" {
		t.Errorf("Expected empty output when IDs are empty, got: %s", result)
	}
}

// TestRenderScripts_MalformedValuesNotInjected locks in the render-time
// format check: an identifier that is not in its documented shape is never
// written into the page, in either the script or the noscript fragment. The
// values below are what a JavaScript-context breakout would look like after
// HTML escaping alone.
func TestRenderScripts_MalformedValuesNotInjected(t *testing.T) {
	for name, settings := range map[string]*Settings{
		"ga4 html":        {GA4Enabled: true, GA4MeasurementID: "G-<script>alert('xss')</script>"},
		"ga4 js breakout": {GA4Enabled: true, GA4MeasurementID: "G-X');alert(1);//"},
		"gtm js breakout": {GTMEnabled: true, GTMContainerID: "GTM-X');alert(1);//"},
		"matomo url":      {MatomoEnabled: true, MatomoURL: `https://x.example.com/");alert(1);//`, MatomoSiteID: "1"},
		"matomo site id":  {MatomoEnabled: true, MatomoURL: "https://x.example.com/", MatomoSiteID: "1');alert(1);//"},
	} {
		m := New()
		m.settings = settings
		if head := string(m.renderHeadScripts("")); head != "" {
			t.Errorf("%s: head scripts rendered a malformed value: %s", name, head)
		}
		if body := string(m.renderBodyScripts("")); body != "" {
			t.Errorf("%s: body scripts rendered a malformed value: %s", name, body)
		}
	}
}

func TestModuleInit(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	defer cleanup()

	m := New()
	moduleutil.RunMigrations(t, db, m.Migrations())

	ctx, _ := moduleutil.TestModuleContext(t, db)
	if err := m.Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	if m.settings == nil {
		t.Error("settings should be initialized after Init")
	}
}

func TestModuleShutdown(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	defer cleanup()

	m := testModule(t, db)

	// Shutdown should not error
	if err := m.Shutdown(); err != nil {
		t.Errorf("Shutdown: %v", err)
	}
}

func TestReloadSettings(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	defer cleanup()

	m := testModule(t, db)

	// Save new settings directly to DB
	newSettings := &Settings{
		GA4Enabled:       true,
		GA4MeasurementID: "G-RELOADED01",
	}
	if err := saveSettings(db, newSettings); err != nil {
		t.Fatalf("saveSettings: %v", err)
	}

	// Reload settings
	if err := m.ReloadSettings(); err != nil {
		t.Fatalf("ReloadSettings: %v", err)
	}

	// Verify settings were reloaded
	if !m.settings.GA4Enabled {
		t.Error("GA4Enabled should be true after reload")
	}
	if m.settings.GA4MeasurementID != "G-RELOADED01" {
		t.Errorf("GA4MeasurementID = %q, want G-RELOADED01", m.settings.GA4MeasurementID)
	}
}

func TestMigrationDown(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	defer cleanup()

	m := New()
	moduleutil.RunMigrations(t, db, m.Migrations())
	moduleutil.RunMigrationsDown(t, db, m.Migrations())

	moduleutil.AssertTableNotExists(t, db, "analytics_settings")
}

func TestAllTrackersEnabled(t *testing.T) {
	m := New()
	m.settings = &Settings{
		GA4Enabled:       true,
		GA4MeasurementID: "G-ALL12345",
		GTMEnabled:       true,
		GTMContainerID:   "GTM-ALL123",
		MatomoEnabled:    true,
		MatomoURL:        "https://all.example.com",
		MatomoSiteID:     "1",
	}

	headResult := string(m.renderHeadScripts(""))
	bodyResult := string(m.renderBodyScripts(""))

	// GTM should be present (overrides GA4)
	if !strings.Contains(headResult, "GTM-ALL123") {
		t.Error("GTM not found in head scripts")
	}

	// Matomo should be present
	if !strings.Contains(headResult, "all.example.com") {
		t.Error("Matomo not found in head scripts")
	}

	// Body should have GTM and Matomo noscripts
	if !strings.Contains(bodyResult, "GTM-ALL123") {
		t.Error("GTM noscript not found in body")
	}
	if !strings.Contains(bodyResult, "all.example.com") {
		t.Error("Matomo noscript not found in body")
	}
}
