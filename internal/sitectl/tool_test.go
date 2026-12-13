// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/olegiv/ocms-go/internal/testutil/elfstub"
)

// writeTool writes a file for an upload and returns its path.
func writeTool(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// shellError returns the error sh gives for script: an exit code, or a
// signal.
func shellError(t *testing.T, script string) error {
	t.Helper()
	err := exec.Command("sh", "-c", script).Run()
	if err == nil {
		t.Fatalf("sh -c %q succeeded", script)
	}
	return err
}

func TestCheckServerExecutable(t *testing.T) {
	freeBSD := elfstub.Linux("amd64", "x")
	freeBSD[elf.EI_OSABI] = byte(elf.ELFOSABI_FREEBSD)
	for name, tc := range map[string]struct {
		data []byte
		arch string
		ok   bool
	}{
		"amd64 build on amd64":   {elfstub.Linux("amd64", "x"), "amd64", true},
		"arm64 build on arm64":   {elfstub.Linux("arm64", "x"), "arm64", true},
		"amd64 build on arm64":   {elfstub.Linux("amd64", "x"), "arm64", false},
		"arm64 build on amd64":   {elfstub.Linux("arm64", "x"), "amd64", false},
		"386 build":              {elfstub.Linux("386", "x"), "amd64", false},
		"FreeBSD build":          {freeBSD, "amd64", false},
		"macOS build":            {[]byte("\xcf\xfa\xed\xfe\x0c\x00\x00\x01 Mach-O"), "arm64", false},
		"only an ELF signature":  {[]byte("\x7fELFtool"), "amd64", false},
		"unknown server machine": {elfstub.Linux("amd64", "x"), "riscv64", false},
		"no architecture":        {elfstub.Linux("amd64", "x"), "", false},
	} {
		err := checkServerExecutable(writeTool(t, tc.data), tc.arch)
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v, want ok=%v", name, err, tc.ok)
		}
	}
	// A FIFO is refused without being opened: reading one would block.
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkServerExecutable(fifo, "amd64"); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("FIFO: %v", err)
	}
}

func TestOlderTool(t *testing.T) {
	for _, tc := range []struct {
		next, installed string
		older           bool
	}{
		{"v0.33.0", "v0.34.0", true},
		{"v0.34.0", "v0.34.0", false},
		{"v0.35.0", "v0.34.0", false},
		{"v0.34.1-0.20261208010203-abcdef012345+dirty", "v0.34.0", false}, // a build after v0.34.0
		{"v0.34.1-0.20261208010203-abcdef012345", "v0.35.0", true},
		{"v0.34.0+dirty", "v0.34.0", false},
		{"(devel)", "v0.34.0", false}, // not ordered here (checkToolInstall decides)
		{"v0.33.0", "(devel)", false},
		{"", "v0.34.0", false},
	} {
		if got := olderTool(tc.next, tc.installed); got != tc.older {
			t.Errorf("olderTool(%q, %q) = %v, want %v", tc.next, tc.installed, got, tc.older)
		}
	}
}

