// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"debug/elf"
	"debug/gosym"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/olegiv/ocms-go/internal/sitectl"
)

const (
	releaseOrigin = "https://github.com/olegiv/ocms-go.git"
	coreModule    = "github.com/olegiv/ocms-go"
	customPrefix  = coreModule + "/custom/modules/"
)

var releaseTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// verifyModules checks the same function table on either end of the upload.
// It survives the production build's -s -w flags and requires no execution.
func verifyModules(path string, required []string) error {
	if len(required) == 0 {
		return nil
	}
	have, err := listModules(path)
	if err != nil {
		return err
	}
	for _, name := range required {
		if !slices.Contains(have, name) {
			return fmt.Errorf("%w %s", sitectl.ErrModuleMissing, name)
		}
	}
	return nil
}

// listModules returns the custom modules a Linux binary was built with,
// from its Go function table.
func listModules(path string) ([]string, error) {
	binary, err := elf.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = binary.Close() }()
	text, pcln := binary.Section(".text"), binary.Section(".gopclntab")
	if text == nil || pcln == nil {
		return nil, errors.New("binary has no Go function table")
	}
	data, err := pcln.Data()
	if err != nil {
		return nil, err
	}
	table, err := gosym.NewTable(nil, gosym.NewLineTable(data, text.Addr))
	if err != nil {
		return nil, err
	}
	// A damaged table can parse to no functions at all: that is no proof
	// that a module is missing.
	if table.LookupFunc("main.main") == nil {
		return nil, errors.New("binary has no usable Go function table")
	}
	var modules []string
	for _, f := range table.Funcs {
		rest, ok := strings.CutPrefix(f.Name, customPrefix)
		if name, _, found := strings.Cut(rest, "."); ok && found && f.Sym != nil && !slices.Contains(modules, name) {
			modules = append(modules, name)
		}
	}
	slices.Sort(modules)
	return modules, nil
}

// taggedSource is what a checkout adds to a release build. A site
// repository adds its committed custom/modules, and a build from it goes to
// that site's own track. A checkout of core adds nothing: the tag holds
// core's own modules, and the build goes to the sites' tracks, with the
// committed modules of the site checkouts --modules-from names (extra).
type taggedSource struct {
	dir     string // the checkout; "" is the working directory
	commit  string
	files   string // git ls-tree of custom/modules; empty for core
	modules []string
	core    bool
	extra   []taggedSource
}

// allModules returns the modules a build from src carries beyond core's.
func (src taggedSource) allModules() []string {
	all := slices.Clone(src.modules)
	for _, extra := range src.extra {
		all = append(all, extra.modules...)
	}
	slices.Sort(all)
	return all
}

// extraSources names the checkouts --modules-from added, with their commits.
func (src taggedSource) extraSources() string {
	var names []string
	for _, extra := range src.extra {
		names = append(names, fmt.Sprintf("%s (%.7s)", extra.dir, extra.commit))
	}
	return strings.Join(names, ", ")
}

// withModulesFrom adds the committed modules of site checkouts to a build
// from core. A module name may come from one of them only, and no checkout
// may change a file another one brings: their archives are extracted into
// one directory.
func (src *taggedSource) withModulesFrom(ctx context.Context, app *sitectl.App, dirs []string) error {
	if len(dirs) == 0 {
		return nil
	}
	if !src.core {
		return errors.New("--modules-from builds from a checkout of core")
	}
	from := map[string]string{}
	for _, dir := range dirs {
		extra, err := readTaggedSource(ctx, app, dir)
		if err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
		if extra.core {
			return fmt.Errorf("--modules-from %s: a checkout of core, not of a site", dir)
		}
		for _, name := range extra.modules {
			if other, ok := from[name]; ok {
				return fmt.Errorf("module %s comes from both %s and %s", name, other, dir)
			}
			from[name] = dir
		}
		src.extra = append(src.extra, extra)
	}
	return checkExtraFiles(src.extra, from)
}

