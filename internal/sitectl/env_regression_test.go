// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joho/godotenv"
)

// envForms are the lines both readers read alike, with the literal value
// each sets. The application's parser is checked here; systemd's on the
// staging VM (rehearsal log, "C2"), with the same lines.
var envForms = map[string]struct{ line, value string }{
	"plain":         {"APP_PLAIN=AZaz09_.,:/+=@%~?&*!^()[]{}|<>;-", "AZaz09_.,:/+=@%~?&*!^()[]{}|<>;-"},
	"empty":         {"APP_EMPTY=", ""},
	"single quoted": {`APP_SQ='single quoted, with spaces #$ and "double" quotes'`, `single quoted, with spaces #$ and "double" quotes`},
	"double quoted": {`APP_DQ="double quoted, with spaces # and 'single' quotes"`, `double quoted, with spaces # and 'single' quotes`},
}

// TestEnvFormsReadAlike: every form envLines accepts, the application's
// parser reads as the same literal value, with comments and blank lines
// beside them and no newline at the end.
func TestEnvFormsReadAlike(t *testing.T) {
	data := "# a comment with = \"quotes\" 'and' $dollar\n   \n"
	want := map[string]string{}
	for _, f := range envForms {
		data += f.line + "\n"
		name, _, _ := strings.Cut(f.line, "=")
		want[name] = f.value
	}
	data += "APP_LAST=end"
	want["APP_LAST"] = "end"
	got, err := envLines([]byte(data), "APP_", "APP_ENV_FILE")
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("envLines = %v, %v; want %v", got, err, want)
	}
	read, err := godotenv.Unmarshal(data)
	if err != nil || !maps.Equal(read, want) {
		t.Errorf("the application reads %v, %v; want %v", read, err, want)
	}
}

// TestEnvLinesRefuseWhatReadersReadOtherwise: a line outside the forms is
// named by its number only: until the whole file has passed, a name-shaped
// part of a line may be part of a value. No message holds a value or a name.
func TestEnvLinesRefuseWhatReadersReadOtherwise(t *testing.T) {
	big := "APP_BIG=" + strings.Repeat("x", 100) + "\n"
	for name, c := range map[string]struct{ data, want, secret string }{
		"inline comment": {"APP_TZ=UTC # zonenote\n", "line 1: a value outside", "zonenote"},
		"dollar":         {"APP_N=x\nAPP_S=pre$APP_N-dollarvalue\n", "line 2: a value outside", "dollarvalue"},
		"backslash":      {`APP_B=back\slashvalue` + "\n", "line 1: a value outside", "slashvalue"},
		"export":         {"export APP_E=exportvalue\n", "line 1: not NAME=value", "exportvalue"},
		"carriage":       {"APP_C=crvalue\r\n", "line 1: a byte outside printable ASCII", "crvalue"},
		"tab":            {"APP_T=tab\tvalue\n", "line 1: a value outside", "tab\tvalue"},
		"not the app's":  {"TZ=Europe/Zurich\n", "line 1: not NAME=value with a name starting APP_", "Zurich"},
		"double $":       {`APP_D="dollar$quoted"` + "\n", "line 1: a value outside", "dollar$quoted"},
		"comment \\":     {"# joined \\\nAPP_J=1\n", "line 1: a comment with a backslash", ""},
		"comment NUL":    {"# nul\x00byte\nAPP_J=1\n", "line 1: a byte outside printable ASCII", ""},
		"comment UTF-8":  {"# caf\u00e9\nAPP_J=1\n", "line 1: a byte outside printable ASCII", ""},
		"twice":          {"APP_X=1\nAPP_X=2\n", "line 2: a variable set twice", ""},
		"the file":       {"APP_ENV_FILE=/elsewhere/envfile\n", "line 1: names the file", "elsewhere"},
		"pasted secret":  {"s3cr3tPASTEDvalue\n", "line 1: not NAME=value", "s3cr3tPASTEDvalue"},
		"indented":       {" APP_I=indentvalue\n", "line 1: not NAME=value", "indentvalue"},
		"spaced":         {"APP_W = spacedvalue\n", "line 1: not NAME=value", "spacedvalue"},
		"multi-line":     {"APP_A=\"first\nAPP_SECRETPART=tail\"\n", "line 2: a value outside", "APP_SECRETPART"},
		"long":           {big, "", ""},
	} {
		_, err := envLines([]byte(c.data), "APP_", "APP_ENV_FILE")
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
			continue
		}
		if c.secret != "" && strings.Contains(err.Error(), c.secret) {
			t.Errorf("%s: the message holds part of a line: %v", name, err)
		}
		if strings.Contains(err.Error(), "(APP_") {
			t.Errorf("%s: the message names a variable: %v", name, err)
		}
	}
}

