// Copyright (c) 2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/olegiv/ocms-go/internal/testutil/gitfixture"
)

const (
	testEnv  = "stag" + "ing"
	testHost = "fixture." + "fly.dev"
)

func TestPaths(t *testing.T) {
	for _, name := range []string{
		"fly.toml", "ops/fly.extra.toml.example", "FLY.OTHER.TOML", "private/.env", ".env.local",
		"docs/" + testEnv + ".md", "docs/" + testHost + ".md", ".fly/scripts/other.sh",
		"ocms-deploy-private/record.md", "client.key", "client.pem", "tools/stage-example.sh", "ops/172.20." + "1.1.log", "ops/node_10." + "22.33.44",
	} {
		if !pathViolation(name) {
			t.Errorf("accepted %q", name)
		}
	}
	for _, name := range []string{demoFile, ".env.example", ".env.example.prod", ".fly/README.md", "internal/handler/import_" + testEnv + "_test.go"} {
		if pathViolation(name) {
			t.Errorf("rejected %q", name)
		}
	}
}

func TestPrivateMaterial(t *testing.T) {
	for _, tc := range []struct{ file, line string }{
		{"page.md", "Our " + strings.ToUpper(testEnv) + " site"},
		{"commit-message.txt", "Set up the " + testEnv + " instance"},
		{"README.md", "https://" + testHost + "/api"},
		{"source.go", "const api = " + testHost},
		{"notes.txt", "service." + "flycast"},
		{"ops.sh", "flyctl deploy --app " + "hidden-app"},
		{"ops.sh", "fly status -a " + "hidden-app"},
		{"ops.sh", "fly apps create " + "hidden-app"},
		{"settings.yml", "FLY_APP: " + "hidden-app"},
		{"settings.json", `{"app":"hidden-app"}`},
		{"settings.toml", `app = "hidden-app"`},
		{demoFile, `app = "hidden-app"`},
		{"manual.md", "[http_service]"},
		{"notes.md", "[[services]]"},
		{"README.md", "OCMS_SITE_URL=" + "https://app.invalid"},
		{"server.json", `{"OCMS_SITE_URL":` + `"https://app.invalid"}`},
		{"ops.sh", "ssh deploy@" + "node.invalid"},
		{"ops.md", "OCMS_TRUSTED_PROXIES=" + "10.47." + "1.2/32"},
		{"ops.yml", "ip: 172.20." + "1.1"},
		{"ops.ini", "address = fdaa" + ":1234:1:" + ":42/128"},
		{"ops.ini", "address = 2a09:" + "abcd:123:" + ":1"},
		{"cmd/ocms/config_docs_drift_test.go", `t.Setenv("OCMS_SESSION_SECRET", "` + strings.Repeat("e", 32) + `")`},
		{"cmd/ocmsctl/templates/env.tmpl", "OCMS_SEED_ADMIN_PASSWORD=" + strings.Repeat("a", 12)},
		{"ops.conf", "PrivateKey = " + strings.Repeat("a", 44)},
		{"config.yml", "FLY_API_TOKEN: '" + "FlyV1 " + strings.Repeat("a", 32) + "'"},
		{"ops.py", "server = '172.20." + "1.1'"},
		{"ops.sh", "fly secrets set OCMS_SESSION_SECRET=" + strings.Repeat("a", 32)},
		{"job.sh", "env FLY_API_TOKEN=" + strings.Repeat("b", 32) + " command"},
		{"compose.yml", "  - OCMS_MFA_KEY=" + strings.Repeat("z", 32)},
		{"runtime.json", `{"FLY_API_TOKEN":"` + strings.Repeat("k", 32) + `"}`},
		{"guide.md", "http://fixture-workload." + "internal:8080"},
		{"script.js", "const ip = '10." + "22.33.44'"},
		{"db.sql", "fdaa" + ":1:2:" + ":3:"},
		{"x.csv", "fc00" + ":1:" + ":/48"},
		{"config.hcl", "root@" + "server.invalid"},
		{"app.go", "// flyctl status -a " + "hidden-app"},
		{"config.go", `t.Setenv("OCMS_MFA_KEY", "` + strings.Repeat("k", 32) + `")`},
		{"config.go", `os.Setenv("OCMS_SITE_URL", ` + `"https://hidden.invalid")`},
		{"boot.env", "OCMS_SEED_ADMIN_PASSWORD=" + strings.Repeat("p", 12)},
		{"local.env", "TOKEN='FlyV1 " + strings.Repeat("t", 32) + "'"},
		{"data.csv", "node_10." + "22.33.44"},
		{"data.csv", "v10." + "22.33.44"},
		{"data.csv", "name\x0010." + "22.33.44"},
		{"data.csv", "x\x00OCMS_MFA_KEY=" + strings.Repeat("x", 32)},
		{"data.csv", "name\x00" + testEnv},
		{"ops.sh", "fly deploy \\\n  --app " + "hidden-app"},
		{"ops.sh", "flyctl launch --name " + "hidden-app"},
		{"ops.sh", "fly apps destroy " + "hidden-app"},
		{"local.env", "OCMS_MFA_KEY=" + "[fixture-value]"},
		{"local.env", "OCMS_SESSION_SECRET=" + ")fixture-value"},
		{"secret.sh", "OCMS_SEED_ADMIN_PASSWORD=" + "short"},
		{"config.go", "os.Setenv(\"OCMS_MFA_KEY\", `" + strings.Repeat("x", 32) + "`)"},
		{"ops.sh", "fly deploy \\\n  --app " + "hidden-app \\"},
		{"policy.tmpl", "safe\x00" + testHost},
		{"internal/config/config_test.go", "OCMS_ENV=" + testEnv + " also " + testEnv},
		{"cmd/ocms/init_test.go", "new address 10." + "22.33.44"},
		{"entry.js", "const ip = '10." + "22.33.44'"},
		{"server.envrc", "export OCMS_SITE_URL=" + "https://hidden.invalid"},
		{"ops.sh", "export FLY_API_TOKEN=" + strings.Repeat("a", 32)},
		{"notes.md", "vol_" + strings.Repeat("a", 15)},
		{"ops.sh", "-----BEGIN " + "PRIVATE KEY-----"},
	} {
		err := check(tc.file, []byte("safe line\n"+tc.line))
		if err == nil || !strings.Contains(err.Error(), "line 2:") || strings.Contains(err.Error(), tc.line) {
			t.Errorf("%s: expected redacted failure for %q, got %v", tc.file, tc.line, err)
		}
	}
}

