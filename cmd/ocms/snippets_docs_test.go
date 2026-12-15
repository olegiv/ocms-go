// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSnippetDocumentationSync(t *testing.T) {
	root := filepath.Join("..", "..")
	read := func(t *testing.T, path string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	const doc = "docs/snippets-module.md"
	const wikiGuide = "Module:-Header-and-Footer-Scripts.md"
	if !strings.Contains(read(t, "CLAUDE.md"), "- `"+doc+"` -") {
		t.Errorf("CLAUDE.md does not list %s", doc)
	}
	t.Run("wiki", func(t *testing.T) {
		entries, err := os.ReadDir(filepath.Join(root, "wiki"))
		if errors.Is(err, fs.ErrNotExist) || err == nil && len(entries) == 0 {
			t.Skip("wiki submodule is not checked out")
		}
		if err != nil {
			t.Fatal(err)
		}
		wikiLinks := strings.NewReplacer(
			"# Header and Footer Scripts\n", "# Module: Header and Footer Scripts\n",
			"custom-themes.md#", "Theme-System#",
			"editorial-review.md#", "Editorial-Review#",
			"](examples/snippets/)", "](https://github.com/olegiv/ocms-go/tree/master/docs/examples/snippets)",
		)
		if got, want := read(t, filepath.Join("wiki", wikiGuide)), wikiLinks.Replace(read(t, doc)); got != want {
			t.Errorf("wiki/%s differs from %s", wikiGuide, doc)
		}
		for _, page := range []struct {
			name, excerpt string
		}{
			{"Security.md", "up to 16 distinct stylesheet origins from its snippets"},
			{"Login-Security.md", "DB Manager or Header and Footer Scripts activation"},
			{"Editorial-Review.md", "## Preview with snippets"},
			{"Deploy:-Ubuntu-Plesk.md", "preview links, and site and page snippets"},
			{"Theme-System.md", "{{.EnableSnippets}}"},
			{"Theme-System.md", "[[administrator-managed snippets|Module: Header and Footer Scripts]]"},
			{"Home.md", "[[Header and Footer Scripts|Module: Header and Footer Scripts]]"},
			{"Module-System.md", "| [[Module: Header and Footer Scripts]] |"},
			{"_Sidebar.md", "- [[Module: Header and Footer Scripts]]"},
		} {
			if !strings.Contains(read(t, filepath.Join("wiki", page.name)), page.excerpt) {
				t.Errorf("wiki/%s is missing %q", page.name, page.excerpt)
			}
		}
	})
}