// envSite sets up a site as the shell scripts, or this tool before it
// handed .env to the application, left it: systemd reads the site's .env
// as root through a drop-in, and the site runs with what systemd passed.
// extra goes into that drop-in's [Service] section.
func envSite(t *testing.T, env *testEnv, id, dotenv, extra string) Site {
	t.Helper()
	ctx := context.Background()
	site, _ := env.addSite(t, id)
	file := filepath.Join(site.Dir, ".env")
	writeFiles(t, site.Dir, map[string]string{".env": dotenv})
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, filepath.Join(env.SystemdDir, env.unit(id)+".service.d"), map[string]string{
		"instance.conf": "[Service]\nUser=" + site.User + "\nWorkingDirectory=" + site.Dir + "\nEnvironmentFile=" + file + "\n" + extra,
	})
	if err := env.systemctl(ctx, "daemon-reload"); err != nil {
		t.Fatal(err)
	}
	if err := env.Start(ctx, []Site{site}); err != nil {
		t.Fatal(err)
	}
	return site
}

// TestSiteLogHandsTheEnvironmentToTheApplication: the managed drop-in
// resets the unit's environment files, so systemd reads nothing as root at
// its next start and the application reads .env itself. The check reads
// .env as the site user and prints no value.
func TestSiteLogHandsTheEnvironmentToTheApplication(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	site := envSite(t, env, "a", "# settings\nAPP_PORT=8080\nAPP_SECRET='plain-secret-1'\nAPP_TZ=Europe/Zurich\n", "")
	if files, err := env.unitEnvFiles(ctx, site); err != nil || files == "" {
		t.Fatalf("before: %q, %v", files, err)
	}
	if err := env.MoveSiteLogs(ctx, []Site{site}); err != nil {
		t.Fatalf("site log: %v\n%s", err, env.out)
	}
	if files, err := env.unitEnvFiles(ctx, site); err != nil || files != "" {
		t.Errorf("systemd still reads %q (%v)", files, err)
	}
	managed := readFile(t, filepath.Join(env.SystemdDir, env.unit(site.ID)+".service.d", managedLogDropIn))
	if !strings.Contains(managed, "\nEnvironmentFile=\n") {
		t.Errorf("the managed drop-in does not reset the environment files:\n%s", managed)
	}
	if err := env.checkSiteLog(ctx, site); err != nil {
		t.Error(err)
	}
	if strings.Contains(env.out.String(), "plain-secret-1") {
		t.Error("a value of .env was printed")
	}
}

