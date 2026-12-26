// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"github.com/olegiv/ocms-go/internal/module"
	"github.com/olegiv/ocms-go/internal/service"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/internal/testutil"
	"github.com/olegiv/ocms-go/modules/hcaptcha"
)

// A validation page, a honeypot, a write failure and a real save all return
// 200. Exercise the decision and the stored rows together at WARN app level.
func TestPublicFormOutcomes(t *testing.T) {
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	sm := testSessionManager(t)
	q := store.New(db)
	now := time.Now()
	form, err := q.CreateForm(t.Context(), store.CreateFormParams{
		Name: "Contact", Slug: "contact-us", Title: "Contact", LanguageCode: "en", IsActive: true, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"text", "captcha"} {
		if _, err := q.CreateFormField(t.Context(), store.CreateFormFieldParams{
			FormID: form.ID, Type: kind, Name: kind, Label: kind, IsRequired: kind == "text", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	logs := captureLogs(t)
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	hooks := module.NewHookRegistry(slog.Default())
	hooks.Register(hcaptcha.HookFormCaptchaVerify, module.HookHandler{
		Name: "fixture", Module: "hcaptcha",
		Fn: func(_ context.Context, data any) (any, error) {
			req := data.(*hcaptcha.VerifyRequest)
			switch req.Response {
			case "":
				req.ErrorCode = "hcaptcha.error_required"
			case "private-valid":
				req.Verified = true
			case "private-fault":
				req.ErrorCode = "hcaptcha.error_verification"
			default:
				req.ErrorCode = "hcaptcha.error_invalid"
			}
			return req, nil
		},
	})
	tm := loadedFrontendThemeManager(t, "default")
	menu := service.NewMenuService(db, nil)
	h := NewFormsHandler(db, nil, sm, hooks, tm, nil, menu, NewFrontendHandler(db, tm, nil, slog.Default(), menu, nil))
	h.SetRequireCaptcha(true)
	h.SetSubmissionLogger(slog.New(slog.NewTextHandler(logs, nil)))
	router := chi.NewRouter()
	router.Use(chimw.RequestID)
	router.Post(RouteFormsSlug, h.Submit)

	const valid = "text=private-message&h-captcha-response=private-valid"
	for _, tc := range []struct {
		name, body, message, reason string
		saved                       int64
	}{
		{"missing", "text=private-message", "form submission rejected", "captcha_missing", 0},
		{"invalid", "text=private-message&h-captcha-response=private-invalid", "form submission rejected", "captcha_invalid", 0},
		{"verifier", "h-captcha-response=private-fault", "form submission rejected", "captcha_verification_failed", 0},
		{"validation", "h-captcha-response=private-valid", "form submission rejected", "validation_failed", 0},
		{"honeypot", valid + "&_website=private-url", "form submission rejected", "honeypot", 0},
		{"stored", valid, "form submission saved", "", 1},
		{"storage failure", valid, "failed to save form submission", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "storage failure" {
				// A database error can echo the submission back to the caller.
				if _, err := db.Exec(`CREATE TRIGGER reject_insert BEFORE INSERT ON form_submissions BEGIN SELECT RAISE(ABORT, NEW.data); END`); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if _, err := db.Exec("DROP TRIGGER reject_insert"); err != nil {
						t.Error(err)
					}
				})
			}
			before, err := q.CountFormSubmissions(t.Context(), form.ID)
			if err != nil {
				t.Fatal(err)
			}
			logs.Reset()
			r := httptest.NewRequest(http.MethodPost, "/forms/contact-us", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("User-Agent", "private-agent")
			r.Header.Set("X-Request-Id", "fixture-\t"+strings.Repeat("x", 248)+"private-tail")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			after, err := q.CountFormSubmissions(t.Context(), form.ID)
			if err != nil || after-before != tc.saved || w.Code != http.StatusOK {
				t.Fatalf("status=%d new rows=%d err=%v", w.Code, after-before, err)
			}
			got := logs.String()
			if tc.name == "storage failure" && !strings.Contains(got, "sqlite_code=") {
				t.Errorf("missing SQLite diagnostic in %q", got)
			}
			if strings.Count(got, "\n") != 1 || strings.Contains(got, "private-") || strings.Contains(got, "192.0.2.1") {
				t.Fatalf("expected a single outcome without visitor data: %q", got)
			}
			for _, field := range []string{`msg="` + tc.message + `"`, "form_slug=contact-us", "request_id=fixture-" + strings.Repeat("x", 248)} {
				if !strings.Contains(got, field) {
					t.Errorf("missing %q in %q", field, got)
				}
			}
			if tc.reason != "" && !strings.HasSuffix(got, " reason="+tc.reason+"\n") {
				t.Errorf("want reason %q in %q", tc.reason, got)
			}
		})
	}
}
