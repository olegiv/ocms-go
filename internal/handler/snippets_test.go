// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	v2 "github.com/olegiv/ocms-go/internal/api/v2"
	apipages "github.com/olegiv/ocms-go/internal/api/v2/pages"
	"github.com/olegiv/ocms-go/internal/auth"
	"github.com/olegiv/ocms-go/internal/config"
	"github.com/olegiv/ocms-go/internal/i18n"
	"github.com/olegiv/ocms-go/internal/logging"
	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/module"
	"github.com/olegiv/ocms-go/internal/pagewrite"
	"github.com/olegiv/ocms-go/internal/preview"
	"github.com/olegiv/ocms-go/internal/provenance"
	"github.com/olegiv/ocms-go/internal/render"
	"github.com/olegiv/ocms-go/internal/service"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/internal/testutil"
	"github.com/olegiv/ocms-go/internal/transfer"
	"github.com/olegiv/ocms-go/modules/snippets"
	"github.com/olegiv/ocms-go/web"
	"golang.org/x/net/html"
)

type snippetFixture struct {
	db            *sql.DB
	admin, editor store.User
	registry      *module.Registry
	handler       http.Handler
	frontend      *FrontendHandler
}

func newSnippetFixture(t *testing.T, themeName string) *snippetFixture {
	t.Helper()
	db, cleanup := testutil.TestDB(t)
	t.Cleanup(cleanup)
	if err := i18n.Init(nil); err != nil {
		t.Fatal(err)
	}
	sm := testSessionManager(t)
	renderer, err := render.New(render.Config{TemplatesFS: web.Templates, SessionManager: sm, DB: db})
	if err != nil {
		t.Fatal(err)
	}
	logger := testutil.TestLoggerSilent()
	q := store.New(db)
	reg := module.NewRegistry(logger)
	if err = reg.Register(snippets.New()); err != nil {
		t.Fatal(err)
	}
	if err = reg.InitAll(&module.Context{DB: db, Store: q, Render: renderer, Logger: logger, Config: &config.Config{}, Events: service.NewEventService(db)}); err != nil {
		t.Fatal(err)
	}
	if reg.IsActive(snippets.Name) || !reg.ActivationNeedsPassword(snippets.Name) {
		t.Fatal("unprotected initial state")
	}
	if err = reg.SetActive(snippets.Name, true); !errors.Is(err, module.ErrActivationNeedsPassword) {
		t.Fatalf("activation without password: %v", err)
	}
	admin := createTestAdminUser(t, db)
	editor := createTestUser(t, db, testUser{Email: "editor@example.test", Name: "Editor", Role: "editor"})
	tm := loadedFrontendThemeManager(t, themeName)
	active := func() bool { return reg.IsActive(snippets.Name) }
	pages := NewPagesHandler(db, renderer, sm)
	pages.SetSnippetsActive(active)
	pages.SetSanitizePageHTML(true)
	front := NewFrontendHandler(db, tm, nil, logger, nil, nil)
	front.SetSnippetsActive(active)
	front.SetSanitizePageHTML(true)
	front.SetModuleTemplateFuncsProvider(reg)
	hooks := module.NewHookRegistry(logger)
	forms := NewFormsHandler(db, renderer, sm, hooks, tm, nil, nil, front)
	mods := NewModulesHandler(db, renderer, sm, reg, hooks)
	router := chi.NewRouter()
	router.Use(middleware.SecurityHeaders(middleware.DefaultSecurityHeadersConfig(false)), preview.Middleware, middleware.RequestPath)
	router.Handle("/static/*", http.FileServer(http.FS(web.Static)))
	activeTheme := tm.GetActiveTheme()
	var assets http.FileSystem = http.Dir(activeTheme.StaticPath)
	if activeTheme.IsEmbedded {
		static, staticErr := fs.Sub(activeTheme.EmbeddedFS, "static")
		if staticErr != nil {
			t.Fatal(staticErr)
		}
		assets = http.FS(static)
	}
	prefix := "/themes/" + themeName + "/static/"
	router.Handle(prefix+"*", http.StripPrefix(prefix, http.FileServer(assets)))
	favicon, err := web.Static.ReadFile("static/dist/favicon.ico")
	if err != nil {
		t.Fatal(err)
	}
	router.Get("/favicon.ico", func(w http.ResponseWriter, r *http.Request) { front.Favicon(w, r, favicon) })
	router.Post(RouteCSPReport, CSPReport)
	router.Route("/admin", func(r chi.Router) {
		r.Use(sm.LoadAndSave, middleware.CSRF(middleware.DefaultCSRFConfig(nil, false)), middleware.RequireEditor())
		reg.AdminRouteAll(r)
		r.With(middleware.RequireAdmin()).Get("/modules", mods.List)
		r.With(middleware.RequireAdmin()).Post("/modules/{name}/toggle", mods.ToggleActive)
		r.Get("/pages", pages.List)
		r.Get("/pages/new", pages.NewForm)
		r.Get("/pages/{id}", pages.EditForm)
		r.Post("/pages", pages.Create)
		r.Post("/pages/{id}", pages.Update)
		r.Post("/pages/{id}/delete", pages.Delete)
		r.Post("/pages/{id}/translate/{langCode}", pages.Translate)
		r.Post("/pages/{id}/versions/{versionId}/restore", pages.RestoreVersion)
		r.With(middleware.RequireAdmin()).Post("/pages/{id}/preview-with-snippets", front.PreviewWithSnippets)
	})
	router.Get("/preview/pages/{id}/revisions/{revision}", front.PreviewSession)
	router.Get(preview.SharePath, front.PreviewShareLanding)
	router.Post(preview.ShareOpenPath, front.PreviewShare)
	router.Group(func(r chi.Router) {
		r.Use(middleware.Language(db))
		r.Get("/", front.Home)
		r.Get("/forms/{slug}", forms.Show)
		r.Get("/{slug}", front.Page)
	})
	return &snippetFixture{db: db, admin: admin, editor: editor, registry: reg, handler: router, frontend: front}
}