// TestEnvironmentMoveRefusesWhatWouldChange: a .env outside the forms or
// unparsable, a variable systemd sets as well, a unit that would have the
// application read another file, other environment files, a .env the site
// user cannot read or that is no regular file, and a running process whose
// environment differs from .env, all stop the move before the drop-in
// changes. Neither the error nor anything printed holds a value.
func TestEnvironmentMoveRefusesWhatWouldChange(t *testing.T) {
	for name, c := range map[string]struct {
		dotenv, extra, edit, want, value string
		unreadable, fifo, link, big      bool
	}{
		"outside the forms":   {dotenv: "APP_N=x\nAPP_SECRET=pre$APP_N-suffixValue\n", want: "line 2: a value outside", value: "suffixValue"},
		"unparsable":          {dotenv: "APP_X=\"unterminatedSecret\n", want: ".env cannot be parsed", value: "unterminatedSecret"},
		"the unit's own":      {dotenv: "APP_MODE=fromdotenv\n", extra: "Environment=APP_MODE=fromunit\n", want: "its unit sets Environment=", value: "fromunit"},
		"the unit's quoted":   {dotenv: "APP_MODE=fromdotenv\n", extra: "Environment=\"APP_MODE=from unit\"\n", want: "its unit sets Environment=", value: "from unit"},
		"the file to read":    {dotenv: "APP_A=avalue\n", extra: "Environment=APP_ENV_FILE=/elsewhere/.env\n", want: "its unit sets Environment=", value: "elsewhere"},
		"inside a value":      {dotenv: "APP_A=avalue\n", extra: "Environment=OTHER=keep-APP_A-inside\n", want: "its unit sets Environment=", value: "keep-APP_A-inside"},
		"passed through":      {dotenv: "APP_A=avalue\n", extra: "PassEnvironment=APP_A\n", want: "its unit sets PassEnvironment=", value: "avalue"},
		"unset":               {dotenv: "APP_A=avalue\n", extra: "UnsetEnvironment=APP_A\n", want: "its unit sets UnsetEnvironment=", value: "avalue"},
		"linked":              {dotenv: "APP_A=linkvalue\n", want: "must be a regular file, not a link", value: "linkvalue", link: true},
		"too large":           {dotenv: "APP_A=1\n", want: "larger than", big: true},
		"working directory":   {dotenv: "APP_A=avalue\n", extra: "WorkingDirectory=/elsewhere\n", want: "its unit runs in", value: "avalue"},
		"another file":        {dotenv: "APP_A=avalue\n", extra: "EnvironmentFile=/etc/other.env\n", want: "only its own", value: "avalue"},
		"unreadable":          {dotenv: "APP_S=unreadvalue\n", want: "permission denied", value: "unreadvalue", unreadable: true},
		"fifo":                {dotenv: "APP_S=fifovalue\n", want: "not a regular file", value: "fifovalue", fifo: true},
		"changed since start": {dotenv: "APP_A=startvalue\n", edit: "APP_A=editvalue\n", want: "APP_A (another value", value: "editvalue"},
		"gone since start":    {dotenv: "APP_A=1\nAPP_B=gonevalue\n", edit: "APP_A=1\n", want: "APP_B (systemd passes it now", value: "gonevalue"},
	} {
		t.Run(name, func(t *testing.T) {
			if c.unreadable {
				skipAsRoot(t)
			}
			ctx := context.Background()
			env := newTestEnv(t)
			site := envSite(t, env, "a", c.dotenv, c.extra)
			file := filepath.Join(site.Dir, ".env")
			switch {
			case c.unreadable:
				if err := os.Chmod(file, 0o000); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = os.Chmod(file, 0o600) }()
			case c.fifo:
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				if err := syscall.Mkfifo(file, 0o600); err != nil {
					t.Fatal(err)
				}
			case c.link:
				elsewhere := filepath.Join(t.TempDir(), "real.env")
				if err := os.Rename(file, elsewhere); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(elsewhere, file); err != nil {
					t.Fatal(err)
				}
			case c.big:
				writeFiles(t, site.Dir, map[string]string{".env": "APP_A=1\n# " + strings.Repeat("x", maxEnvSize) + "\n"})
			case c.edit != "":
				writeFiles(t, site.Dir, map[string]string{".env": c.edit})
			}
			done := make(chan error, 1)
			go func() { done <- env.MoveSiteLogs(ctx, []Site{site}) }()
			var err error
			select {
			case err = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the move did not return: reading .env blocked")
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("site log: %v, want %q\n%s", err, c.want, env.out)
			}
			if c.value != "" && (strings.Contains(err.Error(), c.value) || strings.Contains(env.out.String(), c.value)) {
				t.Errorf("a value of .env was printed: %v\n%s", err, env.out)
			}
			if _, statErr := os.Stat(filepath.Join(env.SystemdDir, env.unit(site.ID)+".service.d", managedLogDropIn)); statErr == nil {
				t.Error("a refused move wrote the managed drop-in")
			}
			if _, statErr := os.Lstat(env.siteLog(site)); statErr == nil {
				t.Error("a refused move created the site log")
			}
		})
	}
}

// TestStoppedSiteIsCheckedNotCompared: with no process to compare with,
// the move says so and still checks .env line by line.
func TestStoppedSiteIsCheckedNotCompared(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ dotenv, want string }{
		{"APP_A='a value'\n", ""},
		{"APP_A=a value # note\n", "line 1: a value outside"},
	} {
		env := newTestEnv(t)
		site := envSite(t, env, "a", c.dotenv, "")
		if err := env.Stop(ctx, []Site{site}); err != nil {
			t.Fatal(err)
		}
		err := env.MoveSiteLogs(ctx, []Site{site})
		switch {
		case c.want == "" && (err != nil || !strings.Contains(env.out.String(), "is not running")):
			t.Errorf("stopped site: %v\n%s", err, env.out)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("stopped site with %q: %v", c.dotenv, err)
		}
	}
}

