// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/olegiv/ocms-go/internal/logging"
	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/modules/snippets"
)

func TestSnippetPageFormRerendersLinkToSavedPreview(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	form := snippetForm("<!-- original -->", "", 0)
	form.Set("title", "Saved page")
	form.Set("slug", "saved-preview-link")
	form.Set("status", "published")
	f.request(t, f.admin, "/admin/pages", form, http.StatusSeeOther)
	q := store.New(f.db)
	saved, err := q.GetPageBySlug(t.Context(), form.Get("slug"))
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/admin/pages/%d", saved.ID)
	staleRevision := saved.Revision
	form.Set("base_revision", fmt.Sprint(staleRevision))
	form.Set("snippet_version", "1")
	form.Set("title", "Latest saved page")
	f.request(t, f.admin, path, form, http.StatusSeeOther)
	saved, err = q.GetPageByID(t.Context(), saved.ID)
	if err != nil || saved.Revision <= staleRevision {
		t.Fatalf("could not advance the page revision: %d, %v", saved.Revision, err)
	}
	form.Set("base_revision", fmt.Sprint(saved.Revision))
	for _, tc := range []struct {
		name, key, value string
		actor            store.User
		status           int
	}{
		{"page validation", "title", "", f.admin, http.StatusOK},
		{"snippet validation", "snippet_head", "<script>incomplete", f.admin, http.StatusBadRequest},
		{"snippet recovery", "title", "Submitted edit", f.editor, http.StatusForbidden},
		{"snippet conflict", "snippet_version", "0", f.admin, http.StatusConflict},
		{"page revision conflict", "base_revision", fmt.Sprint(staleRevision), f.admin, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posted, parseErr := url.ParseQuery(form.Encode())
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			posted.Set(tc.key, tc.value)
			body := f.request(t, tc.actor, path, posted, tc.status).Body.String()
			assertSavedPreviewLink(t, body, saved)
		})
	}
}

func assertSavedPreviewLink(t *testing.T, markup string, saved store.Page) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(markup))
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("/%s/preview/pages/%d/revisions/%d", saved.LanguageCode, saved.ID, saved.Revision)
	for node := range doc.Descendants() {
		if node.Data != "a" || nodeAttr(node, "target") != "_blank" {
			continue
		}
		for child := range node.Descendants() {
			if child.Type == html.TextNode && strings.TrimSpace(child.Data) == "Preview" {
				if got := nodeAttr(node, "href"); got != want {
					t.Fatalf("Preview linked to %q, want %q", got, want)
				}
				return
			}
		}
	}
	t.Fatal("ordinary Preview button missing")
}

func TestSnippetPublicVisibilityAtRenderTime(t *testing.T) {
	for _, state := range []string{"draft", "scheduled"} {
		t.Run(state, func(t *testing.T) {
			f := newSnippetFixture(t, "default")
			f.enable(t)
			const slug = "publication-race"
			const published = "<!-- published snippet -->"
			const unpublished = "<!-- unpublished snippet -->"
			const site = "<!-- site snippet -->"
			form := snippetForm(published, "", 0)
			form.Set("title", "Publication race")
			form.Set("slug", slug)
			form.Set("status", "published")
			f.request(t, f.admin, "/admin/pages", form, http.StatusSeeOther)
			f.request(t, f.admin, "/admin/snippets", snippetForm(site, "", 0), http.StatusSeeOther)
			if got := f.request(t, store.User{}, "/"+slug, nil, http.StatusOK).Body.String(); !strings.Contains(got, published) || !strings.Contains(got, site) {
				t.Fatal("public page is missing published or site snippets")
			}

			// Resolve while public, then commit the actual page form's unpublish
			// and snippet edit before the in-flight request tries to inject them.
			q := store.New(f.db)
			resolved, err := q.GetPublishedPageBySlugAndLanguage(t.Context(), store.GetPublishedPageBySlugAndLanguageParams{Slug: slug, LanguageCode: "en"})
			if err != nil {
				t.Fatal(err)
			}
			path := fmt.Sprintf("/admin/pages/%d", resolved.ID)
			form.Set("base_revision", fmt.Sprint(resolved.Revision))
			form.Set("status", "draft")
			form.Set("snippet_version", "1")
			form.Set("snippet_head", unpublished)
			if state == "scheduled" {
				form.Set("scheduled_at", time.Now().Add(time.Hour).Format("2006-01-02T15:04"))
			}
			f.request(t, f.admin, path, form, http.StatusSeeOther)
			current, err := q.GetPageByID(t.Context(), resolved.ID)
			if err != nil || current.Status != "draft" || current.ScheduledAt.Valid != (state == "scheduled") {
				t.Fatalf("page state after save: status=%s scheduled=%v, %v", current.Status, current.ScheduledAt, err)
			}
			doc := []byte("<html><head></head><body>Already resolved</body></html>")
			body, _, err := snippets.InjectPublic(t.Context(), f.db, doc, resolved.ID, "token")
			if err != nil || !strings.Contains(string(body), site) || strings.Contains(string(body), unpublished) || strings.Contains(string(body), published) {
				t.Fatalf("in-flight public render: %s, %v", body, err)
			}
			body = f.request(t, f.admin, path+"/preview-with-snippets", url.Values{}, http.StatusOK).Body.Bytes()
			if !strings.Contains(string(body), unpublished) || !strings.Contains(string(body), site) {
				t.Fatal("interactive preview is missing the current page or site snippet")
			}
		})
	}
}