// checkExtraFiles refuses a file inside another checkout's module, and a
// path two checkouts bring with different content. The archives are
// extracted onto the build machine's filesystem, which may ignore case:
// paths compare without it, and a name git quotes is refused.
func checkExtraFiles(extras []taggedSource, modules map[string]string) error {
	type origin struct{ blob, dir string }
	owner := map[string]string{}
	for name, dir := range modules {
		owner[strings.ToLower(name)] = dir
	}
	seen := map[string]origin{}
	for _, extra := range extras {
		for line := range strings.SplitSeq(extra.files, "\n") {
			meta, path, found := strings.Cut(line, "\t")
			fields := strings.Fields(meta)
			if !found || len(fields) != 3 {
				continue // taggedModuleNames accepted the tree
			}
			blob := fields[2]
			if strings.HasPrefix(path, `"`) {
				return fmt.Errorf("%s has %s: a name git quotes; rename it", extra.dir, path)
			}
			key := strings.ToLower(path)
			module, _, nested := strings.Cut(strings.TrimPrefix(key, "custom/modules/"), "/")
			if from, ok := owner[module]; nested && ok && from != extra.dir {
				return fmt.Errorf("%s has %s, a file of module %s from %s", extra.dir, path, module, from)
			}
			if prev, ok := seen[key]; ok && prev.blob != blob {
				return fmt.Errorf("%s differs between %s and %s", path, prev.dir, extra.dir)
			}
			seen[key] = origin{blob, extra.dir}
		}
	}
	return nil
}

func readTaggedSource(ctx context.Context, app *sitectl.App, dir string) (taggedSource, error) {
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		cmd := sitectl.Cmd{Name: "git", Args: args, Dir: dir, Stdout: &out, Stderr: app.Stderr}
		if err := app.Exec(ctx, cmd); err != nil {
			return "", fmt.Errorf("%s: %w", cmd, err)
		}
		return strings.TrimSpace(out.String()), nil
	}
	src := taggedSource{dir: dir}
	var err error
	if src.commit, err = run("rev-parse", "--verify", "HEAD"); err != nil {
		return src, err
	}
	gomod, err := run("ls-tree", "--name-only", src.commit, "--", "go.mod")
	if err != nil {
		return src, err
	}
	if gomod != "" {
		data, err := run("show", src.commit+":go.mod")
		if err != nil {
			return src, err
		}
		first, _, _ := strings.Cut(data, "\n")
		if src.core = strings.TrimSpace(first) == "module "+coreModule; src.core {
			return src, nil
		}
	}
	// Quoted as git quotes unusual names whatever the operator's
	// configuration, so checkExtraFiles can refuse them.
	if src.files, err = run("-c", "core.quotepath=true", "ls-tree", "-r", src.commit, "--", "custom/modules"); err != nil {
		return src, err
	}
	src.modules, err = taggedModuleNames(src.files)
	return src, err
}