func TestFirstLineContinuation(t *testing.T) {
	data := []byte("fly deploy \\\n --app " + "hidden-app \\")
	if err := check("ops.sh", data); err == nil || !strings.Contains(err.Error(), "line 1:") {
		t.Fatalf("expected the first physical line, got %v", err)
	}
}

func TestUnicodeConfig(t *testing.T) {
	for _, order := range []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian} {
		for _, prefix := range []string{"", "\ufeff"} {
			var b []byte
			for _, unit := range utf16.Encode([]rune(prefix + "host=" + testHost)) {
				b = order.AppendUint16(b, unit)
			}
			if err := check("export.ps1", b); err == nil || strings.Contains(err.Error(), testHost) {
				t.Fatal("expected redacted UTF-16 failure")
			}
		}
	}
}

func TestPublicExamples(t *testing.T) {
	for _, tc := range []struct{ file, line string }{
		{demoFile, "app = 'example-ocms-demo'"},
		{demoFile, "OCMS_SITE_URL = " + "'https://example-ocms-demo." + "fly.dev'"},
		{"guide.md", "Use https://$DEMO_APP." + "fly.dev/health"},
		{"guide.md", "OCMS_SITE_URL=https://docs.example.com"},
		{"guide.md", "fly deploy --app \"$APP\""},
		{"config.toml", "127.0.0.1 ::1 203.0.113.5 192.0.2.2 198.51.100.1 2001:db8::4"},
		{"docker-compose.yml", "# import " + testEnv + ", media export"},
		{"internal/config/config_test.go", "OCMS_ENV=" + testEnv},
		{"ops.sh", "MY_OCMS_SESSION_SECRET=" + strings.Repeat("a", 32)},
		{"guide.md", "Use $APP." + "internal for private DNS."},
		{"ops.sh", "fly deploy \\\n  --app \"$APP\""},
		{"config.go", `t.Setenv("OCMS_MFA_KEY", os.Getenv("MFA"))`},
		{"config.go", `os.Setenv("OCMS_SITE_URL", "https://cms.test")`},
		{"cmd/ocmsctl/templates/env.tmpl", "OCMS_SEED_ADMIN_PASSWORD=" + "{{.HexSecret}}"},
		{"example.sh", "OCMS_SESSION_SECRET=$(openssl rand -hex 32)"},
		{"image.png", "\x00" + testHost},
	} {
		if err := check(tc.file, []byte(tc.line)); err != nil {
			t.Error(err)
		}
	}
}

