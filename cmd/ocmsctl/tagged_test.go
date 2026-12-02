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
		// What migrate reads to derive a pinned site's module policy.
		modules, err := listModules(binary)
		if want := map[string][]string{"with": {"weather"}}[name]; err != nil || !slices.Equal(modules, want) {
			t.Errorf("%s: modules %v, %v; want %v", name, modules, err, want)
		}
	}
}

// TestTaggedReleaseFollowsTheCheckout: from a site repository a tagged build
// carries the site's committed modules and goes to that site's own track. From
// a checkout of core it is the tag alone, for any sites on their own tracks:
// core's own modules are no site's (the Leon rehearsal's first finding).
func TestTaggedReleaseFollowsTheCheckout(t *testing.T) {
	coreTree := map[string]string{
		"go.mod":                               "module github.com/olegiv/ocms-go\n\ngo 1.27.4\n",
		"custom/modules/imports_bookmarks.go":  "package modules\n",
		"custom/modules/bookmarks/register.go": "package bookmarks\n",
	}
	siteTree := map[string]string{
		"custom/modules/imports_weather.go":  "package modules\n",
		"custom/modules/weather/register.go": "package weather\n",
	}
	ownModule := map[string]string{"go.mod": "module example.com/site\n"}
	for name, c := range map[string]struct {
		trees []map[string]string
		sites []string
		want  []string // in the dry-run output
	}{
		"core checkout": {[]map[string]string{coreTree}, []string{"a_com", "b_com"},
			[]string{"with core's own modules", "_deploy-check auto a_com b_com"}},
		"site checkout": {[]map[string]string{siteTree}, []string{"a_com"},
			[]string{"with this site's committed custom/modules", "_deploy-check scoped a_com"}},
		"site checkout with its own module": {[]map[string]string{siteTree, ownModule}, []string{"a_com"},
			[]string{"with this site's committed custom/modules", "_deploy-check scoped a_com"}},
		"site checkout, two sites": {[]map[string]string{siteTree}, []string{"a_com", "b_com"},
			[]string{"requires one named site"}},
	} {
		t.Run(name, func(t *testing.T) {
			chdirTemp(t)
			repo := "."
			for _, tree := range c.trees {
				writeTree(t, repo, tree)
			}
			for _, args := range [][]string{{"init", "-q"}, {"add", "-A"},
				{"-c", "user.name=test", "-c", "user.email=test@example.test", "commit", "-q", "-m", "site"}} {
				cmd := exec.CommandContext(t.Context(), "git", args...)
				cmd.Dir = repo
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			w := newWorld(t)
			w.local.Exec = func(ctx context.Context, cmd sitectl.Cmd) error {
				if cmd.Name != "git" {
					return fmt.Errorf("unexpected command in a dry run: %s", cmd)
				}
				return sitectl.RunCmd(ctx, cmd)
			}
			args := append(append([]string{"deploy", "root@server"}, c.sites...), "--release", "v0.33.0", "--dry-run")
			err := run(t.Context(), w.local, args, nil)
			got := w.out.String()
			if err != nil {
				got += err.Error()
			}
			for _, want := range c.want {
				if !strings.Contains(got, want) {
					t.Errorf("output does not mention %q:\n%s", want, got)
				}
			}
		})
	}
}

// TestMigrateRunsOnTheServerItInstalls: migrate with a host installs this
// ocmsctl there, then runs the server's migrate with the same choices; on
// the server, --plan is the dry run.
func TestMigrateRunsOnTheServerItInstalls(t *testing.T) {
	w := newWorld(t)
	binary := filepath.Join(t.TempDir(), "ocmsctl-linux")
	if err := os.WriteFile(binary, []byte("\x7fELFtool"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls []string
	w.local.Exec = func(_ context.Context, c sitectl.Cmd) error {
		calls = append(calls, c.String())
		return nil
	}
	err := run(t.Context(), w.local, []string{"migrate", "root@server", "--ctl", binary, "--pin", "tunisie_ru", "--require-module", "tunisie_ru:weather", "--plan"}, nil)
	if err != nil || len(calls) != 2 || !strings.Contains(calls[0], "ocmsctl.new") ||
		!strings.HasSuffix(calls[1], "/opt/bin/ocmsctl migrate --pin tunisie_ru --require-module tunisie_ru:weather --plan") {
		t.Fatalf("calls %q, error %v", calls, err)
	}
	if err := run(t.Context(), w.server, []string{"migrate", "--dry-run"}, nil); err == nil || !strings.Contains(err.Error(), "--plan") {
		t.Errorf("server migrate --dry-run: %v", err)
	}
	if err := run(t.Context(), w.local, []string{"migrate", "root@server", "--require-module", "weather"}, nil); err == nil {
		t.Error("accepted --require-module without a site")
	}
}
