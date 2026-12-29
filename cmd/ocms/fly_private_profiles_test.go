// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFlyPrivateProfiles(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, ignore := range []string{".gitignore", ".dockerignore"} {
		rules := "\n" + string(readWorkflowFile(t, filepath.Join(root, ignore))) + "\n"
		for _, name := range []string{"fly.toml", "fly.*.toml"} {
			if ignore == ".dockerignore" {
				name = "**/" + name + "*"
			}
			if !strings.Contains(rules, "\n"+name+"\n") {
				t.Errorf("%s must exclude %s", ignore, name)
			}
		}
	}
	for _, name := range []string{"fly.toml", "fly.staging.toml", "fly.staging.bootstrap.toml"} {
		text := string(readWorkflowFile(t, filepath.Join(root, name+".example")))
		if !strings.Contains(text, "app = 'example-") || strings.Contains(text, "OCMS_SESSION_SECRET =") {
			t.Errorf("expected a sample app without credentials in %s.example", name)
		}
	}
}

// The CLI stub accepts the JSON representation of each fixture. Use the real
// shell script and jq checks, without using the owner's Fly account or files.
func TestFlyPrepareStaging(t *testing.T) {
	for _, tool := range []string{"bash", "jq", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	const public = `{"app":"test-stage","primary_region":"ams",
		"mounts":[{"source":"stage_data","destination":"/app/data"}],
		"http_service":{"force_https":true},
		"env":{"OCMS_SITE_URL":"https://test-stage.fly.dev","OCMS_ENV":"staging",
		"OCMS_REQUIRE_MFA":"true","OCMS_DEMO_MODE":"false","OCMS_DO_SEED":"false","OCMS_OAUTH_ENABLED":"true"}}`
	bootstrap := strings.NewReplacer(`"http_service":{"force_https":true},`, "", `"staging"`, `"development"`,
		`"OCMS_DO_SEED":"false"`, `"OCMS_DO_SEED":"true","OCMS_AI_DISABLED":"true"`, `"OCMS_OAUTH_ENABLED":"true"`, `"OCMS_OAUTH_ENABLED":"false"`).Replace(public)
	script, err := filepath.Abs("../../.fly/scripts/prepare-staging.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, firstBoot string }{
		{"valid", bootstrap},
		{"missing", ""},
		{"wrong app", strings.ReplaceAll(bootstrap, "test-stage", "other-stage")},
		{"other volume", strings.Replace(bootstrap, "stage_data", "other_data", 1)},
		{"public bootstrap", strings.Replace(bootstrap, "{", `{"http_service":{"force_https":true},`, 1)},
		{"legacy services", strings.Replace(bootstrap, "{", `{"services":[{}],`, 1)},
		{"MFA off", strings.Replace(bootstrap, `"OCMS_REQUIRE_MFA":"true"`, `"OCMS_REQUIRE_MFA":"false"`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			bin, profiles, tmp := filepath.Join(root, "bin"), filepath.Join(root, "private files"), filepath.Join(root, "builds")
			for _, dir := range []string{bin, profiles, tmp} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			writeStubs(t, bin, map[string]string{
				"flyctl": `#!/bin/sh
case "$1 $2 $3 $4" in
  "config validate --strict --config") test -s "$5" ;;
  "config show --local --config") cat "$5" ;;
  *) exit 33 ;;
esac
`,
				"git": `#!/bin/sh
case "$3" in
  rev-parse) echo abcdef ;;
  archive)
    [ "$5" = abcdef ] && [ "$8" = ':(exclude)fly*.toml' ] || exit 34
    tar -cf - -C "$HOME" tracked ;;
  *) exit 35 ;;
esac
`,
			})
			files := map[string]string{filepath.Join(root, "tracked"): "source", filepath.Join(profiles, "fly.staging.toml"): public}
			if tc.firstBoot != "" {
				files[filepath.Join(profiles, "fly.staging.bootstrap.toml")] = tc.firstBoot
			}
			for file, data := range files {
				if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("bash", script) // #nosec G204 -- fixed script, isolated CLI stubs
			cmd.Dir = root
			cmd.Env = []string{"HOME=" + root, "PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "TMPDIR=" + tmp, "OCMS_FLY_CONFIG_DIR=" + profiles}
			out, err := cmd.Output()
			if tc.name != "valid" {
				if err == nil {
					t.Fatal("unsafe profile accepted")
				}
				if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
					t.Fatal("private snapshots left behind")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			work := strings.TrimSpace(string(out))
			for name, want := range map[string]string{"revision": "abcdef\n", "source/tracked": "source", "fly.staging.toml": public, "fly.staging.bootstrap.toml": bootstrap} {
				if got := string(readWorkflowFile(t, filepath.Join(work, name))); got != want {
					t.Errorf("%s was not preserved", name)
				}
			}
			if entries, err := os.ReadDir(filepath.Join(work, "source")); err != nil || len(entries) != 1 {
				t.Fatal("unexpected files in build context")
			}
		})
	}
}