// TestMigrateRefusesAnEnvironmentThatWouldChangeBeforeAnything: migrate
// gives every unit the managed drop-in after its switch, so its plan, and
// its run before any change, refuse a .env the application would read
// otherwise. Corrected, the migration hands each .env to the application.
func TestMigrateRefusesAnEnvironmentThatWouldChangeBeforeAnything(t *testing.T) {
	ctx := context.Background()
	env, sites, ran := legacyServer(t)
	a := sites["a"]
	file := filepath.Join(a.Dir, ".env")
	writeFiles(t, a.Dir, map[string]string{".env": "APP_N=x\nAPP_SECRET=pre$APP_N-suffixValue\n"})
	conf := filepath.Join(env.SystemdDir, "app@a.service.d", "instance.conf")
	writeFiles(t, filepath.Dir(conf), map[string]string{"instance.conf": readFile(t, conf) + "WorkingDirectory=" + a.Dir + "\nEnvironmentFile=" + file + "\n"})
	if err := env.systemctl(ctx, "daemon-reload"); err != nil {
		t.Fatal(err)
	}
	if err := env.Restart(ctx, []Site{a}); err != nil {
		t.Fatal(err)
	}
	ran["a"] = digestOf(t, env.host.executable(env.unit("a")))
	before := serverTree(t, env)
	for _, plan := range []bool{true, false} {
		err := env.Migrate(ctx, MigrateOpts{Plan: plan})
		if err == nil || !strings.Contains(err.Error(), "line 2: a value outside") {
			t.Fatalf("migrate (plan %v): %v\n%s", plan, err, env.out)
		}
	}
	if !maps.Equal(serverTree(t, env), before) {
		t.Fatal("a refused migration changed the server")
	}

	writeFiles(t, a.Dir, map[string]string{".env": "APP_SECRET=plain-value\n"})
	if err := env.Restart(ctx, []Site{a}); err != nil {
		t.Fatal(err)
	}
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatalf("migrate: %v\n%s", err, env.out)
	}
	requireSameNextStart(t, env, ran)
	for _, id := range slices.Sorted(maps.Keys(sites)) {
		if files, err := env.unitEnvFiles(ctx, sites[id]); err != nil || files != "" {
			t.Errorf("%s: systemd still reads %q (%v)", id, files, err)
		}
	}
}

// TestDeployRefusesAUnitSystemdReadsAnEnvironmentFileFor: a deploy or
// rollback restarts its sites, and systemd would read the environment file
// as root; site log hands it to the application.
func TestDeployRefusesAUnitSystemdReadsAnEnvironmentFileFor(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	site := envSite(t, env, "a", "APP_SECRET=plain-value\n", "")
	err := env.install(t, "v1", site)
	if err == nil || !strings.Contains(err.Error(), "as root") || !strings.Contains(err.Error(), "site log a") {
		t.Fatalf("deploy to a unit systemd reads .env for: %v", err)
	}
	if err := env.MoveSiteLogs(ctx, []Site{site}); err != nil {
		t.Fatal(err)
	}
	if err := env.install(t, "v1", site); err != nil {
		t.Fatalf("deploy after site log: %v\n%s", err, env.out)
	}
}

// handBackEnv makes a managed site what this tool left before it handed
// .env to the application: a managed drop-in without the reset, and an
// environment file systemd reads as root, which the running site has.
func handBackEnv(t *testing.T, env *testEnv, site Site, dotenv string) {
	t.Helper()
	ctx := context.Background()
	dir := filepath.Join(env.SystemdDir, env.unit(site.ID)+".service.d")
	managed := filepath.Join(dir, managedLogDropIn)
	instance := readFile(t, filepath.Join(dir, "instance.conf"))
	if old := "EnvironmentFile=" + filepath.Join(site.Dir, ".env") + "\n"; !strings.Contains(instance, old) {
		instance += "WorkingDirectory=" + site.Dir + "\n" + old
	}
	writeFiles(t, dir, map[string]string{
		managedLogDropIn: strings.Replace(readFile(t, managed), "\nEnvironmentFile=\n", "\n", 1),
		"instance.conf":  instance,
	})
	writeFiles(t, site.Dir, map[string]string{".env": dotenv})
	if err := env.systemctl(ctx, "daemon-reload"); err != nil {
		t.Fatal(err)
	}
	if err := env.Restart(ctx, []Site{site}); err != nil {
		t.Fatal(err)
	}
}