func TestSnippetInteractivePreviewUsesPublicBase(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	const head = `<script type="module">import "./helper.js";</script><style>.hero{background:url(./hero.png)}</style>` +
		`<link rel="stylesheet" href="https://styles.test/a.css">`
	const footer = `<img src="%2e/../logo.png"><a href="#anchor">Snippet link</a>`
	const pageBody = `<base href="/from-page/"><p id="anchor"><a href="./next">Page link</a></p>`
	headWithNonce := func(nonce string) string {
		return strings.Replace(head, `<script type="module">`, `<script type="module" nonce="`+nonce+`">`, 1)
	}
	f.request(t, f.admin, "/admin/snippets", snippetForm(head, footer, 0), http.StatusSeeOther)
	createTestLanguage(t, f.db, "fr", true)
	q := store.New(f.db)
	for _, tc := range []struct {
		name, slug, language, publicPath string
	}{
		{"default language", "assets", "en", "/assets"},
		{"translated", "translated-assets", "fr", "/fr/translated-assets"},
		{"no public path", "Legacy Slug", "en", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := createPublishedLanguagePage(t, f.db, tc.slug, tc.language, f.admin.ID)
			if _, err := f.db.ExecContext(t.Context(), "UPDATE pages SET body=? WHERE id=?", pageBody, id); err != nil {
				t.Fatal(err)
			}
			page, err := q.GetPageByID(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			recordFrontendFixture(t, f.db, page)
			path := fmt.Sprintf("/admin/pages/%d/preview-with-snippets", id)
			w := f.request(t, f.admin, path, url.Values{}, http.StatusOK)
			assertPreviewBase(t, w, tc.publicPath)

			sessionPath := fmt.Sprintf("/preview/pages/%d/revisions/%d", id, page.Revision)
			ordinary := f.request(t, f.admin, sessionPath, nil, http.StatusOK)
			assertPreviewBase(t, ordinary, "")
			wantCSP := snippetCSPDirectives(t, ordinary)
			if wantCSP["script-src"] != "'none'" || wantCSP["style-src"] != "'self' 'unsafe-inline'" {
				t.Fatalf("unexpected ordinary preview policy: %v", wantCSP)
			}
			nonce := snippetResponseNonce(t, w)
			wantCSP["script-src"] = "'nonce-" + nonce + "'"
			wantCSP["style-src"] += " https://styles.test"
			if tc.publicPath != "" {
				wantCSP["base-uri"] = "'self'"
			}
			if got := snippetCSPDirectives(t, w); !maps.Equal(got, wantCSP) {
				t.Errorf("interactive CSP = %v, want %v", got, wantCSP)
			}
			for _, markup := range []string{
				headWithNonce(nonce),
				footer,
				`<a href="./next" rel="noopener noreferrer nofollow">Page link</a>`,
			} {
				if !strings.Contains(w.Body.String(), markup) {
					t.Errorf("preview lost original relative markup %q", markup)
				}
			}
		})
	}

	public := f.request(t, store.User{}, "/assets", nil, http.StatusOK)
	assertDocumentBase(t, public.Body.String(), "")
	nonce := snippetResponseNonce(t, public)
	for _, expected := range []string{headWithNonce(nonce), footer} {
		if !strings.Contains(public.Body.String(), expected) {
			t.Errorf("public fragment changed: %s", expected)
		}
	}
}

