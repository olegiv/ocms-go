// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"

	"github.com/olegiv/ocms-go/internal/config"
	"github.com/olegiv/ocms-go/internal/module"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/modules/hcaptcha"
)

func newPolicyTestDB(t *testing.T) *sql.DB {
	t.Helper()

	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("opening sqlite db: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	_, err = db.Exec(`
		CREATE TABLE forms (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			is_active INTEGER NOT NULL DEFAULT 1
		);
		CREATE TABLE form_fields (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			form_id INTEGER NOT NULL,
			type TEXT NOT NULL
		);
		CREATE TABLE webhooks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			url TEXT NOT NULL,
			is_active INTEGER NOT NULL DEFAULT 1
		);
		CREATE TABLE scheduled_tasks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			url TEXT NOT NULL,
			is_active INTEGER NOT NULL DEFAULT 1
		);
		CREATE TABLE api_keys (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL DEFAULT 'policy key',
			is_active INTEGER NOT NULL DEFAULT 1,
			expires_at DATETIME
		);
		CREATE TABLE api_key_source_cidrs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			api_key_id INTEGER NOT NULL,
			cidr TEXT NOT NULL
		);
		CREATE TABLE embed_settings (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			provider TEXT NOT NULL,
			settings TEXT NOT NULL DEFAULT '{}',
			is_enabled INTEGER NOT NULL DEFAULT 0
		);
		CREATE TABLE pages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			body TEXT NOT NULL DEFAULT ''
		);
	`)
	if err != nil {
		t.Fatalf("creating schema: %v", err)
	}

	return db
}

func newHookRegistryWithCaptcha(enabled bool) *module.HookRegistry {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	hooks := module.NewHookRegistry(logger)
	if !enabled {
		return hooks
	}

	hooks.Register(hcaptcha.HookFormCaptchaVerify, module.HookHandler{
		Name:     "test-captcha-verify",
		Module:   "hcaptcha",
		Priority: 0,
		Fn: func(ctx context.Context, data any) (any, error) {
			return data, nil
		},
	})

	return hooks
}

func TestAuditRequiredFormCaptchaPosture_RejectsMissingVerifier(t *testing.T) {
	db := newPolicyTestDB(t)
	hooks := newHookRegistryWithCaptcha(false)

	if err := auditRequiredFormCaptchaPosture(context.Background(), db, hooks, false); err == nil {
		t.Fatal("expected error when captcha verifier hook is missing")
	}
}

func TestAuditRequiredFormCaptchaPosture_RejectsActiveFormsWithoutCaptcha(t *testing.T) {
	db := newPolicyTestDB(t)
	hooks := newHookRegistryWithCaptcha(true)

	if _, err := db.Exec(`INSERT INTO forms (is_active) VALUES (1)`); err != nil {
		t.Fatalf("inserting form: %v", err)
	}

	if err := auditRequiredFormCaptchaPosture(context.Background(), db, hooks, true); err == nil {
		t.Fatal("expected error when active form lacks captcha field")
	}
}

func TestAuditRequiredFormCaptchaPosture_AllowsWhenCompliant(t *testing.T) {
	db := newPolicyTestDB(t)
	hooks := newHookRegistryWithCaptcha(true)

	res, err := db.Exec(`INSERT INTO forms (is_active) VALUES (1)`)
	if err != nil {
		t.Fatalf("inserting form: %v", err)
	}
	formID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("reading form id: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO form_fields (form_id, type) VALUES (?, 'captcha')`, formID); err != nil {
		t.Fatalf("inserting captcha field: %v", err)
	}

	if err := auditRequiredFormCaptchaPosture(context.Background(), db, hooks, true); err != nil {
		t.Fatalf("expected compliant posture to pass, got: %v", err)
	}
}

func TestAuditRequiredFormCaptchaPosture_RejectsDisabledVerifier(t *testing.T) {
	db := newPolicyTestDB(t)
	hooks := newHookRegistryWithCaptcha(true)

	res, err := db.Exec(`INSERT INTO forms (is_active) VALUES (1)`)
	if err != nil {
		t.Fatalf("inserting form: %v", err)
	}
	formID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("reading form id: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO form_fields (form_id, type) VALUES (?, 'captcha')`, formID); err != nil {
		t.Fatalf("inserting captcha field: %v", err)
	}

	if err := auditRequiredFormCaptchaPosture(context.Background(), db, hooks, false); err == nil {
		t.Fatal("expected error when captcha verifier is not fully enabled")
	}
}