// TestServerChangesCheckTheEnvironmentFirst: site pin, site share and a
// layout give a site the managed drop-in after their switch, so they
// refuse a .env the application would read otherwise before they change
// anything.
func TestServerChangesCheckTheEnvironmentFirst(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	for _, id := range []string{"a", "p"} {
		handBackEnv(t, env, sites[id], "APP_N=x\nAPP_SECRET=pre$APP_N-suffixValue\n")
	}
	before := serverTree(t, env)
	for name, change := range map[string]func() error{
		"site pin":     func() error { return env.PinSite(ctx, sites["a"], nil) },
		"site share":   func() error { return env.ShareSite(ctx, sites["p"]) },
		"layout plan":  func() error { return env.Layout(ctx, LayoutOpts{Target: "separate", Plan: true}) },
		"layout":       func() error { return env.Layout(ctx, LayoutOpts{Target: "separate"}) },
		"migrate plan": func() error { return env.Migrate(ctx, MigrateOpts{Plan: true}) },
	} {
		if err := change(); err == nil || !strings.Contains(err.Error(), "line 2: a value outside") {
			t.Errorf("%s: %v", name, err)
		}
		if !maps.Equal(serverTree(t, env), before) {
			t.Fatalf("a refused %s changed the server", name)
		}
	}
}

// TestLayoutPlanChecksEverySiteItsApplyChecks: a layout's apply ends with a
// deploy's checks on every site, so a site it leaves alone, for which
// systemd still reads an environment file, stops its plan and its run
// before anything changes. A site it restarts must have moved its .env
// first; one that joins without a restart moves only with a .env both read
// alike.
func TestLayoutPlanChecksEverySiteItsApplyChecks(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	handBackEnv(t, env, sites["w"], "APP_A=avalue\n") // stays on its own track
	before := serverTree(t, env)
	for _, plan := range []bool{true, false} {
		err := env.Layout(ctx, LayoutOpts{Target: "separate", Plan: plan})
		if err == nil || !strings.Contains(err.Error(), "site log w") {
			t.Fatalf("layout (plan %v) with w unconverted: %v", plan, err)
		}
	}
	if !maps.Equal(serverTree(t, env), before) {
		t.Fatal("a refused layout changed the server")
	}
	if err := env.MoveSiteLogs(ctx, []Site{sites["w"]}); err != nil {
		t.Fatal(err)
	}

	handBackEnv(t, env, sites["p"], "APP_A='a value'\n") // joins with a restart
	join := LayoutOpts{Target: "shared", Pin: []string{"w"}, Plan: true}
	if err := env.Layout(ctx, join); err == nil || !strings.Contains(err.Error(), "site log p") {
		t.Fatalf("layout restarting p, unconverted: %v", err)
	}
	if err := env.MoveSiteLogs(ctx, []Site{sites["p"]}); err != nil {
		t.Fatal(err)
	}
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core", sites["p"]); err != nil { // the shared file's bytes
		t.Fatal(err)
	}
	handBackEnv(t, env, sites["p"], "APP_A=a value # note\n") // joins without a restart
	before = serverTree(t, env)
	for _, plan := range []bool{true, false} {
		join.Plan = plan
		err := env.Layout(ctx, join)
		if err == nil || !strings.Contains(err.Error(), "line 1: a value outside") {
			t.Fatalf("layout (plan %v) joining p: %v", plan, err)
		}
	}
	if !maps.Equal(serverTree(t, env), before) {
		t.Fatal("a refused layout changed the server")
	}
	handBackEnv(t, env, sites["p"], "APP_A='a value'\n")
	join.Plan = false
	if err := env.Layout(ctx, join); err != nil {
		t.Fatalf("layout joining p: %v\n%s", err, env.out)
	}
	if files, err := env.unitEnvFiles(ctx, sites["p"]); err != nil || files != "" {
		t.Errorf("p: systemd still reads %q (%v)", files, err)
	}
}

