// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// legacyServer sets up what the shell scripts left on the production server:
// sites a, b and c launched through stacked, hand-named drop-ins into one
// core build, w into a build with the weather module, a stale plain bin/app
// that p still launches, and the scripts' jobs in root's crontab.
func legacyServer(t *testing.T) (*testEnv, map[string]Site, map[string]string) {
	t.Helper()
	env := newTestEnv(t)
	env.host.followDropIns = true
	env.LegacyScripts = []string{"backup-multi.sh", "healthcheck-multi.sh"}
	env.ListModules = func(path string) ([]string, error) {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if bytes.Contains(data, []byte("weather")) {
			return []string{"bookmarks", "weather"}, nil
		}
		return []string{"bookmarks"}, nil
	}
	env.VerifyModules = func(path string, required []string) error {
		have, err := env.ListModules(path)
		for _, name := range required {
			if err == nil && !slices.Contains(have, name) {
				err = fmt.Errorf("%w %s", ErrModuleMissing, name)
			}
		}
		return err
	}
	core := filepath.Join(env.releasesDir(), "v1-core", "app")
	weather := filepath.Join(env.releasesDir(), "v1-weather", "app")
	writeFiles(t, filepath.Dir(core), map[string]string{"app": "\x7fELFcore"})
	writeFiles(t, filepath.Dir(weather), map[string]string{"app": "\x7fELFcore+weather"})
	writeFiles(t, env.binDir(), map[string]string{"app": "\x7fELFstale"})
	for _, binary := range []string{core, weather, env.binary()} {
		if err := os.Chmod(binary, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFiles(t, env.Root, map[string]string{"backup-multi.sh": "#!/bin/sh\necho backup\n", "healthcheck-multi.sh": "#!/bin/sh\necho check\n"})
	crontab := "#@desc: oCMS backup\n0\t3\t*\t*\t*\t(" + filepath.Join(env.Root, "backup-multi.sh") + " >> /var/log/app-backup.log 2>&1)  > /dev/null\n" +
		"#@desc: oCMS multi healthcheck\n*/5\t*\t*\t*\t*\t(" + filepath.Join(env.Root, "healthcheck-multi.sh") + " 2>&1 | grep -v \"^$\")  > /dev/null\n" +
		"15\t4\t*\t*\t*\t/usr/local/bin/other-job\n"
	env.host.crontab = &crontab

	sites := map[string]Site{}
	var all []Site
	for _, id := range []string{"a", "b", "c", "w", "p"} {
		site, _ := env.addSite(t, id)
		files := map[string]string{
			"instance.conf":       "[Service]\nUser=" + site.User + "\nStandardOutput=append:" + filepath.Join(site.Dir, "logs", "app.log") + "\n",
			"zz-app-v0.conf":      "[Service]\nExecStart=\nExecStart=" + filepath.Join(env.releasesDir(), "v0", "app") + "\n",
			"zzzzzzz-app-v1.conf": "[Service]\nExecStart=\nExecStart=" + core + "\n",
		}
		switch id {
		case "w":
			files["zzzzzzz-app-v1.conf"] = "[Service]\nExecStart=\nExecStart=" + weather + "\n"
		case "p": // the unit's own ExecStart: bin/app
			delete(files, "zz-app-v0.conf")
			delete(files, "zzzzzzz-app-v1.conf")
		}
		writeFiles(t, filepath.Join(env.SystemdDir, "app@"+id+".service.d"), files)
		sites[id] = site
		all = append(all, site)
	}
	if err := env.systemctl(context.Background(), "daemon-reload"); err != nil {
		t.Fatal(err)
	}
	if err := env.Start(context.Background(), all); err != nil {
		t.Fatal(err)
	}
	// What each process runs. The fake's /proc links name a path, which
	// migrate may point elsewhere; the real ones keep the file.
	ran := map[string]string{}
	for id := range sites {
		ran[id] = digestOf(t, env.host.executable(env.unit(id)))
	}
	return env, sites, ran
}

// serverTree maps every file and link under the test root, the run state
// aside, to its content or target.
func serverTree(t *testing.T, env *testEnv) map[string]string {
	t.Helper()
	tree := map[string]string{}
	root := filepath.Dir(env.Root)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == env.StateDir || path == env.host.proc {
			if d != nil && d.IsDir() && path != root {
				return filepath.SkipDir
			}
			return err
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			tree[path] = "-> " + target
			return err
		case d.Type().IsRegular():
			data, err := os.ReadFile(path)
			tree[path] = string(data)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if env.host.crontab != nil {
		tree["crontab"] = *env.host.crontab
	}
	return tree
}

func digestOf(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// requireSameNextStart is Migrate's invariant: every site's next start runs
// the bytes it runs now, whether systemd reloads first or not.
func requireSameNextStart(t *testing.T, env *testEnv, ran map[string]string) {
	t.Helper()
	for _, id := range slices.Sorted(maps.Keys(ran)) {
		unit := env.unit(id)
		for _, launch := range []string{env.host.executable(unit), env.host.launchOnDisk(unit)} {
			if digestOf(t, launch) != ran[id] {
				t.Errorf("%s would start %s, not what it runs", id, launch)
			}
		}
	}
}

// TestMigrateAdoptsALegacyServerWithoutRestarts: one command takes the
// shell scripts' server to managed tracks. The three sites on one build
// share it, the weather site gets its own track requiring weather, and none
// restarts. The plan changes nothing; a second run finds everything done.
func TestMigrateAdoptsALegacyServerWithoutRestarts(t *testing.T) {
	ctx := context.Background()
	env, sites, ran := legacyServer(t)
	pids := maps.Clone(env.host.pids)
	if err := env.Init(ctx); err == nil || !strings.Contains(err.Error(), "run appctl migrate") {
		t.Fatalf("init beside the shell scripts: %v", err)
	}

	before := serverTree(t, env)
	calls := len(env.host.calls)
	if err := env.Migrate(ctx, MigrateOpts{Plan: true}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"a                    runs ", ": joins the shared release", "gets its own track, requiring modules [weather]",
		"gets its own track, requiring modules []", "a plain file, goes to"} {
		if !strings.Contains(env.out.String(), want) {
			t.Errorf("plan does not say %q:\n%s", want, env.out)
		}
	}
	if after := serverTree(t, env); !maps.Equal(before, after) || len(env.host.calls) != calls {
		t.Fatalf("the plan changed something: calls %v", env.host.calls[calls:])
	}

	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatalf("migrate: %v\n%s", err, env.out)
	}
	if !maps.Equal(env.host.pids, pids) {
		t.Fatalf("a site restarted: %v, was %v", env.host.pids, pids)
	}
	requireSameNextStart(t, env, ran)
	if info, err := os.Lstat(env.binary()); err != nil || info.Mode()&os.ModeSymlink == 0 || readFile(t, env.binary()) != "\x7fELFcore" {
		t.Errorf("bin/app is not the shared sites' build: %v, %v", info, err)
	}
	if got := readFile(t, filepath.Join(env.preMigrationDir(), "bin", "app")); got != "\x7fELFstale" {
		t.Errorf("the plain bin/app was not kept: %q", got)
	}
	if info, err := os.Stat(env.preMigrationDir()); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("pre-migration directory: %v, %v", info, err)
	}
	for _, id := range []string{"a", "b", "c", "w", "p"} {
		dir := filepath.Join(env.SystemdDir, "app@"+id+".service.d")
		want, kept := []string{"instance.conf", managedLogDropIn}, []string{"zz-app-v0.conf", "zzzzzzz-app-v1.conf"}
		if id == "w" || id == "p" {
			want = append(want, managedReleaseDropIn)
		}
		if id == "p" {
			kept = nil
		}
		if got := entryNames(t, dir); !slices.Equal(got, want) {
			t.Errorf("%s drop-ins %v, want %v", id, got, want)
		}
		if got, _ := os.ReadDir(filepath.Join(env.preMigrationDir(), "systemd", "app@"+id+".service.d")); len(got) != len(kept) {
			t.Errorf("%s kept drop-ins %v, want %v", id, got, kept)
		}
		if err := env.CheckReleaseTargets(ctx, []Site{sites[id]}, ""); err != nil {
			t.Errorf("%s after the migration: %v", id, err)
		}
	}
	if track, err := env.track(sites["w"]); err != nil || track.site == nil || !slices.Equal(track.required, []string{"weather"}) {
		t.Errorf("w's track: %+v, %v", track, err)
	}
	if readFile(t, env.siteTrack(sites["p"]).link) != "\x7fELFstale" {
		t.Error("p does not keep the plain bin/app it ran")
	}
	crontab := *env.host.crontab
	for _, script := range []string{"backup-multi.sh", "healthcheck-multi.sh"} {
		path := filepath.Join(env.Root, script)
		if !strings.Contains(crontab, "# Retired by appctl migrate: ") || strings.Count(crontab, path) != 1 ||
			slices.ContainsFunc(strings.Split(crontab, "\n"), func(line string) bool { return strings.Contains(line, path) && !strings.HasPrefix(line, "#") }) {
			t.Errorf("root's crontab still runs %s:\n%s", script, crontab)
		}
		if stub := readFile(t, path); !strings.Contains(stub, "Retired by appctl migrate") || !strings.HasSuffix(stub, "exit 1\n") {
			t.Errorf("%s was not retired: %q", script, stub)
		}
		// Run, it fails and says where the job went (C9).
		var stderr bytes.Buffer
		run := exec.Command("/bin/sh", path) // #nosec G204 -- the stub this test's migration wrote
		run.Stderr = &stderr
		var exit *exec.ExitError
		if err := run.Run(); !errors.As(err, &exit) || exit.ExitCode() != 1 ||
			!strings.Contains(stderr.String(), env.CronFile) || !strings.Contains(stderr.String(), filepath.Join(env.preMigrationDir(), "scripts", script)) {
			t.Errorf("the retired %s, run: %v, said %q", script, err, stderr.String())
		}
		if kept := readFile(t, filepath.Join(env.preMigrationDir(), "scripts", script)); !strings.HasPrefix(kept, "#!/bin/sh\necho") {
			t.Errorf("original %s not kept: %q", script, kept)
		}
	}
	if !strings.Contains(crontab, "#@desc: oCMS backup\n") || !strings.Contains(crontab, "\n15\t4\t*\t*\t*\t/usr/local/bin/other-job") {
		t.Errorf("unrelated crontab lines changed:\n%s", crontab)
	}
	if !strings.Contains(readFile(t, filepath.Join(env.preMigrationDir(), "crontab.root")), "\t("+filepath.Join(env.Root, "backup-multi.sh")) {
		t.Error("the original crontab was not kept")
	}
	if !strings.Contains(readFile(t, env.CronFile), "backup --all") {
		t.Error("no cron file")
	}

	// The shared release takes a deploy and a rollback back to what the
	// sites ran before; w stays on its own track throughout.
	shared := []Site{sites["a"], sites["b"], sites["c"]}
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core-v2", shared...); err != nil {
		t.Fatal(err)
	}
	if err := env.Rollback(ctx, "", shared); err != nil || readFile(t, env.binary()) != "\x7fELFcore" {
		t.Fatalf("rollback to the migrated build: %v", err)
	}
	if env.host.pids["app@w"] != pids["app@w"] || env.host.pids["app@p"] != pids["app@p"] {
		t.Error("a shared deploy restarted a site on its own track")
	}

	before, calls = serverTree(t, env), len(env.host.systemctlCalls())
	env.out.Reset()
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if after := serverTree(t, env); !maps.Equal(before, after) {
		for path := range after {
			if before[path] != after[path] {
				t.Errorf("second run changed %s", path)
			}
		}
	}
	if got := strings.Count(env.out.String(), "already"); got != 5 {
		t.Errorf("second run:\n%s", env.out)
	}
	for _, call := range env.host.systemctlCallsSince(t, calls) {
		if call != "daemon-reload" {
			t.Errorf("second run ran systemctl %s", call)
		}
	}
}

// TestMigrateRefusesBeforeChangingAnything: what migrate cannot adopt
// without changing a site's next start, it reports before any change.
func TestMigrateRefusesBeforeChangingAnything(t *testing.T) {
	ctx := context.Background()
	stop := func(t *testing.T, env *testEnv, ids ...string) {
		t.Helper()
		for _, id := range ids {
			if err := env.systemctl(ctx, "stop", env.unit(id)); err != nil {
				t.Fatal(err)
			}
		}
	}
	unregister := func(t *testing.T, env *testEnv, ids ...string) {
		t.Helper()
		for _, id := range ids {
			if err := env.unregister(id); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		setup func(t *testing.T, env *testEnv, sites map[string]Site)
		want  string
	}{
		"a stopped site": {func(t *testing.T, env *testEnv, _ map[string]Site) { stop(t, env, "c") }, "c is not running"},
		"a running unit the registry does not know": {func(t *testing.T, env *testEnv, _ map[string]Site) { unregister(t, env, "c") },
			"app@c.service is active but not in"},
		"as many sites on each build": {func(t *testing.T, env *testEnv, _ map[string]Site) {
			stop(t, env, "b", "c")
			unregister(t, env, "b", "c")
		}, "name the sites to give their own track with --pin"},
		"a launch drop-in with other settings": {func(t *testing.T, env *testEnv, _ map[string]Site) {
			writeFiles(t, filepath.Join(env.SystemdDir, "app@a.service.d"), map[string]string{
				"zzzzzzzz-env.conf": "[Service]\nEnvironment=X=1\nExecStart=\nExecStart=" + filepath.Join(env.releasesDir(), "v1-core", "app") + "\n",
			})
		}, "zzzzzzzz-env.conf sets ExecStart along with other settings"},
		"a site whose next start runs something else": {func(t *testing.T, env *testEnv, _ map[string]Site) {
			writeFiles(t, filepath.Join(env.SystemdDir, "app@a.service.d"), map[string]string{
				"zzzzzzzz-next.conf": "[Service]\nExecStart=\nExecStart=" + filepath.Join(env.releasesDir(), "v1-weather", "app") + "\n",
			})
		}, "a: its next start would not run what runs now"},
		"a cron file that runs neither job": {func(t *testing.T, env *testEnv, _ map[string]Site) {
			writeFiles(t, filepath.Dir(env.CronFile), map[string]string{filepath.Base(env.CronFile): "# mine\n"})
		}, "is there, and is not the file appctl writes"},
		"an executable others can change": {func(t *testing.T, env *testEnv, _ map[string]Site) {
			if err := os.Chmod(filepath.Join(env.releasesDir(), "v1-weather", "app"), 0o666); err != nil {
				t.Fatal(err)
			}
		}, "w runs an executable that is not root's alone"},
	} {
		t.Run(name, func(t *testing.T) {
			env, sites, _ := legacyServer(t)
			c.setup(t, env, sites)
			before, pids := serverTree(t, env), maps.Clone(env.host.pids)
			err := env.Migrate(ctx, MigrateOpts{})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("migrate: %v, want %q", err, c.want)
			}
			if after := serverTree(t, env); !maps.Equal(before, after) || !maps.Equal(env.host.pids, pids) {
				t.Error("a refused migration changed something")
			}
		})
	}

	// --pin settles a tie, and --require-module names the policy.
	env, _, _ := legacyServer(t)
	stop(t, env, "b", "c")
	unregister(t, env, "b", "c")
	if err := env.Migrate(ctx, MigrateOpts{Pin: []string{"w", "p"}, Required: map[string][]string{"w": {"weather"}}}); err != nil {
		t.Fatalf("with --pin: %v", err)
	}
	if err := env.Migrate(ctx, MigrateOpts{Pin: []string{"w"}}); err == nil || !strings.Contains(err.Error(), "managed track already") {
		t.Errorf("pinning a managed site: %v", err)
	}
}

// TestMigrateKeepsEveryNextStartWhereverItStops: failing or killed at any
// systemd reload, migrate leaves each site's next start running what it
// runs now, whether systemd reloads before it or not, and a second run
// completes it. A kill runs no clean-up: runtime.Goexit stops the run as
// SIGKILL would, the deployment lock released with the process.
func TestMigrateKeepsEveryNextStartWhereverItStops(t *testing.T) {
	ctx := context.Background()
	env, _, _ := legacyServer(t)
	reloads := 0
	base := env.Exec
	env.Exec = func(ctx context.Context, c Cmd) error {
		if c.String() == "systemctl daemon-reload" {
			reloads++
		}
		return base(ctx, c)
	}
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	if reloads < 6 {
		t.Fatalf("only %d reloads", reloads)
	}
	for _, kill := range []bool{false, true} {
		for stopAt := 1; stopAt <= reloads; stopAt++ {
			t.Run(fmt.Sprintf("kill=%v/%d", kill, stopAt), func(t *testing.T) {
				stopMigrationAt(t, stopAt, kill)
			})
		}
	}
}

func stopMigrationAt(t *testing.T, stopAt int, kill bool) {
	ctx := context.Background()
	env, sites, ran := legacyServer(t)
	pids := maps.Clone(env.host.pids)
	n, base := 0, env.Exec
	env.Exec = func(ctx context.Context, c Cmd) error {
		if c.String() == "systemctl daemon-reload" {
			if n++; n == stopAt {
				if kill {
					runtime.Goexit()
				}
				return errors.New("interrupted")
			}
		}
		return base(ctx, c)
	}
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- env.Migrate(ctx, MigrateOpts{})
	}()
	if err, finished := <-done; finished && err == nil {
		t.Fatal("an interrupted migration succeeded")
	}
	requireSameNextStart(t, env, ran)
	env.Exec = base
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatalf("second run: %v", err)
	}
	requireSameNextStart(t, env, ran)
	if !maps.Equal(env.host.pids, pids) {
		t.Error("a site restarted")
	}
	for _, site := range sites {
		if err := env.CheckReleaseTargets(ctx, []Site{site}, ""); err != nil {
			t.Error(err)
		}
	}
}

