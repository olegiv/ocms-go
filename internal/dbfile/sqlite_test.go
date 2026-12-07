// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package dbfile

import (
	"bufio"
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

const holdEnv = "DBFILE_TEST_HOLD_DB"

// TestMain lets the test binary act as another process that has a database
// open through SQLite, without the .ocms-lock flock (as releases before
// v0.33.0 do), until its standard input closes.
func TestMain(m *testing.M) {
	if path := os.Getenv(holdEnv); path != "" {
		os.Exit(hold(path))
	}
	os.Exit(m.Run())
}

func hold(path string) int {
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		fmt.Println("error:", err)
		return 1
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS t(x)"); err != nil {
		fmt.Println("error:", err)
		return 1
	}
	fmt.Println("holding")
	_, _ = io.Copy(io.Discard, os.Stdin)
	return 0
}

// holder starts another process with the database at path open; closing the
// returned writer ends it.
func holder(t *testing.T, path string) io.WriteCloser {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), holdEnv+"="+path)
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
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "holding" {
		t.Fatalf("holder: %q, %v", line, err)
	}
	return stdin
}

func TestOpenBySQLiteSeesAnotherProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ocms.db")
	if open, err := OpenBySQLite(path); err != nil || open {
		t.Fatalf("missing database: open %v, %v", open, err)
	}
	stdin := holder(t, path)
	if open, err := OpenBySQLite(path); err != nil || !open {
		t.Fatalf("held by another process: open %v, %v", open, err)
	}
	// The process's own connection is not "another process".
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ { // the holder closes its connection and exits
		if open, err := OpenBySQLite(path); err == nil && !open {
			return
		}
		_ = exec.Command("sleep", "0.05").Run()
	}
	t.Fatal("still open after the other process ended")
}
