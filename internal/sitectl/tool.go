// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"bytes"
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/mod/semver"
)

// ToolInstall is the build of this tool that bootstrap, migrate and layout
// install on a server.
type ToolInstall struct {
	Binary string // Linux build of this tool
	// Arch is the Go architecture (amd64, arm64) Binary must be built for:
	// the server's. The server also test-runs the upload before it replaces
	// its tool, which a wrong Arch alone would not catch.
	Arch string
	// AllowDowngrade replaces a newer installed tool with an older Binary,
	// or a release with a build that has no release version.
	AllowDowngrade bool
}

// serverMachines are the ELF machines of the server architectures.
var serverMachines = map[string]elf.Machine{
	"amd64": elf.EM_X86_64,
	"arm64": elf.EM_AARCH64,
}

// checkServerArch refuses an architecture no server runs.
func checkServerArch(arch string) error {
	if _, ok := serverMachines[arch]; !ok {
		return fmt.Errorf("server architecture %q: use amd64 or arm64", arch)
	}
	return nil
}

// goArchOf names an ELF machine by the Go architecture that builds it.
func goArchOf(machine elf.Machine) string {
	for arch, m := range serverMachines {
		if m == machine {
			return arch
		}
	}
	return machine.String()
}

// checkServerExecutable refuses a file that is not a Linux executable for
// the server architecture arch: not a regular file (a FIFO would block the
// read), not ELF, built for another system or another machine.
func checkServerExecutable(path, arch string) error {
	if err := checkServerArch(arch); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	f, err := elf.Open(path)
	if err != nil {
		return fmt.Errorf("%s is not a Linux executable (build it with GOOS=linux, or take it from the server's release archive): %w", path, err)
	}
	defer func() { _ = f.Close() }()
	if f.OSABI != elf.ELFOSABI_NONE && f.OSABI != elf.ELFOSABI_LINUX {
		return fmt.Errorf("%s is built for %s, not Linux", path, f.OSABI)
	}
	if want := serverMachines[arch]; f.Machine != want {
		return fmt.Errorf("%s is built for %s, not the server's %s: use the linux-%s build or archive, or the --arch the file was built for", path, goArchOf(f.Machine), arch, arch)
	}
	return nil
}

// olderTool reports whether version next is older than installed, both
// as Go records a build's module version (v0.34.0 for a tagged build, a
// pseudo-version for a build from a checkout, which sorts after the tag it
// follows). Versions that are not semantic versions, such as (devel), are
// not ordered here.
func olderTool(next, installed string) bool {
	return semver.IsValid(next) && semver.IsValid(installed) && semver.Compare(next, installed) < 0
}

// isToolVersion reports whether v is what `version` prints as a version:
// a semantic version, or Go's (devel) or (unknown). A banner line that
// starts with the tool's name is not mistaken for the answer.
func isToolVersion(v string) bool {
	return semver.IsValid(v) || v == "(devel)" || v == "(unknown)"
}

// legacyNoVersion is an older tool's answer to `version`, with exit 1: the
// Go tool before versions (on standard error) and the shell scripts' tool
// (on standard output).
var legacyNoVersion = regexp.MustCompile(`(?i)unknown command:? "?version`)

// installedToolVersion asks the server's tool for its version. "" with no
// error means none to compare: no tool there (exit 127) or one from before
// versions (exit 1, legacyNoVersion). Any other answer is an error that
// stops the install, with the last line ssh or the server printed: ssh
// failing (255) or killed, the tool failing otherwise, or answering
// without a "<tool> <version>" line.
func (a *App) installedToolVersion(ctx context.Context, host string) (string, error) {
	var out bytes.Buffer
	var said tailBuffer
	err := a.Exec(ctx, Cmd{Name: "ssh", Args: []string{"-C", host, a.ctl(), "version"}, Stdout: &out, Stderr: &said})
	var exitErr interface{ ExitCode() int } // *exec.ExitError, from RunCmd
	code := -1
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	}
	switch {
	case err == nil:
		name := filepath.Base(a.ctl())
		for line := range strings.Lines(out.String()) {
			if f := strings.Fields(line); len(f) >= 2 && f[0] == name && isToolVersion(f[1]) {
				return f[1], nil
			}
		}
		return "", fmt.Errorf("%s on %s answered `version` without a version: %q", a.ctl(), host, strings.TrimSpace(out.String()))
	case code == 127:
		return "", nil
	case code == 1 && legacyNoVersion.MatchString(out.String()+said.text()):
		return "", nil
	}
	return "", fmt.Errorf("asking %s on %s for its version: %w: %q", a.ctl(), host, err, said.lastLine())
}

// checkToolInstall runs before anything is uploaded: t.Binary must be a
// build of this tool (ToolVersion), no older than the server's tool and,
// over a release, a release itself, unless t.AllowDowngrade. It returns the
// line to log once the tool is installed. nil ToolVersion checks nothing.
// A dry run prints the question it would ask the server.
func (a *App) checkToolInstall(ctx context.Context, host string, t ToolInstall, dryRun bool) (string, error) {
	if a.ToolVersion == nil {
		return "", nil
	}
	next, err := a.ToolVersion(t.Binary)
	if err != nil {
		return "", err
	}
	if dryRun {
		a.logf("[dry-run] %s", Cmd{Name: "ssh", Args: []string{"-C", host, a.ctl(), "version"}})
		return "", nil
	}
	installed, err := a.installedToolVersion(ctx, host)
	if err != nil {
		return "", err
	}
	line := fmt.Sprintf("Installed %s %s", a.ctl(), next)
	switch {
	case installed == "":
		return line, nil
	case !semver.IsValid(installed):
		return fmt.Sprintf("%s, replacing %q (versions not compared)", line, installed), nil
	case semver.IsValid(next) && !olderTool(next, installed):
		return fmt.Sprintf("%s, replacing %s", line, installed), nil
	case t.AllowDowngrade:
		return fmt.Sprintf("%s, replacing %s (--allow-downgrade)", line, installed), nil
	case !semver.IsValid(next):
		return "", fmt.Errorf("%s on %s is release %s and %s has no release version (%s): install a release, or pass --allow-downgrade", a.ctl(), host, installed, t.Binary, next)
	}
	return "", fmt.Errorf("%s on %s is %s, newer than %s (%s): install the same or a newer release, or pass --allow-downgrade", a.ctl(), host, installed, t.Binary, next)
}