func assertPreviewBase(t *testing.T, response *httptest.ResponseRecorder, wantPath string) {
	t.Helper()
	assertDocumentBase(t, response.Body.String(), wantPath)
	wantPolicy := "'none'"
	if wantPath != "" {
		wantPolicy = "'self'"
	}
	if got := snippetCSPDirectives(t, response)["base-uri"]; got != wantPolicy {
		t.Errorf("CSP base-uri = %q, want %q", got, wantPolicy)
	}
}

func assertDocumentBase(t *testing.T, markup, wantPath string) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(markup))
	if err != nil {
		t.Fatal(err)
	}
	var bases []*html.Node
	for node := range doc.Descendants() {
		if node.Type == html.ElementNode && node.Data == "base" {
			bases = append(bases, node)
		}
	}
	if wantPath == "" {
		if len(bases) != 0 {
			t.Fatalf("found %d base elements, want none", len(bases))
		}
		return
	}
	if len(bases) != 1 {
		t.Fatalf("found %d base elements, want exactly one", len(bases))
	}
	base := bases[0]
	if base.Parent.Data != "head" || base.Parent.FirstChild != base || nodeAttr(base, "href") != wantPath {
		t.Fatalf("base href = %q under <%s>, want %q as first child of <head>", nodeAttr(base, "href"), base.Parent.Data, wantPath)
	}
}

func snippetCSPDirectives(t *testing.T, response *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	policy := response.Header().Get("Content-Security-Policy")
	directives := make(map[string]string)
	for part := range strings.SplitSeq(policy, ";") {
		name, sources, _ := strings.Cut(strings.TrimSpace(part), " ")
		if _, duplicate := directives[name]; name == "" || duplicate {
			t.Fatalf("invalid or repeated CSP directive %q in %q", part, policy)
		}
		directives[name] = sources
	}
	return directives
}

func snippetResponseNonce(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	policy := snippetCSPDirectives(t, response)["script-src"]
	nonce := regexp.MustCompile(`'nonce-([^']+)'`).FindStringSubmatch(policy)
	if len(nonce) != 2 {
		t.Fatalf("document has no CSP nonce: %s", policy)
	}
	return nonce[1]
}

func TestInactiveSnippetSettingsPostRecordsSecurityWarning(t *testing.T) {
	f := newSnippetFixture(t, "default")
	f.enable(t)
	if err := f.registry.SetActive(snippets.Name, false); err != nil {
		t.Fatal(err)
	}
	q := store.New(f.db)
	securityEvents := func() []store.Event {
		t.Helper()
		events, err := q.ListEventsByCategory(t.Context(), store.ListEventsByCategoryParams{
			Category: model.EventCategorySecurity, Limit: 2,
		})
		if err != nil {
			t.Fatal(err)
		}
		return events
	}
	checkRedirect := func(form url.Values) {
		t.Helper()
		w := f.request(t, f.admin, "/admin/snippets", form, http.StatusSeeOther)
		if location := w.Header().Get("Location"); location != "/admin/modules" {
			t.Fatalf("inactive settings redirect = %q, want /admin/modules", location)
		}
	}
	checkRedirect(nil)
	if got := securityEvents(); len(got) != 0 {
		t.Fatalf("inactive settings GET recorded %d Security events, want none", len(got))
	}

	// A repeated POST must use the same denial-log dedupe as other refusals.
	form := snippetForm("<!-- site head -->", "", 0)
	for attempt := 1; attempt <= 2; attempt++ {
		checkRedirect(form)
		got := securityEvents()
		if len(got) != 1 {
			t.Fatalf("after POST %d, got %d Security events, want 1", attempt, len(got))
		}
		var meta struct {
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(got[0].Metadata), &meta); err != nil {
			t.Fatal(err)
		}
		if got[0].Level != model.EventLevelWarning || meta.Reason != "snippet_save_forbidden" {
			t.Errorf("inactive settings POST recorded level %q and reason %q, want warning and snippet_save_forbidden", got[0].Level, meta.Reason)
		}
	}
}

