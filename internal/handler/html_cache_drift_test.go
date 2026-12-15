// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// publicHTMLWriters may build or render public theme pages. Each must reach
// setFrontendHTMLHeaders, which sends Cache-Control: no-store (#247), by
// calling the listed function; an empty value means its callers are checked.
var publicHTMLWriters = map[string]string{
	"templComponent":                         "",
	"(*FrontendHandler).render":              "renderTheme",
	"(*FormsHandler).render":                 "renderTheme",
	"(*FrontendHandler).renderTheme":         "setFrontendHTMLHeaders",
	"(*FrontendHandler).renderInternalError": "setFrontendHTMLHeaders",
	// Preview routes set preview.Headers (private, no-store) before this.
	"(*FrontendHandler).renderCapturedPreview": "",
}

// TestPublicHTMLGoesThroughNoStoreRenderers fails when a handler builds a
// theme page, renders a theme or sets an HTML content type for a public page
// outside the writers above, or when one of them stops reaching the header.
func TestPublicHTMLGoesThroughNoStoreRenderers(t *testing.T) {
	fset := token.NewFileSet()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	pages := map[string]bool{"templComponent": true}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, parseErr := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		if !strings.HasSuffix(path, "_templ.go") {
			files = append(files, file)
			continue
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && strings.HasPrefix(fn.Name.Name, "Frontend") {
				pages[fn.Name.Name] = true
			}
		}
	}
	if len(files) == 0 || len(pages) == 1 {
		t.Fatal("no handler sources or theme page components found; run from internal/handler")
	}
	seen := map[string]bool{}
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := funcName(fn)
			public := strings.HasPrefix(name, "(*FrontendHandler).") || strings.HasPrefix(name, "(*FormsHandler).")
			calls := map[string]bool{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var callee string
				switch fun := call.Fun.(type) {
				case *ast.Ident:
					callee = fun.Name
				case *ast.SelectorExpr:
					callee = fun.Sel.Name
				}
				calls[callee] = true
				// theme.Theme's RenderPage takes three arguments, render.Renderer's four.
				writes := pages[callee] || (callee == "RenderPage" && len(call.Args) == 3)
				if callee == "Set" && len(call.Args) == 2 && public && name != "(*FrontendHandler).renderCapturedPreview" {
					if value, ok := stringValue(call.Args[1]); ok && strings.HasPrefix(value, "text/html") {
						t.Errorf("%s: %s sets an HTML content type; call setFrontendHTMLHeaders", fset.Position(call.Pos()), name)
					}
				}
				if _, allowed := publicHTMLWriters[name]; writes && !allowed {
					t.Errorf("%s: %s renders a theme page outside renderTheme; route it through renderTheme", fset.Position(call.Pos()), name)
				}
				seen[name] = seen[name] || writes
				return true
			})
			if via, listed := publicHTMLWriters[name]; listed && via != "" && !calls[via] {
				t.Errorf("%s no longer calls %s, so its HTML may be cached", name, via)
			}
		}
	}
	for name := range publicHTMLWriters {
		if !seen[name] {
			t.Errorf("publicHTMLWriters lists %s, which no longer renders a theme page; drop the entry", name)
		}
	}
}