// TestMigrateFinishesAPinThatStoppedHalfway: a pin killed between its
// policy and its drop-in left a policy that launches nothing. Migrate starts
// that pin over; it never changed what systemd launches.
func TestMigrateFinishesAPinThatStoppedHalfway(t *testing.T) {
	ctx := context.Background()
	env, sites, ran := legacyServer(t)
	policy := env.siteTrack(sites["w"]).policy()
	writeFiles(t, filepath.Dir(policy), map[string]string{filepath.Base(policy): `["weather"]`})
	if err := env.CheckReleaseTargets(ctx, []Site{sites["w"]}, ""); err == nil {
		t.Fatal("a half-made pin passed the preflight")
	}
	if err := env.Migrate(ctx, MigrateOpts{Plan: true}); err != nil {
		t.Fatalf("plan: %v", err)
	}
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if track, err := env.track(sites["w"]); err != nil || track.site == nil || env.host.executable("app@w") != track.link {
		t.Errorf("w's track: %+v, %v", track, err)
	}
	requireSameNextStart(t, env, ran)
}

// TestMigrateWithoutASharedRelease: when every site gets its own track, the
// plain bin/app launches nothing any more. It goes with the rest, and the
// first shared install creates the release link.
func TestMigrateWithoutASharedRelease(t *testing.T) {
	ctx := context.Background()
	env, sites, ran := legacyServer(t)
	if err := env.Migrate(ctx, MigrateOpts{Pin: slices.Sorted(maps.Keys(sites))}); err != nil {
		t.Fatal(err)
	}
	requireSameNextStart(t, env, ran)
	if _, err := os.Lstat(env.binary()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("bin/app stayed: %v", err)
	}
	if got := readFile(t, filepath.Join(env.preMigrationDir(), "bin", "app")); got != "\x7fELFstale" {
		t.Errorf("kept %q", got)
	}
	if err := env.install(t, "fresh"); err != nil || readFile(t, env.binary()) != "\x7fELFfresh" {
		t.Errorf("first shared install: %v", err)
	}
}

