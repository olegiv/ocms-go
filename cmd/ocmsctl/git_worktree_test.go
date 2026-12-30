// Copyright (c) 2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLinkedWorktreeGitIsolation(t *testing.T) {
	t.Run("pre-push", func(t *testing.T) {
		linked, head, env := linkedGitFixture(t)
		hook, err := filepath.Abs("../../.githooks/pre-push")
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "bash", hook)
		cmd.Dir, cmd.Env = linked, env
		cmd.Stdin = strings.NewReader("HEAD " + head + " refs/heads/master " + head + "\n")
		if out, err := cmd.CombinedOutput(); err != nil || !bytes.Contains(out, []byte("gate-ran")) {
			t.Fatalf("pre-push: %v\n%s", err, out)
		}
	})

	t.Run("tagged release", func(t *testing.T) {
		// Exercise setup and dry-run reads with the hook environment still present.
		linked, _, env := linkedGitFixture(t)
		const test = "TestTaggedReleaseFollowsTheCheckout"
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+test+"$/^core_checkout$", "-test.v")
		cmd.Dir, cmd.Env = linked, env
		if out, err := cmd.CombinedOutput(); err != nil || !bytes.Contains(out, []byte("--- PASS: "+test+"/core_checkout")) {
			t.Fatalf("tagged release: %v\n%s", err, out)
		}
	})
}

// linkedGitFixture reproduces the absolute GIT_DIR exported by Git in a
// linked worktree. Setup and verification never inherit the caller's Git state.
func linkedGitFixture(t *testing.T) (string, string, []string) {
	t.Helper()
	root := canonicalTempDir(t)
	mainDir := filepath.Join(root, "main")
	linked := filepath.Join(root, "linked checkout")
	bin := filepath.Join(root, "bin")
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + root,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_OPTIONAL_LOCKS=0",
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		// Cleanup also checks both worktrees after t.Context is canceled.
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	script := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git(root, "init", "-q", "--template=", mainDir)
	git(mainDir, "config", "extensions.worktreeConfig", "true")
	// Stand in for the privacy check and test gate without recursively running the suite.
	script(filepath.Join(bin, "go"), `
test "$1 $2 $3" = "run ./scripts/check-privacy -base"
test "$GIT_DIR" = "$(git rev-parse --absolute-git-dir)"
touch "$HOME/privacy"
`)
	script(filepath.Join(mainDir, "scripts", "test-gate.sh"), `
test -f "$HOME/privacy"
git init -q --template= "$HOME/child"
test -d "$HOME/child/.git"
test -z "${GIT_INDEX_FILE+x}${GIT_OBJECT_DIRECTORY+x}${GIT_CONFIG_COUNT+x}"
echo gate-ran
`)
	git(mainDir, "add", "scripts/test-gate.sh")
	git(mainDir, "-c", "user.name=test", "-c", "user.email=test@example.test", "commit", "-qm", "fixture")
	git(mainDir, "worktree", "add", "-q", "--detach", linked, "HEAD")
	gitDir := git(linked, "rev-parse", "--absolute-git-dir")
	common := filepath.Join(mainDir, ".git")
	files := map[string][]byte{}
	for _, file := range []string{
		filepath.Join(common, "config"),
		filepath.Join(common, "index"), filepath.Join(gitDir, "index"),
		filepath.Join(common, "HEAD"), filepath.Join(gitDir, "HEAD"),
	} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		files[file] = data
	}
	t.Cleanup(func() {
		for file, before := range files {
			if after, err := os.ReadFile(file); err != nil {
				t.Error(err)
			} else if !bytes.Equal(before, after) {
				t.Errorf("%s changed", file)
			}
		}
		for _, checkout := range []string{mainDir, linked} {
			if status := git(checkout, "status", "--porcelain"); status != "" {
				t.Errorf("unexpected changes in %s: %s", checkout, status)
			}
		}
	})

	hookEnv := append(slices.Clone(env),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GIT_DIR="+gitDir, "GIT_INDEX_FILE="+filepath.Join(gitDir, "index"),
		"GIT_OBJECT_DIRECTORY="+filepath.Join(common, "objects"), "GIT_CONFIG_COUNT=0",
	)
	return linked, git(linked, "rev-parse", "HEAD"), hookEnv
}
