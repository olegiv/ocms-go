// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/olegiv/ocms-go/internal/sitectl"
	"github.com/olegiv/ocms-go/internal/testutil/elfstub"
	"github.com/olegiv/ocms-go/internal/testutil/gitfixture"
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
	if err := os.WriteFile(binary, elfstub.Linux("amd64", "tool"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls []string
	w.local.Exec = func(_ context.Context, c sitectl.Cmd) error {
		calls = append(calls, c.String())
		if asked, err := answerVersion(c); asked {
			return err
		}
		if c.Name != "ssh" || c.Stdin == nil {
			return fmt.Errorf("unexpected command %s", c)
		}
		return nil
	}
	err := run(t.Context(), w.local, []string{"bootstrap", "root@server", "--tool-only", "--ctl", binary}, nil)
	if err != nil || len(afterVersionQuery(t, calls)) != 1 {
		t.Fatalf("controller-only upgrade ran %v, error %v", calls, err)
	}
}

// answerVersion answers the install's version query as an ocmsctl without
// a release version does, and reports whether c was that query.
func answerVersion(c sitectl.Cmd) (bool, error) {
	if !strings.HasSuffix(c.String(), "/ocmsctl version") {
		return false, nil
	}
	_, err := io.WriteString(c.Stdout, "ocmsctl (devel)\n")
	return true, err
}

// afterVersionQuery checks that an install first asks the server's ocmsctl
// for its version (the downgrade check) and returns the calls after it.
func afterVersionQuery(t *testing.T, calls []string) []string {
	t.Helper()
	if len(calls) == 0 || !strings.HasSuffix(calls[0], "/ocmsctl version") {
		t.Fatalf("the install did not ask the server's ocmsctl for its version first: %q", calls)
	}
	return calls[1:]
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
		// A rollback passes over a release only for this error.
		if name == "with" && err != nil || name == "without" && (err == nil || !errors.Is(err, sitectl.ErrModuleMissing) || !strings.Contains(err.Error(), "missing required custom module weather")) {
			t.Errorf("%s: verify Weather: %v", name, err)
		}
		// What migrate reads to derive a pinned site's module policy.
		modules, err := listModules(binary)
		if want := map[string][]string{"with": {"weather"}}[name]; err != nil || !slices.Equal(modules, want) {
			t.Errorf("%s: modules %v, %v; want %v", name, modules, err, want)
		}
	}
	// A damaged function table is no missing module: a rollback must not
	// pass over that release as if it lacked one.
	damaged := filepath.Join(dir, "damaged-linux")
	data, err := os.ReadFile(filepath.Join(dir, "with-linux"))
	if err != nil {
		t.Fatal(err)
	}
	file, err := elf.Open(filepath.Join(dir, "with-linux"))
	if err != nil {
		t.Fatal(err)
	}
	pcln := file.Section(".gopclntab")
	_ = file.Close()
	if pcln == nil {
		t.Fatal("fixture has no .gopclntab")
	}
	copy(data[pcln.Offset:pcln.Offset+8], make([]byte, 8))
	if err := os.WriteFile(damaged, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyModules(damaged, []string{"weather"}); err == nil || errors.Is(err, sitectl.ErrModuleMissing) {
		t.Errorf("damaged function table: %v", err)
	}
}

func TestTaggedCloneLeavesCallerIntact(t *testing.T) {
	gitfixture.Isolate(t)
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	linked, _, _ := linkedGitFixture(t)
	// Give the offline origin a different index from the caller's.
	origin := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = origin
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "--template=")
	writeTree(t, origin, map[string]string{"custom/modules/doc.go": "package modules\n"})
	git("add", ".")
	head := git("-c", "user.name=test", "-c", "user.email=test@example.test", "commit-tree", git("write-tree"), "-m", "release")
	writeTree(t, origin, map[string]string{".git/HEAD": head + "\n", ".git/refs/tags/v0.1.0": head + "\n"})
	w := newWorld(t)
	stop := errors.New("stop before compilation")
	w.local.Exec = func(ctx context.Context, c sitectl.Cmd) error {
		switch c.Name {
		case "git":
			if c.Dir == "" {
				c.Dir = linked
			}
			if c.Args[0] == "clone" {
				c.Args[len(c.Args)-2] = origin
			}
			return sitectl.RunCmd(ctx, c)
		case "go":
			if _, err := os.Stat(filepath.Join(c.Dir, ".git/index")); err != nil {
				return fmt.Errorf("missing release index: %w", err)
			}
			return stop
		default:
			return fmt.Errorf("unexpected command: %s", c)
		}
	}
	for key, path := range map[string]string{
		"GIT_INDEX_FILE": git("-C", linked, "rev-parse", "--path-format=absolute", "--git-path", "index"),
		"GIT_COMMON_DIR": git("-C", linked, "rev-parse", "--path-format=absolute", "--git-common-dir"),
	} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, path)
			err := run(t.Context(), w.local, []string{"deploy", "root@server", "example_com", "--release", "v0.1.0", "--build-only"}, nil)
			if !errors.Is(err, stop) {
				t.Fatalf("offline build: %v\n%s", err, w.out)
			}
		})
	}
}