func TestAuditRequiredHTTPSOutboundPosture_RejectsNonHTTPSWebhook(t *testing.T) {
	db := newPolicyTestDB(t)
	if _, err := db.Exec(`INSERT INTO webhooks (url, is_active) VALUES ('http://example.com/webhook', 1)`); err != nil {
		t.Fatalf("inserting webhook: %v", err)
	}

	if err := auditRequiredHTTPSOutboundPosture(context.Background(), db); err == nil {
		t.Fatal("expected error when active webhook URL is non-HTTPS")
	}
}

func TestAuditRequiredHTTPSOutboundPosture_RejectsNonHTTPSTask(t *testing.T) {
	db := newPolicyTestDB(t)
	if _, err := db.Exec(`INSERT INTO scheduled_tasks (url, is_active) VALUES ('http://example.com/health', 1)`); err != nil {
		t.Fatalf("inserting scheduled task: %v", err)
	}

	if err := auditRequiredHTTPSOutboundPosture(context.Background(), db); err == nil {
		t.Fatal("expected error when active scheduled task URL is non-HTTPS")
	}
}

func TestAuditRequiredHTTPSOutboundPosture_AllowsCompliantConfig(t *testing.T) {
	db := newPolicyTestDB(t)
	_, err := db.Exec(`
		INSERT INTO webhooks (url, is_active) VALUES
			('https://example.com/webhook', 1),
			('http://example.com/inactive-webhook', 0);
		INSERT INTO scheduled_tasks (url, is_active) VALUES
			('https://example.com/health', 1),
			('http://example.com/inactive-task', 0);
	`)
	if err != nil {
		t.Fatalf("inserting policy fixtures: %v", err)
	}

	if err := auditRequiredHTTPSOutboundPosture(context.Background(), db); err != nil {
		t.Fatalf("expected compliant HTTPS posture to pass, got: %v", err)
	}
}

// TestAuditRequiredAPIKeyExpiryPosture_WarnsAboutNonExpiringActiveKeys
// checks that an active key without an expiry is logged by ID and name and
// does not stop the start: authentication rejects the key anyway, and
// refusing to start turned one unusable key into a site that would not
// start.
//
// Bug state: return an error for such a key again and this fails.
func TestAuditRequiredAPIKeyExpiryPosture_WarnsAboutNonExpiringActiveKeys(t *testing.T) {
	db := newPolicyTestDB(t)
	if _, err := db.Exec(`INSERT INTO api_keys (is_active, expires_at) VALUES (1, NULL)`); err != nil {
		t.Fatalf("inserting api key: %v", err)
	}
	logs := captureDefaultLog(t)

	if err := auditRequiredAPIKeyExpiryPosture(context.Background(), db); err != nil {
		t.Fatalf("audit = %v, want the start to go ahead", err)
	}
	if !strings.Contains(logs.String(), "without an expiration") || !strings.Contains(logs.String(), `keys="1: policy key"`) {
		t.Errorf("the key without an expiry was not logged by ID and name:\n%s", logs.String())
	}
}

func TestAuditRequiredAPIKeyExpiryPosture_AllowsCompliantConfig(t *testing.T) {
	db := newPolicyTestDB(t)
	logs := captureDefaultLog(t)
	_, err := db.Exec(`
		INSERT INTO api_keys (is_active, expires_at) VALUES
			(1, '2030-01-01T00:00:00Z'),
			(0, NULL);
	`)
	if err != nil {
		t.Fatalf("inserting api key fixtures: %v", err)
	}

	if err := auditRequiredAPIKeyExpiryPosture(context.Background(), db); err != nil {
		t.Fatalf("expected compliant API key expiry posture to pass, got: %v", err)
	}
	if logs.Len() != 0 {
		t.Errorf("compliant keys were logged:\n%s", logs.String())
	}
}

