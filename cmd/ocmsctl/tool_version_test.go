// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/olegiv/ocms-go/internal/sitectl"
	"github.com/olegiv/ocms-go/internal/testutil/elfstub"
)

// buildPrograms builds the two programs of a release archive, as stand-ins
// with this module's paths, for linux/amd64, and returns ocmsctl's and
// ocms's paths.
func buildPrograms(t *testing.T) (ctl, cms string) {
	t.Helper()
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"go.mod":              "module github.com/olegiv/ocms-go\n\ngo 1.27.4\n",
		"cmd/ocmsctl/main.go": "package main\nfunc main() {}\n",
		"cmd/ocms/main.go":    "package main\nfunc main() {}\n",
	})
	for _, name := range []string{"ocmsctl", "ocms"} {
		cmd := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-ldflags=-s -w", "-o", filepath.Join(dir, "out", name), "./cmd/"+name)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64", "GOWORK=off", "GOFLAGS=")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
	}
	return filepath.Join(dir, "out", "ocmsctl"), filepath.Join(dir, "out", "ocms")
}

// TestVersionPrintsTheRecordedModuleVersion: `ocmsctl version` prints the
// module version Go recorded in this build. stampedToolVersion reads the
// same from a build without running it, and only from a build of ocmsctl:
// the CMS binary beside it in the archive, a test binary, a stub or a
// missing file fails. The App ocmsctl runs with uses it, and checks uploads
// against the architecture it runs.
func TestVersionPrintsTheRecordedModuleVersion(t *testing.T) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Skip("test binary has no build information")
	}
	app := newApp()
	var out bytes.Buffer
	app.Stdout = &out
	if err := run(t.Context(), app, []string{"version"}, nil); err != nil {
		t.Fatal(err)
	}
	if fields := strings.Fields(out.String()); len(fields) < 2 || fields[0] != "ocmsctl" || fields[1] != info.Main.Version {
		t.Errorf("version printed %q, want ocmsctl %s", out.String(), info.Main.Version)
	}

	ctl, cms := buildPrograms(t)
	if version, err := stampedToolVersion(ctl); err != nil || version == "" {
		t.Errorf("a build of ocmsctl: %q, %v", version, err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "ocmsctl")
	if err := os.WriteFile(stub, elfstub.Linux("amd64", "stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"the CMS": cms, "a test binary": self, "a stub": stub, "a missing file": filepath.Join(t.TempDir(), "missing")} {
		if version, err := stampedToolVersion(path); err == nil {
			t.Errorf("%s passed for ocmsctl (%q)", name, version)
		}
	}
	if app.ToolVersion == nil {
		t.Error("ocmsctl's App checks no tool builds")
	}
	if app.ServerArch != runtime.GOARCH {
		t.Errorf("ocmsctl's App checks uploads against %q, not the architecture it runs (%s)", app.ServerArch, runtime.GOARCH)
	}
}

// TestCommandsCheckWhatTheyUpload: every command that uploads a binary
// passes its --arch on, and the archive's two programs cannot stand in for
// each other: a build for another architecture, the CMS as --ctl, or
// ocmsctl as --binary is refused before anything reaches the server.
func TestCommandsCheckWhatTheyUpload(t *testing.T) {
	w := newWorld(t)
	w.local.ToolVersion = stampedToolVersion // the real check, on real builds
	ctl, cms := buildPrograms(t)
	var calls []string
	w.local.Exec = func(_ context.Context, c sitectl.Cmd) error {
		calls = append(calls, c.String())
		return nil
	}
	for args, want := range map[string]string{
		"bootstrap root@server --ctl CTL --arch arm64":                     "not the server's arm64",
		"bootstrap root@server --tool-only --ctl CTL --arch arm64":         "not the server's arm64",
		"migrate root@server --ctl CTL --arch arm64 --plan":                "not the server's arm64",
		"layout root@server shared --ctl CTL --arch arm64 --plan":          "not the server's arm64",
		"deploy root@server --all --no-build --binary CMS --arch arm64":    "not the server's arm64",
		"bootstrap root@server --tool-only --ctl CMS":                      "not ocmsctl",
		"migrate root@server --ctl CMS --plan":                             "not ocmsctl",
		"bootstrap root@server --tool-only --ctl CMS --dry-run":            "not ocmsctl",
		"deploy root@server --all --no-build --binary CTL":                 "not of the application",
		"deploy root@server --all --no-build --binary CTL --dry-run":       "not of the application",
		"deploy root@server --all --no-build --binary CMS --arch riscv64":  "server architecture",
		"bootstrap root@server --tool-only --ctl CTL --arch arm --dry-run": "server architecture",
	} {
		calls = nil
		fields := strings.Fields(strings.NewReplacer("CTL", ctl, "CMS", cms).Replace(args))
		err := run(t.Context(), w.local, fields, nil)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want an error about %q", args, err, want)
		}
		if len(calls) != 0 {
			t.Errorf("%s: reached the server: %q", args, calls)
		}
	}
}

// TestAllowDowngradeReachesTheInstall: --allow-downgrade on the command line
// is what lets an older ocmsctl replace a newer one on the server.
func TestAllowDowngradeReachesTheInstall(t *testing.T) {
	w := newWorld(t)
	w.local.ToolVersion = func(string) (string, error) { return "v0.33.0", nil }
	ctl := filepath.Join(t.TempDir(), "ocmsctl-linux")
	if err := os.WriteFile(ctl, elfstub.Linux("amd64", "tool"), 0o600); err != nil {
		t.Fatal(err)
	}
	installed := false
	w.local.Exec = func(_ context.Context, c sitectl.Cmd) error {
		if strings.HasSuffix(c.String(), "/ocmsctl version") {
			_, err := io.WriteString(c.Stdout, "ocmsctl v0.34.0 (commit 0123456789ab)\n")
			return err
		}
		installed = installed || strings.Contains(c.String(), "mktemp ")
		return nil
	}
	err := run(t.Context(), w.local, []string{"bootstrap", "root@server", "--tool-only", "--ctl", ctl}, nil)
	if err == nil || !strings.Contains(err.Error(), "--allow-downgrade") || installed {
		t.Fatalf("an older ocmsctl without --allow-downgrade: %v (installed: %v)", err, installed)
	}
	if err := run(t.Context(), w.local, []string{"bootstrap", "root@server", "--tool-only", "--ctl", ctl, "--allow-downgrade"}, nil); err != nil || !installed {
		t.Fatalf("an older ocmsctl with --allow-downgrade: %v (installed: %v)", err, installed)
	}
	if !strings.Contains(w.out.String(), "replacing v0.34.0 (--allow-downgrade)") {
		t.Errorf("the install does not say what it replaced:\n%s", w.out)
	}
}
