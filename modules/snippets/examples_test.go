// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package snippets

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

func TestSnippetExamples(t *testing.T) {
	root := filepath.Join("..", "..", "docs", "examples", "snippets")
	readme, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	examples := make(map[string]Values)
	for _, entry := range entries {
		if entry.Name() == "README.md" {
			continue
		}
		t.Run(entry.Name(), func(t *testing.T) {
			dir := filepath.Join(root, entry.Name())
			files, listErr := os.ReadDir(dir)
			if listErr != nil {
				t.Fatal(listErr)
			}
			if len(files) != 2 {
				t.Fatalf("%s must contain head.html and footer.html, found %v", dir, files)
			}
			if !strings.Contains(string(readme), "]("+entry.Name()+"/") {
				t.Error("README.md must link to this example")
			}
			var values Values
			for _, part := range []struct {
				name      string
				placement atom.Atom
				value     *string
			}{
				{"head.html", atom.Head, &values.Head},
				{"footer.html", atom.Body, &values.Footer},
			} {
				t.Run(part.name, func(t *testing.T) {
					body, readErr := os.ReadFile(filepath.Join(dir, part.name))
					if readErr != nil {
						t.Fatal(readErr)
					}
					*part.value = string(body)
					if strings.TrimSpace(*part.value) == "" {
						t.Fatal("empty snippet")
					}
					checkExampleAssets(t, *part.value, part.placement)
				})
			}
			// Use the actual save validator for both placements and their shared budget.
			if validationErr := values.validate(Values{}, Values{}); validationErr != nil {
				var fields *fieldErrors
				if errors.As(validationErr, &fields) {
					t.Fatalf("save-time validation: head.html: %v; footer.html: %v", fields.head, fields.footer)
				}
				t.Fatal(validationErr)
			}
			examples[entry.Name()] = values
		})
	}
	site, siteOK := examples["code-highlighting"]
	page, pageOK := examples["table-of-contents"]
	if !siteOK || !pageOK {
		t.Fatal("code-highlighting and table-of-contents examples are required")
	}
	if err = page.validate(site, Values{}); err != nil {
		t.Fatalf("shared site and page stylesheet budget: %v", err)
	}
}

var (
	exampleVersionPath = regexp.MustCompile(`(?:^|/)[^/@]+@v?[0-9]+\.[0-9]+\.[0-9]+/`)
	exampleSRI         = regexp.MustCompile(`^sha(?:256|384|512)-[A-Za-z0-9+/]+={0,2}$`)
)

func checkExampleAssets(t *testing.T, fragment string, placement atom.Atom) {
	t.Helper()
	root := &html.Node{Type: html.ElementNode, DataAtom: placement, Data: placement.String()}
	nodes, err := html.ParseFragment(strings.NewReader(fragment), root)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range nodes {
		root.AppendChild(node)
	}
	for node := range root.Descendants() {
		if node.Type != html.ElementNode || (node.DataAtom != atom.Link && node.DataAtom != atom.Script) {
			continue
		}
		attrs := make(map[string]string, len(node.Attr))
		for _, attr := range node.Attr {
			attrs[attr.Key] = attr.Val
		}
		address, external := attrs["src"]
		if node.DataAtom == atom.Link {
			address, external = attrs["href"], false
			for _, rel := range strings.Fields(attrs["rel"]) {
				external = external || strings.EqualFold(rel, "stylesheet")
			}
		}
		if !external {
			continue
		}
		asset, parseErr := url.Parse(address)
		if parseErr != nil || asset.Scheme != "https" || asset.Hostname() == "" || asset.User != nil ||
			!exampleVersionPath.MatchString(asset.Path) {
			t.Errorf("<%s> asset %q must use HTTPS and pin a full version", node.Data, address)
		}
		if !exampleSRI.MatchString(attrs["integrity"]) || attrs["crossorigin"] != "anonymous" {
			t.Errorf("<%s> asset %q must include integrity and crossorigin=anonymous", node.Data, address)
		}
	}
}