// TestProcFilesDefaultToProc: on a server ProcDir is empty, and a path
// joined from it alone would be relative. Only procFile reads it.
func TestProcFilesDefaultToProc(t *testing.T) {
	if got := (&App{}).procFile(42, "environ"); got != "/proc/42/environ" {
		t.Errorf("procFile = %s", got)
	}
	for _, name := range sourceFiles(t) {
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Name.Name == "procFile" {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "ProcDir" {
					t.Errorf("%s reads ProcDir: use procFile", fn.Name.Name)
				}
				return true
			})
		}
	}
}

// TestLayoutPlanRefusesAnUntouchedSiteTheApplyWould: the apply ends with a
// deploy's checks on every site, so a site the layout leaves alone with
// its output in its own tree stops the plan and the run before any track
// moves, not after.
func TestLayoutPlanRefusesAnUntouchedSiteTheApplyWould(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	w := sites["w"] // keeps its own track
	writeFiles(t, filepath.Join(env.SystemdDir, env.unit(w.ID)+".service.d"), map[string]string{
		"zzzzzzzzzzz-legacy-output.conf": "[Service]\nStandardOutput=append:" + filepath.Join(w.Dir, "logs", "app.log") + "\n",
	})
	if err := env.systemctl(ctx, "daemon-reload"); err != nil {
		t.Fatal(err)
	}
	before := serverTree(t, env)
	for _, plan := range []bool{true, false} {
		err := env.Layout(ctx, LayoutOpts{Target: "separate", Plan: plan})
		if err == nil || !strings.Contains(err.Error(), "w sends its StandardOutput") {
			t.Fatalf("layout (plan %v) with w's output in its tree: %v", plan, err)
		}
	}
	if !maps.Equal(serverTree(t, env), before) {
		t.Fatal("a refused layout changed the server")
	}
}