// TestSiteShareReturnsASiteToTheSharedRelease: site share moves a site
// from its own track to the shared release when it runs the same bytes,
// without a restart, and refuses one that runs another build.
func TestSiteShareReturnsASiteToTheSharedRelease(t *testing.T) {
	ctx := context.Background()
	env, sites, ran := legacyServer(t)
	if err := env.ShareSite(ctx, sites["a"]); err == nil || !strings.Contains(err.Error(), "run appctl migrate") {
		t.Fatalf("share before the migration: %v", err)
	}
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	pids := maps.Clone(env.host.pids)
	if err := env.ShareSite(ctx, sites["w"]); err == nil || !strings.Contains(err.Error(), "deploy that release to w first") {
		t.Errorf("sharing another build: %v", err)
	}
	if track, err := env.track(sites["w"]); err != nil || track.site == nil || !maps.Equal(env.host.pids, pids) {
		t.Errorf("a refused share moved w: %+v, %v", track, err)
	}
	// a has database snapshots from a deploy: its own track must still be
	// open to the site user that systemd starts it as.
	createSiteDB(t, sites["a"])
	if err := env.install(t, "core", sites["a"], sites["b"], sites["c"]); err != nil {
		t.Fatal(err)
	}
	pids = maps.Clone(env.host.pids)
	if err := env.PinSite(ctx, sites["a"], nil); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Dir(env.siteTrack(sites["a"]).dir), env.siteTrack(sites["a"]).dir} {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o755 {
			t.Errorf("%s: %v, %v; the site user must reach its executable", dir, info, err)
		}
	}
	if err := env.ShareSite(ctx, sites["a"]); err != nil {
		t.Fatal(err)
	}
	if track, err := env.track(sites["a"]); err != nil || track.site != nil {
		t.Errorf("a is not on the shared release: %+v, %v", track, err)
	}
	if got := entryNames(t, filepath.Join(env.SystemdDir, "app@a.service.d")); slices.Contains(got, managedReleaseDropIn) {
		t.Errorf("a keeps its pin: %v", got)
	}
	if err := env.CheckReleaseTargets(ctx, []Site{sites["a"], sites["b"]}, "shared"); err != nil {
		t.Error(err)
	}
	if !maps.Equal(env.host.pids, pids) {
		t.Error("a site restarted")
	}
	requireSameNextStart(t, env, ran)
}