func runTaggedDeploy(ctx context.Context, app *sitectl.App, o sitectl.DeployOpts, tag, arch string, buildOnly bool, modulesFrom []string) error {
	if !releaseTag.MatchString(tag) || (arch != "amd64" && arch != "arm64") {
		return errors.New("tagged deployment requires vMAJOR.MINOR.PATCH and architecture amd64 or arm64")
	}
	if o.Themes || o.ThemesOnly || (o.DryRun && buildOnly) {
		return errors.New("tagged deployment requires separate theme operations")
	}
	// A hook's index and object store override even a fresh clone's paths.
	// Isolate source reads and every build subprocess, including nested Git
	// calls in make and Go. Preserve transport settings and the original App.
	var names bytes.Buffer
	list := sitectl.Cmd{Name: "git", Args: []string{"rev-parse", "--local-env-vars"}, Stdout: &names, Stderr: app.Stderr}
	if err := app.Exec(ctx, list); err != nil {
		return fmt.Errorf("%s: %w", list, err)
	}
	local := strings.Fields(names.String())
	if !slices.Contains(local, "GIT_DIR") || !slices.Contains(local, "GIT_INDEX_FILE") {
		return errors.New("git did not identify repository-local environment variables")
	}
	build := *app
	build.Exec = func(ctx context.Context, cmd sitectl.Cmd) error {
		cmd.UnsetEnv = local
		return app.Exec(ctx, cmd)
	}
	src, err := readTaggedSource(ctx, &build, "")
	if err != nil {
		return err
	}
	if err := src.withModulesFrom(ctx, &build, modulesFrom); err != nil {
		return err
	}
	if !src.core {
		if o.All || len(o.Sites) != 1 {
			return errors.New("a site's tagged deployment requires one named site")
		}
		o.Scoped = true
	}
	if o.DryRun {
		what := "this site's committed custom/modules"
		switch {
		case len(src.extra) > 0:
			what = fmt.Sprintf("core's own modules and %v from %s", src.allModules(), src.extraSources())
		case src.core:
			what = "core's own modules"
		}
		_, _ = fmt.Fprintf(app.Stdout, "[dry-run] Build %s for linux/%s with %s\n", tag, arch, what)
		o.Binary = "tagged-build/" + app.Name + "-linux-" + arch
		return app.Deploy(ctx, o)
	}
	if !buildOnly {
		if err := app.PreflightDeploy(ctx, o); err != nil {
			return err
		}
	}
	work, err := os.MkdirTemp("", "ocms-release-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	binary, err := buildTagged(ctx, &build, src, work, tag, arch)
	if err != nil || buildOnly {
		return err
	}
	o.Binary = binary
	return app.Deploy(ctx, o)
}

func buildTagged(ctx context.Context, app *sitectl.App, src taggedSource, work, tag, arch string) (string, error) {
	core, site := filepath.Join(work, "core"), filepath.Join(work, "site")
	run := func(dir string, env []string, name string, args ...string) (string, error) {
		var out bytes.Buffer
		cmd := sitectl.Cmd{Name: name, Args: args, Dir: dir, Env: env, Stdout: &out, Stderr: app.Stderr}
		err := app.Exec(ctx, cmd)
		if err != nil {
			return "", fmt.Errorf("%s: %w", cmd, err)
		}
		return strings.TrimSpace(out.String()), nil
	}
	modules := src.allModules()
	if err := os.Mkdir(site, 0o755); err != nil {
		return "", err
	}
	// Recursive make targets in the tag use the default Makefile name.
	// This file is generated here, independent of the site's checkout.
	if err := os.WriteFile(filepath.Join(site, "Makefile"), []byte("include ../core/site.mk\n"), 0o600); err != nil {
		return "", err
	}
	for i, from := range append([]taggedSource{src}, src.extra...) {
		if from.files == "" {
			continue
		}
		archive := filepath.Join(work, fmt.Sprintf("site-custom-modules-%d.tar", i))
		if _, err := run(from.dir, nil, "git", "archive", "--output", archive, from.commit, "custom/modules"); err != nil {
			return "", err
		}
		if _, err := run(site, nil, "tar", "-xf", archive); err != nil {
			return "", err
		}
	}
	if _, err := run(work, nil, "git", "clone", "--quiet", "--depth", "1", "--branch", tag, releaseOrigin, core); err != nil {
		return "", err
	}
	ref, err := run(core, nil, "git", "rev-parse", "--verify", "refs/tags/"+tag+"^{commit}")
	if err != nil {
		return "", err
	}
	head, err := run(core, nil, "git", "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if head != ref {
		return "", errors.New("checkout does not match the requested release tag")
	}
	// Both what the checkouts declare and what their archives brought: a
	// declared module whose files the archive leaves out would be the tag's.
	coreModules := filepath.Join(core, "custom", "modules")
	if err := errors.Join(checkCoreModuleNames(coreModules, modules), checkSyncInputs(filepath.Join(site, "custom", "modules"), coreModules)); err != nil {
		return "", err
	}
	env := []string{"CI=true", "GOWORK=off", "GOTOOLCHAIN=local", "GOFLAGS=", "MAKEFLAGS=", "MFLAGS=", "MAKEOVERRIDES=", "GNUMAKEFLAGS="}
	version, err := run(core, env, "go", "list", "-m", "-f", "{{.Version}}", "github.com/a-h/templ")
	if err != nil {
		return "", err
	}
	installed, err := run(core, env, "templ", "version")
	if err != nil || installed != version {
		return "", fmt.Errorf("release %s requires templ %s (found %q)", tag, version, installed)
	}
	switch {
	case len(src.extra) > 0:
		_, _ = fmt.Fprintf(app.Stdout, "Building %s (%s) with core's own modules and modules %v from %s\n", tag, ref, modules, src.extraSources())
	case src.core:
		_, _ = fmt.Fprintf(app.Stdout, "Building %s (%s) with core's own modules\n", tag, ref)
	default:
		_, _ = fmt.Fprintf(app.Stdout, "Building %s (%s) with site %s and modules %v\n", tag, ref, src.commit, modules)
	}
	for _, step := range []sitectl.Cmd{
		{Name: "make", Dir: core, Args: []string{"assets"}},
		{Name: "make", Dir: site, Args: []string{"build-linux-" + arch,
			"SITE_DIR=" + site, "CORE_DIR=" + core, "BUILD_DIR=" + filepath.Join(site, "bin"),
			"SITE_MODULES_DIR=" + filepath.Join(site, "custom", "modules"), "CORE_MODULES_DIR=" + filepath.Join(core, "custom", "modules"),
			"VERSION=" + tag, "GIT_COMMIT=" + ref[:7]}},
	} {
		step.Env, step.Stdout, step.Stderr = env, app.Stdout, app.Stderr
		if err := app.Exec(ctx, step); err != nil {
			return "", fmt.Errorf("%s: %w", step, err)
		}
	}
	binary := filepath.Join(site, "bin", app.Name+"-linux-"+arch)
	if err := verifyModules(binary, modules); err != nil {
		return "", err
	}
	if len(modules) != 0 {
		if err := testTaggedModules(ctx, app, core, env, modules); err != nil {
			return "", err
		}
	}
	_, _ = fmt.Fprintf(app.Stdout, "Verified %s (%s), registered modules %v\n", tag, ref[:7], modules)
	return binary, nil
}

// checkCoreModuleNames refuses a declared site module named like one the
// tag ships, also in another case.
func checkCoreModuleNames(coreModules string, modules []string) error {
	entries, err := os.ReadDir(coreModules)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		for _, name := range modules {
			if entry.IsDir() && strings.EqualFold(entry.Name(), name) {
				return fmt.Errorf("site module %s and the tag's own module %s would share a directory", name, entry.Name())
			}
		}
	}
	return nil
}

