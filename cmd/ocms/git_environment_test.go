// Copyright (c) 2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Use two actual indexes. A nonempty list of the wrong repository's
// modules used to pass the safety check and allow deletion of core files.
func TestSiteMakefileUsesCoreGit(t *testing.T) {
	for _, mode := range []string{"clean", "GIT_DIR", "GIT_INDEX_FILE", "GIT_COMMON_DIR"} {
		t.Run(mode, func(t *testing.T) {
			f := newProxyWorkflowFixture(t)
			core := filepath.Join(f.dir, "core")
			f.git("init", "-q", "--template=", core)
			f.write("custom/modules/.gitkeep", "")
			f.git("add", "custom/modules/.gitkeep")
			f.write(".git/HEAD", f.git("commit-tree", f.git("write-tree"), "-m", "site")+"\n")
			const stock = "custom/modules/imports_stock.go"
			f.write("core/"+stock, "original")
			f.git("-C", core, "add", stock)
			head := f.git("-C", core, "commit-tree", f.git("-C", core, "write-tree"), "-m", "core")
			f.write("core/.git/HEAD", head+"\n")
			short := f.git("-C", core, "rev-parse", "--short", "HEAD")
			f.write("core/site.mk", string(readWorkflowFile(t, "../../site.mk")))
			f.write("Makefile", "CORE_DIR = core\ninclude core/site.mk\nmetadata:\n\t@echo $(GIT_COMMIT) $(VERSION)\n")
			switch mode {
			case "GIT_DIR":
				f.env = append(f.env, "GIT_DIR="+filepath.Join(f.dir, ".git"))
			case "GIT_INDEX_FILE":
				f.env = append(f.env, "GIT_INDEX_FILE="+filepath.Join(f.dir, ".git/index"))
			case "GIT_COMMON_DIR":
				f.env = append(f.env, "GIT_COMMON_DIR="+filepath.Join(f.dir, ".git"))
			}
			run := func(target string, fail bool) string {
				t.Helper()
				out, err := f.command("make", "-s", "SITE_DIR="+f.dir, "BUILD_DIR=bin", target).CombinedOutput()
				if (err != nil) != fail {
					t.Fatalf("%s: %v\n%s", target, err, out)
				}
				if got := string(readWorkflowFile(t, filepath.Join(core, stock))); got != "original" {
					t.Fatalf("%s replaced tracked file with %q", target, got)
				}
				return strings.TrimSpace(string(out))
			}
			if got := run("metadata", false); got != short+" "+short {
				t.Errorf("metadata %q, want core %s", got, short)
			}
			// Go runs Git again for VCS stamping, outside make's metadata lookups.
			f.script("go", `#!/bin/sh
set -eu
[ "$1" = build ] && [ "$5" = ./cmd/ocmsctl ] || exit 1
test -z "${GIT_DIR+x}${GIT_INDEX_FILE+x}${GIT_COMMON_DIR+x}"
git rev-parse --short HEAD
`)
			if got := run("build-ctl", false); got != short {
				t.Errorf("build-ctl saw %q, want core %s", got, short)
			}
			for _, target := range []string{"sync-modules", "clean-modules"} {
				f.write("core/custom/modules/.owners", "imports_stock.go\t"+f.dir+"\nold\t"+f.dir+"\n")
				f.write("core/custom/modules/old/register.go", "stale")
				run(target, false)
				requireWorkflowFileAbsent(t, filepath.Join(core, "custom/modules/old"))
			}
			f.write(stock, "collision")
			if out := run("sync-modules", true); !strings.Contains(out, "ships with oCMS") {
				t.Fatal(out)
			}
		})
	}
}

func TestHookInstallersUseCurrentWorktree(t *testing.T) {
	f := newProxyWorkflowFixture(t)
	f.write("Makefile", string(readWorkflowFile(t, "../../Makefile")))
	f.write(".githooks/pre-push", "#!/bin/sh\necho from-main \"$@\"\n")
	f.git("add", "Makefile", ".githooks/pre-push")
	f.write(".git/HEAD", f.git("commit-tree", f.git("write-tree"), "-m", "main")+"\n")
	linked, other := t.TempDir(), t.TempDir()
	f.git("worktree", "add", "--detach", "-q", linked, "HEAD")
	f.git("init", "-q", "--template=", other)
	config := filepath.Join(other, ".git/config")
	before := string(readWorkflowFile(t, config))
	install := func(target string) {
		t.Helper()
		cmd := f.command("make", "-s", target)
		cmd.Dir = linked
		cmd.Env = append(slices.Clone(f.env), "GIT_DIR="+filepath.Join(other, ".git"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", target, err, out)
		}
		if string(readWorkflowFile(t, config)) != before {
			t.Fatal("installer changed the other repository's config")
		}
		requireWorkflowFileAbsent(t, filepath.Join(other, ".git/hooks/pre-push"))
	}
	install("install-test-gate")
	gate := filepath.Join(f.dir, ".git/hooks/pre-push")
	// A shared hook must keep working once the installing worktree is gone.
	f.git("worktree", "move", linked, filepath.Join(t.TempDir(), "moved"))
	if out, err := f.command(gate, "origin").CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "from-main origin" {
		t.Fatalf("installed gate: %v\n%s", err, out)
	}
	linked = f.dir
	install("install-hooks")
	if got := f.git("config", "--local", "core.hooksPath"); got != ".githooks" {
		t.Fatalf("hooksPath %q", got)
	}
}

func TestTrackedFilesUseTheirOwnIndex(t *testing.T) {
	f := newProxyWorkflowFixture(t)
	f.write(".gitignore", "probe.go\nscratch.go\n")
	f.write("probe.go", "tracked")
	f.write("scratch.go", "ignored")
	f.write("new.go", "untracked")
	f.git("add", "-f", "probe.go")
	other := t.TempDir()
	f.git("init", "-q", "--template=", other)
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_INDEX_FILE", filepath.Join(other, ".git/index"))
	files, err := trackedFiles(f.dir)
	if err != nil || !slices.Contains(files, "probe.go") || !slices.Contains(files, "new.go") || slices.Contains(files, "scratch.go") {
		t.Fatalf("files %q, error %v", files, err)
	}
}
