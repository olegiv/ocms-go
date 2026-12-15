// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package snippets

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/net/html/atom"
	"modernc.org/sqlite"

	"github.com/olegiv/ocms-go/internal/store"
)

func TestPublicSnippetPublicationPredicateMatchesGetPublishedPageByID(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "internal", "store", "queries", "pages.sql"))
	if err != nil {
		t.Fatal(err)
	}
	_, named, found := strings.Cut(string(source), "-- name: GetPublishedPageByID :one")
	if !found {
		t.Fatal("GetPublishedPageByID is missing from pages.sql")
	}
	statement, _, _ := strings.Cut(named, ";")
	_, want, found := strings.Cut(strings.Join(strings.Fields(statement), " "), " WHERE ")
	if !found {
		t.Fatal("GetPublishedPageByID has no WHERE clause")
	}
	_, predicate, found := strings.Cut(strings.Join(strings.Fields(publishedSnippetPage), " "), " WHERE ")
	if !found {
		t.Fatal("the public snippets page check has no WHERE clause")
	}
	if got := strings.Replace(predicate, "p.page_id", "?", 1); got != want {
		t.Fatalf("public snippets page predicate = %q, GetPublishedPageByID predicate = %q", got, want)
	}
}

func TestInjectPublicReadsOnlyPagePublicationColumns(t *testing.T) {
	db, err := store.NewDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	ctx := t.Context()
	_, err = db.ExecContext(ctx, `
		CREATE TABLE pages (id INTEGER PRIMARY KEY, status TEXT, body TEXT);
		CREATE TABLE modules (name TEXT PRIMARY KEY, is_active INTEGER);
		INSERT INTO pages VALUES (1, 'published', 'page body');
		INSERT INTO modules VALUES (?, 1);`, Name)
	if err != nil {
		t.Fatal(err)
	}
	if err = New().Migrations()[0].Up(db); err != nil {
		t.Fatal(err)
	}
	const snippet = "<!-- page snippet -->"
	if _, err = db.ExecContext(ctx, `INSERT INTO page_snippets VALUES (1, ?, '', 1)`, snippet); err != nil {
		t.Fatal(err)
	}

	// The in-memory store keeps a single connection. Install the authorizer
	// after setup, then return the connection to the pool for InjectPublic.
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	authErr := conn.Raw(func(driverConn any) error {
		authorizer, ok := driverConn.(sqlite.AuthorizerRegisterer)
		if !ok {
			return errors.New("SQLite connection does not support an authorizer")
		}
		return authorizer.RegisterAuthorizer(func(action sqlite.AuthorizerActionCode, table, column, _, _ string) sqlite.AuthorizerReturnCode {
			if action == sqlite.AuthTransaction || (action == sqlite.AuthRead && table == "pages" && column != "id" && column != "status") {
				return sqlite.AuthorizerDeny
			}
			return sqlite.AuthorizerOK
		})
	})
	if err = errors.Join(authErr, conn.Close()); err != nil {
		t.Fatal(err)
	}
	body, _, err := InjectPublic(ctx, db, []byte("<head></head><body></body>"), 1, "nonce")
	if err != nil || !strings.Contains(string(body), snippet) {
		t.Fatalf("public snippet injection = %s, %v", body, err)
	}
}

func TestInsertEmptyDocument(t *testing.T) {
	site := Values{Head: `<link rel="stylesheet" href="https://cdn.example.org/a.css">`, Footer: "footer"}
	body, origins := storedFragments.insert(t.Context(), nil, site, Values{}, "token", 0)
	if len(body) != 0 || len(origins) != 0 {
		t.Fatalf("empty document yielded body %q and origins %v", body, origins)
	}
}

