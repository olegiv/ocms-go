// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	od, err := exec.LookPath("od")
	if err != nil {
		t.Skip("od is not installed")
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
	// The committed config trusts the addresses the dig stub resolves to. The
	// [build.args] decoy lists the dns case's address: reading the key outside
	// [env] would let that case pass.
	const flyConfig = "app = 'ocms-demo'\n\n[build.args]\n  OCMS_TRUSTED_PROXIES = '66.241.124.200,192.0.2.1'\n\n" +
		"[env]\n  OCMS_TRUSTED_PROXIES = '172.16.6.106,2a09:8280:1::cf:f0e6:0,66.241.124.107'\n"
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
		{name: "untrusted public IPv4 address", failure: "dns", want: 1},
		{name: "untrusted public IPv6 address", failure: "dns6", want: 1},
		{name: "failed AAAA lookup", failure: "dnsfail", want: 1},
		{name: "missing AAAA record", failure: "dnsnone", want: 1},
		{name: "public check failure", failure: "public", want: 1},
		{name: "public check retries curl errors", failure: "flaky"},
		{name: "public check with a truncated body", failure: "truncated", want: 1},
		{name: "probe resolves to the proxy peer", failure: "stalepeer", want: 1},
		{name: "probe resolves to an app address", failure: "appaddress", want: 1},
		{name: "probe missing from the logs", failure: "noprobe", want: 1},
		{name: "logs unreadable after the deploy", failure: "logsfail", want: 1},
		{name: "probe record arrives late", failure: "lateprobe"},
		{name: "probe ID cannot be generated", failure: "nood", want: 1},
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
  'logs -a')
    # The access log line for the deploy probe, resolved per case. An older
    # probe's line is always present, so only an exact match may count. In
    # the lateprobe case the line appears on the second read.
    reads=$(($(cat "$FIXTURE/logs-reads" 2>/dev/null || echo 0) + 1))
    echo "$reads" > "$FIXTURE/logs-reads"
    probe=$(grep -o 'deploy_probe=[a-z0-9-]*' "$FIXTURE/curl-calls" 2>/dev/null | tail -1 | cut -d= -f2)
    case "$FAILURE" in
      logsfail) echo 'Error: could not read logs' >&2; exit 1 ;;
      noprobe) from= ;;
      lateprobe) if [ "$reads" -ge 2 ]; then from=198.51.100.200; else from=; fi ;;
      stalepeer) from=172.16.9.9 ;;
      appaddress) from=66.241.124.107 ;;
      *) from=198.51.100.200 ;;
    esac
    printf 'app[1] msg="starting server"\n'
    printf 'app[1] "GET https://ocms-demo.fly.dev/health/live?deploy_probe=deploy-probe-%s HTTP/1.1" from 172.16.6.106 - 200 16B\n' "${probe#deploy-probe-}0"
    if [ -n "$from" ] && [ -n "$probe" ]; then
      printf 'app[1] "GET https://ocms-demo.fly.dev/health/live?deploy_probe=%s HTTP/1.1" from %s - 200 16B\n' "$probe" "$from"
    fi ;;
esac
`,
				"git": `#!/bin/sh
set -e
"$REAL_GIT" "$@"
# Return a failure even after writing a valid archive. Extraction succeeds
# and the script must still stop before it starts Docker.
if [ "$FAILURE" = archive ] && [ "${3:-}" = archive ]; then exit 17; fi
`,
				// "dig +noall +comments +answer TYPE NAME": the app's hostname
				// resolves to the trusted addresses unless the case changes one,
				// fails the AAAA lookup, or leaves it without an answer.
				"dig": `#!/bin/sh
type=$4
case "$FAILURE:$type" in
  dnsfail:AAAA) printf ';; ->>HEADER<<- opcode: QUERY, status: SERVFAIL, id: 1\n'; exit 0 ;;
  dnsnone:AAAA) printf ';; ->>HEADER<<- opcode: QUERY, status: NOERROR, id: 1\n'; exit 0 ;;
  dns:A) address=66.241.124.200 ;;
  *:A) address=66.241.124.107 ;;
  dns6:AAAA) address=2a09:8280:1::cf:f0e6:1 ;;
  *) address=2a09:8280:1::cf:f0e6:0 ;;
esac
printf ';; ->>HEADER<<- opcode: QUERY, status: NOERROR, id: 1\n;; ANSWER SECTION:\n'
printf '%s.\t300\tIN\t%s\t%s\n' "$5" "$type" "$address"
`,
				// The public homepage check passes unless the case fails it. In
				// the flaky case curl fails to connect twice before answering; in
				// the truncated case it gets a 200 but the body fails.
				"curl": `#!/bin/sh
