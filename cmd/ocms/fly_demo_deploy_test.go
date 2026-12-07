// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestFlyDemoDeployUsesCommittedContext runs the actual deploy script against
// a disposable repository. Docker and Fly are stubs that record the source,
// arguments and config they would receive. The original script passed ignored
// modules and a dirty config to the build and deployment.
func TestFlyDemoDeployUsesCommittedContext(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	checkout := filepath.Join(t.TempDir(), "checkout with spaces")
	write := func(name, contents string) {
		t.Helper()
		path := filepath.Join(checkout, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const script = ".fly/scripts/deploy.sh"
	for _, name := range []string{script, ".gitignore", ".dockerignore"} {
		write(name, string(readWorkflowFile(t, filepath.Join("..", "..", name))))
	}
	// The committed config trusts the addresses the dig stub resolves to.
	const flyConfig = "app = 'ocms-demo'\n\n[env]\n  OCMS_TRUSTED_PROXIES = '172.16.6.106,2a09:8280:1::cf:f0e6:0,66.241.124.107'\n"
	write("fly.toml", flyConfig)
	write("custom/modules/doc.go", "package modules\n")
	write("custom/modules/imports_bookmarks.go", "package modules\n")
	write("custom/modules/bookmarks/register.go", "package bookmarks\n")
	gitEnv := []string{
		"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid",
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(git, args...) // #nosec G204 -- fixed Git operations in a disposable checkout
		cmd.Dir, cmd.Env = checkout, gitEnv
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q", "--template=")
	runGit("add", "--all")
	commit := runGit("commit-tree", runGit("write-tree"), "-m", "Demo fixture")
	write(".git/HEAD", commit+"\n")
	short := runGit("rev-parse", "--short", commit)
	write("custom/modules/weather/register.go", "package weather\n")
	write("custom/modules/imports_weather.go", "package modules\n")
	write("custom/modules/bookmarks/register.go", "package local_edit\n")
	write("fly.toml", "app = 'worktree-app'\n")
	runGit("add", "--", "fly.toml")
	runGit("check-ignore", "custom/modules/weather/register.go", "custom/modules/imports_weather.go")

	for _, tc := range []struct {
		name, failure string
		args          []string
		want          int
	}{
		{name: "default"},
		{name: "reset and logs", args: []string{"--reset", "--logs"}},
		{name: "build failure", failure: "build", want: 23},
		{name: "archive failure", failure: "archive", want: 17},
		{name: "untrusted public address", failure: "dns", want: 1},
		{name: "public check failure", failure: "public", want: 1},
		{name: "public check retries curl errors", failure: "flaky"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := t.TempDir()
			stubs := filepath.Join(fixture, "bin")
			tmp := filepath.Join(fixture, "tmp with spaces")
			for _, dir := range []string{stubs, tmp} {
				if err := os.Mkdir(dir, 0o750); err != nil {
					t.Fatal(err)
				}
			}
			writeStubs(t, stubs, map[string]string{
				"docker": `#!/bin/sh
set -e
printf '%s\n' "$@" > "$FIXTURE/build-args"
for context do :; done
cd "$context"
find custom/modules -type f | LC_ALL=C sort > "$FIXTURE/module-files"
cp custom/modules/bookmarks/register.go "$FIXTURE/bookmarks"
[ "$FAILURE" != build ] || exit 23
`,
				"fly": `#!/bin/sh
set -e
printf '%s\n' "$*" >> "$FIXTURE/fly-calls"
case "$1 $2" in
  'deploy --local-only') cp fly.toml "$FIXTURE/deploy-config" ;;
  'machines list') printf 'fixture-machine\n' ;;
esac
`,
				"git": `#!/bin/sh
set -e
"$REAL_GIT" "$@"
# Return a failure even after writing a valid archive. Extraction succeeds
# and the script must still stop before it starts Docker.
if [ "$FAILURE" = archive ] && [ "${3:-}" = archive ]; then exit 17; fi
`,
				// The app's hostname resolves to the trusted addresses, except in
				// the dns case, where its IPv4 address is one fly.toml lacks.
				"dig": `#!/bin/sh
case "$2" in
  A) if [ "$FAILURE" = dns ]; then printf '66.241.124.200\n'; else printf '66.241.124.107\n'; fi ;;
  AAAA) printf '2a09:8280:1::cf:f0e6:0\n' ;;
esac
`,
				// The public homepage check passes unless the case fails it. In
				// the flaky case curl fails to connect twice before answering.
				"curl": `#!/bin/sh
for url do :; done
printf '%s\n' "$url" >> "$FIXTURE/curl-calls"
case "$FAILURE" in
  public) printf 403 ;;
  flaky)
    failures=$(cat "$FIXTURE/curl-failures" 2>/dev/null || echo 0)
    if [ "$failures" -lt 2 ]; then
      echo $((failures + 1)) > "$FIXTURE/curl-failures"
      printf 000
      echo 'curl: (7) Failed to connect' >&2
      exit 7
    fi
    printf 200 ;;
  *) printf 200 ;;
esac
`,
				"sleep": "#!/bin/sh\nexit 0\n",
			})
			cmd := exec.Command(bash, append([]string{filepath.Join(checkout, script)}, tc.args...)...) // #nosec G204 -- repository script in a disposable checkout
			cmd.Dir = checkout
			if slices.Contains(tc.args, "--reset") {
				cmd.Dir = fixture // resolution must work outside the checkout too
			}
			cmd.Env = append(slices.Clone(gitEnv), "PATH="+stubs+string(os.PathListSeparator)+os.Getenv("PATH"),
				"HOME="+fixture, "TMPDIR="+tmp, "FIXTURE="+fixture, "REAL_GIT="+git, "FAILURE="+tc.failure)
			out, err := cmd.CombinedOutput()
			code := 0
			if err != nil {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatal(err)
				}
				code = exitErr.ExitCode()
			}
			if code != tc.want {
				t.Fatalf("deploy exit = %d, want %d\n%s", code, tc.want, out)
			}
			if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
				t.Errorf("temporary build context was left behind: %v, %v", entries, err)
			}
			if tc.failure == "build" || tc.failure == "archive" || tc.failure == "dns" {
				requireWorkflowFileAbsent(t, filepath.Join(fixture, "fly-calls"))
			}
			if tc.failure == "dns" && !strings.Contains(string(out), "resolves to 66.241.124.200") {
				t.Errorf("an untrusted public address was not named:\n%s", out)
			}
			if tc.failure == "archive" || tc.failure == "dns" {
				requireWorkflowFileAbsent(t, filepath.Join(fixture, "build-args"))
				return
			}
			files := readWorkflowFile(t, filepath.Join(fixture, "module-files"))
			const wanted = "custom/modules/bookmarks/register.go\ncustom/modules/doc.go\ncustom/modules/imports_bookmarks.go\n"
			if string(files) != wanted {
				t.Errorf("Docker saw the wrong module files:\n%s", files)
			}
			if got := readWorkflowFile(t, filepath.Join(fixture, "bookmarks")); string(got) != "package bookmarks\n" {
				t.Errorf("Docker saw modified Bookmarks source: %q", got)
			}
			args := strings.Split(strings.TrimSpace(string(readWorkflowFile(t, filepath.Join(fixture, "build-args")))), "\n")
			for _, want := range []string{"VERSION=" + short, "GIT_COMMIT=" + short, "linux/amd64", "ocms-test"} {
				if !slices.Contains(args, want) {
					t.Errorf("Docker did not get %q in %q", want, args)
				}
			}
			reset := slices.Contains(tc.args, "--reset")
			if slices.Contains(args, "--no-cache") != reset {
				t.Errorf("Docker cache arguments differ from the reset contract: %q", args)
			}
			if tc.failure == "build" {
				return
			}
			if got := readWorkflowFile(t, filepath.Join(fixture, "deploy-config")); string(got) != flyConfig {
				t.Errorf("Fly saw modified config: %q", got)
			}
			curls := strings.Split(strings.TrimSpace(string(readWorkflowFile(t, filepath.Join(fixture, "curl-calls")))), "\n")
			if last := curls[len(curls)-1]; last != "https://ocms-demo.fly.dev/" {
				t.Errorf("deploy did not end by checking the public homepage; last curl was %q", last)
			}
			homepageChecks := 0
			for _, curl := range curls {
				if curl == "https://ocms-demo.fly.dev/" {
					homepageChecks++
				}
			}
			wantChecks := map[string]int{"public": 12, "flaky": 3}[tc.failure]
			if wantChecks == 0 {
				wantChecks = 1
			}
			if homepageChecks != wantChecks {
				t.Errorf("homepage checked %d times, want %d\n%s", homepageChecks, wantChecks, out)
			}
			succeeded := strings.Contains(string(out), "Deployment complete")
			if succeeded != (tc.failure != "public") {
				t.Errorf("success reported = %v for the %q case:\n%s", succeeded, tc.name, out)
			}
			if tc.failure == "public" {
				for _, want := range []string{"answered HTTP 403", "Sentinel ban", "not rolled back"} {
					if !strings.Contains(string(out), want) {
						t.Errorf("failing public check does not say %q:\n%s", want, out)
					}
				}
			}
			calls := "deploy --local-only --image ocms-test\n"
			if reset {
				calls += "machines list -a ocms-demo -q\nssh console -C /app/scripts/reset-demo.sh -a ocms-demo\nmachines restart fixture-machine -a ocms-demo\nlogs -a ocms-demo --no-tail\n"
			}
			if tc.failure == "public" {
				calls += "logs -a ocms-demo --no-tail\n" // recent logs come with the failure
			}
			if got := readWorkflowFile(t, filepath.Join(fixture, "fly-calls")); string(got) != calls {
				t.Errorf("Fly commands = %q, want %q", got, calls)
			}
		})
	}
}
