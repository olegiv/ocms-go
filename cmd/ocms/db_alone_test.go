// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/olegiv/ocms-go/internal/dbfile"
	"github.com/olegiv/ocms-go/internal/store"
)

// TestDatabaseCommandsRefuseWhileTheServerRuns: migrate and mfa-reset open
// the database themselves, so they refuse while a server holds it (its
// shared lock stands in for the running site here, then another process
// with the database open, as a release without the flock) and run once it
// stops. Two production databases were damaged in December 2026 after a
// second process opened them; the cause is not proven.
func TestDatabaseCommandsRefuseWhileTheServerRuns(t *testing.T) {
	unsetEnv(t, "OCMS_DB_PATH", "OCMS_ENV_FILE")
	t.Chdir(t.TempDir()) // no ./.env
	path := filepath.Join(t.TempDir(), "ocms.db")
	db, err := store.NewDB(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	server, err := dbfile.Lock(path, false)
	if err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func() error{
		"migrate":   func() error { return runMigrate([]string{"-db", path, "status"}) },
		"mfa-reset": func() error { return runMFAReset([]string{"-db", path, "admin@example.com"}) },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "stop the site") {
			t.Errorf("%s while the server runs: %v, want a refusal that says to stop the site", name, err)
		}
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}

	// A release before v0.33.0 takes no flock: SQLite's own lock gives it
	// away (Codex review).
	stdin := holdOpen(t, path)
	for name, run := range map[string]func() error{
		"migrate":   func() error { return runMigrate([]string{"-db", path, "status"}) },
		"mfa-reset": func() error { return runMFAReset([]string{"-db", path, "admin@example.com"}) },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "stop the site") {
			t.Errorf("%s while an older release has it open: %v, want a refusal", name, err)
		}
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, path)
	if err := runMigrate([]string{"-db", path, "status"}); err != nil {
		t.Errorf("migrate after the server stopped: %v", err)
	}
}

const holdDBEnv = "OCMS_TEST_HOLD_DB"

// holdDatabase keeps the database at path open through SQLite, without the
// .ocms-lock flock, until standard input closes.
func holdDatabase(path string) int {
	db, err := store.NewDB(path)
	if err != nil {
		fmt.Println("error:", err)
		return 1
	}
	defer func() { _ = db.Close() }()
	fmt.Println("holding")
	_, _ = io.Copy(io.Discard, os.Stdin)
	return 0
}

// holdOpen starts another process with the database at path open; closing
// the returned writer ends it.
func holdOpen(t *testing.T, path string) io.WriteCloser {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), holdDBEnv+"="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Wait() })
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || strings.TrimSpace(line) != "holding" {
		t.Fatalf("holder: %q, %v", line, err)
	}
	return stdin
}

func waitClosed(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		open, err := dbfile.OpenBySQLite(path)
		if err == nil && !open {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("still open after the holder ended: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestServerServesDatabaseCopies: run starts the copy service on the
// database it opened, after registering the database's close, so ocmsctl
// never has to open a live database itself.
func TestServerServesDatabaseCopies(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var run *ast.FuncDecl
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "run" && fn.Recv == nil {
			run = fn
		}
	}
	if run == nil {
		t.Fatal("no func run in main.go")
	}
	var opened, closeDeferred, served token.Pos
	ast.Inspect(run.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			switch fn := n.Fun.(type) {
			case *ast.Ident:
				if fn.Name == "openDatabase" && !opened.IsValid() {
					opened = n.Pos()
				}
			case *ast.SelectorExpr:
				if pkg, ok := fn.X.(*ast.Ident); ok && pkg.Name == "dbsnapshot" && fn.Sel.Name == "Serve" {
					served = n.Pos()
				}
			}
		case *ast.DeferStmt:
			if lit, ok := n.Call.Fun.(*ast.FuncLit); ok && !closeDeferred.IsValid() {
				ast.Inspect(lit.Body, func(m ast.Node) bool {
					if sel, ok := m.(*ast.SelectorExpr); ok && sel.Sel.Name == "Close" {
						if id, ok := sel.X.(*ast.Ident); ok && id.Name == "db" {
							closeDeferred = n.Pos()
						}
					}
					return true
				})
			}
		}
		return true
	})
	switch {
	case !served.IsValid():
		t.Fatal("run does not call dbsnapshot.Serve")
	case !opened.IsValid() || served < opened:
		t.Error("dbsnapshot.Serve runs before openDatabase")
	case !closeDeferred.IsValid() || served < closeDeferred:
		t.Error("dbsnapshot.Serve runs before the database's close is deferred: the copies would outlive the database")
	}
}