// TestEnvDigestsAcceptOnlyNamesAndDigests: the parent takes from the site
// user's process only lines of a variable's name and a digest, and echoes
// none it refuses.
func TestEnvDigestsAcceptOnlyNamesAndDigests(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	if got, err := parseEnvDigests("APP_A "+digest+"\nAPP_B "+digest+"\n", "APP_"); err != nil || len(got) != 2 {
		t.Fatalf("valid lines: %v, %v", got, err)
	}
	for name, line := range map[string]string{
		"value as name":   "secret-value " + digest,
		"other prefix":    "TZ " + digest,
		"short digest":    "APP_A abc123",
		"value as digest": "APP_A plainsecretvalue",
		"extra field":     "APP_A " + digest + " more",
		"prefix, no name": "APP_lower " + digest,
	} {
		_, err := parseEnvDigests(line, "APP_")
		if err == nil || strings.Contains(err.Error(), strings.Fields(line)[0]) || strings.Contains(err.Error(), strings.Fields(line)[1]) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestConversionsLoadPendingUnitEditsFirst: systemd starts a unit as it has
// it loaded, and a conversion reloads it. Every command that converts a
// unit reloads first, under the lock, so an edit waiting for a reload is
// checked, not taken in unchecked by the conversion's own reload; refused,
// nothing changes. Plans do not reload: they check what systemd has loaded.
func TestConversionsLoadPendingUnitEditsFirst(t *testing.T) {
	ctx := context.Background()
	for name, change := range map[string]func(*testEnv, map[string]Site) error{
		"site log":   func(env *testEnv, sites map[string]Site) error { return env.MoveSiteLogs(ctx, []Site{sites["a"]}) },
		"site pin":   func(env *testEnv, sites map[string]Site) error { return env.PinSite(ctx, sites["a"], nil) },
		"site share": func(env *testEnv, sites map[string]Site) error { return env.ShareSite(ctx, sites["p"]) },
		"layout":     func(env *testEnv, _ map[string]Site) error { return env.Layout(ctx, LayoutOpts{Target: "separate"}) },
		"migrate":    func(env *testEnv, _ map[string]Site) error { return env.Migrate(ctx, MigrateOpts{}) },
	} {
		t.Run(name, func(t *testing.T) {
			env, sites := layoutServer(t)
			env.host.loadedProps = true
			for _, id := range []string{"a", "p"} {
				handBackEnv(t, env, sites[id], "APP_MODE=fromdotenv\n")
			}
			for _, id := range []string{"a", "p"} {
				writeFiles(t, filepath.Join(env.SystemdDir, env.unit(id)+".service.d"), map[string]string{
					"pending.conf": "[Service]\nEnvironment=APP_MODE=fromunit\n",
				})
			}
			before := serverTree(t, env)
			err := change(env, sites)
			if err == nil || !strings.Contains(err.Error(), "its unit sets Environment=") {
				t.Fatalf("%s with a unit edit waiting for a reload: %v\n%s", name, err, env.out)
			}
			for _, value := range []string{"fromunit", "fromdotenv"} {
				if strings.Contains(err.Error(), value) || strings.Contains(env.out.String(), value) {
					t.Errorf("a value was printed: %v\n%s", err, env.out)
				}
			}
			if !maps.Equal(serverTree(t, env), before) {
				t.Fatalf("a refused %s changed the server", name)
			}
		})
	}
}

// TestSiteLogChecksEverySiteBeforeAny: site log for several sites (--all)
// converts none while one of them would change, here a .env edited since
// its site started. Corrected, all convert.
func TestSiteLogChecksEverySiteBeforeAny(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	a := envSite(t, env, "a", "APP_A=avalue\n", "")
	b := envSite(t, env, "b", "APP_A=startvalue\n", "")
	writeFiles(t, b.Dir, map[string]string{".env": "APP_A=editvalue\n"})
	before := serverTree(t, env)
	err := env.MoveSiteLogs(ctx, []Site{a, b})
	if err == nil || !strings.Contains(err.Error(), "b: b: from its next start") || !strings.Contains(err.Error(), "no site was converted") {
		t.Fatalf("site log a b, b edited since its start: %v", err)
	}
	if !maps.Equal(serverTree(t, env), before) {
		t.Fatal("a refused site log changed a site")
	}
	if err := env.Restart(ctx, []Site{b}); err != nil {
		t.Fatal(err)
	}
	if err := env.MoveSiteLogs(ctx, []Site{a, b}); err != nil {
		t.Fatalf("site log a b: %v\n%s", err, env.out)
	}
	for _, site := range []Site{a, b} {
		if files, err := env.unitEnvFiles(ctx, site); err != nil || files != "" {
			t.Errorf("%s: systemd still reads %q (%v)", site.ID, files, err)
		}
	}
}

// TestAConversionThatFailsAfterItsWritePutsTheDropInBack: a drop-in
// sorting after the managed one that names .env again shows only once
// systemd has both loaded, and the conversion's own reload can fail. Either
// way the conversion puts the managed drop-in back as it was (none, or an
// older version's with its mode) and systemd loads it so. Only that drop-in
// goes back, and the message says so.
func TestAConversionThatFailsAfterItsWritePutsTheDropInBack(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		older      os.FileMode // an older version's drop-in with this mode; 0: none
		failReload bool        // the conversion's own reload fails, not the override
		want       string
	}{
		"override":                            {want: "may override it"},
		"override over an older drop-in":      {older: 0o644, want: "may override it"},
		"override over an older private one":  {older: 0o600, want: "may override it"},
		"failed reload":                       {failReload: true, want: "exit status 1"},
		"failed reload over an older drop-in": {older: 0o644, failReload: true, want: "exit status 1"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newTestEnv(t)
			env.host.loadedProps = true
			site := envSite(t, env, "a", "APP_A=avalue\n", "")
			dir := filepath.Join(env.SystemdDir, env.unit(site.ID)+".service.d")
			managed := filepath.Join(dir, managedLogDropIn)
			if c.older != 0 {
				if err := env.MoveSiteLogs(ctx, []Site{site}); err != nil {
					t.Fatal(err)
				}
				handBackEnv(t, env, site, "APP_A=avalue\n")
				if err := os.Chmod(managed, c.older); err != nil {
					t.Fatal(err)
				}
			}
			file := filepath.Join(site.Dir, ".env")
			if c.failReload {
				reloads := 0
				env.Exec = func(ctx context.Context, cmd Cmd) error {
					if cmd.String() == "systemctl daemon-reload" {
						if reloads++; reloads == 2 { // the conversion's own
							return errors.New("exit status 1")
						}
					}
					return env.host.exec(ctx, cmd)
				}
			} else {
				writeFiles(t, dir, map[string]string{"zzzzzzzzzzz-override.conf": "[Service]\nEnvironmentFile=\nEnvironmentFile=" + file + "\n"})
			}
			units := func() map[string]string {
				tree := map[string]string{}
				for path, data := range serverTree(t, env) {
					if strings.HasPrefix(path, env.SystemdDir+string(filepath.Separator)) {
						tree[path] = data
					}
				}
				return tree
			}
			before := units()
			err := env.MoveSiteLogs(ctx, []Site{site})
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), managedLogDropIn+" is back as it was (what ran before it stays)") {
				t.Fatalf("site log: %v\n%s", err, env.out)
			}
			if !maps.Equal(units(), before) {
				t.Error("the failed conversion left the units changed")
			}
			if c.older != 0 {
				if info, err := os.Lstat(managed); err != nil || info.Mode().Perm() != c.older {
					t.Errorf("the older drop-in came back as %v (%v), want mode %v", info.Mode(), err, c.older)
				}
			}
			if files, err := env.unitEnvFiles(ctx, site); err != nil || files != file+" (ignore_errors=no)" {
				t.Errorf("after the refusal systemd reads %q (%v)", files, err)
			}
			if unit := env.unit(site.ID); env.host.unitConfig(unit) != env.host.dropIns(unit) {
				t.Error("systemd did not load the unit as it was put back")
			}
		})
	}
}