// TestAuditRequiredAPIKeySourceCIDRPosture_WarnsAboutMissingCIDRs checks
// that an active key without a source CIDR is logged by ID and name and does
// not stop the start: authentication rejects the key anyway.
//
// Bug state: return an error for such a key again and this fails.
func TestAuditRequiredAPIKeySourceCIDRPosture_WarnsAboutMissingCIDRs(t *testing.T) {
	db := newPolicyTestDB(t)
	if _, err := db.Exec(`INSERT INTO api_keys (is_active, expires_at) VALUES (1, '2030-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("inserting api key: %v", err)
	}
	logs := captureDefaultLog(t)

	if err := auditRequiredAPIKeySourceCIDRPosture(context.Background(), db); err != nil {
		t.Fatalf("audit = %v, want the start to go ahead", err)
	}
	if !strings.Contains(logs.String(), "without a source CIDR restriction") || !strings.Contains(logs.String(), `keys="1: policy key"`) {
		t.Errorf("the key without a source CIDR was not logged by ID:\n%s", logs.String())
	}
}

func TestAuditRequiredAPIKeySourceCIDRPosture_AllowsCompliantConfig(t *testing.T) {
	db := newPolicyTestDB(t)
	logs := captureDefaultLog(t)

	res, err := db.Exec(`INSERT INTO api_keys (is_active, expires_at) VALUES (1, '2030-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatalf("inserting api key: %v", err)
	}
	keyID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("reading api key id: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO api_key_source_cidrs (api_key_id, cidr) VALUES (?, '203.0.113.0/24')`, keyID); err != nil {
		t.Fatalf("inserting source cidr: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO api_keys (is_active, expires_at) VALUES (0, NULL)`); err != nil {
		t.Fatalf("inserting inactive api key: %v", err)
	}

	if err := auditRequiredAPIKeySourceCIDRPosture(context.Background(), db); err != nil {
		t.Fatalf("expected compliant API key source CIDR posture to pass, got: %v", err)
	}
	if logs.Len() != 0 {
		t.Errorf("compliant keys were logged:\n%s", logs.String())
	}
}

func TestAuditRequiredSuspiciousPageHTMLPosture_RejectsSuspiciousPages(t *testing.T) {
	db := newPolicyTestDB(t)
	if _, err := db.Exec(`INSERT INTO pages (body) VALUES ('<script>alert(1)</script>')`); err != nil {
		t.Fatalf("inserting page: %v", err)
	}

	if err := auditRequiredSuspiciousPageHTMLPosture(context.Background(), db); err == nil {
		t.Fatal("expected error when page body contains suspicious HTML")
	}
}

func TestUnsetEnvironmentAuditsExistingDrafts(t *testing.T) {
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "OCMS_") {
			unsetEnv(t, name)
		}
	}
	for _, name := range []string{"OCMS_SESSION_SECRET", "OCMS_MFA_KEY"} {
		secret, err := generateSessionSecret()
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(name, secret)
	}
	t.Setenv("OCMS_TRUSTED_PROXIES", "127.0.0.1/32")
	t.Setenv("OCMS_API_ALLOWED_CIDRS", "203.0.113.10/32")

	db, err := store.NewDB(filepath.Join(t.TempDir(), "existing.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	if err = store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(t.Context(), `
		INSERT INTO users (email, password_hash, role, name)
		VALUES ('legacy@example.test', 'unused', 'editor', 'Legacy editor');
		INSERT INTO pages (title, slug, body, status, author_id, language_code)
		VALUES ('Legacy draft', 'legacy-draft', '<iframe src="https://example.test"></iframe>', 'draft',
			(SELECT id FROM users WHERE email='legacy@example.test'),
			(SELECT code FROM languages WHERE is_default=1 LIMIT 1));
	`); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	err = runPreModulePostureAudits(t.Context(), cfg, db, false, nil, nil)
	const refusal = "refusing to start in production: found 1 page(s) with suspicious HTML markers"
	if err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("unset OCMS_ENV with legacy draft: got %v, want %q", err, refusal)
	}
	t.Setenv("OCMS_ENV", "development")
	cfg, err = config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err = runPreModulePostureAudits(t.Context(), cfg, db, false, nil, nil); err != nil {
		t.Fatalf("explicit development should accept the same draft: %v", err)
	}
}

func TestAuditRequiredSuspiciousPageHTMLPosture_AllowsCleanPages(t *testing.T) {
	db := newPolicyTestDB(t)
	if _, err := db.Exec(`INSERT INTO pages (body) VALUES ('<p>Safe content</p>')`); err != nil {
		t.Fatalf("inserting page: %v", err)
	}

	if err := auditRequiredSuspiciousPageHTMLPosture(context.Background(), db); err != nil {
		t.Fatalf("expected clean page content posture to pass, got: %v", err)
	}
}

// TestAuditRequiredSuspiciousPageHTMLPosture_MatchesRuntimeBlocker locks the
// startup audit to the same detector as the save/API blocker
// (security.DetectSuspiciousHTMLTokens). Each payload is caught by the expanded
// blocker (M-02) but was NOT matched by the previous hard-coded SQL LIKE
// predicates, so this fails on the pre-fix audit and passes after it reuses the
// detector — preventing the two from drifting apart again.
func TestAuditRequiredSuspiciousPageHTMLPosture_MatchesRuntimeBlocker(t *testing.T) {
	payloads := []string{
		`<button onclick=alert(1)>x</button>`, // structural on* handler
		`<div onmouseover=alert(1)>x</div>`,   // another on* handler
		`<object data="evil.swf">`,            // newly-listed dangerous element
		`<embed src="evil">`,                  // newly-listed dangerous element
	}
	for _, body := range payloads {
		t.Run(body, func(t *testing.T) {
			db := newPolicyTestDB(t)
			if _, err := db.Exec(`INSERT INTO pages (body) VALUES (?)`, body); err != nil {
				t.Fatalf("inserting page: %v", err)
			}
			if err := auditRequiredSuspiciousPageHTMLPosture(context.Background(), db); err == nil {
				t.Errorf("expected startup audit to reject page body %q (must match runtime blocker)", body)
			}
		})
	}
}

func TestAuditRequiredEmbedHTTPSPosture_RejectsNonHTTPSEndpoint(t *testing.T) {
	db := newPolicyTestDB(t)

	_, err := db.Exec(`
		INSERT INTO embed_settings (provider, settings, is_enabled)
		VALUES ('dify', '{"api_endpoint":"http://example.com/v1"}', 1)
	`)
	if err != nil {
		t.Fatalf("inserting embed settings: %v", err)
	}

	if err := auditRequiredEmbedHTTPSPosture(context.Background(), db); err == nil {
		t.Fatal("expected error when active embed endpoint is non-HTTPS")
	}
}

func TestAuditRequiredEmbedHTTPSPosture_AllowsCompliantConfig(t *testing.T) {
	db := newPolicyTestDB(t)

	_, err := db.Exec(`
		INSERT INTO embed_settings (provider, settings, is_enabled)
		VALUES
			('dify', '{"api_endpoint":"https://example.com/v1"}', 1),
			('dify', '{"api_endpoint":"http://example.com/v1"}', 0)
	`)
	if err != nil {
		t.Fatalf("inserting embed settings fixtures: %v", err)
	}

	if err := auditRequiredEmbedHTTPSPosture(context.Background(), db); err != nil {
		t.Fatalf("expected compliant embed HTTPS posture to pass, got: %v", err)
	}
}

func TestParseAllowedEmbedUpstreamHosts(t *testing.T) {
	t.Run("valid entries", func(t *testing.T) {
		hosts, err := parseAllowedEmbedUpstreamHosts("api.dify.ai,dify.internal.example")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(hosts) != 2 {
			t.Fatalf("expected 2 hosts, got %d", len(hosts))
		}
	})

	t.Run("reject host with scheme", func(t *testing.T) {
		if _, err := parseAllowedEmbedUpstreamHosts("https://api.dify.ai"); err == nil {
			t.Fatal("expected error for host containing scheme")
		}
	})
}

func TestAuditEmbedUpstreamHostPosture_RejectsDisallowedHost(t *testing.T) {
	db := newPolicyTestDB(t)

	_, err := db.Exec(`
		INSERT INTO embed_settings (provider, settings, is_enabled)
		VALUES ('dify', '{"api_endpoint":"https://evil.example/v1"}', 1)
	`)
	if err != nil {
		t.Fatalf("inserting embed settings: %v", err)
	}

	allowed := map[string]struct{}{"api.dify.ai": {}}
	if err := auditEmbedUpstreamHostPosture(context.Background(), db, allowed); err == nil {
		t.Fatal("expected error when active embed endpoint host is not allowlisted")
	}
}

func TestAuditEmbedUpstreamHostPosture_AllowsCompliantHost(t *testing.T) {
	db := newPolicyTestDB(t)

	_, err := db.Exec(`
		INSERT INTO embed_settings (provider, settings, is_enabled)
		VALUES
			('dify', '{"api_endpoint":"https://api.dify.ai/v1"}', 1),
			('dify', '{"api_endpoint":"https://evil.example/v1"}', 0)
	`)
	if err != nil {
		t.Fatalf("inserting embed settings fixtures: %v", err)
	}

	allowed := map[string]struct{}{"api.dify.ai": {}}
	if err := auditEmbedUpstreamHostPosture(context.Background(), db, allowed); err != nil {
		t.Fatalf("expected compliant host posture to pass, got: %v", err)
	}
}

func TestAuditRequiredEmbedUpstreamHostPolicyPosture_RejectsMissingAllowlist(t *testing.T) {
	db := newPolicyTestDB(t)
	_, err := db.Exec(`
		INSERT INTO embed_settings (provider, settings, is_enabled)
		VALUES ('dify', '{"api_endpoint":"https://api.dify.ai/v1"}', 1)
	`)
	if err != nil {
		t.Fatalf("inserting embed settings fixture: %v", err)
	}

	if err := auditRequiredEmbedUpstreamHostPolicyPosture(context.Background(), db, ""); err == nil {
		t.Fatal("expected error when upstream host allowlist is required but missing")
	}
}

func TestAuditRequiredEmbedUpstreamHostPolicyPosture_AllowsConfiguredAllowlist(t *testing.T) {
	db := newPolicyTestDB(t)
	_, err := db.Exec(`
		INSERT INTO embed_settings (provider, settings, is_enabled)
		VALUES ('dify', '{"api_endpoint":"https://api.dify.ai/v1"}', 1)
	`)
	if err != nil {
		t.Fatalf("inserting embed settings fixture: %v", err)
	}

	if err := auditRequiredEmbedUpstreamHostPolicyPosture(context.Background(), db, "api.dify.ai"); err != nil {
		t.Fatalf("expected configured allowlist to pass, got: %v", err)
	}
}

func TestAuditWebhookAllowedHostPosture_RejectsDisallowedDestination(t *testing.T) {
	db := newPolicyTestDB(t)
	_, err := db.Exec(`
		INSERT INTO webhooks (url, is_active) VALUES
			('https://hooks.evil.example/webhook', 1)
	`)
	if err != nil {
		t.Fatalf("inserting webhook fixture: %v", err)
	}

	allowed := map[string]struct{}{"hooks.example.com": {}}
	if err := auditWebhookAllowedHostPosture(context.Background(), db, allowed); err == nil {
		t.Fatal("expected error when active webhook destination host is not allowlisted")
	}
}

func TestAuditWebhookAllowedHostPosture_AllowsCompliantConfig(t *testing.T) {
	db := newPolicyTestDB(t)
	_, err := db.Exec(`
		INSERT INTO webhooks (url, is_active) VALUES
			('https://hooks.example.com/webhook', 1),
			('https://hooks.evil.example/webhook', 0)
	`)
	if err != nil {
		t.Fatalf("inserting webhook fixtures: %v", err)
	}

	allowed := map[string]struct{}{"hooks.example.com": {}}
	if err := auditWebhookAllowedHostPosture(context.Background(), db, allowed); err != nil {
		t.Fatalf("expected compliant webhook destination host posture to pass, got: %v", err)
	}
}

func TestAuditRequiredWebhookAllowedHostPolicyPosture_RejectsMissingAllowlist(t *testing.T) {
	db := newPolicyTestDB(t)
	_, err := db.Exec(`
		INSERT INTO webhooks (url, is_active) VALUES
			('https://hooks.example.com/webhook', 1)
	`)
	if err != nil {
		t.Fatalf("inserting webhook fixture: %v", err)
	}

	if err := auditRequiredWebhookAllowedHostPolicyPosture(context.Background(), db, ""); err == nil {
		t.Fatal("expected error when webhook allowlist is required but missing")
	}
}

func TestAuditRequiredWebhookAllowedHostPolicyPosture_AllowsConfiguredAllowlist(t *testing.T) {
	db := newPolicyTestDB(t)
	_, err := db.Exec(`
		INSERT INTO webhooks (url, is_active) VALUES
			('https://hooks.example.com/webhook', 1)
	`)
	if err != nil {
		t.Fatalf("inserting webhook fixture: %v", err)
	}

	if err := auditRequiredWebhookAllowedHostPolicyPosture(context.Background(), db, "hooks.example.com"); err != nil {
		t.Fatalf("expected configured webhook allowlist to pass, got: %v", err)
	}
}

func TestProductionHostAllowlistWarnings(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		requireEmbed, requireWebhook bool
		hosts                        string
		warnEmbed, warnWebhook       bool
	}{
		{"both required", true, true, "", false, false},
		{"only embed required", true, false, " ", false, true},
		{"only webhook required", false, true, " ", true, false},
		{"neither required", false, false, "", true, true},
		{"configured but optional", false, false, "example.com", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureDefaultLog(t)
			logProductionSecurityWarnings(&config.Config{
				Env:                              "production",
				RequireEmbedAllowedUpstreamHosts: tc.requireEmbed,
				RequireWebhookAllowedHosts:       tc.requireWebhook,
				EmbedAllowedUpstreamHosts:        tc.hosts,
				WebhookAllowedHosts:              tc.hosts,
			})
			for msg, want := range map[string]bool{
				"OCMS_EMBED_ALLOWED_UPSTREAM_HOSTS is not configured":   tc.warnEmbed,
				"OCMS_WEBHOOK_ALLOWED_HOSTS is not configured":          tc.warnWebhook,
				"OCMS_REQUIRE_EMBED_ALLOWED_UPSTREAM_HOSTS is disabled": !tc.requireEmbed,
				"OCMS_REQUIRE_WEBHOOK_ALLOWED_HOSTS is disabled":        !tc.requireWebhook,
			} {
				if got := strings.Contains(logs.String(), msg); got != want {
					t.Errorf("warning %q present = %t, want %t", msg, got, want)
				}
			}
		})
	}
}

func TestRequiredHostAllowlistsGateActiveFeatures(t *testing.T) {
	db := newPolicyTestDB(t)
	registry := module.NewRegistry(slog.Default())
	cfg := &config.Config{
		Env:                              "production",
		RequireEmbedAllowedUpstreamHosts: true,
		RequireWebhookAllowedHosts:       true,
	}
	if _, err := db.Exec(`
		INSERT INTO webhooks (url, is_active) VALUES ('https://hooks.example.com', 0);
		INSERT INTO embed_settings (provider, is_enabled) VALUES ('dify', 0);
	`); err != nil {
		t.Fatal(err)
	}
	if err := runPreModulePostureAudits(t.Context(), cfg, db, false, nil, nil); err != nil {
		t.Fatalf("inactive webhook: %v", err)
	}
	if err := runPostModulePostureAudits(t.Context(), cfg, db, registry, nil); err != nil {
		t.Fatalf("inactive provider: %v", err)
	}
	if _, err := db.Exec("UPDATE webhooks SET is_active = 1; UPDATE embed_settings SET is_enabled = 1"); err != nil {
		t.Fatal(err)
	}
	if err := runPreModulePostureAudits(t.Context(), cfg, db, false, nil, nil); err == nil || !strings.Contains(err.Error(), "OCMS_WEBHOOK_ALLOWED_HOSTS") {
		t.Errorf("expected startup to reject active webhook without allowlist, got %v", err)
	}
	if err := runPostModulePostureAudits(t.Context(), cfg, db, registry, nil); err == nil || !strings.Contains(err.Error(), "OCMS_EMBED_ALLOWED_UPSTREAM_HOSTS") {
		t.Errorf("expected startup to reject active provider without allowlist, got %v", err)
	}
}

func TestRunPreModulePostureAudits_RejectsDefaultAdminCredsInProduction(t *testing.T) {
	db := newPolicyTestDB(t)
	cfg := &config.Config{Env: "production"}

	err := runPreModulePostureAudits(context.Background(), cfg, db, true, nil, nil)
	if err == nil {
		t.Fatal("expected error when default admin credentials are active in production")
	}
	if !strings.Contains(err.Error(), store.DefaultAdminEmail) {
		t.Fatalf("expected error to mention default admin account, got: %v", err)
	}
}

func TestRunPreModulePostureAudits_RejectsDefaultAdminCredsInProductionDemoMode(t *testing.T) {
	t.Setenv("OCMS_DEMO_MODE", "true")
	db := newPolicyTestDB(t)
	cfg := &config.Config{Env: "production"}

	err := runPreModulePostureAudits(context.Background(), cfg, db, true, nil, nil)
	if err == nil {
		t.Fatal("expected error when default admin credentials are active in production even in demo mode")
	}
}