// TestTaggedReleaseFollowsTheCheckout: from a site repository a tagged build
// carries the site's committed modules and goes to that site's own track. From
// a checkout of core it is the tag alone, for any sites on their own tracks:
// core's own modules are no site's.
func TestTaggedReleaseFollowsTheCheckout(t *testing.T) {
	gitfixture.Isolate(t)

	coreTree := map[string]string{
		"go.mod":                               "module github.com/olegiv/ocms-go\n\ngo 1.27.4\n",
		"custom/modules/imports_bookmarks.go":  "package modules\n",
		"custom/modules/bookmarks/register.go": "package bookmarks\n",
	}
	siteTree := map[string]string{
		"custom/modules/imports_weather.go":  "package modules\n",
		"custom/modules/weather/register.go": "package weather\n",
	}
	radarTree := map[string]string{
		"custom/modules/imports_radar.go":  "package modules\n",
		"custom/modules/radar/register.go": "package radar\n",
	}
	docTree := func(text string) map[string]string {
		return map[string]string{"custom/modules/doc.go": "// " + text + "\npackage modules\n"}
	}
	ownModule := map[string]string{"go.mod": "module example.com/site\n"}
	noModules := map[string]string{"README.md": "a site without Go modules\n"}
	for name, c := range map[string]struct {
		trees []map[string]string
		sites []string
		want  []string                       // in the dry-run output
		extra map[string][]map[string]string // further checkouts, committed beside it
		flags []string
	}{
		"core checkout": {[]map[string]string{coreTree}, []string{"a_com", "b_com"},
			[]string{"with core's own modules", "_deploy-check auto a_com b_com"}, nil, nil},
		"site checkout": {[]map[string]string{siteTree}, []string{"a_com"},
			[]string{"with this site's committed custom/modules", "_deploy-check scoped a_com"}, nil, nil},
		"site checkout with its own module": {[]map[string]string{siteTree, ownModule}, []string{"a_com"},
			[]string{"with this site's committed custom/modules", "_deploy-check scoped a_com"}, nil, nil},
		"site checkout, two sites": {[]map[string]string{siteTree}, []string{"a_com", "b_com"},
			[]string{"requires one named site"}, nil, nil},
		"site checkout without modules": {[]map[string]string{noModules}, []string{"a_com"},
			[]string{"with this site's committed custom/modules", "_deploy-check scoped a_com"}, nil, nil},
		"core checkout with a site's modules": {[]map[string]string{coreTree}, nil,
			[]string{"with core's own modules and [weather] from example", "_deploy-check shared --shared-sites"},
			map[string][]map[string]string{"example": {siteTree}}, []string{"--shared-sites", "--modules-from", "example"}},
		"core hook with a site's modules": {[]map[string]string{coreTree}, nil,
			[]string{"with core's own modules and [weather] from example", "_deploy-check shared --shared-sites"},
			map[string][]map[string]string{"example": {siteTree}}, []string{"--shared-sites", "--modules-from", "example"}},
		"site checkout with another site's modules": {[]map[string]string{siteTree}, []string{"a_com"},
			[]string{"--modules-from builds from a checkout of core"},
			map[string][]map[string]string{"other": {noModules}}, []string{"--modules-from", "other"}},
		"modules from core": {[]map[string]string{coreTree}, []string{"a_com"},
			[]string{"a checkout of core, not of a site"},
			map[string][]map[string]string{"core2": {coreTree}}, []string{"--modules-from", "core2"}},
		"one module from two sites": {[]map[string]string{coreTree}, []string{"a_com"},
			[]string{"module weather comes from both one and two"},
			map[string][]map[string]string{"one": {siteTree}, "two": {siteTree}}, []string{"--modules-from", "one", "--modules-from", "two"}},
		"modules from two sites": {[]map[string]string{coreTree}, nil,
			[]string{"with core's own modules and [radar weather] from one (", "), two ("},
			map[string][]map[string]string{"one": {siteTree, docTree("same")}, "two": {radarTree, docTree("same")}},
			[]string{"--shared-sites", "--modules-from", "one", "--modules-from", "two"}},
		"a site's files in another site's module": {[]map[string]string{coreTree}, nil,
			[]string{"two has custom/modules/weather/forecast.go, a file of module weather from one"},
			map[string][]map[string]string{"one": {siteTree}, "two": {radarTree, {"custom/modules/weather/forecast.go": "package weather\n"}}},
			[]string{"--shared-sites", "--modules-from", "one", "--modules-from", "two"}},
		"a quoted file name in another site's module": {[]map[string]string{coreTree}, nil,
			[]string{"two has \"custom/modules/weather/\\303\\251.go\": a name git quotes"},
			map[string][]map[string]string{"one": {siteTree}, "two": {radarTree, {"custom/modules/weather/é.go": "package weather\n"}}},
			[]string{"--shared-sites", "--modules-from", "one", "--modules-from", "two"}},
		"another case of a site's module": {[]map[string]string{coreTree}, nil,
			[]string{"two has custom/modules/Weather/forecast.go, a file of module weather from one"},
			map[string][]map[string]string{"one": {siteTree}, "two": {radarTree, {"custom/modules/Weather/forecast.go": "package weather\n"}}},
			[]string{"--shared-sites", "--modules-from", "one", "--modules-from", "two"}},
		"one file from two sites": {[]map[string]string{coreTree}, nil,
			[]string{"custom/modules/doc.go differs between one and two"},
			map[string][]map[string]string{"one": {siteTree, docTree("one")}, "two": {radarTree, docTree("two")}},
			[]string{"--shared-sites", "--modules-from", "one", "--modules-from", "two"}},
	} {
		t.Run(name, func(t *testing.T) {
			chdirTemp(t)
			repos := map[string][]map[string]string{".": c.trees}
			maps.Copy(repos, c.extra)
			for repo, trees := range repos {
				for _, tree := range trees {
					writeTree(t, repo, tree)
				}
				for _, args := range [][]string{{"init", "-q", "--template="}, {"add", "-A"},
					{"-c", "user.name=test", "-c", "user.email=test@example.test", "commit", "-q", "-m", "site"}} {
					cmd := exec.CommandContext(t.Context(), "git", args...)
					cmd.Dir = repo
					if out, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("git %v: %v\n%s", args, err, out)
					}
				}
			}
			if name == "core hook with a site's modules" {
				dir, err := filepath.Abs(".git")
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("GIT_DIR", dir)
			}
			w := newWorld(t)
			w.local.Exec = func(ctx context.Context, cmd sitectl.Cmd) error {
				if cmd.Name != "git" {
					return fmt.Errorf("unexpected command in a dry run: %s", cmd)
				}
				return sitectl.RunCmd(ctx, cmd)
			}
			args := append(append(append([]string{"deploy", "root@server"}, c.sites...), "--release", "v0.33.0", "--dry-run"), c.flags...)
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
	if err := os.WriteFile(binary, elfstub.Linux("amd64", "tool"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls []string
	w.local.Exec = func(_ context.Context, c sitectl.Cmd) error {
		calls = append(calls, c.String())
		_, err := answerVersion(c)
		return err
	}
	err := run(t.Context(), w.local, []string{"migrate", "root@server", "--ctl", binary, "--pin", "site_a", "--require-module", "site_a:weather", "--plan"}, nil)
	if rest := afterVersionQuery(t, calls); err != nil || len(rest) != 2 || !strings.Contains(rest[0], "mktemp ") ||
		!strings.HasSuffix(rest[1], "/opt/bin/ocmsctl migrate --pin site_a --require-module site_a:weather --plan") {
		t.Fatalf("calls %q, error %v", calls, err)
	}
	if err := run(t.Context(), w.server, []string{"migrate", "--dry-run"}, nil); err == nil || !strings.Contains(err.Error(), "--plan") {
		t.Errorf("server migrate --dry-run: %v", err)
	}
	if err := run(t.Context(), w.local, []string{"migrate", "root@server", "--require-module", "weather"}, nil); err == nil {
		t.Error("accepted --require-module without a site")
	}
}

func TestLayoutRunsOnTheServerItInstalls(t *testing.T) {
	w := newWorld(t)
	binary := filepath.Join(t.TempDir(), "ocmsctl-linux")
	if err := os.WriteFile(binary, elfstub.Linux("amd64", "tool"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls []string
	w.local.Exec = func(_ context.Context, c sitectl.Cmd) error {
		calls = append(calls, c.String())
		_, err := answerVersion(c)
		return err
	}
	err := run(t.Context(), w.local, []string{"layout", "root@server", "shared", "--ctl", binary, "--pin", "site_a", "--shared-from", "site_b", "--restart", "--plan"}, nil)
	if rest := afterVersionQuery(t, calls); err != nil || len(rest) != 2 || !strings.Contains(rest[0], "mktemp ") ||
		!strings.HasSuffix(rest[1], "/opt/bin/ocmsctl layout shared --pin site_a --shared-from site_b --restart --plan") {
		t.Fatalf("calls %q, error %v", calls, err)
	}
	if err := run(t.Context(), w.server, []string{"layout", "shared", "--dry-run"}, nil); err == nil || !strings.Contains(err.Error(), "--plan") {
		t.Errorf("server layout --dry-run: %v", err)
	}
	if err := run(t.Context(), w.local, []string{"layout", "root@server"}, nil); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("layout without a target: %v", err)
	}
	calls = nil
	err = run(t.Context(), w.local, []string{"migrate", "root@server", "--ctl", binary, "--layout", "shared", "--shared-from", "site_a", "--require-module", "site_a:weather", "--restart"}, nil)
	if rest := afterVersionQuery(t, calls); err != nil || len(rest) != 2 ||
		!strings.HasSuffix(rest[1], "/opt/bin/ocmsctl migrate --layout shared --shared-from site_a --require-module site_a:weather --restart") {
		t.Fatalf("migrate --layout: calls %q, error %v", calls, err)
	}
}

// TestRestartFalseAllowsNoRestart: --restart=false, also after --restart,
// leaves restarts refused on the server, for layout and migrate --layout.
func TestRestartFalseAllowsNoRestart(t *testing.T) {
	w := newWorld(t)
	binary := filepath.Join(t.TempDir(), "ocmsctl-linux")
	if err := os.WriteFile(binary, elfstub.Linux("amd64", "tool"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls []string
	w.local.Exec = func(_ context.Context, c sitectl.Cmd) error {
		calls = append(calls, c.String())
		_, err := answerVersion(c)
		return err
	}
	for _, args := range [][]string{
		{"layout", "root@server", "shared", "--restart=false"},
		{"layout", "root@server", "shared", "--restart", "--restart=false"},
		{"migrate", "root@server", "--layout", "shared", "--restart=false"},
		{"migrate", "root@server", "--layout", "shared", "--restart", "--restart=false"},
	} {
		calls = nil
		if err := run(t.Context(), w.local, append(args, "--ctl", binary), nil); err != nil {
			t.Fatalf("%q: calls %q, error %v", args, calls, err)
		}
		commands := afterVersionQuery(t, calls)
		if len(commands) != 2 {
			t.Fatalf("%q: want two calls after the version check, got %q", args, commands)
		}
		if strings.Contains(commands[1], "--restart") {
			t.Errorf("%q runs %q on the server", args, commands[1])
		}
	}
}

// TestSiteModulesKeepClearOfTheTagsModules: any directory a site's
// modules bring (declared module or support directory) whose name differs
// only in case from one the tag ships would share its directory on a
// case-insensitive build volume, where sync-modules copies it.
func TestSiteModulesKeepClearOfTheTagsModules(t *testing.T) {
	core, site := t.TempDir(), t.TempDir()
	for _, dir := range []string{filepath.Join(core, "bookmarks"), filepath.Join(site, "weather")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkSyncInputs(site, core); err != nil {
		t.Errorf("distinct modules: %v", err)
	}
	// A declared module the archive left out (export-ignore) is checked by
	// its name too.
	if err := checkCoreModuleNames(core, []string{"Bookmarks"}); err == nil || !strings.Contains(err.Error(), "bookmarks") {
		t.Errorf("declared Bookmarks beside the tag's bookmarks: %v", err)
	}
	for _, name := range []string{"Bookmarks", "bookmarks"} {
		dir := filepath.Join(site, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := checkSyncInputs(site, core); err == nil || !strings.Contains(err.Error(), "bookmarks") {
			t.Errorf("site directory %s beside the tag's bookmarks: %v", name, err)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
}

// TestLifecycleSelectsSitesUnderTheLock: a lifecycle command resolves its
// sites while it holds the deploy lock, so a removal or layout that holds
// it cannot change them between selection and use.
func TestLifecycleSelectsSitesUnderTheLock(t *testing.T) {
	w := newWorld(t)
	if err := os.MkdirAll(w.server.ConfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.server.ConfDir, "sites.conf"), []byte("not a registry line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"start", "--all"}, {"restart", "--shared-sites"}, {"themes", "a_com"}} {
		err := w.server.WithDeployLock(func() error { return run(t.Context(), w.server, args, strings.NewReader("")) })
		if !errors.Is(err, sitectl.ErrDeployBusy) {
			t.Errorf("%q while the deploy lock is held: %v", args, err)
		}
	}
}

// TestBuiltinModulesAreCoresOwn: the modules the plans treat as carried by
// every build are exactly those core commits under custom/modules, which
// .gitignore lists as its exceptions (synced site modules stay ignored).
func TestBuiltinModulesAreCoresOwn(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	var own []string
	for line := range strings.SplitSeq(string(data), "\n") {
		name, ok := strings.CutPrefix(strings.TrimSpace(line), "!custom/modules/imports_")
		if name, found := strings.CutSuffix(name, ".go"); ok && found {
			own = append(own, name)
		}
	}
	got := slices.Clone(newApp().BuiltinModules)
	slices.Sort(own)
	slices.Sort(got)
	if len(own) == 0 || !slices.Equal(got, own) {
		t.Errorf("BuiltinModules %v, core's own modules %v", got, own)
	}
	// And core still has each of them: its import and its registration.
	for _, name := range got {
		for _, file := range []string{"imports_" + name + ".go", filepath.Join(name, "register.go")} {
			if _, err := os.Stat(filepath.Join("..", "..", "custom", "modules", file)); err != nil {
				t.Errorf("BuiltinModules names %s, but core lacks custom/modules/%s: %v", name, file, err)
			}
		}
	}
}

// TestTemplatesNameNoEnvironmentFile: systemd reads a unit's environment
// files as root, before it drops to the site user; oCMS reads the site's
// .env itself. No unit or drop-in template may name one again.
func TestTemplatesNameNoEnvironmentFile(t *testing.T) {
	entries, err := os.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join("templates", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
			if ok && strings.TrimSpace(key) == "EnvironmentFile" && strings.TrimSpace(value) != "" {
				t.Errorf("%s names an environment file: %s", entry.Name(), line)
			}
		}
		checked++
	}
	if checked < 2 {
		t.Fatalf("only %d templates read", checked)
	}
}