// TestABootstrapRefusesAToolTheServerCannotRun: bootstrap, migrate and
// layout install a build for the server's architecture only, and only a
// build of this tool, checked before anything reaches the server, in a dry
// run too: a wrong file would replace a working tool, and with it the one
// root's cron jobs run, by one that cannot do their work.
func TestABootstrapRefusesAToolTheServerCannotRun(t *testing.T) {
	notTheTool := errors.New("a build of another program")
	for name, tc := range map[string]struct {
		data   []byte
		isTool bool
	}{
		"arm64 build":            {elfstub.Linux("arm64", "tool"), true},
		"macOS build":            {[]byte("\xcf\xfa\xed\xfe\x0c\x00\x00\x01 Mach-O"), true},
		"not even ELF":           {[]byte("#!/bin/sh\n"), true},
		"another program, amd64": {elfstub.Linux("amd64", "app"), false},
	} {
		env := newTestEnv(t)
		var calls int
		env.Exec = func(context.Context, Cmd) error { calls++; return nil }
		env.ToolVersion = func(string) (string, error) {
			if !tc.isTool {
				return "", notTheTool
			}
			return "v0.34.0", nil
		}
		tool := ToolInstall{Binary: writeTool(t, tc.data), Arch: "amd64"}
		for op, install := range map[string]func(dryRun bool) error{
			"bootstrap": func(dry bool) error { return env.Bootstrap(t.Context(), "root@server", tool, dry) },
			"update":    func(dry bool) error { return env.UpdateController(t.Context(), "root@server", tool, dry) },
			"migrate": func(dry bool) error {
				return env.MigrateServer(t.Context(), "root@server", tool, []string{"--plan"}, dry)
			},
			"layout": func(dry bool) error {
				return env.LayoutServer(t.Context(), "root@server", tool, []string{"shared", "--plan"}, dry)
			},
		} {
			for _, dry := range []bool{false, true} {
				if err := install(dry); err == nil {
					t.Errorf("%s, %s (dry run %v): accepted", name, op, dry)
				}
			}
		}
		if calls != 0 {
			t.Errorf("%s: %d commands reached the server", name, calls)
		}
	}
}

// TestABootstrapRefusesADowngrade: before the upload, bootstrap asks the
// server's tool for its version. No tool (127) and a tool from before
// versions (both legacy answers) leave nothing to compare. An older build,
// or a build without a release version over a release, needs
// --allow-downgrade. Any other answer stops the install, saying what ssh
// or the server printed. The install says what it replaced.
func TestABootstrapRefusesADowngrade(t *testing.T) {
	answer := func(stdout, stderr, script string) func(t *testing.T, c Cmd) error {
		return func(t *testing.T, c Cmd) error {
			_, _ = io.WriteString(c.Stdout, stdout)
			_, _ = io.WriteString(c.Stderr, stderr)
			if script == "" {
				return nil
			}
			return shellError(t, script)
		}
	}
	for name, tc := range map[string]struct {
		next   string
		probe  func(t *testing.T, c Cmd) error
		allow  bool
		logged string // "" for a refusal
	}{
		"older":                             {"v0.33.0", answer("appctl v0.34.0 (commit 0123456789ab)\n", "", ""), false, ""},
		"older, allowed":                    {"v0.33.0", answer("appctl v0.34.0\n", "", ""), true, "replacing v0.34.0 (--allow-downgrade)"},
		"same":                              {"v0.34.0", answer("appctl v0.34.0\n", "", ""), false, "replacing v0.34.0"},
		"newer":                             {"v0.35.0", answer("appctl v0.34.0\n", "", ""), false, "replacing v0.34.0"},
		"build after a release":             {"v0.34.1-0.20261208010203-abcdef012345+dirty", answer("appctl v0.34.0\n", "", ""), false, "replacing v0.34.0"},
		"unversioned build over a release":  {"(devel)", answer("appctl v0.34.0\n", "", ""), false, ""},
		"unversioned build, allowed":        {"(devel)", answer("appctl v0.34.0\n", "", ""), true, "replacing v0.34.0 (--allow-downgrade)"},
		"unversioned tool on the server":    {"v0.33.0", answer("appctl (devel)\n", "", ""), false, `replacing "(devel)" (versions not compared)`},
		"login banner before the answer":    {"v0.33.0", answer("Welcome to Ubuntu\nappctl v0.35.0\n", "", ""), false, ""},
		"an answer without a version":       {"v0.33.0", answer("Welcome to Ubuntu\n", "", ""), false, ""},
		"a banner naming the tool":          {"v0.33.0", answer("appctl maintenance window tonight\nappctl v0.35.0\n", "", ""), false, ""},
		"no tool there":                     {"v0.33.0", answer("", "sh: appctl: not found\n", "exit 127"), false, "Installed"},
		"Go tool from before versions":      {"v0.33.0", answer("", "appctl: unknown command \"version\" (see appctl help)\n", "exit 1"), false, "Installed"},
		"shell tool from before versions":   {"v0.33.0", answer("\x1b[0;31m[ERROR]\x1b[0m Unknown command: version\nUsage: ...\n", "", "exit 1"), false, "Installed"},
		"the tool fails otherwise":          {"v0.33.0", answer("", "appctl: database is locked\n", "exit 1"), false, ""},
		"the tool cannot execute (126)":     {"v0.33.0", answer("", "Exec format error\n", "exit 126"), false, ""},
		"the tool crashes (139)":            {"v0.33.0", answer("", "", "exit 139"), false, ""},
		"server not reached (255)":          {"v0.33.0", answer("", "ssh: Could not resolve hostname server\n", "exit 255"), false, ""},
		"probe killed, allowed or not (-1)": {"v0.33.0", answer("", "", "kill -9 $$"), true, ""},
	} {
		env := newTestEnv(t)
		env.ToolVersion = func(string) (string, error) { return tc.next, nil }
		installed := false
		env.Exec = func(_ context.Context, c Cmd) error {
			switch {
			case strings.HasSuffix(c.String(), env.ctl()+" version"):
				return tc.probe(t, c)
			case strings.Contains(c.String(), "mktemp "+env.binDir()):
				installed = true
			}
			return nil
		}
		tool := ToolInstall{Binary: writeTool(t, elfstub.Linux("amd64", "tool")), Arch: "amd64", AllowDowngrade: tc.allow}
		err := env.UpdateController(t.Context(), "root@server", tool, false)
		if tc.logged == "" {
			if err == nil || installed {
				t.Errorf("%s: %v (installed: %v), want a refusal before the upload", name, err, installed)
			}
			if name == "server not reached (255)" && (err == nil || !strings.Contains(err.Error(), "Could not resolve hostname")) {
				t.Errorf("%s: the error does not say what ssh printed: %v", name, err)
			}
			continue
		}
		if err != nil || !installed {
			t.Errorf("%s: %v (installed: %v)", name, err, installed)
		}
		if want := "Installed " + env.ctl() + " " + tc.next; !strings.Contains(env.out.String(), want) || !strings.Contains(env.out.String(), tc.logged) {
			t.Errorf("%s: output lacks %q and %q:\n%s", name, want, tc.logged, env.out)
		}
	}
}

