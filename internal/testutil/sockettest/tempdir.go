// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

// Package sockettest provides temporary directories for Unix socket tests.
package sockettest

import (
	"os"
	"path/filepath"
	"testing"
)

// TempDir leaves room for the relative socket path in the 103 bytes
// available on macOS. Tests using net.Listen or net.Dial directly cannot
// rely on the database copy service's shortcut for longer addresses.
func TempDir(t testing.TB, socket string) string {
	t.Helper()
	base, err := filepath.Abs(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, err := dirForSocket(base, socket)
	if err != nil {
		t.Fatal(err)
	}
	if dir != base {
		t.Cleanup(func() {
			if err := os.RemoveAll(dir); err != nil {
				t.Error(err)
			}
		})
	}
	return dir
}

// A long TMPDIR or test name can exhaust the address space on its own.
// Use a private directory under a fixed short parent in that case.
func dirForSocket(base, socket string) (string, error) {
	if len(filepath.Join(base, socket)) <= 103 {
		return base, nil
	}
	return os.MkdirTemp("/tmp", "ocms-test-")
}