// checkSyncInputs refuses a directory the site checkouts bring (a module
// or a support directory) named like one the tag ships, also in another
// case: sync-modules copies every one of them beside the tag's, and on a
// case-insensitive build volume the two would be one directory.
func checkSyncInputs(siteModules, coreModules string) error {
	brought, err := os.ReadDir(siteModules)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	shipped, err := os.ReadDir(coreModules)
	if err != nil {
		return err
	}
	for _, own := range shipped {
		for _, entry := range brought {
			if own.IsDir() && entry.IsDir() && strings.EqualFold(own.Name(), entry.Name()) {
				return fmt.Errorf("custom/modules/%s from the site checkouts and the tag's own %s would share a directory", entry.Name(), own.Name())
			}
		}
	}
	return nil
}

// Registration is conventionally declared by imports_<name>.go and implemented
// in that module's register.go. Check both so a missing import cannot pass.
func taggedModuleNames(tree string) ([]string, error) {
	var imports, registrations []string
	if tree == "" {
		return nil, nil
	}
	for _, line := range strings.Split(tree, "\n") {
		mode, path, found := strings.Cut(line, "\t")
		if !found || !strings.HasPrefix(mode, "100644 ") && !strings.HasPrefix(mode, "100755 ") {
			return nil, fmt.Errorf("site module sources must be committed regular files: %s", line)
		}
		parts := strings.Split(strings.TrimPrefix(path, "custom/modules/"), "/")
		switch {
		case len(parts) == 1 && strings.HasPrefix(parts[0], "imports_") && strings.HasSuffix(parts[0], ".go"):
			imports = append(imports, strings.TrimSuffix(strings.TrimPrefix(parts[0], "imports_"), ".go"))
		case len(parts) == 2 && parts[1] == "register.go":
			registrations = append(registrations, parts[0])
		}
	}
	slices.Sort(imports)
	slices.Sort(registrations)
	if !slices.Equal(imports, registrations) {
		return nil, fmt.Errorf("module declarations %v do not match registration packages %v", imports, registrations)
	}
	return imports, nil
}

func testTaggedModules(ctx context.Context, app *sitectl.App, core string, env, modules []string) error {
	// cmd/ocms imports the actual registration package; checking a test in
	// a module directory alone would miss a missing blank import in main.
	probe := fmt.Sprintf(`package main
import ("testing"; "github.com/olegiv/ocms-go/internal/module")
func TestOCMSCTLTaggedModules(t *testing.T) {
 seen := map[string]bool{}
 for _, m := range module.CustomModules() { seen[m.Name()] = true }
 for _, name := range %s {
  if !seen[name] { t.Errorf("custom module %%q was not registered", name) }
 }
}
`, fmt.Sprintf("%#v", modules))
	if err := os.WriteFile(filepath.Join(core, "cmd", "ocms", "ocmsctl_registration_test.go"), []byte(probe), 0o600); err != nil {
		return err
	}
	testEnv := append(slices.Clone(env), "OCMS_SESSION_SECRET=ocmsctl-tagged-test-secret-32-bytes", "OCMS_ENV=development")
	commands := [][]string{{"test", "-run", "^TestOCMSCTLTaggedModules$", "./cmd/ocms"}, {"test"}}
	for _, name := range modules {
		commands[1] = append(commands[1], "./custom/modules/"+name+"/...")
	}
	for _, args := range commands {
		if err := app.Exec(ctx, sitectl.Cmd{Name: "go", Args: args, Dir: core, Env: testEnv, Stdout: app.Stdout, Stderr: app.Stderr}); err != nil {
			return fmt.Errorf("go %s: %w", strings.Join(args, " "), err)
		}
	}
	return nil
}