// runInstallLine runs the line bootstrap sends to the server here, with
// upload as what the server receives.
func runInstallLine(ctx context.Context, c Cmd, upload io.Reader) error {
	sh := exec.CommandContext(ctx, "sh", "-c", c.Args[2])
	sh.Stdin, sh.Stdout, sh.Stderr = upload, c.Stdout, c.Stderr
	return sh.Run()
}

// TestAToolTheServerCannotRunReplacesNothing: the server stages the upload
// under a name of its own and runs it before the rename, so a build it
// cannot run (here: an ELF stub, which runs nowhere) leaves the working
// tool in place and no staged file behind.
func TestAToolTheServerCannotRunReplacesNothing(t *testing.T) {
	env := newTestEnv(t)
	writeFiles(t, env.binDir(), map[string]string{filepath.Base(env.ctl()): "#!/bin/sh\necho working\n"})
	env.Exec = func(ctx context.Context, c Cmd) error {
		if c.Name != "ssh" || len(c.Args) != 3 || !strings.HasPrefix(c.Args[2], "set -e;") {
			return errors.New("unexpected command: " + c.String())
		}
		return runInstallLine(ctx, c, c.Stdin)
	}
	tool := ToolInstall{Binary: writeTool(t, elfstub.Linux("amd64", "tool")), Arch: "amd64"}
	err := env.UpdateController(t.Context(), "root@server", tool, false)
	if err == nil {
		t.Fatal("a tool the server cannot run replaced the working one")
	}
	if got := readFile(t, env.ctl()); got != "#!/bin/sh\necho working\n" {
		t.Errorf("the working tool was replaced: %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(env.binDir(), ".*")); len(left) != 0 {
		t.Errorf("staged files left behind: %v", left)
	}
}

// TestADeployRefusesABinaryForAnotherArchitecture: the binary a deploy
// uploads, given or built, must be built for the server's architecture;
// the check runs before anything reaches the server, after the build.
func TestADeployRefusesABinaryForAnotherArchitecture(t *testing.T) {
	env := newTestEnv(t)
	o := DeployOpts{Host: "root@server", Sites: []string{"a"}, Binary: writeTool(t, elfstub.Linux("amd64", "app")), Arch: "arm64"}
	if err := env.Deploy(t.Context(), o); err == nil || !strings.Contains(err.Error(), "not the server's arm64") {
		t.Fatalf("deploy of an amd64 binary to arm64: %v", err)
	}
	if got := sshCalls(env); len(got) != 0 {
		t.Errorf("reached the server: %v", got)
	}
	o.Arch = ""
	if err := env.Deploy(t.Context(), o); err == nil {
		t.Error("a deploy without the server's architecture was accepted")
	}

	// Built: the build writes the binary, the check reads what it wrote.
	built := filepath.Join(t.TempDir(), "app-linux-arm64")
	o = DeployOpts{Host: "root@server", Sites: []string{"a"}, Binary: built, Arch: "arm64", Build: []string{"build"}}
	ran := false
	forward := env.Exec
	env.Exec = func(ctx context.Context, c Cmd) error {
		if c.Name == "build" {
			ran = true
			return os.WriteFile(built, elfstub.Linux("amd64", "built"), 0o600)
		}
		return forward(ctx, c)
	}
	env.host.calls = nil
	if err := env.Deploy(t.Context(), o); err == nil || !strings.Contains(err.Error(), "not the server's arm64") || !ran {
		t.Errorf("a build for the wrong architecture: %v (built: %v)", err, ran)
	}
	if got := sshCalls(env); len(got) != 0 {
		t.Errorf("reached the server after the build: %v", got)
	}
}

// TestADeployRefusesTheToolAsTheApplication: a build of this tool given as
// the application binary (the archive holds both) is refused before the
// server is contacted.
func TestADeployRefusesTheToolAsTheApplication(t *testing.T) {
	env := newTestEnv(t)
	bin := writeTool(t, elfstub.Linux("amd64", "tool"))
	env.ToolVersion = func(path string) (string, error) {
		if path == bin {
			return "v0.34.0", nil
		}
		return "", errors.New("not the tool")
	}
	err := env.Deploy(t.Context(), DeployOpts{Host: "root@server", Sites: []string{"a"}, Binary: bin, Arch: "amd64"})
	if err == nil || !strings.Contains(err.Error(), "not of the application") {
		t.Fatalf("deploy of the tool as the application: %v", err)
	}
	if got := sshCalls(env); len(got) != 0 {
		t.Errorf("reached the server: %v", got)
	}
}

// TestTheServerRefusesABinaryForAnotherArchitecture: the server's install
// checks an upload against the architecture it runs, whatever --arch the
// workstation was given, before anything is installed.
func TestTheServerRefusesABinaryForAnotherArchitecture(t *testing.T) {
	env := newTestEnv(t)
	env.ServerArch = "arm64"
	for arch, ok := range map[string]bool{"amd64": false, "arm64": true} {
		data := elfstub.Linux(arch, "release")
		digest := sha256.Sum256(data)
		path, _, err := env.receive(bytes.NewReader(data), hex.EncodeToString(digest[:]))
		if (err == nil) != ok {
			t.Errorf("a %s upload on an arm64 server: %v", arch, err)
		}
		if err == nil {
			_ = os.Remove(path)
		}
	}
}
