// Copyright (c) 2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/olegiv/ocms-go/internal/sitectl"
)

func TestTaggedModuleDeclarations(t *testing.T) {
	tree := "100644 blob abc\tcustom/modules/imports_weather.go\n100644 blob def\tcustom/modules/weather/register.go"
	got, err := taggedModuleNames(tree)
	if err != nil || !slices.Equal(got, []string{"weather"}) {
		t.Fatalf("modules %v, error %v", got, err)
	}
	for _, invalid := range []string{strings.Split(tree, "\n")[1], strings.Replace(tree, "100644", "120000", 1)} {
		if _, err := taggedModuleNames(invalid); err == nil {
			t.Fatalf("accepted invalid module tree %q", invalid)
		}
	}
}

func TestControllerUpdateDoesNotInitializeServer(t *testing.T) {
	w := newWorld(t)
	binary := filepath.Join(t.TempDir(), "ocmsctl-linux")
	if err := os.WriteFile(binary, []byte("\x7fELFtool"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls []string
	w.local.Exec = func(_ context.Context, c sitectl.Cmd) error {
		calls = append(calls, c.String())
		if c.Name != "ssh" || c.Stdin == nil {
			return fmt.Errorf("unexpected command %s", c)
		}
		return nil
	}
	err := run(t.Context(), w.local, []string{"bootstrap", "root@server", "--tool-only", "--ctl", binary}, nil)
	if err != nil || len(calls) != 1 {
		t.Fatalf("controller-only upgrade ran %v, error %v", calls, err)
	}
}

func TestVerifyModulesFromStrippedLinuxBinary(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"go.mod":                      "module github.com/olegiv/ocms-go\n\ngo 1.27.4\n",
		"custom/modules/weather/w.go": "package weather\nimport \"os\"\nfunc init() { _ = os.Getenv(\"TEST_WEATHER\") }\n",
		"with/main.go":                "package main\nimport _ \"github.com/olegiv/ocms-go/custom/modules/weather\"\nfunc main() {}\n",
		"without/main.go":             "package main\nfunc main() {}\n",
	})
	for _, name := range []string{"with", "without"} {
		binary := filepath.Join(dir, name+"-linux")
		cmd := exec.CommandContext(t.Context(), "go", "build", "-ldflags=-s -w", "-o", binary, "./"+name)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64", "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build fixture %s: %v\n%s", name, err, out)
		}
		err := verifyModules(binary, []string{"weather"})
		if name == "with" && err != nil || name == "without" && (err == nil || !strings.Contains(err.Error(), "missing required custom module weather")) {
			t.Errorf("%s: verify Weather: %v", name, err)
		}
	}
}
