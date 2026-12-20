// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/net/html"

	"github.com/olegiv/ocms-go/internal/i18n"
)

// Limit the assertions to post links inside the sidebar. Main search and
// taxonomy results have their own selection rules.
func sidebarPostLinks(t *testing.T, f *feedFixture, path string) []string {
	t.Helper()
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("%s: HTTP %d", path, w.Code)
	}
	doc, err := html.Parse(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	var links []string
	for node := range doc.Descendants() {
		if node.Type != html.ElementNode || node.Data != "aside" {
			continue
		}
		for child := range node.Descendants() {
			if child.Type == html.ElementNode && child.Data == "a" {
				if href := htmlAttribute(child, "href"); strings.Contains(href, "/story-") {
					links = append(links, href)
				}
			}
		}
	}
	return links
}

func TestSidebarPublication(t *testing.T) {
	if err := i18n.Init(nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		renderer string
		paths    []string
	}{
		{"fallback", []string{"/", "/category/tech", "/tag/go", "/search", "/blog"}},
		{"developer", []string{"/", "/story-a"}},
	} {
		t.Run(tc.renderer, func(t *testing.T) {
			f := newStructuredDataFixture(t, tc.renderer)
			for _, name := range []string{"a", "b", "c", "d", "e", "f", "due", "later"} {
				f.post(t, "story-"+name, "en")
			}
			f.post(t, "story-ru", "ru")
			synctest.Test(t, func(t *testing.T) {
				// The same database is rendered on either side of a one-nanosecond boundary.
				due := time.Now().UTC().Add(time.Nanosecond)
				f.exec(t, "UPDATE pages SET published_at=?", due.Add(-time.Hour))
				f.exec(t, "UPDATE pages SET published_at=? WHERE slug IN ('story-due','story-ru')", due)
				f.exec(t, "UPDATE pages SET published_at=? WHERE slug='story-later'", due.Add(time.Nanosecond))
				check := func(want []string) {
					t.Helper()
					for _, path := range tc.paths {
						if got := sidebarPostLinks(t, f, path); !slices.Equal(got, want) {
							t.Errorf("%s at %v: sidebar %v, want %v", path, time.Now().UTC(), got, want)
						}
					}
				}
				check([]string{"/story-f", "/story-e", "/story-d", "/story-c", "/story-b"})
				if tc.renderer == "fallback" {
					if got := sidebarPostLinks(t, f, "/ru/search"); len(got) != 0 {
						t.Errorf("Russian sidebar before publication %v", got)
					}
				}
				time.Sleep(time.Nanosecond) // Advance only the virtual clock.
				check([]string{"/story-due", "/story-f", "/story-e", "/story-d", "/story-c"})
				if tc.renderer == "fallback" {
					if got := sidebarPostLinks(t, f, "/ru/search"); !slices.Equal(got, []string{"/ru/story-ru"}) {
						t.Errorf("Russian sidebar %v", got)
					}
				}
			})
		})
	}
}

func TestSidebarAllLanguages(t *testing.T) {
	f := newStructuredDataFixture(t, "fallback")
	for _, slug := range []string{"story-old", "story-undated", "story-draft", "story-page", "story-excluded", "story-future"} {
		f.post(t, slug, "en")
	}
	f.post(t, "story-ru", "ru")
	f.exec(t, "UPDATE pages SET published_at='2000-01-01 00:00:00'")
	f.exec(t, "UPDATE pages SET status='draft' WHERE slug='story-draft'")
	f.exec(t, "UPDATE pages SET page_type='page' WHERE slug='story-page'")
	f.exec(t, "UPDATE pages SET exclude_from_lists=1 WHERE slug='story-excluded'")
	f.exec(t, "UPDATE pages SET published_at=NULL WHERE slug='story-undated'")
	f.exec(t, "UPDATE pages SET published_at=? WHERE slug='story-future'", time.Now().UTC().Add(time.Hour))
	_, _, recent := f.handler.getSidebarData(t.Context(), "", "")
	var got []string
	for _, post := range recent {
		got = append(got, post.Slug)
	}
	if want := []string{"story-ru", "story-old", "story-undated"}; !slices.Equal(got, want) {
		t.Errorf("all languages sidebar %v, want %v", got, want)
	}
}

func TestSidebarHomeFormats(t *testing.T) {
	if err := i18n.Init(nil); err != nil {
		t.Fatal(err)
	}
	f := newStructuredDataFixture(t, "fallback")
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "future"} {
		f.post(t, "story-"+name, "en")
	}
	f.exec(t, "UPDATE pages SET published_at='2000-01-01 00:00:00'")
	f.exec(t, "UPDATE pages SET published_at=? WHERE slug='story-future'", time.Now().UTC().Add(24*time.Hour))
	for _, accept := range []string{"text/html", "text/markdown"} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Accept", accept)
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, r)
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), accept) {
			t.Fatalf("%s: got HTTP %d %s", accept, w.Code, w.Header().Get("Content-Type"))
		}
		main, _, _ := strings.Cut(w.Body.String(), "<aside")
		// Eleven eligible posts fill ten slots. The oldest and the future post stay out.
		if strings.Contains(main, "/story-future") || strings.Contains(main, "/story-a") || !strings.Contains(main, "/story-b") || !strings.Contains(main, "/story-k") {
			t.Errorf("%s: wrong homepage cutoff or limit", accept)
		}
	}
}