func (f *snippetFixture) request(t *testing.T, actor store.User, path string, form url.Values, status int) *httptest.ResponseRecorder {
	t.Helper()
	method := "GET"
	if form != nil {
		method = "POST"
	}
	r := httptest.NewRequest(method, "https://cms.test"+path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if actor.ID != 0 {
		r = withUser(r, actor)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s: got %d want %d, %.300s", method, path, w.Code, status, w.Body.String())
	}
	return w
}

func (f *snippetFixture) enable(t *testing.T) {
	t.Helper()
	if err := f.registry.ActivateConfirmed(snippets.Name); err != nil {
		t.Fatal(err)
	}
}

func snippetForm(head, footer string, version int64) url.Values {
	return url.Values{"snippet_version": {fmt.Sprint(version)}, "snippet_head": {head}, "snippet_footer": {footer}}
}

func (f *snippetFixture) check(t *testing.T, pageID int64, head, footer string, version int64) {
	t.Helper()
	v, err := snippets.Load(t.Context(), store.New(f.db), pageID)
	if err != nil || v.Head != head || v.Footer != footer || v.Version != version {
		t.Fatalf("unexpected settings for %d: %+v, %v", pageID, v, err)
	}
}

func TestSnippetSettings(t *testing.T) {
	f := newSnippetFixture(t, "default")
	hash, err := auth.HashPassword("fixture-password")
	if err != nil {
		t.Fatal(err)
	}
	f.admin.PasswordHash = hash
	toggle := func(body string, status int) {
		t.Helper()
		req := httptest.NewRequest("POST", "https://cms.test/admin/modules/snippets/toggle", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, withUser(req, f.admin))
		if w.Code != status {
			t.Fatalf("toggle %d: %s", w.Code, w.Body.String())
		}
	}
	list := f.request(t, f.admin, "/admin/modules", nil, 200)
	if !strings.Contains(list.Body.String(), "run code on public pages") || strings.Contains(list.Body.String(), "read and change every table") {
		t.Fatal("wrong password confirmation message")
	}
	const path = "/admin/snippets"
	f.request(t, f.admin, path, nil, 303)
	toggle(`{"active":true}`, 403)
	toggle(`{"active":true,"password":"wrong-password"}`, 403)
	toggle(`{"active":true,"password":"fixture-password"}`, 200)
	const raw = `<script>let x="</textarea>"</script>`
	values := snippetForm(raw, `<button onclick="test()">Go</button>`, 0)
	f.request(t, f.editor, path, nil, 403)
	f.request(t, f.editor, path, values, 403)
	f.request(t, f.admin, path, url.Values{"snippet_head": {"partial"}}, 400)
	f.request(t, f.admin, path, values, 303)
	w := f.request(t, f.admin, path, nil, 200)
	s := w.Body.String()
	if strings.Contains(s, raw) || !strings.Contains(s, "&lt;script&gt;") || !strings.Contains(s, "sanitization is off") || !strings.Contains(s, "CSP blocks inline") {
		t.Fatal("settings warnings or escaped source missing")
	}
	conflict := f.request(t, f.admin, path, snippetForm("<!-- unsaved -->", "", 0), 409)
	if !strings.Contains(conflict.Body.String(), "unsaved") || !strings.Contains(conflict.Body.String(), "View saved snippets") {
		t.Fatal("site conflict lost edits")
	}
	toggle(`{"active":false}`, 200)
	f.request(t, f.admin, path, values, 303)
	f.check(t, 0, raw, values.Get("snippet_footer"), 1)
	toggle(`{"active":true,"password":"fixture-password"}`, 200)
	f.request(t, f.admin, path, snippetForm("", "", 1), 303)
	f.check(t, 0, "", "", 2)
}

func TestSnippetPageLifecycle(t *testing.T) {
	f := newSnippetFixture(t, "default")
	form := snippetForm("<script>pageOnly()</script>", "first", 0)
	form.Set("title", "Testing page")
	form.Set("slug", "testing-page")
	form.Set("status", "")
	form.Set("body", "<p>Testing</p>")
	form.Set("page_type", "page")
	form.Set("language_code", "en")
	refused := f.request(t, f.admin, "/admin/pages", form, 403)
	if status := recoveryPageStatus(t, refused.Body.String()); status != "draft" {
		t.Fatalf("create retry selected %q, want draft", status)
	}
	f.enable(t)
	f.request(t, f.editor, "/admin/pages", form, 403)
	for _, actor := range []store.User{f.admin, f.editor} {
		w := f.request(t, actor, "/admin/pages/new", nil, 200)
		if strings.Contains(w.Body.String(), "snippet_head") != (actor.ID == f.admin.ID) {
			t.Fatal("incorrect editor visibility")
		}
	}
	f.request(t, f.admin, "/admin/pages", form, 303)
	q, ctx := store.New(f.db), t.Context()
	p, err := q.GetPageBySlug(ctx, "testing-page")
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/admin/pages/%d", p.ID)
	head := form.Get("snippet_head")
	f.check(t, p.ID, head, "first", 1)
	first, err := q.GetPageVersionByRevision(ctx, store.GetPageVersionByRevisionParams{PageID: p.ID, Revision: sql.NullInt64{Int64: 1, Valid: true}})
	if err != nil || strings.Contains(first.SnapshotJson.String, "pageOnly") {
		t.Fatalf("snapshot isolation: %v", err)
	}
	form.Set("base_revision", "1")
	form.Set("snippet_version", "1")
	form.Set("created_at", p.CreatedAt.Format("2006-01-02T15:04"))
	form.Set("snippet_footer", "second")
	f.request(t, f.editor, path, form, 403)
	f.request(t, f.admin, path, form, 303)
	f.check(t, p.ID, head, "second", 2)
	form.Set("snippet_footer", "not-saved")
	form.Set("title", "")
	invalid := f.request(t, f.admin, path, form, 200)
	if !strings.Contains(invalid.Body.String(), "not-saved") {
		t.Fatal("lost input on validation error")
	}
	form.Set("title", "Stale change")
	conflict := f.request(t, f.admin, path, form, 409)
	if !strings.Contains(conflict.Body.String(), "not-saved") || !strings.Contains(conflict.Body.String(), "second") {
		t.Fatal("lost input during snippet conflict")
	}
	after, err := q.GetPageByID(ctx, p.ID)
	if err != nil || after.Revision != 1 || after.Title != p.Title {
		t.Fatalf("unexpected content change: %+v, %v", after, err)
	}
	for _, key := range []string{"snippet_version", "snippet_head", "snippet_footer"} {
		form.Del(key)
	}
	form.Set("title", "Editor update")
	f.request(t, f.editor, path, form, 303)
	f.check(t, p.ID, head, "second", 2)
	f.request(t, f.admin, fmt.Sprintf("%s/versions/%d/restore", path, first.ID), url.Values{"base_revision": {"2"}}, 303)
	f.check(t, p.ID, head, "second", 2)
	restored, err := q.GetPageByID(ctx, p.ID)
	if err != nil || restored.Title != p.Title || restored.Revision != 3 {
		t.Fatalf("restore: %v %+v", err, restored)
	}
	createTestLanguage(t, f.db, "ru", true)
	f.request(t, f.admin, path+"/translate/ru", url.Values{"base_revision": {"3"}}, 303)
	var translated int64
	if err = f.db.QueryRow("SELECT id FROM pages WHERE language_code='ru'").Scan(&translated); err != nil {
		t.Fatal(err)
	}
	f.check(t, translated, "", "", 0)
	f.check(t, p.ID, head, "second", 2)
	if err = f.registry.SetActive(snippets.Name, false); err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.Exec(`CREATE TRIGGER refuse_delete_log BEFORE INSERT ON events WHEN NEW.message='Header and footer snippets deleted' BEGIN SELECT RAISE(ABORT,'test audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	f.request(t, f.admin, path+"/delete", url.Values{}, 500)
	f.check(t, p.ID, head, "second", 2)
	if _, err = f.db.Exec("DROP TRIGGER refuse_delete_log"); err != nil {
		t.Fatal(err)
	}
	f.request(t, f.admin, path+"/delete", url.Values{}, 303)
	f.check(t, p.ID, "", "", 0)
	var meta string
	err = f.db.QueryRow("SELECT metadata FROM events WHERE message='Header and footer snippets deleted' AND user_id=?", f.admin.ID).Scan(&meta)
	if err != nil || strings.Contains(meta, "pageOnly") || !strings.Contains(meta, `"fields":["head","footer"]`) {
		t.Fatalf("deletion audit %s %v", meta, err)
	}
}

func TestSnippetAuditRollback(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	createDraftPage(t, f.db, f.admin.ID)
	q := store.New(f.db)
	p, err := q.GetPageBySlug(t.Context(), "draft-page")
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/admin/pages/%d", p.ID)
	form := snippetForm("<script>privateMarker()</script>", "", 0)
	form.Set("base_revision", "1")
	form.Set("slug", p.Slug)
	form.Set("title", "Revised")
	form.Set("page_type", "post")
	form.Set("body", p.Body)
	form.Set("status", "draft")
	if _, err = f.db.Exec(`CREATE TRIGGER refuse_snippet_log BEFORE INSERT ON events WHEN NEW.message='Header and footer snippets updated' BEGIN SELECT RAISE(ABORT,'test audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	f.request(t, f.admin, path, form, 503)
	f.request(t, f.admin, "/admin/snippets", form, 503)
	form.Set("slug", "rolled-back")
	f.request(t, f.admin, "/admin/pages", form, 503)
	if _, err = q.GetPageBySlug(t.Context(), "rolled-back"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("initial page creation escaped rollback: %v", err)
	}
	form.Set("slug", p.Slug)
	f.check(t, p.ID, "", "", 0)
	f.check(t, 0, "", "", 0)
	if _, err = f.db.Exec("DROP TRIGGER refuse_snippet_log"); err != nil {
		t.Fatal(err)
	}
	f.request(t, f.admin, path, form, 303)
	form.Set("base_revision", "2")
	form.Set("snippet_version", "1")
	f.request(t, f.admin, path, form, 303)
	var count int
	var metadata string
	err = f.db.QueryRow("SELECT count(*),metadata FROM events WHERE message=? AND user_id=? AND category='security'", "Header and footer snippets updated", f.admin.ID).Scan(&count, &metadata)
	if err != nil || count != 1 || strings.Contains(metadata, "privateMarker") || !strings.Contains(metadata, `"fields":["head"]`) || !strings.Contains(metadata, fmt.Sprintf(`"page_id":%d`, p.ID)) {
		t.Fatalf("audit %d %q %v", count, metadata, err)
	}
}

func TestSnippetPublicAndPreview(t *testing.T) {
	for _, name := range []string{"default", "developer", "starter"} {
		t.Run(name, func(t *testing.T) {
			f := newSnippetFixture(t, name)
			f.enable(t)
			createPublishedLanguagePage(t, f.db, "example", "en", f.admin.ID)
			createDraftPage(t, f.db, f.admin.ID)
			anon := store.User{}
			assertSnippetNoStore(t, f.request(t, anon, "/example", nil, http.StatusOK))
			assertSnippetNoStore(t, f.request(t, anon, "/missing", nil, http.StatusNotFound))
			const site = `<script>window.siteMarker=true</script>`
			const head = `<link href="https://styles.test/a.css" rel="stylesheet"><script>window.localMarker=true</script>`
			f.request(t, f.admin, "/admin/snippets", snippetForm(site, "site-end", 0), 303)
			if _, err := f.db.Exec("INSERT INTO page_snippets(page_id,head,footer,version) SELECT id,?,'page-end',1 FROM pages", head); err != nil {
				t.Fatal(err)
			}
			first := f.request(t, anon, "/example", nil, 200)
			assertSnippetNoStore(t, first)
			next := f.request(t, anon, "/example", nil, 200)
			const key = "Content-Security-Policy"
			policy := first.Header().Get(key)
			nonce := regexp.MustCompile(`'nonce-([^']+)'`).FindStringSubmatch(policy)
			body := first.Body.String()
			if len(nonce) == 2 {
				expected := strings.ReplaceAll(middleware.DefaultSecurityHeadersConfig(false).ContentSecurityPolicy, "{{nonce}}", nonce[1])
				if strings.Replace(policy, " https://styles.test", "", 1) != expected {
					t.Fatalf("unrelated policy changes: %s", policy)
				}
			}
			if len(nonce) != 2 || next.Header().Get(key) == policy || strings.Count(body, `nonce="`+nonce[1]+`"`) < 2 || !strings.Contains(policy, "https://styles.test") || strings.Contains(policy, "unsafe-eval") {
				t.Fatalf("CSP/nonce mismatch: %s", policy)
			}
			last := -1
			for _, marker := range []string{"siteMarker", "localMarker", "</head>", "site-end", "page-end", "</body>"} {
				i := strings.Index(body, marker)
				if i <= last || strings.Count(body, marker) != 1 {
					t.Fatalf("missing, repeated or misplaced %s", marker)
				}
				last = i
			}
			for path, code := range map[string]int{"/": 200, "/missing": 404} {
				w := f.request(t, anon, path, nil, code)
				assertSnippetNoStore(t, w)
				if !strings.Contains(w.Body.String(), "siteMarker") || strings.Contains(w.Body.String(), "localMarker") || strings.Contains(w.Header().Get(key), "styles.test") {
					t.Errorf("wrong scope on %s", path)
				}
			}
			now := time.Now()
			if _, err := store.New(f.db).CreateForm(t.Context(), store.CreateFormParams{Name: "Test", Title: "Test", Slug: "contact", LanguageCode: "en", IsActive: true, CreatedAt: now, UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(f.request(t, anon, "/forms/contact", nil, 200).Body.String(), "siteMarker") {
				t.Fatal("public form missing site snippet")
			}
			p, err := store.New(f.db).GetPageBySlug(t.Context(), "draft-page")
			if err != nil {
				t.Fatal(err)
			}
			action := fmt.Sprintf("/admin/pages/%d/preview-with-snippets", p.ID)
			// noreferrer would make the browser send Origin: null, which the CSRF
			// check refuses when Sec-Fetch-Site is absent (plain HTTP).
			editPage := f.request(t, f.admin, fmt.Sprintf("/admin/pages/%d", p.ID), nil, 200).Body.String()
			if form := regexp.MustCompile(`<form[^>]*action="` + regexp.QuoteMeta(action) + `"[^>]*>`).FindString(editPage); form == "" || strings.Contains(form, "noreferrer") || !strings.Contains(form, `rel="noopener"`) {
				t.Errorf("preview-with-snippets form = %q, want rel=\"noopener\" without noreferrer", form)
			}
			f.request(t, f.editor, action, url.Values{}, 403)
			previewed := f.request(t, f.admin, action, url.Values{}, 200)
			if !strings.Contains(previewed.Body.String(), "localMarker") || !strings.Contains(previewed.Body.String(), "siteMarker") || !strings.Contains(previewed.Body.String(), "trusted code") || !strings.Contains(previewed.Header().Get(key), "script-src 'nonce-") || !strings.Contains(previewed.Header().Get(key), "https://styles.test") || previewed.Header().Get("Cache-Control") != "private, no-store" || previewed.Header().Get("X-Frame-Options") != "DENY" {
				t.Errorf("interactive preview: %s", previewed.Header())
			}
			for _, path := range []string{"/draft-page", fmt.Sprintf("/preview/pages/%d/revisions/1", p.ID)} {
				w := f.request(t, f.admin, path, nil, 200)
				assertPreviewBase(t, w, "")
				if !strings.Contains(w.Header().Get(key), "script-src 'none'") || strings.Contains(w.Body.String(), "Marker") || strings.Contains(w.Header().Get(key), "styles.test") {
					t.Fatalf("unsafe ordinary preview: %s", path)
				}
			}
			if err = f.registry.SetActive(snippets.Name, false); err != nil {
				t.Fatal(err)
			}
			disabled := f.request(t, anon, "/example", nil, 200)
			if got := disabled.Result().Header.Values("Cache-Control"); len(got) != 0 {
				t.Errorf("Cache-Control with snippets disabled = %q, want no header", got)
			}
			if strings.Contains(disabled.Body.String(), "localMarker") {
				t.Fatal("snippet after disable")
			}
			f.request(t, f.admin, action, url.Values{}, 403)
			f.enable(t)
			if !strings.Contains(f.request(t, anon, "/example", nil, 200).Body.String(), "localMarker") {
				t.Fatal("not reactivated")
			}
			if name == "developer" {
				f.frontend.themeManager.GetActiveTheme().Templates = template.Must(template.New("layouts/base.html").Parse(`<html><head></head><body>plain</body></html>{{define "content_page"}}plain{{end}}`))
				plain := f.request(t, anon, "/example", nil, 200)
				if got := plain.Result().Header.Values("Cache-Control"); len(got) != 0 {
					t.Errorf("Cache-Control without layout opt-in = %q, want no header", got)
				}
				if strings.Contains(plain.Body.String(), "Marker") || strings.Contains(plain.Header().Get(key), "styles.test") {
					t.Fatal("theme without opt-in affected")
				}
				f.request(t, f.admin, action, url.Values{}, 422)
			}
		})
	}
}

func TestHTMLThemeMissing404KeepsNotFoundStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		active bool
	}{
		{name: "inactive"},
		{name: "active", active: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSnippetFixture(t, "starter")
			const head = "<!-- fixture snippet head -->"
			const footer = "<!-- fixture snippet footer -->"
			if tc.active {
				f.enable(t)
				f.request(t, f.admin, "/admin/snippets", snippetForm(head, footer, 0), http.StatusSeeOther)
			}
			f.frontend.themeManager.GetActiveTheme().Templates = template.Must(template.New("layouts/base.html").Parse(`
				{{.EnableSnippets}}<html><head></head><body>{{template "content" .}}</body></html>
				{{define "content_home"}}Fixture home{{end}}
				{{define "content_page"}}{{.MissingField}}{{end}}`))
			createPublishedLanguagePage(t, f.db, "example", "en", f.admin.ID)
			anon := store.User{}
			home := f.request(t, anon, "/", nil, http.StatusOK).Body.String()
			if strings.Contains(home, head) != tc.active || strings.Contains(home, footer) != tc.active {
				t.Fatal("home snippet output does not match module activation")
			}
			for _, route := range []struct {
				path   string
				status int
			}{
				{path: "/example", status: http.StatusInternalServerError},
				{path: "/missing", status: http.StatusNotFound},
			} {
				w := f.request(t, anon, route.path, nil, route.status)
				body := w.Body.String()
				if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(body, "<html") {
					t.Errorf("%s did not return an HTML fallback", route.path)
				}
				if strings.Contains(body, head) || strings.Contains(body, footer) {
					t.Errorf("%s fallback contains snippet markup", route.path)
				}
			}
		})
	}
}

func assertSnippetNoStore(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	// modules/analytics_int/tracker.go skips page views if the header contains "private".
	if got := response.Result().Header.Values("Cache-Control"); len(got) != 1 || got[0] != "no-store" {
		t.Errorf("Cache-Control for HTTP %d = %q, want [no-store]", response.Code, got)
	}
}

func TestSnippetDemo(t *testing.T) {
	if os.Getenv("OCMS_SNIPPET_DEMO_TEST") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSnippetDemo$")
		cmd.Env = append(os.Environ(), "OCMS_DEMO_MODE=true", "OCMS_SNIPPET_DEMO_TEST=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	f := newSnippetFixture(t, "default")
	f.enable(t)
	f.request(t, f.admin, "/admin/snippets", nil, 403)
	f.request(t, f.admin, "/admin/snippets", snippetForm("code", "", 0), 403)
	f.request(t, f.admin, "/admin/pages", snippetForm("code", "", 0), 403)
	f.request(t, f.admin, "/admin/pages/1/preview-with-snippets", url.Values{}, 403)
}

func TestSnippetIsolation(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	ctx, q := t.Context(), store.New(f.db)
	seedSiteURL(t, f.db)
	createPublishedLanguagePage(t, f.db, "example", "en", f.admin.ID)
	createDraftPage(t, f.db, f.admin.ID)
	p, err := q.GetPageBySlug(ctx, "draft-page")
	if err != nil {
		t.Fatal(err)
	}
	f.request(t, f.admin, "/admin/snippets", snippetForm("<script>siteMarker()</script>", "", 0), 303)
	if _, err = f.db.Exec(`INSERT INTO page_snippets(page_id,head,footer,version) SELECT id,'<link href="https://styles.test/a" rel="stylesheet">','pageMarker',1 FROM pages`); err != nil {
		t.Fatal(err)
	}
	if err = q.SetPageAIAccess(ctx, store.SetPageAIAccessParams{PageID: p.ID, AiEditable: true, SetBy: f.admin.ID, SetAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	link, err := (preview.Service{Q: q}).Issue(ctx, provenance.Principal{UserID: f.admin.ID, Source: "human"}, p.ID, p.Revision, "https://cms.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	assertPreviewBase(t, f.request(t, store.User{}, preview.SharePath, nil, http.StatusOK), "")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, postedShareRequest(t, link.URL.Reveal()))
	const key = "Content-Security-Policy"
	if w.Code != 200 || !strings.Contains(w.Header().Get(key), "script-src 'none'") || strings.Contains(w.Body.String(), "Marker") || strings.Contains(w.Header().Get(key), "styles.test") {
		t.Fatalf("unsafe share %d %v", w.Code, w.Header())
	}
	assertPreviewBase(t, w, "")
	w = httptest.NewRecorder()
	f.handler.ServeHTTP(w, newMarkdownPageRequest("example"))
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/markdown") || strings.Contains(w.Body.String(), "Marker") || strings.Contains(w.Header().Get(key), "styles.test") {
		t.Fatalf("unsafe Markdown response %d %v", w.Code, w.Header())
	}
	for _, path := range []string{"/admin/snippets", fmt.Sprintf("/admin/pages/%d/preview-with-snippets", p.ID)} {
		req := httptest.NewRequest("POST", "https://cms.test"+path, strings.NewReader(snippetForm("<!-- forged -->", "", 1).Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		w = httptest.NewRecorder()
		f.handler.ServeHTTP(w, withUser(req, f.admin))
		if w.Code != 403 {
			t.Errorf("cross-site POST to %s returned %d", path, w.Code)
		}
	}
	if _, err = f.db.Exec("UPDATE users SET role='editor' WHERE id=?", f.admin.ID); err != nil {
		t.Fatal(err)
	}
	f.request(t, f.admin, "/admin/snippets", snippetForm("<!-- forged -->", "", 1), 403)
	f.request(t, f.admin, fmt.Sprintf("/admin/pages/%d/preview-with-snippets", p.ID), url.Values{}, 403)
	f.check(t, 0, "<script>siteMarker()</script>", "", 1)
}

func TestSnippetContentWriters(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	ctx, q, now := t.Context(), store.New(f.db), time.Now()
	permissions := []string{model.PermissionMCPAccess, model.PermissionMCPDrafts, model.PermissionPagesRead, model.PermissionPagesWrite}
	encoded, err := json.Marshal(permissions)
	if err != nil {
		t.Fatal(err)
	}
	key, err := q.CreateAPIKey(ctx, store.CreateAPIKeyParams{Name: "Snippet test", KeyHash: "unused", KeyPrefix: "test", Permissions: string(encoded), IsActive: true, CreatedBy: f.admin.ID, CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	actor := v2.Actor{APIKey: &key, Permissions: permissions}
	svc := apipages.NewService(f.db, q, nil, nil, apipages.Policy{})
	page, err := svc.Create(ctx, actor, apipages.CreatePageBody{Title: "Before", Slug: "original", Body: "Initial body"})
	if err != nil {
		t.Fatal(err)
	}
	if err = q.SetPageAIAccess(ctx, store.SetPageAIAccessParams{PageID: page.ID, AiEditable: true, SetBy: f.admin.ID, SetAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.Exec(`INSERT INTO page_snippets VALUES(?, 'reservedMarker', '', 1)`, page.ID); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"REST", "MCP"} {
		var patch apipages.UpdatePageBody
		if err = json.Unmarshal(fmt.Appendf(nil, `{"title":%q,"base_revision":%d,"snippet_head":"forged","snippet_version":1}`, name, page.Revision), &patch); err != nil {
			t.Fatal(err)
		}
		if name == "REST" {
			page, err = svc.Update(ctx, actor, page.ID, patch)
		} else {
			page, err = svc.UpdateWith(ctx, actor, page.ID, patch, apipages.WriteOptions{ForceDraft: true, RequestID: uuid.NewString(), Authorize: func(context.Context, *store.Queries) error { return nil }})
		}
		if err != nil || page == nil {
			t.Fatalf("%s update returned no page: %v", name, err)
		}
		if page.Title != name {
			t.Fatalf("%s update: got title %q", name, page.Title)
		}
		wire, marshalErr := json.Marshal(page)
		if marshalErr != nil || strings.Contains(string(wire), "reservedMarker") {
			t.Fatalf("%s leaked code: %v", name, marshalErr)
		}
		f.check(t, page.ID, "reservedMarker", "", 1)
	}
	logger := testutil.TestLoggerSilent()
	data, err := transfer.NewExporter(q, logger).Export(ctx, transfer.DefaultExportOptions())
	if err != nil || len(data.Pages) != 1 {
		t.Fatalf("export: %v", err)
	}
	wire, err := json.Marshal(data)
	if err != nil || strings.Contains(string(wire), "reservedMarker") {
		t.Fatalf("export leaked code: %v", err)
	}
	if err = json.Unmarshal([]byte(`{"title":"Imported","snippet_head":"forged"}`), &data.Pages[0]); err != nil {
		t.Fatal(err)
	}
	result, err := transfer.NewImporter(q, f.db, logger).Import(ctx, data, transfer.ImportOptions{ImportPages: true, ConflictStrategy: transfer.ConflictOverwrite})
	if err != nil || result.Updated["pages"] != 1 {
		t.Fatalf("import: %v", err)
	}
	f.check(t, page.ID, "reservedMarker", "", 1)

	// The REST handler passes the HTTP context through the service to pagewrite.
	path := fmt.Sprintf("/api/v2/pages/%d", page.ID)
	req := httptest.NewRequest(http.MethodDelete, path+"?ignored=1", nil)
	req.RemoteAddr = "192.0.2.20:33333"
	middleware.RequestPath(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if err := svc.Delete(r.Context(), actor, page.ID); err != nil {
			t.Fatal(err)
		}
	})).ServeHTTP(httptest.NewRecorder(), req)
	var ip, loggedPath string
	if err := f.db.QueryRow("SELECT ip_address,request_url FROM events WHERE message='Header and footer snippets deleted'").Scan(&ip, &loggedPath); err != nil || ip != "192.0.2.20" || loggedPath != path {
		t.Fatalf("REST deletion context %q %q %v", ip, loggedPath, err)
	}
}

func TestSnippetConcurrentSettings(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	start := make(chan struct{})
	results := make(chan int, 2)
	for _, head := range []string{"<!-- first -->", "<!-- second -->"} {
		go func() {
			req := httptest.NewRequest("POST", "https://cms.test/admin/snippets", strings.NewReader(snippetForm(head, "", 0).Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			w := httptest.NewRecorder()
			<-start
			f.handler.ServeHTTP(w, withUser(req, f.admin))
			results <- w.Code
		}()
	}
	close(start)
	a, b := <-results, <-results
	if min(a, b) != http.StatusSeeOther || max(a, b) != http.StatusConflict {
		t.Fatalf("concurrent responses %d %d", a, b)
	}
	var count int
	if err := f.db.QueryRow("SELECT COUNT(*) FROM events WHERE user_id=? AND message='Header and footer snippets updated' AND metadata LIKE '%\"scope\":\"site\"%'", f.admin.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("site events: %d, %v", count, err)
	}
}

func TestSnippetDatePrecision(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	ctx, q := t.Context(), store.New(f.db)
	const layout = "2006-01-02T15:04"
	for _, status := range []string{"published", "draft"} {
		slug := "post-" + status
		form := snippetForm("", "", 0)
		form.Set("page_type", "post")
		form.Set("status", status)
		form.Set("title", "Post")
		form.Set("body", "Text")
		form.Set("slug", slug)
		form.Set("language_code", "en")
		if status == "draft" {
			form.Set("scheduled_at", "2035-03-04T12:00")
		}
		f.request(t, f.admin, "/admin/pages", form, 303)
		p, err := q.GetPageBySlug(ctx, slug)
		if err != nil {
			t.Fatal(err)
		}
		action := fmt.Sprintf("/admin/pages/%d", p.ID)
		form.Set("base_revision", "1")
		form.Set("snippet_footer", "<script>window.post=true</script>")
		form.Set("created_at", p.CreatedAt.Format(layout))
		if p.PublishedAt.Valid {
			form.Set("published_at", p.PublishedAt.Time.Format(layout))
		}
		f.request(t, f.admin, action, form, 303)
		after, err := q.GetPageByID(ctx, p.ID)
		if err != nil || after.Revision != 1 || !p.CreatedAt.Equal(after.CreatedAt) || !p.PublishedAt.Time.Equal(after.PublishedAt.Time) || !p.ScheduledAt.Time.Equal(after.ScheduledAt.Time) {
			t.Fatalf("%s snippet-only save changed revision or date: revision=%d %v", status, after.Revision, err)
		}
		f.check(t, p.ID, "", form.Get("snippet_footer"), 1)
		form.Set("created_at", "2021-02-03T11:45")
		form.Set("title", "Current title")
		form.Set("snippet_footer", "")
		form.Set("snippet_version", "1")
		if status == "published" {
			form.Set("published_at", "2022-03-04T09:00")
		} else {
			form.Set("scheduled_at", "2036-03-04T11:00")
		}
		f.request(t, f.admin, action, form, 303)
		after, err = q.GetPageByID(ctx, p.ID)
		if err != nil || after.Revision != 2 || after.CreatedAt.Format(layout) != form.Get("created_at") || status == "published" && after.PublishedAt.Time.Format(layout) != form.Get("published_at") || status == "draft" && after.ScheduledAt.Time.Format(layout) != form.Get("scheduled_at") {
			t.Fatalf("explicit %s date change lost: %+v %v", status, after, err)
		}
		f.check(t, p.ID, "", "", 2)
		w := f.request(t, f.admin, action+"/preview-with-snippets", url.Values{"revision": {"1"}, "snippet_head": {"forgedMarker"}, "title": {"Unsaved title"}}, 200)
		if !strings.Contains(w.Body.String(), "Current title") || strings.Contains(w.Body.String(), "window.post") || strings.Contains(w.Body.String(), "forgedMarker") || strings.Contains(w.Body.String(), "Unsaved title") {
			t.Fatal("interactive preview did not use only the latest saved settings and content")
		}
	}
}

func TestSnippetFieldLimits(t *testing.T) {
	const limit = 64 << 10
	for _, scope := range []string{"site", "create", "edit"} {
		t.Run(scope, func(t *testing.T) {
			f := newSnippetFixture(t, "default")
			f.enable(t)
			q, ctx := store.New(f.db), t.Context()
			action := "/admin/snippets"
			var id int64
			form := snippetForm("<!-- keep-head -->", "keep-footer", 0)
			if scope != "site" {
				action = "/admin/pages"
				form.Set("title", "Retained title")
				form.Set("slug", "limit-test")
				form.Set("status", "draft")
				form.Set("page_type", "post")
				form.Set("language_code", "en")
				form.Set("body", "Preserve body")
				if scope == "edit" {
					createDraftPage(t, f.db, f.admin.ID)
					draft, err := q.GetPageBySlug(ctx, "draft-page")
					if err != nil {
						t.Fatal(err)
					}
					id = draft.ID
					action += fmt.Sprintf("/%d", id)
					form.Set("base_revision", "1")
				}
			}
			for _, field := range []string{"snippet_head", "snippet_footer"} {
				// One byte over the UTF-8 limit even though there are fewer characters.
				over := strings.Repeat("я", limit/2) + "x"
				keep := form.Get(field)
				form.Set(field, over)
				f.request(t, f.editor, action, form, 403)
				w := f.request(t, f.admin, action, form, 400)
				body := w.Body.String()
				if !strings.Contains(body, "64 KiB") || !strings.Contains(body, "aria-invalid=\"true\"") || !strings.Contains(body, over) || !strings.Contains(body, "keep-") {
					t.Fatalf("missing size error or submitted values for %s", field)
				}
				if scope != "site" && (!strings.Contains(body, "Retained title") || !strings.Contains(body, "Preserve body") || !strings.Contains(body, `class="collapsible-section" open`)) {
					t.Fatal("returned editor hid the error or lost content")
				}
				form.Set(field, keep)
			}
			if _, err := q.GetPageBySlug(ctx, "limit-test"); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("oversize submission changed page: %v", err)
			}
			f.check(t, id, "", "", 0)
			var writes int
			if err := f.db.QueryRow("SELECT COUNT(*) FROM events WHERE message='Header and footer snippets updated'").Scan(&writes); err != nil || writes != 0 {
				t.Fatalf("unexpected writes %d %v", writes, err)
			}
			// The two limits are independent. A browser's CRLF encodes one stored newline.
			form.Set("snippet_head", "<!--"+strings.Repeat("я", (limit-8)/2)+" -->")
			form.Set("snippet_footer", strings.Repeat("z", limit-1)+"\r\n")
			f.request(t, f.admin, action, form, 303)
			if scope == "create" {
				p, err := q.GetPageBySlug(ctx, "limit-test")
				if err != nil {
					t.Fatal(err)
				}
				id = p.ID
			}
			f.check(t, id, form.Get("snippet_head"), strings.Repeat("z", limit-1)+"\n", 1)
		})
	}
}

func TestSnippetRequestAudit(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	createDraftPage(t, f.db, f.admin.ID)
	p, err := store.New(f.db).GetPageBySlug(t.Context(), "draft-page")
	if err != nil {
		t.Fatal(err)
	}
	edit := fmt.Sprintf("/admin/pages/%d", p.ID)
	form := snippetForm("<!-- privateSource -->", "", 0)
	form.Set("title", p.Title)
	form.Set("slug", p.Slug)
	form.Set("body", p.Body)
	form.Set("status", "draft")
	form.Set("page_type", "post")
	form.Set("base_revision", "1")
	for _, path := range []string{"/admin/snippets", edit, edit + "/delete"} {
		req := httptest.NewRequest("POST", "https://cms.test"+path+"?token=do-not-log", strings.NewReader(form.Encode()))
		req.RemoteAddr = "192.0.2.19:44555"
		req.Header.Set("X-Forwarded-For", "198.51.100.22")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, withUser(req, f.admin))
		if w.Code != 303 {
			t.Fatalf("%s returned %d", path, w.Code)
		}
		var ip, requestPath, metadata string
		err = f.db.QueryRow(`SELECT ip_address,request_url,metadata FROM events WHERE message LIKE 'Header and footer snippets %' AND user_id=? ORDER BY id DESC LIMIT 1`, f.admin.ID).Scan(&ip, &requestPath, &metadata)
		if err != nil || ip != "192.0.2.19" || requestPath != path || strings.Contains(metadata, "privateSource") || strings.Contains(metadata, "do-not-log") {
			t.Errorf("%s: unexpected client %q, path %q, metadata %q, error %v", path, ip, requestPath, metadata, err)
		}
	}
}

func TestSnippetAuditWithoutRequest(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	createDraftPage(t, f.db, f.admin.ID)
	ctx, q := t.Context(), store.New(f.db)
	p, err := q.GetPageBySlug(ctx, "draft-page")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.Exec("INSERT INTO page_snippets VALUES(?, 'saved', '', 1)", p.ID); err != nil {
		t.Fatal(err)
	}
	if err = pagewrite.DeleteFromQueries(ctx, q, p.ID); err != nil {
		t.Fatal(err)
	}
	var ip, path, metadata string
	err = f.db.QueryRow("SELECT ip_address,request_url,metadata FROM events WHERE message='Header and footer snippets deleted'").Scan(&ip, &path, &metadata)
	if err != nil || ip != "" || path != "" || !strings.Contains(metadata, `"source":"system"`) {
		t.Fatalf("background deletion %q %q %q %v", ip, path, metadata, err)
	}
}

func TestSnippetLoadFailure(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	createPublishedLanguagePage(t, f.db, "example", "en", f.admin.ID)
	if _, err := f.db.Exec("DROP TABLE site_snippets"); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	events := logging.NewEventLogHandler(slog.NewTextHandler(&logs, nil), f.db)
	previous := slog.Default()
	slog.SetDefault(slog.New(events))
	defer func() {
		slog.SetDefault(previous)
		if err := events.Close(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	for range 2 {
		w := f.request(t, store.User{}, "/example", nil, 200)
		assertSnippetNoStore(t, w)
		if !strings.Contains(w.Body.String(), "Published content") || strings.Contains(w.Body.String(), "site_snippets") {
			t.Fatal("public fallback failed")
		}
	}
	if err := events.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "loading public snippets") {
		t.Fatal("missing server diagnostic")
	}
	var count int
	if err := f.db.QueryRow("SELECT COUNT(*) FROM events WHERE message='loading public snippets'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed snippet reads queued %d database log events: %v", count, err)
	}
}

func TestStalePageSnippetForm(t *testing.T) {
	const savedHead = "<!-- saved head -->"
	const savedSummary = "Saved summary"
	const savedSchedule = "2035-01-02T15:04"
	for _, change := range []string{"module-disabled", "admin-demoted"} {
		t.Run(change, func(t *testing.T) {
			f := newSnippetFixture(t, "default")
			f.enable(t)
			form := snippetForm(savedHead, "saved footer", 0)
			form.Set("title", "Saved title")
			form.Set("slug", "stale-snippet-form")
			form.Set("status", "published")
			form.Set("page_type", "page")
			form.Set("language_code", "en")
			form.Set("summary", savedSummary)
			form.Set("scheduled_at", savedSchedule)
			f.request(t, f.admin, "/admin/pages", form, http.StatusSeeOther)

			ctx, q := t.Context(), store.New(f.db)
			before, err := q.GetPageBySlug(ctx, form.Get("slug"))
			if err != nil {
				t.Fatal(err)
			}
			path := fmt.Sprintf("/admin/pages/%d", before.ID)
			opened := f.request(t, f.admin, path, nil, http.StatusOK)
			loaded := recoveryFormValues(t, opened.Body.String(), path)
			if loaded.Get("snippet_version") != "1" || loaded.Get("snippet_head") != savedHead {
				t.Fatal("initial editor is missing the current snippet fields")
			}
			if loaded.Get("summary") != savedSummary || loaded.Get("scheduled_at") != savedSchedule {
				t.Fatal("initial editor did not display the stored summary and schedule")
			}
			if change == "module-disabled" {
				if err = f.registry.SetActive(snippets.Name, false); err != nil {
					t.Fatal(err)
				}
			} else if _, err = f.db.Exec(`UPDATE users SET role='editor' WHERE id=?`, f.admin.ID); err != nil {
				t.Fatal(err)
			}
			counts := func() (versions, events int) {
				t.Helper()
				if countErr := f.db.QueryRow(`SELECT (SELECT COUNT(*) FROM page_versions WHERE page_id=?), (SELECT COUNT(*) FROM events)`, before.ID).Scan(&versions, &events); countErr != nil {
					t.Fatal(countErr)
				}
				return versions, events
			}
			versions, events := counts()
			form.Set("base_revision", loaded.Get("base_revision"))
			form.Set("snippet_version", loaded.Get("snippet_version"))
			form.Set("snippet_head", "<!-- refused snippet edit -->")
			form.Set("title", "Retained title")
			form.Set("body", "<p>Retained body</p>")
			form.Set("status", "")
			form.Del("summary")
			form.Del("scheduled_at")
			omitted := f.request(t, f.admin, path, form, http.StatusForbidden)
			fallback := recoveryFormValues(t, omitted.Body.String(), path)
			if fallback.Get("summary") != savedSummary || fallback.Get("scheduled_at") != savedSchedule {
				t.Error("retry form lost stored values for omitted fields")
			}
			form.Set("summary", "")
			form.Set("scheduled_at", "")
			// Use the pre-demotion request identity so the transaction's live
			// role check is exercised even though the form gate sees an admin.
			w := f.request(t, f.admin, path, form, http.StatusForbidden)
			if !strings.Contains(w.Body.String(), "Snippet editing is no longer available. Nothing was saved.") || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("missing form-level error or no-store header")
			}
			retryStatus := recoveryPageStatus(t, w.Body.String())
			if retryStatus != "published" {
				t.Errorf("edit retry selected %q, want published", retryStatus)
			}
			form.Set("status", retryStatus)
			retained := recoveryFormValues(t, w.Body.String(), path)
			for _, field := range []string{"snippet_version", "snippet_head", "snippet_footer"} {
				if retained.Has(field) {
					t.Errorf("retry form contains stale field %s", field)
				}
				form.Del(field)
			}
			for _, field := range []string{"title", "body", "slug", "base_revision", "summary", "scheduled_at"} {
				if !retained.Has(field) || retained.Get(field) != form.Get(field) {
					t.Errorf("retry form lost %s: got %q, want %q", field, retained.Get(field), form.Get(field))
				}
				form.Set(field, retained.Get(field))
			}
			after, err := q.GetPageByID(ctx, before.ID)
			if err != nil || after.Title != before.Title || after.Body != before.Body || after.Revision != before.Revision ||
				after.Summary != before.Summary || after.ScheduledAt != before.ScheduledAt || after.Status != before.Status {
				t.Fatalf("refused save changed the page: %+v, %v", after, err)
			}
			f.check(t, before.ID, savedHead, "saved footer", 1)
			if gotVersions, gotEvents := counts(); gotVersions != versions || gotEvents != events+1 {
				t.Fatalf("refused saves should add one deduplicated event and no revision: %d/%d, want %d/%d", gotVersions, gotEvents, versions, events+1)
			}

			currentActor, err := q.GetUserByID(ctx, f.admin.ID)
			if err != nil {
				t.Fatal(err)
			}
			f.request(t, currentActor, path, form, http.StatusSeeOther)
			after, err = q.GetPageByID(ctx, before.ID)
			if err != nil || after.Title != form.Get("title") || after.Body != form.Get("body") || after.Revision != before.Revision+1 ||
				after.Summary != "" || after.ScheduledAt.Valid || after.Status != "published" {
				t.Fatalf("retry lost the page edits: %+v, %v", after, err)
			}
			f.check(t, before.ID, savedHead, "saved footer", 1)
		})
	}
}

func recoveryPageStatus(t *testing.T, markup string) string {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(markup))
	if err != nil {
		t.Fatal(err)
	}
	for node := range doc.Descendants() {
		value := nodeAttr(node, "data-tui-selectbox-value")
		if (value == "draft" || value == "published") && nodeAttr(node, "data-tui-selectbox-selected") == "true" {
			return value
		}
	}
	t.Fatal("recovery form has no selected page status")
	return ""
}

func TestSnippetRecoveryCoreTranslations(t *testing.T) {
	f := newSnippetFixture(t, "default")
	const key = "pages.snippets_unavailable"
	for _, tc := range []struct{ lang, want string }{
		{"en", "Snippet editing is no longer available. Nothing was saved. Save again to keep your page edits."},
		{"ru", "Редактирование фрагментов больше недоступно. Ничего не сохранено. Сохраните страницу ещё раз, чтобы применить правки."},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			if got := i18n.T(tc.lang, key); got != tc.want {
				t.Errorf("core catalog returned %q for %s", got, key)
			}
			form := snippetForm("<script>savedBeforeRestart()</script>", "", 1)
			req := httptest.NewRequest(http.MethodPost, "https://cms.test/admin/pages", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.AddCookie(&http.Cookie{Name: middleware.AdminLanguageCookieName, Value: tc.lang})
			w := httptest.NewRecorder()
			f.handler.ServeHTTP(w, withUser(req, f.admin))
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), tc.want) {
				t.Errorf("inactive-at-startup recovery form: status %d, translated alert missing", w.Code)
			}
		})
	}
}

func TestSnippetInvalidFragments(t *testing.T) {
	type fragmentCase struct{ name, raw string }
	forms := []fragmentCase{
		{"comment", "<!-- still open >"},
		{"closed-plaintext", "<plaintext>open</plaintext>"},
		{"self-closing-script", "<script/>"},
		{"unfinished-raw-end-tag", "<style></style "},
		{"document-html", "<HTML>"},
		{"document-head", "</head>"},
		{"document-body", `<body class="example">`},
		{"document-base", `<base href="/local/">`},
	}
	for _, tag := range []string{"script", "style", "textarea", "title", "xmp", "iframe", "noembed", "noframes", "noscript", "plaintext"} {
		forms = append(forms, fragmentCase{tag, "<" + tag + ">open"})
	}
	for _, tc := range forms {
		t.Run(tc.name, func(t *testing.T) {
			assertSnippetFieldRefused(t, tc.raw, "Close elements and comments")
		})
	}
}

func TestSnippetNULFormInput(t *testing.T) {
	assertSnippetFieldRefused(t, "<script\x00>retained text</script\x00>", "Remove any NUL bytes")
}

func TestSnippetRenderSkipsInvalidStoredFragments(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	pageID := createPublishedLanguagePage(t, f.db, "stored-snippets", "en", f.admin.ID)
	if _, err := f.db.Exec(`INSERT INTO site_snippets VALUES (1, ?, ?, 1)`,
		`<link rel="stylesheet" href="https://skipped.example.test/a.css"><template><!-- broken-head -->`, `<p>valid footer</p>`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO page_snippets VALUES (?, ?, ?, 1)`, pageID,
		`<script>validHead()</script>`, `<svg><!-- broken-footer -->`); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	events := logging.NewEventLogHandler(slog.NewTextHandler(&logs, nil), f.db)
	previous := slog.Default()
	slog.SetDefault(slog.New(events))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		if err := events.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	f.request(t, store.User{}, "/stored-snippets", nil, http.StatusOK)
	w := f.request(t, store.User{}, "/stored-snippets", nil, http.StatusOK)
	markup := w.Body.String()
	for _, want := range []string{"validHead()", "valid footer", "Published content", "</head>", "</body>"} {
		if !strings.Contains(markup, want) {
			t.Errorf("render lost %q", want)
		}
	}
	if strings.Contains(markup, "broken-head") || strings.Contains(markup, "broken-footer") ||
		strings.Contains(w.Header().Get("Content-Security-Policy"), "skipped.example.test") {
		t.Error("invalid fragment contributed markup or CSP sources")
	}
	const message = "skipping invalid stored snippet"
	if strings.Count(logs.String(), message) != 2 || !strings.Contains(logs.String(), "scope=site field=head") ||
		!strings.Contains(logs.String(), "scope=page field=footer") {
		t.Fatalf("expected one server diagnostic per skipped fragment: %s", logs.String())
	}
	if _, err := f.db.Exec(`UPDATE page_snippets SET footer=? WHERE page_id=?`, "<p>stored NUL\x00 text</p>", pageID); err != nil {
		t.Fatal(err)
	}
	if response := f.request(t, store.User{}, "/stored-snippets", nil, http.StatusOK); strings.Contains(response.Body.String(), "stored NUL") {
		t.Fatal("stored fragment containing a NUL was rendered")
	}
	if strings.Count(logs.String(), message) != 3 {
		t.Fatalf("expected a new diagnostic for a distinct invalid fragment: %s", logs.String())
	}
	if err := events.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM events WHERE message=?`, message).Scan(&count); err != nil || count != 0 {
		t.Fatalf("invalid snippets queued %d database log events: %v", count, err)
	}
}

func TestSnippetRenderStylesheetOriginLimit(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	pageID := createPublishedLanguagePage(t, f.db, "style-limit", "en", f.admin.ID)
	otherID := createPublishedLanguagePage(t, f.db, "other-style-limit", "en", f.admin.ID)
	const siteFooterOrigin = 16
	f.request(t, f.admin, "/admin/snippets", snippetForm(snippetStylesheets(0, 10), snippetStylesheets(siteFooterOrigin, siteFooterOrigin+1), 0), http.StatusSeeOther)
	// Simulate a stored field from outside the forms with an over-limit count.
	if _, err := f.db.Exec(`INSERT INTO page_snippets VALUES (?, ?, '', 1), (?, ?, '', 1)`,
		pageID, snippetStylesheets(5, 22), otherID, snippetStylesheets(5, 22)); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	f.request(t, store.User{}, "/style-limit", nil, http.StatusOK)
	w := f.request(t, store.User{}, "/style-limit", nil, http.StatusOK)
	policy := w.Header().Get("Content-Security-Policy")
	for i := range 22 {
		origin := fmt.Sprintf("https://styles-%02d.example.test", i)
		want := 0
		if i < 15 || i == siteFooterOrigin {
			want = 1
		}
		if got := strings.Count(policy, origin); got != want || !strings.Contains(w.Body.String(), origin) {
			t.Errorf("%s: got %d policy entries, want %d, with the link still in the HTML", origin, got, want)
		}
	}
	f.request(t, store.User{}, "/other-style-limit", nil, http.StatusOK)
	f.request(t, store.User{}, "/other-style-limit", nil, http.StatusOK)
	if strings.Count(logs.String(), "dropping snippet stylesheet origins above response limit") != 2 ||
		strings.Count(logs.String(), fmt.Sprintf("page_id=%d ", pageID)) != 1 ||
		strings.Count(logs.String(), fmt.Sprintf("page_id=%d ", otherID)) != 1 {
		t.Fatalf("expected one overflow diagnostic per page: %s", logs.String())
	}
}

func TestSnippetPageSaveAfterSiteBudgetGrows(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	ctx, q := t.Context(), store.New(f.db)
	pageID := createPublishedLanguagePage(t, f.db, "growing-site-budget", "en", f.admin.ID)
	page, err := q.GetPageByID(ctx, pageID)
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/admin/pages/%d", pageID)
	pageHead := snippetStylesheets(16, 17)
	form := snippetForm(pageHead, "", 0)
	form.Set("title", page.Title)
	form.Set("slug", page.Slug)
	form.Set("status", page.Status)
	form.Set("page_type", page.PageType)
	form.Set("base_revision", fmt.Sprint(page.Revision))
	f.request(t, f.admin, path, form, http.StatusSeeOther)
	f.request(t, f.admin, "/admin/snippets", snippetForm(snippetStylesheets(0, 16), "", 0), http.StatusSeeOther)

	readPage := func() store.Page {
		t.Helper()
		current, loadErr := q.GetPageByID(ctx, pageID)
		if loadErr != nil {
			t.Fatal(loadErr)
		}
		return current
	}
	audits := func() int {
		t.Helper()
		var count int
		if countErr := f.db.QueryRow(`SELECT COUNT(*) FROM events WHERE message LIKE 'Header and footer snippets %'`).Scan(&count); countErr != nil {
			t.Fatal(countErr)
		}
		return count
	}
	before := audits()
	form.Set("base_revision", fmt.Sprint(readPage().Revision))
	form.Set("title", "Title after site snippet edit")
	f.request(t, f.admin, path, form, http.StatusConflict)
	form.Set("snippet_version", "1")
	f.request(t, f.admin, path, form, http.StatusSeeOther)
	f.check(t, pageID, pageHead, "", 1)
	saved := readPage()
	if saved.Title != form.Get("title") || audits() != before {
		t.Fatal("title edit failed or unchanged snippets were audited")
	}

	form.Set("base_revision", fmt.Sprint(saved.Revision))
	form.Set("snippet_footer", snippetStylesheets(17, 18))
	refused := f.request(t, f.admin, path, form, http.StatusBadRequest)
	if !strings.Contains(refused.Body.String(), "Use at most 16 distinct stylesheet origins") {
		t.Fatal("over-budget footer did not show a stylesheet error")
	}
	f.check(t, pageID, pageHead, "", 1)
	if readPage().Revision != saved.Revision || audits() != before {
		t.Fatal("refused footer changed the page or added a snippet audit")
	}

	footer := snippetStylesheets(0, 1)
	form.Set("snippet_footer", footer)
	f.request(t, f.admin, path, form, http.StatusSeeOther)
	f.check(t, pageID, pageHead, footer, 2)
	if audits() != before+1 {
		t.Fatal("changed footer should add one snippet audit")
	}
}

func TestSnippetFieldStylesheetOriginLimit(t *testing.T) {
	assertSnippetFieldRefused(t, snippetStylesheets(0, 17), "Use at most 16 distinct stylesheet origins")
	f := newSnippetFixture(t, "default")
	f.enable(t)
	// Duplicates and links in inactive markup do not count toward the limit.
	field := snippetStylesheets(0, 16) + snippetStylesheets(0, 1) +
		"<template>" + snippetStylesheets(16, 17) + "</template>"
	f.request(t, f.admin, "/admin/snippets", snippetForm(field, "", 0), http.StatusSeeOther)
	f.check(t, 0, field, "", 1)
}

func TestSnippetCombinedStylesheetSaveLimits(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limit  int
		origin func(int) string
	}{
		{"count", 16, func(i int) string { return fmt.Sprintf("https://styles-%02d.example.test", i) }},
		{"bytes", 8, longSnippetOrigin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSnippetFixture(t, "default")
			f.enable(t)
			links := func(start, end int) string {
				var out strings.Builder
				for i := start; i < end; i++ {
					fmt.Fprintf(&out, `<link rel="stylesheet" href="%s/main.css">`, tc.origin(i))
				}
				return out.String()
			}
			const message = "Use at most 16 distinct stylesheet origins and 2048 bytes"
			const sitePath = "/admin/snippets"
			siteHead := links(0, tc.limit-3)
			tooManySite := snippetForm(siteHead, links(tc.limit-3, tc.limit+1), 0)
			w := f.request(t, f.admin, sitePath, tooManySite, http.StatusBadRequest)
			if !strings.Contains(w.Body.String(), message) {
				t.Error("site form did not explain the combined limit")
			}
			f.check(t, 0, "", "", 0)
			f.request(t, f.admin, sitePath, snippetForm(siteHead, links(tc.limit-3, tc.limit-2), 0), http.StatusSeeOther)

			ctx, q := t.Context(), store.New(f.db)
			pageID := createPublishedLanguagePage(t, f.db, "stylesheet-budget", "en", f.admin.ID)
			page, err := q.GetPageByID(ctx, pageID)
			if err != nil {
				t.Fatal(err)
			}
			path := fmt.Sprintf("/admin/pages/%d", pageID)
			head, footer := links(tc.limit-3, tc.limit-1), links(tc.limit-1, tc.limit+1)
			form := snippetForm(head, footer, 0)
			form.Set("title", "Retain stylesheet edit")
			form.Set("slug", page.Slug)
			form.Set("status", page.Status)
			form.Set("page_type", page.PageType)
			form.Set("language_code", page.LanguageCode)
			form.Set("base_revision", fmt.Sprint(page.Revision))
			w = f.request(t, f.admin, path, form, http.StatusBadRequest)
			markup := w.Body.String()
			retained := recoveryFormValues(t, markup, path)
			if !strings.Contains(markup, message) || strings.Count(markup, `aria-invalid="true"`) != 1 ||
				retained.Get("snippet_head") != head || retained.Get("snippet_footer") != footer {
				t.Fatal("page form did not retain both fields and show one error")
			}
			after, err := q.GetPageByID(ctx, pageID)
			if err != nil || after.Title != page.Title || after.Revision != page.Revision {
				t.Fatalf("invalid stylesheet save changed the page: %+v, %v", after, err)
			}
			f.check(t, pageID, "", "", 0)
			form.Set("snippet_footer", links(tc.limit-1, tc.limit))
			f.request(t, f.admin, path, form, http.StatusSeeOther)
			f.check(t, pageID, head, form.Get("snippet_footer"), 1)
			w = f.request(t, store.User{}, "/stylesheet-budget", nil, http.StatusOK)
			policy := w.Header().Get("Content-Security-Policy")
			for i := range tc.limit {
				if strings.Count(policy, tc.origin(i)) != 1 {
					t.Errorf("missing or repeated origin %d in %s", i, policy)
				}
			}
		})
	}
}

func TestSnippetRenderStylesheetByteLimit(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	pageID := createPublishedLanguagePage(t, f.db, "stylesheet-bytes", "en", f.admin.ID)
	var head strings.Builder
	// A stored record may predate the save-time checks.
	oversizeHost := "https://" + strings.Repeat("a", 64) + ".test"
	fmt.Fprintf(&head, `<link rel="stylesheet" href="%s/style.css">`, oversizeHost)
	for i := range 9 {
		fmt.Fprintf(&head, `<link rel="stylesheet" href="%s/style.css">`, longSnippetOrigin(i))
	}
	if _, err := f.db.Exec(`INSERT INTO page_snippets VALUES (?, ?, '', 1)`, pageID, head.String()); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	f.request(t, store.User{}, "/stylesheet-bytes", nil, http.StatusOK)
	w := f.request(t, store.User{}, "/stylesheet-bytes", nil, http.StatusOK)
	policy := w.Header().Get("Content-Security-Policy")
	if strings.Contains(policy, oversizeHost) || strings.Contains(policy, longSnippetOrigin(8)) ||
		!strings.Contains(w.Body.String(), oversizeHost) || !strings.Contains(w.Body.String(), longSnippetOrigin(8)) {
		t.Fatal("over-limit origins must remain in HTML and be excluded from style-src")
	}
	for i := range 8 {
		if strings.Count(policy, longSnippetOrigin(i)) != 1 {
			t.Errorf("origin %d did not fit the byte budget", i)
		}
	}
	if strings.Count(logs.String(), "dropping snippet stylesheet origins above response limit") != 1 ||
		!strings.Contains(logs.String(), `reason="header bytes"`) {
		t.Fatalf("expected one byte-limit warning across requests: %s", logs.String())
	}
}

// Each origin costs 256 bytes in style-src, including its leading space.
func longSnippetOrigin(i int) string {
	label := strings.Repeat("b", 61)
	return fmt.Sprintf("https://%02d%s.%s.%s.%s", i, strings.Repeat("a", 59), label, label, label)
}

func assertSnippetFieldRefused(t *testing.T, raw, message string) {
	t.Helper()
	f := newSnippetFixture(t, "default")
	f.enable(t)
	createDraftPage(t, f.db, f.admin.ID)
	q := store.New(f.db)
	page, err := q.GetPageBySlug(t.Context(), "draft-page")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/admin/snippets", fmt.Sprintf("/admin/pages/%d", page.ID)} {
		for _, field := range []string{"snippet_head", "snippet_footer"} {
			form := snippetForm("<!-- keep head -->", "keep footer", 0)
			form.Set("title", "Retained title")
			form.Set("body", "Retained page body")
			form.Set("slug", page.Slug)
			form.Set("page_type", page.PageType)
			form.Set("status", page.Status)
			form.Set("base_revision", fmt.Sprint(page.Revision))
			form.Set(field, raw)
			w := f.request(t, f.admin, path, form, http.StatusBadRequest)
			body := w.Body.String()
			if !strings.Contains(body, message) {
				t.Fatalf("missing validation message on %s", path)
			}
			retained := recoveryFormValues(t, body, path)
			for _, name := range []string{"snippet_head", "snippet_footer"} {
				// The HTML parser represents a literal NUL in a textarea as U+FFFD.
				if retained.Get(name) != strings.ReplaceAll(form.Get(name), "\x00", "\uFFFD") {
					t.Fatalf("%s lost %s", path, name)
				}
			}
			doc, parseErr := html.Parse(strings.NewReader(body))
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			var invalid []string
			for node := range doc.Descendants() {
				if node.Data == "textarea" && nodeAttr(node, "aria-invalid") == "true" {
					invalid = append(invalid, nodeAttr(node, "name"))
				}
			}
			if len(invalid) != 1 || invalid[0] != field {
				t.Fatalf("%s marked %v invalid, want only %s", path, invalid, field)
			}
			if path != "/admin/snippets" && (retained.Get("title") != form.Get("title") || retained.Get("body") != form.Get("body") ||
				!strings.Contains(body, `class="collapsible-section" open`)) {
				t.Fatal("page form lost edits or hid field errors")
			}
		}
	}
	current, err := q.GetPageByID(t.Context(), page.ID)
	if err != nil || current.Revision != page.Revision || current.Title != page.Title {
		t.Fatalf("refused inputs changed the page: %+v, %v", current, err)
	}
	f.check(t, 0, "", "", 0)
	f.check(t, page.ID, "", "", 0)
}

func snippetStylesheets(start, end int) string {
	var out strings.Builder
	for i := start; i < end; i++ {
		fmt.Fprintf(&out, `<link rel="stylesheet" href="https://styles-%02d.example.test/main.css">`, i)
	}
	return out.String()
}
