// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/olegiv/ocms-go/internal/dbsnapshot"
	"github.com/olegiv/ocms-go/internal/sitectl"
	"github.com/olegiv/ocms-go/internal/testutil/sockettest"
)

// TestOcmsctlAsksRunningSitesForCopies: the App ocmsctl builds gives sitectl
// both hooks a safe copy needs, the database lock (is the site running?)
// and the running site's own copy, so ocmsctl need not open a live database.
func TestOcmsctlAsksRunningSitesForCopies(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		sel, ok := lit.Type.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "App" {
			return true
		}
		found++
		keys := map[string]bool{}
		for _, elt := range lit.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if id, ok := kv.Key.(*ast.Ident); ok {
					keys[id.Name] = true
				}
			}
		}
		for _, key := range []string{"LockDatabase", "CopyRunning"} {
			if !keys[key] {
				t.Errorf("the sitectl.App in main.go does not set %s", key)
			}
		}
		return true
	})
	if found == 0 {
		t.Fatal("no sitectl.App literal in main.go")
	}
}

// TestCopyRunningFallsBackOnlyForAReleaseWithoutCopies: nothing answering is
// a release without copies only when none ever served this database; a
// service that served before and does not answer, or answers with an error,
// fails the copy instead of falling back to a read-only one.
func TestCopyRunningFallsBackOnlyForAReleaseWithoutCopies(t *testing.T) {
	ctx := context.Background()
	dir := sockettest.TempDir(t, dbsnapshot.SocketPath("app.db"))
	db := filepath.Join(dir, "app.db")

	if err := copyRunning(ctx, db, io.Discard); !errors.Is(err, sitectl.ErrNoOwnCopy) {
		t.Errorf("never served: %v, want sitectl.ErrNoOwnCopy", err)
	}

	if err := os.Mkdir(dbsnapshot.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	err := copyRunning(ctx, db, io.Discard)
	if !errors.Is(err, sitectl.ErrCopyServiceDown) || errors.Is(err, sitectl.ErrNoOwnCopy) {
		t.Errorf("served before, nothing answers: %v, want sitectl.ErrCopyServiceDown", err)
	}

	ln, err := net.Listen("unix", dbsnapshot.SocketPath(db))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = bufio.NewReader(conn).ReadString('\n')
		_, _ = io.WriteString(conn, "error busy: too many copies are waiting\n")
	}()
	err = copyRunning(ctx, db, io.Discard)
	if err == nil || errors.Is(err, sitectl.ErrNoOwnCopy) || errors.Is(err, sitectl.ErrCopyServiceDown) || !strings.Contains(err.Error(), "busy") {
		t.Errorf("a busy service: %v, want its error, not a fallback", err)
	}
}

// TestIgnoresSIGPIPE: main ignores SIGPIPE, so a write to a closed standard
// output or error (a dropped ssh session) fails as an error instead of
// killing a site-user child that has copied successfully.
func TestIgnoresSIGPIPE(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "main" {
			continue
		}
		found := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Ignore" || len(call.Args) != 1 {
				return true
			}
			if arg, ok := call.Args[0].(*ast.SelectorExpr); ok && arg.Sel.Name == "SIGPIPE" {
				found = true
			}
			return true
		})
		if !found {
			t.Error("main does not ignore SIGPIPE")
		}
		return
	}
	t.Fatal("no func main in main.go")
}