func TestInsertOnlyRewritesTrustedFragments(t *testing.T) {
	const original = `<html><head><!-- </head> --><script>let a="</head>";</script></HEAD><body><p hx-get="/">public</p><script>document.body.textContent="</body>"</script></body></html>`
	site := Values{Head: `<SCRIPT nonce="stale" nonce="other" defer async integrity="sha384-test" crossorigin="anonymous" referrerpolicy="no-referrer" type="module" src="https://example.test/js?a=1&amp;b=2"></SCRIPT>`,
		Footer: `<div hx-nonce="old" data-hx-nonce="old" data-hx-post="/submit"><button hx-on:click="go()" onclick="warn()">go</button></div>`}
	page := Values{Head: `<script>if (1 < 2 && true) { window.msg = "{{.Page}}\n"; }</script>`,
		Footer: `<!-- <script> -->page-end`}
	body, origins := storedFragments.insert(t.Context(), []byte(original), site, page, "xyz+/", 1)
	s := string(body)
	if len(origins) != 0 || strings.Contains(s, "stale") || strings.Contains(s, "old") || strings.Count(s, `nonce="xyz+/"`) != 4 || strings.Count(s, `hx-nonce="xyz+/"`) != 2 {
		t.Fatalf("wrong nonce or policy: %v %s", origins, s)
	}
	for _, want := range []string{`<script>let a="</head>";</script><script`, `<p hx-get="/">public</p><script>document.body.textContent="</body>"</script><div`,
		`defer`, `async`, `integrity="sha384-test"`, `crossorigin="anonymous"`, `referrerpolicy="no-referrer"`, `type="module"`, `src="https://example.test/js?a=1&amp;b=2"`, `if (1 < 2 && true) { window.msg = "{{.Page}}\n"; }`, `onclick="warn()"`,
		"</script>\n</HEAD>", "<!-- <script> -->page-end\n</body>"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %s", want, s)
		}
	}
}

