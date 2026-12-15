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
	"strings"
	"testing"

	"github.com/olegiv/ocms-go/internal/sitectl"
	"github.com/olegiv/ocms-go/internal/testutil/elfstub"
)

// releaseDownloadSection returns the guide's "From a release download"
// section (docs/deploy-ubuntu-plesk.md).
func releaseDownloadSection(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "deploy-ubuntu-plesk.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(data), "\n### From a release download\n")
	if !ok {
		t.Fatal(`docs/deploy-ubuntu-plesk.md has no "From a release download" section`)
	}
	if end := strings.Index(section, "\n## "); end >= 0 {
		section = section[:end]
	}
	return section
}

// TestReleaseDownloadIsVerifiedBeforeUse: the guide downloads both archives
// of one tag with curl -f, verifies each against this repository's release
// workflow and that tag before extracting either into a new directory, and
// stops at the first failure.
func TestReleaseDownloadIsVerifiedBeforeUse(t *testing.T) {
	section := releaseDownloadSection(t)
	var lines []string
	for line := range strings.SplitSeq(section, "\n") {
		lines = append(lines, strings.TrimSpace(line))
	}
	index := func(want string) int {
		for i, line := range lines {
			if line == want {
				return i
			}
		}
		t.Errorf("the guide's release download lost %q", want)
		return -1
	}
	setEU := index("set -eu")
	loop := index("for a in ocms-darwin-arm64 ocms-linux-amd64; do")
	download := index(`curl -fLO "https://github.com/olegiv/ocms-go/releases/download/$v/$a.tar.gz"`)
	verify := index(`gh attestation verify "$a.tar.gz" --repo olegiv/ocms-go \`)
	index(`--source-ref "refs/tags/$v" \`)
	index(`--signer-workflow olegiv/ocms-go/.github/workflows/release.yml`)
	mkdir := index(`mkdir "workstation-$v" "server-$v"`)
	index(`tar -xzf ocms-darwin-arm64.tar.gz -C "workstation-$v"`)
	extract := index(`tar -xzf ocms-linux-amd64.tar.gz -C "server-$v"`)
	index(`w=workstation-$v s=server-$v`)
	closing := -1
	for i := setEU + 1; setEU >= 0 && i < len(lines); i++ {
		if lines[i] == ")" {
			closing = i
			break
		}
	}
	if setEU < 0 || loop < setEU || download < loop || verify < download || mkdir < verify || extract < mkdir || closing < extract {
		t.Error("the guide's release download does not download, verify, and only then extract, all under set -eu")
	}

	// The README's quick start chains its steps: nothing is extracted or
	// run after a failed download or verification.
	readme, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	quickStart := "v=$(gh release view --repo olegiv/ocms-go --json tagName --jq .tagName) &&\n" +
		"  curl -fLO \"https://github.com/olegiv/ocms-go/releases/download/$v/ocms-linux-amd64.tar.gz\" &&\n" +
		"  gh attestation verify ocms-linux-amd64.tar.gz --repo olegiv/ocms-go \\\n" +
		"    --source-ref \"refs/tags/$v\" --signer-workflow olegiv/ocms-go/.github/workflows/release.yml &&\n" +
		"  tar -xzf ocms-linux-amd64.tar.gz &&\n" +
		"  ./ocms -version\n"
	if !strings.Contains(string(readme), quickStart) {
		t.Error("the README's quick start does not resolve the tag and chain download, pinned verification, extraction and the first run")
	}
}

// TestReleaseDownloadCommandsNeedNoCheckout: the guide's ocmsctl commands
// for a release download run from an empty directory with nothing but the
// two archives' files: bootstrap installs the server archive's ocmsctl and
// prepares the server, and the deploy installs its ocms while the registry
// is still empty, starting nothing.
func TestReleaseDownloadCommandsNeedNoCheckout(t *testing.T) {
	w := newWorld(t)
	server := t.TempDir()
	ctl, cms := filepath.Join(server, "ocmsctl"), filepath.Join(server, "ocms")
	for path, data := range map[string][]byte{ctl: elfstub.Linux("amd64", "ocmsctl"), cms: elfstub.Linux("amd64", "ocms")} {
		if err := os.WriteFile(path, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var uploaded []byte
	const runnable = "#!/bin/sh\nexit 0\n"
	forward := w.local.Exec
	w.local.Exec = func(ctx context.Context, c sitectl.Cmd) error {
		// The installer line bootstrap sends: run it here, on the test server.
		// It test-runs the upload, which no ELF stub survives: record what
		// was sent, and let the line install a stand-in that runs.
		if c.Name == "ssh" && len(c.Args) == 3 && c.Args[1] == "root@server" && strings.HasPrefix(c.Args[2], "set -e;") {
			var err error
			if uploaded, err = io.ReadAll(c.Stdin); err != nil {
				return err
			}
			sh := exec.CommandContext(ctx, "sh", "-c", c.Args[2])
			sh.Stdin, sh.Stdout, sh.Stderr = strings.NewReader(runnable), c.Stdout, c.Stderr
			return sh.Run()
		}
		return forward(ctx, c)
	}
	section := releaseDownloadSection(t)
	chdirTemp(t)
	empty, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	var ran []string
	chained := false
	for line := range strings.SplitSeq(section, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), `"$w/ocmsctl" `)
		if !ok {
			continue
		}
		if rest, ok = strings.CutSuffix(rest, " &&"); ok && len(ran) == 0 {
			chained = true // the deploy runs only when bootstrap worked
		}
		args := strings.Fields(rest)
		if len(args) == 0 {
			t.Fatalf("missing ocmsctl command in %q", line)
		}
		for i, field := range args {
			switch strings.Trim(field, `"`) {
			case "root@server.example.com":
				field = "root@server"
			case "$s/ocmsctl":
				field = ctl
			case "$s/ocms":
				field = cms
			}
			if strings.Contains(field, "$") {
				t.Fatalf("unresolved %s in the guide's %q", field, line)
			}
			args[i] = field
		}
		if err := run(t.Context(), w.local, args, nil); err != nil {
			t.Fatalf("%q from an empty directory: %v\n%s", args, err, w.out)
		}
		ran = append(ran, args[0])
	}
	if strings.Join(ran, " ") != "bootstrap deploy" || !chained {
		t.Fatalf("the guide's commands were %q (chained: %v), want bootstrap && deploy", ran, chained)
	}
	if want, err := os.ReadFile(ctl); err != nil || !bytes.Equal(uploaded, want) {
		t.Errorf("bootstrap did not upload the archive's ocmsctl (%d bytes sent): %v", len(uploaded), err)
	}
	if info, err := os.Stat(filepath.Join(w.server.Root, "bin", "ocmsctl")); err != nil || info.Mode().Perm() != 0o755 || info.Size() != int64(len(runnable)) {
		t.Errorf("the server's ocmsctl is not what its install line installed: %v %v", info, err)
	}
	want, err := os.ReadFile(cms)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(w.server.Root, "bin", "ocms")); err != nil || !bytes.Equal(got, want) {
		t.Errorf("the server's ocms is not the archive's: %v", err)
	}
	for _, call := range w.systemctl {
		if strings.HasPrefix(call, "start") || strings.HasPrefix(call, "restart") {
			t.Errorf("a fresh server's first deploy ran systemctl %s", call)
		}
	}
	if entries, err := os.ReadDir(empty); err != nil || len(entries) != 0 {
		t.Errorf("the commands wrote into the working directory: %v %v", entries, err)
	}
}
