// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/olegiv/ocms-go/internal/i18n"
)

func TestBlogPublicationAndPagination(t *testing.T) {
	if err := i18n.Init(nil); err != nil {
		t.Fatal(err)
	}
	f := newStructuredDataFixture(t, "fallback")
	// Ten posts with the same publication time fill one page exactly.
	for i := 1; i <= 10; i++ {
		f.post(t, fmt.Sprintf("entry-%02d", i), "en")
	}
	f.post(t, "other-language", "ru")
	f.exec(t, "UPDATE pages SET published_at='2000-01-01 00:00:00'")
	id := f.post(t, "tomorrow", "en")
	f.exec(t, "UPDATE pages SET published_at=? WHERE id=?", time.Now().UTC().Add(24*time.Hour), id)
	get := func(path string) string {
		t.Helper()
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, w.Code)
		}
		return w.Body.String()
	}
	links := regexp.MustCompile(`href="/entry-[0-9]+"`)
	check := func(path string, wantPosts int, next bool) {
		t.Helper()
		body := get(path)
		main, sidebar, ok := strings.Cut(body, "<aside")
		if !ok {
			t.Fatalf("%s: missing sidebar", path)
		}
		for _, slug := range []string{"tomorrow", "other-language"} {
			if strings.Contains(body, slug) {
				t.Errorf("%s: exposed %s", path, slug)
			}
		}
		for _, region := range []struct {
			label, html string
			want        int
		}{{"page", main, wantPosts}, {"sidebar", sidebar, 5}} {
			var want []string
			for i := 0; i < region.want; i++ {
				want = append(want, fmt.Sprintf(`href="/entry-%02d"`, 10-i))
			}
			if got := links.FindAllString(region.html, -1); !slices.Equal(got, want) {
				t.Errorf("%s %s: got %v, want %v", path, region.label, got, want)
			}
		}
		if strings.Contains(main, `href="/blog?page=2"`) != next {
			t.Errorf("%s: unexpected page two link", path)
		}
	}
	check("/blog", 10, false)
	check("/blog?page=2", 0, false)
	if strconv.IntSize == 64 {
		check("/blog?page=4611686018427387905", 0, false)
	}
	f.exec(t, "UPDATE pages SET published_at=NULL,slug='undated',title='Undated' WHERE id=?", id)
	check("/blog?page=1", 10, true)
	if !strings.Contains(get("/blog?page=2"), `href="/undated"`) {
		t.Error("second page did not include the undated post")
	}
	if body := get("/ru/blog"); !strings.Contains(body, `href="/ru/other-language"`) || strings.Contains(body, "/entry-") {
		t.Error("wrong language scope or prefix on the Russian blog")
	}
}