// TestSiteLogNeedsASite: site log without a site or --all converts nothing
// and does not reload systemd, which would take in unrelated unit edits.
func TestSiteLogNeedsASite(t *testing.T) {
	env := newTestEnv(t)
	if err := env.MoveSiteLogs(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "no site to convert") {
		t.Fatalf("site log without a site: %v", err)
	}
	if slices.Contains(env.host.systemctlCalls(), "daemon-reload") {
		t.Error("site log without a site reloaded systemd")
	}
}

// TestSiteLogRefusesAManagedDropInThatIsNoPlainFile: a refusal would put a
// link back as a copy of its target, so a managed drop-in that is not a
// plain file stops the conversion before anything changes.
func TestSiteLogRefusesAManagedDropInThatIsNoPlainFile(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	site := envSite(t, env, "a", "APP_A=avalue\n", "")
	if err := env.MoveSiteLogs(ctx, []Site{site}); err != nil {
		t.Fatal(err)
	}
	handBackEnv(t, env, site, "APP_A=avalue\n")
	managed := filepath.Join(env.SystemdDir, env.unit(site.ID)+".service.d", managedLogDropIn)
	elsewhere := filepath.Join(t.TempDir(), "managed.conf")
	writeFiles(t, filepath.Dir(elsewhere), map[string]string{filepath.Base(elsewhere): readFile(t, managed)})
	if err := os.Remove(managed); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, managed); err != nil {
		t.Fatal(err)
	}
	before := serverTree(t, env)
	err := env.MoveSiteLogs(ctx, []Site{site})
	if err == nil || !strings.Contains(err.Error(), "is not a plain file") || !strings.Contains(err.Error(), "no site was converted") {
		t.Fatalf("site log with a linked managed drop-in: %v", err)
	}
	if !maps.Equal(serverTree(t, env), before) {
		t.Fatal("a refused site log changed the server")
	}
}

// TestEnvironmentMoveComparesTheRunningSitesView: a mount in the unit can
// show the running site another file at .env than the server's, which
// systemd read as root. The application would read that one, so the move
// stops before anything changes; with the same file in both views it goes.
func TestEnvironmentMoveComparesTheRunningSitesView(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	site := envSite(t, env, "a", "APP_A=avalue\n", "")
	file := filepath.Join(site.Dir, ".env")
	view := t.TempDir()
	writeFiles(t, filepath.Join(view, strings.TrimPrefix(filepath.Dir(file), "/")), map[string]string{".env": "APP_A=avalue\n"})
	root := env.procFile(env.host.pids[env.unit(site.ID)], "root")
	setRoot := func(target string) {
		t.Helper()
		if err := os.Remove(root); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, root); err != nil {
			t.Fatal(err)
		}
	}
	setRoot(view)
	before := serverTree(t, env)
	err := env.MoveSiteLogs(ctx, []Site{site})
	if err == nil || !strings.Contains(err.Error(), "sees another file at "+file) {
		t.Fatalf("site log, another .env in the site's view: %v\n%s", err, env.out)
	}
	if !maps.Equal(serverTree(t, env), before) {
		t.Fatal("a refused move changed the server")
	}
	setRoot("/")
	if err := env.MoveSiteLogs(ctx, []Site{site}); err != nil {
		t.Fatalf("site log, the same .env in both views: %v\n%s", err, env.out)
	}
}
