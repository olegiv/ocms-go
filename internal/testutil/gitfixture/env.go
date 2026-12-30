// Copyright (c) 2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

// Package gitfixture isolates tests that create disposable repositories.
package gitfixture

import (
	"os"
	"strings"
	"testing"
)

// Isolate removes hook and user overrides for the duration of a test.
// Like t.Setenv, it must not be used by parallel tests.
func Isolate(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "GIT_") {
			t.Setenv(key, "") // Restore the original value when the test ends.
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}