for url do :; done
printf '%s\n' "$url" >> "$FIXTURE/curl-calls"
case "$FAILURE" in
  public) printf 403 ;;
  truncated)
    printf 200
    echo 'curl: (18) transfer closed with outstanding read data remaining' >&2
    exit 18 ;;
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
				// od fails in the nood case; otherwise the real one runs.
				"od": "#!/bin/sh\n[ \"$FAILURE\" != nood ] || exit 1\nexec \"$REAL_OD\" \"$@\"\n",
			})
			cmd := exec.Command(bash, append([]string{filepath.Join(checkout, script)}, tc.args...)...) // #nosec G204 -- repository script in a disposable checkout
			cmd.Dir = checkout
			if slices.Contains(tc.args, "--reset") {
				cmd.Dir = fixture // resolution must work outside the checkout too
			}
			cmd.Env = append(slices.Clone(gitEnv), "PATH="+stubs+string(os.PathListSeparator)+os.Getenv("PATH"),
				"HOME="+fixture, "TMPDIR="+tmp, "FIXTURE="+fixture, "REAL_GIT="+git, "REAL_OD="+od, "FAILURE="+tc.failure)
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
			// What each failing case must tell the operator.
			messages := map[string][]string{
				"dns":        {"resolves to 66.241.124.200"},
				"dns6":       {"resolves to 2a09:8280:1::cf:f0e6:1"},
				"dnsfail":    {"AAAA lookup for ocms-demo.fly.dev failed", "SERVFAIL"},
				"dnsnone":    {"no AAAA record"},
				"public":     {"answered HTTP 403", "Sentinel ban", "not rolled back"},
				"truncated":  {"did not load", "transfer closed", "not rolled back"},
				"stalepeer":  {"resolved this check's request to 172.16.9.9", "every visitor shares"},
				"appaddress": {"resolved this check's request to 66.241.124.107"},
				"noprobe":    {"is not in the Fly logs", "Recent logs"},
				"logsfail":   {"could not read the Fly logs"},
				"nood":       {"could not generate a probe ID"},
			}[tc.failure]
			for _, want := range messages {
				if !strings.Contains(string(out), want) {
					t.Errorf("output does not say %q:\n%s", want, out)
				}
			}
			beforeBuild := slices.Contains([]string{"archive", "dns", "dns6", "dnsfail", "dnsnone"}, tc.failure)
			if tc.failure == "build" || beforeBuild {
				requireWorkflowFileAbsent(t, filepath.Join(fixture, "fly-calls"))
			}
			if beforeBuild {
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
			// A passing homepage check is followed by the attribution probe.
			last := curls[len(curls)-1]
			homepageFailed := tc.failure == "public" || tc.failure == "truncated"
			probeSent := !homepageFailed && tc.failure != "nood"
			if !probeSent && last != "https://ocms-demo.fly.dev/" ||
				probeSent && !regexp.MustCompile(`^https://ocms-demo\.fly\.dev/health/live\?deploy_probe=deploy-probe-[0-9a-f]{16}$`).MatchString(last) {
				t.Errorf("unexpected last request %q", last)
			}
			probeFound := probeSent && tc.failure != "noprobe" && tc.failure != "logsfail"
			if probeFound && !strings.Contains(string(out), "resolved this check's request to") {
				t.Errorf("the attribution check did not report its result:\n%s", out)
			}
			homepageChecks := 0
			for _, curl := range curls {
				if curl == "https://ocms-demo.fly.dev/" {
					homepageChecks++
				}
			}
			wantChecks := map[string]int{"public": 12, "truncated": 12, "flaky": 3}[tc.failure]
			if wantChecks == 0 {
				wantChecks = 1
			}
			if homepageChecks != wantChecks {
				t.Errorf("homepage checked %d times, want %d\n%s", homepageChecks, wantChecks, out)
			}
			succeeded := strings.Contains(string(out), "Deployment complete")
			if succeeded != (tc.want == 0) {
				t.Errorf("success reported = %v for the %q case:\n%s", succeeded, tc.name, out)
			}
			calls := "deploy --local-only --image ocms-test\n"
			if reset {
				calls += "machines list -a ocms-demo -q\nssh console -C /app/scripts/reset-demo.sh -a ocms-demo\nmachines restart fixture-machine -a ocms-demo\n"
			}
			// Logs are read once with a failed homepage check; otherwise the
			// probe polls them until its record appears, up to six reads; and
			// again at the end for --reset and --logs.
			logReads := map[string]int{"nood": 0, "noprobe": 6, "logsfail": 6, "lateprobe": 2}
			reads, listed := logReads[tc.failure]
			if !listed {
				reads = 1
			}
			calls += strings.Repeat("logs -a ocms-demo --no-tail\n", reads)
			if succeeded && (reset || slices.Contains(tc.args, "--logs")) {
				calls += "logs -a ocms-demo --no-tail\n"
			}
			if got := readWorkflowFile(t, filepath.Join(fixture, "fly-calls")); string(got) != calls {
				t.Errorf("Fly commands = %q, want %q", got, calls)
			}
		})
	}
}