func TestSnippetRefusalsRecordSecurityEvents(t *testing.T) {
	f := newSnippetFixture(t, "default")
	eventLog := logging.NewEventLogHandler(slog.NewTextHandler(io.Discard, nil), f.db)
	previous := slog.Default()
	slog.SetDefault(slog.New(eventLog))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		if err := eventLog.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	createDraftPage(t, f.db, f.admin.ID)
	page, err := store.New(f.db).GetPageBySlug(t.Context(), "draft-page")
	if err != nil {
		t.Fatal(err)
	}
	pagePath := fmt.Sprintf("/admin/pages/%d", page.ID)
	const sitePath = "/admin/snippets"
	const private = "privateSnippetText"
	const client = "192.0.2.19"
	form := snippetForm("<!-- "+private+" -->", "", 0)
	form.Set("title", page.Title)
	form.Set("slug", page.Slug)
	form.Set("status", page.Status)
	form.Set("base_revision", fmt.Sprint(page.Revision))

	submit := func(actor store.User, path string, values url.Values, want int) {
		t.Helper()
		method := http.MethodPost
		if values == nil {
			method = http.MethodGet
		}
		req := httptest.NewRequest(method, "https://cms.test"+path+"?token=ignored", strings.NewReader(values.Encode()))
		req.RemoteAddr = client + ":44555"
		req.Header.Set("X-Forwarded-For", "198.51.100.22")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, withUser(req, actor))
		if w.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %.300s", method, path, w.Code, want, w.Body.String())
		}
	}

	const denied = "Header and footer snippets access denied"
	count := func(message string, want int) {
		t.Helper()
		var got int
		if countErr := f.db.QueryRow("SELECT COUNT(*) FROM events WHERE message=?", message).Scan(&got); countErr != nil || got != want {
			t.Fatalf("%q events: got %d, want %d, error %v", message, got, want, countErr)
		}
	}
	check := func(n int, actor store.User, path, reason string, pageID int64) {
		t.Helper()
		count(denied, n)
		var userID int64
		var category, level, ip, urlPath, metadata string
		queryErr := f.db.QueryRow(`SELECT user_id,category,level,ip_address,request_url,metadata
			FROM events WHERE message=? ORDER BY id DESC LIMIT 1`, denied).Scan(&userID, &category, &level, &ip, &urlPath, &metadata)
		if queryErr != nil || userID != actor.ID || category != model.EventCategorySecurity ||
			level != model.EventLevelWarning || ip != client || urlPath != path {
			t.Fatalf("denial event: user=%d category=%q level=%q ip=%q path=%q error=%v", userID, category, level, ip, urlPath, queryErr)
		}
		var meta struct {
			Role   string `json:"user_role"`
			Reason string `json:"reason"`
			PageID *int64 `json:"page_id"`
		}
		if decodeErr := json.Unmarshal([]byte(metadata), &meta); decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if meta.Role != actor.Role || meta.Reason != reason || (pageID == 0 && meta.PageID != nil) ||
			(pageID != 0 && (meta.PageID == nil || *meta.PageID != pageID)) ||
			strings.Contains(metadata, private) || strings.Contains(metadata, "token") {
			t.Errorf("denial event metadata: %s", metadata)
		}
	}

	submit(f.editor, sitePath, nil, http.StatusForbidden)
	check(1, f.editor, sitePath, "admin_role_required", 0)
	f.enable(t)
	submit(f.editor, sitePath, form, http.StatusForbidden)
	count(denied, 1)

	submit(f.editor, pagePath, form, http.StatusForbidden)
	check(2, f.editor, pagePath, "snippet_edit_unavailable", page.ID)
	submit(f.editor, pagePath, form, http.StatusForbidden)
	count(denied, 2)

	submit(f.admin, sitePath, form, http.StatusSeeOther)
	submit(f.admin, sitePath, form, http.StatusConflict)
	const updated = "Header and footer snippets updated"
	count(updated, 1)
	submit(f.admin, sitePath, snippetForm("<script>incomplete", "", 1), http.StatusBadRequest)
	form.Set("snippet_version", "1")
	submit(f.admin, pagePath, form, http.StatusConflict)
	form.Set("snippet_version", "0")
	form.Set("snippet_head", "<script>incomplete")
	submit(f.admin, pagePath, form, http.StatusBadRequest)
	form.Set("snippet_head", "<!-- "+private+" -->")
	count(updated, 1)
	count(denied, 2)

	// The request has its original admin identity while the transaction
	// observes the administrator's new role.
	if _, err = f.db.Exec("UPDATE users SET role='editor' WHERE id=?", f.admin.ID); err != nil {
		t.Fatal(err)
	}
	submit(f.admin, pagePath, form, http.StatusForbidden)
	check(3, f.admin, pagePath, "snippet_save_forbidden", page.ID)
	submit(f.admin, sitePath, form, http.StatusForbidden)
	check(4, f.admin, sitePath, "snippet_save_forbidden", 0)
	count(updated, 1)
	if err = eventLog.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	count("access denied", 0)
}