func TestIndexAndPinnedWikiFromHook(t *testing.T) {
	// Run the entire fixture with a foreign object store, as in a hook.
	objects := t.TempDir()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestIndexAndPinnedWiki$", "-test.v")
	cmd.Env = append(os.Environ(), "GIT_OBJECT_DIRECTORY="+objects, "GIT_COMMON_DIR="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestIndexAndPinnedWiki") {
		t.Fatalf("inherited hook environment: %v\n%s", err, out)
	}
	if entries, err := os.ReadDir(objects); err != nil || len(entries) != 0 {
		t.Fatalf("foreign objects directory: %v, %v", entries, err)
	}
}

// Use disposable indexes and tree objects. No commit or branch is needed.
func TestIndexAndPinnedWiki(t *testing.T) {
	gitfixture.Isolate(t)
	root, wiki := t.TempDir(), t.TempDir()
	t.Setenv("HOME", root)
	t.Chdir(root)
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := git(dir, args...)
		if err != nil {
			t.Fatalf("git %s: %v", args[0], err)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{root, wiki} {
		run(dir, "init", "-q", "--template=")
	}
	t.Setenv("GIT_DIR", filepath.Join(root, ".git"))
	t.Setenv("GIT_WORK_TREE", root)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(root, ".git", "index"))
	scan := func() error {
		return (scanner{wiki: wiki, seen: map[string]bool{}}).run(true, "")
	}
	write(root, "guide.md", testHost)
	run(root, "add", "guide.md")
	write(root, "guide.md", "safe")
	if err := scan(); err == nil || strings.Contains(err.Error(), testHost) {
		t.Fatalf("unsafe index: %v", err)
	}
	run(root, "add", "guide.md")
	write(root, "guide.md", testHost)
	if err := scan(); err != nil {
		t.Fatal(err)
	}
	write(wiki, "Home.md", testHost)
	run(wiki, "add", "Home.md")
	pin := run(wiki, "write-tree")
	write(wiki, "Home.md", "safe")
	run(wiki, "add", "Home.md")
	run(root, "update-index", "--add", "--cacheinfo", "160000,"+pin+",wiki")
	if err := scan(); err == nil || !strings.Contains(err.Error(), "wiki "+pin) {
		t.Fatalf("unsafe wiki: %v", err)
	}
	if err := (scanner{seen: map[string]bool{}}).run(true, ""); err == nil || !strings.Contains(err.Error(), "wiki") {
		t.Fatal("missing wiki silently passed")
	}
	pin = run(wiki, "write-tree")
	run(root, "update-index", "--cacheinfo", "160000,"+pin+",wiki")
	if err := scan(); err != nil {
		t.Fatal(err)
	}
	write(root, ".gitignore", "fly.toml\n")
	write(root, "fly.toml", "ignored")
	run(root, "add", "-f", "fly.toml")
	if err := scan(); err == nil || !strings.Contains(err.Error(), "filename") {
		t.Fatalf("forced profile: %v", err)
	}
}