func TestInsertSnippetsWithForeignContent(t *testing.T) {
	const (
		headOpen   = `<!doctype html><html><head><title>Layout</title>`
		bodyOpen   = `</head><body>`
		bodyClose  = `<p>after</p>`
		end        = `</body></html>`
		siteHead   = `<!-- site head -->`
		siteFooter = `<!-- site footer -->`
		pageFooter = `<!-- page footer -->`
	)
	for _, tc := range []struct {
		name, markup string
	}{
		{"SVG self-closing title", `<svg><title/></svg>`},
		{"SVG self-closing style", `<svg><style/></svg>`},
		{"SVG self-closing script", `<svg><script/></svg>`},
		{"SVG title", `<svg><title>x</title></svg>`},
		{"nested SVG", `<svg><svg><title/></svg><g><style/></g></svg>`},
		{"MathML identifier", `<math><mi>x</mi></math>`},
		{"MathML text integration", `<math><mtext><style>p{content:"<script>"}</style></mtext><style/></math>`},
		{"MathML HTML annotation", `<math><annotation-xml encoding="Application/XHTML+XML"><style>p{content:"<script>"}</style></annotation-xml><title/></math>`},
		{"MathML non-HTML annotation", `<math><annotation-xml encoding="application/xml"><style/></annotation-xml></math>`},
		{"SVG foreignObject", `<svg><foreignObject><style>p{}</style></foreignObject></svg>`},
		{"SVG foreignObject raw text", `<svg><foreignObject><style>p{content:"</foreignObject><script>"}</style></foreignObject><style/></svg>`},
		{"SVG title with HTML title", `<svg><title><title>&lt;Icon&gt;</title><style>p{content:"<script>"}</style></title><style/></svg>`},
		{"SVG followed by HTML script", `<svg><title/></svg><script>let a="</body><svg><title/>";</script>`},
		{"self-closing SVG followed by HTML script", `<svg/><script>let a="</body><plaintext>";</script>`},
		{"SVG CDATA", `<svg><style><![CDATA[> </svg><plaintext>]]></style></svg>`},
		{"HTML only", `<p data-text="</body>">x</p><script>let a="</body><plaintext>";</script>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := headOpen + bodyOpen + tc.markup + bodyClose + end
			site := Values{Head: siteHead, Footer: siteFooter}
			page := Values{Footer: pageFooter}
			got, origins := storedFragments.insert(t.Context(), []byte(doc), site, page, "token", 1)
			want := headOpen + siteHead + "\n" + bodyOpen + tc.markup + bodyClose + siteFooter + "\n" + pageFooter + "\n" + end
			if string(got) != want || len(origins) != 0 {
				t.Fatalf("inserted document = %q, origins %v; want %q with no origins", got, origins, want)
			}
		})
	}
}

func TestStylesheetOrigins(t *testing.T) {
	var site Values
	for _, href := range []string{"https://CDN.example.org/a.css?version=2", "https://cdn.example.org/b.css", "https://other.test:8443/x.css", "https://*.bad.test/x", "https://user@bad.test/s", "http://bad.test", "//bad.test", "/local", "https://bad.test:99999/s", "https://bad.test;script-src", "https://bad.test,%20x/"} {
		site.Head += `<link rel="alternate StyleSheet" href="` + href + `">`
	}
	site.Footer = `<link rel="icon" href="https://icon.test"><link rel="stylesheet" href="/a" href="https://duplicate.test"><link rel="icon" rel="stylesheet" href="https://duplicate.test"><script>let x='<link rel="stylesheet" href="https://js.test">'</script>`
	_, origins := storedFragments.insert(t.Context(), []byte("<HEAD></HEAD><body></body>"), site, Values{}, "token", 0)
	if !slices.Equal(origins, []string{"https://cdn.example.org", "https://other.test:8443"}) {
		t.Fatalf("unexpected stylesheet policy: %v", origins)
	}
	_, origins = storedFragments.insert(t.Context(), []byte("<body></body>"), site, Values{}, "token", 0)
	if len(origins) != 0 {
		t.Fatal("authorized a stylesheet that was not emitted")
	}
}

func TestStylesheetBudgetPrioritizesSiteOrigins(t *testing.T) {
	const pageOrigin = "https://page.example.test"
	const pageHead = `<link rel="stylesheet" href="` + pageOrigin + `/page.css">`
	const siteOriginCount = 16
	var siteOrigins, siteLinks [siteOriginCount]string
	for i := range siteOrigins {
		siteOrigins[i] = fmt.Sprintf("https://site-%d.example.test", i)
		siteLinks[i] = `<link rel="stylesheet" href="` + siteOrigins[i] + `/site.css">`
	}
	const doc = "<head></head><body>content</body>"
	for _, tc := range []struct {
		name string
		site int
		want []string
	}{
		{"full", siteOriginCount, siteOrigins[:]},
		{"room for page", siteOriginCount - 1, append(slices.Clone(siteOrigins[:siteOriginCount-1]), pageOrigin)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			footer := strings.Join(siteLinks[:tc.site], "")
			body, origins := storedFragments.insert(t.Context(), []byte(doc), Values{Footer: footer}, Values{Head: pageHead}, "token", 1)
			wantHTML := "<head>" + pageHead + "\n</head><body>content" + footer + "\n</body>"
			if string(body) != wantHTML {
				t.Errorf("inserted HTML = %q, want %q", body, wantHTML)
			}
			if !slices.Equal(origins, tc.want) {
				t.Errorf("stylesheet origins = %v, want %v", origins, tc.want)
			}
		})
	}
}

func TestInertSnippetStylesheetOrigins(t *testing.T) {
	site := Values{
		Head: `<template><template><link rel="stylesheet" href="https://nested.test/a.css"></template>` +
			`<link rel="stylesheet" href="https://template.test/b.css"></template>` +
			`<noscript><link rel="stylesheet" href="https://noscript.test/a.css"></noscript>`,
		Footer: `<link rel="stylesheet" href="https://active.test/a.css">`,
	}
	doc := []byte("<head></head><body></body>")
	got, origins := storedFragments.insert(t.Context(), doc, site, Values{}, "token", 0)
	if !slices.Equal(origins, []string{"https://active.test"}) || !strings.Contains(string(got), site.Head) {
		t.Fatalf("inert markup or its policy changed: %v, %s", origins, got)
	}
}

func TestStylesheetOriginsUseHTMLNamespace(t *testing.T) {
	const footer = `<svg><link rel="stylesheet" href="https://svg.test/a.css"></link>` +
		`<title><link rel="stylesheet" href="https://integration.test/a.css"></title></svg>` +
		`<link rel="stylesheet" href="https://ordinary.test/a.css">`
	got, origins := storedFragments.insert(t.Context(), []byte("<head></head><body></body>"), Values{Footer: footer}, Values{}, "token", 0)
	if !strings.Contains(string(got), footer) || !slices.Equal(origins, []string{"https://integration.test", "https://ordinary.test"}) {
		t.Fatalf("unexpected markup or stylesheet origins: %s, %v", got, origins)
	}
}

func TestStylesheetDefaultHTTPSPort(t *testing.T) {
	const footer = `<link rel="stylesheet" href="https://cdn.example.com:443/a.css">` +
		`<link rel="stylesheet" href="https://cdn.example.com/b.css">` +
		`<link rel="stylesheet" href="https://cdn.example.com:8443/c.css">`
	_, origins := storedFragments.insert(t.Context(), []byte("<head></head><body></body>"), Values{Footer: footer}, Values{}, "token", 0)
	if !slices.Equal(origins, []string{"https://cdn.example.com", "https://cdn.example.com:8443"}) {
		t.Fatalf("unexpected stylesheet origins: %v", origins)
	}
}

func TestStylesheetWarningCache(t *testing.T) {
	var warnings stylesheetWarnings
	key := stylesheetWarning{pageID: 1, limit: stylesheetCountLimit}
	if !warnings.first(key) || warnings.first(key) ||
		!warnings.first(stylesheetWarning{pageID: key.pageID, limit: stylesheetBytesLimit}) {
		t.Fatal("warning dedupe did not distinguish the limits on the same page")
	}
	for id := int64(2); id <= maxStylesheetWarnings*2; id++ {
		if !warnings.first(stylesheetWarning{pageID: id, limit: key.limit}) {
			t.Fatalf("new page %d did not get a warning", id)
		}
		if len(warnings.seen) > maxStylesheetWarnings {
			t.Fatalf("warning cache grew to %d entries", len(warnings.seen))
		}
	}
}

// Templates, page bodies and ordinary snippet elements do not need an HTMX
// nonce. A pasted nonce by itself is not an HTMX instruction.
func TestNonceScope(t *testing.T) {
	const nonce = "response-nonce"
	const layout = `<p hx-get="/page" data-hx-post="/form">body</p><script>body()</script>`
	doc := []byte(`<head></head><body>` + layout + `</body>`)
	site := Values{Footer: `<i hx-nonce="old">one</i><span data-hx-nonce="old">two</span><script hx-nonce="old">site()</script>`}
	page := Values{Footer: `<button data-hx-get="/more" hx-nonce="old">more</button><div hx-trigger="load">load</div>`}
	out, _ := storedFragments.insert(t.Context(), doc, site, page, nonce, 1)
	s := string(out)
	if !strings.Contains(s, layout) || strings.Contains(s, "old") ||
		strings.Count(s, nonce) != 3 || strings.Count(s, `hx-nonce="response-nonce"`) != 2 ||
		!strings.Contains(s, `<script nonce="response-nonce">site()</script>`) {
		t.Fatalf("nonce escaped the intended elements: %s", s)
	}
}

func TestSnippetFragmentInsertionContext(t *testing.T) {
	for _, tc := range []struct {
		name, raw    string
		head, footer bool
	}{
		{"empty", "", true, true},
		{"head metadata", `<meta name="description" content="Example"><link rel="stylesheet" href="https://styles.test/a.css">`, true, true},
		{"closed script", `<script>if (1 < 2) { window.example = true; }</script>`, true, true},
		{"closed style", `<style>body { color: red }</style>`, true, true},
		{"closed comment", "<!-- <script> -->", true, true},
		{"closed template", "<template><div>content</div></template>", true, true},
		{"closed noscript", "<noscript><p>Enable scripts</p></noscript>", true, true},
		{"closed SVG", "<svg><title>Icon</title><path /></svg>", false, true},
		{"closed MathML", "<math><mi>x</mi></math>", false, true},
		{"paragraph", "<p>Footer text</p>", false, true},
		{"unclosed template", "<template>", false, false},
		{"unclosed SVG", "<svg>", false, false},
		{"unclosed MathML", "<math>", false, false},
		{"unclosed div", "<div>", false, false},
		{"unclosed table", "<table>", false, false},
		{"unclosed select", "<select>", false, false},
		{"SVG CDATA", "<svg><![CDATA[</svg>", false, false},
		{"closed CDATA", "<svg><![CDATA[sample]]></svg>", false, false},
		{"CDATA outside SVG", "<!-- <![CDATA[ -->", false, false},
		{"script double escape", "<script><!-- < <script></script>", false, false},
		{"script nested token", `<script>const name = "<ScRiPt";</script>`, false, false},
		{"script comment opener", "<script><!-- example --></script>", false, false},
		{"HTML script inside SVG title", `<svg><title><script>const text = "<ScRiPt";</script></title></svg>`, false, false},
		{"nonce target script inside SVG title", `<svg><title><script>console.log("title");</script></title></svg>`, false, false},
		{"nonce target HTMX inside SVG title", `<svg><title><button hx-get="/more">HTML</button></title></svg>`, false, false},
		{"script in SVG namespace", `<svg><script>console.log("svg");</script></svg>`, false, false},
		{"HTMX in SVG foreignObject", `<svg><foreignObject><button hx-get="/more">HTML</button></foreignObject></svg>`, false, true},
		{"style comment opener", "<style><!-- example --></style>", false, false},
		{"style script marker", `<style>p::before { content: "<ScRiPt"; }</style>`, false, false},
		{"unfinished comment", "<!-- example", false, false},
		{"unfinished raw text", "<textarea>example", false, false},
		{"plaintext", "<plaintext>one</plaintext>", false, false},
		{"document tag", "<body>example</body>", false, false},
		{"base tag", `<base href="/">`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, field := range []struct {
				placement atom.Atom
				valid     bool
			}{{atom.Head, tc.head}, {atom.Body, tc.footer}} {
				if _, err := inspectFragment(tc.raw, field.placement); (err == nil) != field.valid {
					t.Errorf("%s: valid=%t, got %v", field.placement, field.valid, err)
				}
			}
		})
	}
}

func TestSnippetFragmentRejectsNULAtEveryPosition(t *testing.T) {
	for _, tc := range []struct {
		placement atom.Atom
		raw       string
	}{
		{atom.Head, `<!-- comment --><script src="asset.js">ready()</script>`},
		{atom.Body, `<button hx-get="/next">Continue</button><img src="photo.png"/>`},
	} {
		if _, err := inspectFragment(tc.raw, tc.placement); err != nil {
			t.Fatalf("fixture is invalid: %v", err)
		}
		for i := 0; i <= len(tc.raw); i++ {
			raw := tc.raw[:i] + "\x00" + tc.raw[i:]
			if _, err := inspectFragment(raw, tc.placement); !errors.Is(err, errFragment) {
				t.Errorf("%s insertion at byte %d returned %v", tc.placement, i, err)
			}
		}
	}
}

func TestStoredFragmentCacheReusesValidAndInvalidInspections(t *testing.T) {
	var parses int
	cache := fragmentCache{inspect: func(raw string, placement atom.Atom) (fragmentInspection, error) {
		parses++
		return inspectFragment(raw, placement)
	}}
	doc := []byte("<head></head><body></body>")
	site := Values{Head: `<link rel="stylesheet" href="https://theme.test/site.css"><script src="site.js"></script>`, Footer: "<div>"}

	// Responses sharing an inspection get their own nonce and stylesheet slice.
	body, origins := cache.insert(t.Context(), doc, site, Values{}, "preview", 0)
	if !strings.Contains(string(body), `src="site.js" nonce="preview"`) || len(origins) != 1 {
		t.Fatalf("unexpected first render: %s, origins %v", body, origins)
	}
	origins[0] = "https://changed.test"
	body, origins = cache.insert(t.Context(), doc, site, Values{}, "public", 0)
	want := "<head>" + `<link rel="stylesheet" href="https://theme.test/site.css"><script src="site.js" nonce="public"></script>` + "\n</head><body></body>"
	if parses != 2 || !slices.Equal(origins, []string{"https://theme.test"}) || string(body) != want {
		t.Fatalf("unexpected cached render: %s, origins %v, parses %d", body, origins, parses)
	}
	// An inspection from the head cannot be reused in the footer.
	cache.insert(t.Context(), doc, Values{Footer: site.Head}, Values{}, "token", 0)
	if parses != 3 {
		t.Fatalf("parsed %d times after changing placement, want 3", parses)
	}
}

func TestStoredFragmentCacheBound(t *testing.T) {
	cache := fragmentCache{inspect: inspectFragment}
	doc := []byte("<head></head><body></body>")
	for i := range 2 * maxCachedFragments {
		body, _ := cache.insert(t.Context(), doc, Values{Head: fmt.Sprintf("<!-- %d -->", i)}, Values{}, "token", 0)
		if len(cache.entries) > maxCachedFragments || !strings.Contains(string(body), fmt.Sprintf("<!-- %d -->", i)) {
			t.Fatalf("render %d: cache size %d, markup %s", i, len(cache.entries), body)
		}
	}
}

func TestStoredFragmentCacheConcurrentRenders(t *testing.T) {
	cache := fragmentCache{inspect: inspectFragment}
	doc := []byte("<head></head><body></body>")
	site := Values{Head: `<script src="relative.js"></script>`, Footer: `<div hx-get="/more">Widget</div>`}
	ctx := t.Context()
	var group sync.WaitGroup
	for i := range 32 {
		group.Go(func() {
			nonce := fmt.Sprintf("nonce-%d", i)
			body, _ := cache.insert(ctx, doc, site, Values{}, nonce, 0)
			if !strings.Contains(string(body), `src="relative.js" nonce="`+nonce+`"`) ||
				!strings.Contains(string(body), `hx-nonce="`+nonce+`"`) {
				t.Errorf("render %d used another response's attributes: %s", i, body)
			}
		})
	}
	group.Wait()
}
