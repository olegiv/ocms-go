// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/olegiv/ocms-go/internal/testutil/elfstub"
)

// TestRepairOfAJoinerKeepsItsRollback: a site joining from its own track
// restarts onto the shared release there and fails its readiness check.
// Its repair, and a failed deploy of the same bytes again, must keep the
// release before as its previous one, not the failed bytes.
func TestRepairOfAJoinerKeepsItsRollback(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	p := sites["p"]
	adopted := linkedRelease(env.siteTrack(p).link)
	env.health["p"].setReady(false)
	o := LayoutOpts{Target: "shared", Pin: []string{"w"}, Restart: true}
	for range 2 {
		env.now = env.now.Add(time.Minute)
		env.out.Reset()
		if err := env.Layout(ctx, o); err == nil {
			t.Fatal("a layout whose joiner is not ready succeeded")
		}
		if got := linkedRelease(env.siteTrack(p).previous); got != adopted {
			t.Fatalf("p's previous is %s, not %s, the release before the failed one\n%s", got, adopted, env.out)
		}
		if want := "rollback p --to " + adopted; !strings.Contains(env.out.String(), want) {
			t.Errorf("the failed restart does not print %q:\n%s", want, env.out)
		}
	}
}

// TestFailedRedeployOfTheSameBytesKeepsTheRollback: deploying the bytes
// that just failed again, under a new release name, must still offer the
// release before them, on the shared track and on a site's own track.
func TestFailedRedeployOfTheSameBytesKeepsTheRollback(t *testing.T) {
	env := newTestEnv(t)
	site, health := env.addSite(t, "a")
	if err := env.install(t, "v1", site); err != nil {
		t.Fatal(err)
	}
	first := env.Current()
	health.set(false)
	for range 2 {
		env.now = env.now.Add(time.Minute)
		env.out.Reset()
		if err := env.install(t, "v2", site); err == nil {
			t.Fatal("install of an unhealthy release succeeded")
		}
		if want := "rollback --shared-sites --to " + first; !strings.Contains(env.out.String(), want) {
			t.Errorf("the failed deploy does not print %q:\n%s", want, env.out)
		}
	}

	ctx := context.Background()
	lenv, sites := layoutServer(t)
	p := sites["p"]
	before := linkedRelease(lenv.siteTrack(p).link)
	lenv.health["p"].set(false)
	for range 2 {
		lenv.now = lenv.now.Add(time.Minute)
		if err := lenv.install(t, "p2", p); err == nil {
			t.Fatal("install of an unhealthy release succeeded")
		}
		if got := linkedRelease(lenv.siteTrack(p).previous); got != before {
			t.Fatalf("p's previous is %s, not %s", got, before)
		}
	}
	lenv.health["p"].set(true)
	if err := lenv.Rollback(ctx, "", []Site{p}); err != nil || linkedRelease(lenv.siteTrack(p).link) != before {
		t.Errorf("rollback p: %v, now %s", err, linkedRelease(lenv.siteTrack(p).link))
	}
}

// TestSecondFailureNamesTheReleaseBeforeTheSwitch: with --shared-from
// reusing an older installed release, a retry that fails again must still
// name the release that was current before the switch.
func TestSecondFailureNamesTheReleaseBeforeTheSwitch(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	group := []Site{sites["a"], sites["b"], sites["c"]}
	for _, build := range []string{"core+weather", "core v2"} { // the first: w's bytes
		env.now = env.now.Add(time.Minute)
		if err := env.install(t, build, group...); err != nil {
			t.Fatal(err)
		}
	}
	current := env.Current()
	env.host.fail["systemctl stop app@b"] = true
	o := LayoutOpts{Target: "shared", SharedFrom: "w", Restart: true}
	for try := range 2 {
		env.now = env.now.Add(time.Minute)
		env.out.Reset()
		if err := env.Layout(ctx, o); err == nil {
			t.Fatal("a layout whose site did not stop succeeded")
		}
		if want := "rollback --shared-sites --to " + current; !strings.Contains(env.out.String(), want) {
			t.Fatalf("try %d does not print %q:\n%s", try+1, want, env.out)
		}
	}
}

// TestLayoutKeepsWhatADisabledSiteRequires: a site taken out of the
// registry keeps its entry in the shared policy, and starts the shared file
// again once it is back: no layout may make that file a release without
// what the entry requires.
func TestLayoutKeepsWhatADisabledSiteRequires(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", SharedFrom: "w", Restart: true}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if err := env.Stop(ctx, []Site{sites["w"]}); err != nil {
		t.Fatal(err)
	}
	if err := env.unregister("w"); err != nil {
		t.Fatal(err)
	}
	// p leaves and runs a core build on its own track.
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", Pin: []string{"p"}}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core 3", sites["p"]); err != nil {
		t.Fatal(err)
	}
	current := env.Current()
	err := env.Layout(ctx, LayoutOpts{Target: "shared", SharedFrom: "p", Restart: true})
	if err == nil || !strings.Contains(err.Error(), "missing required custom module weather") {
		t.Fatalf("a switch to a build without what w requires: %v", err)
	}
	if env.Current() != current {
		t.Errorf("a refused layout made %s the shared release", env.Current())
	}
	if got, err := env.sharedRequirement("w"); err != nil || !slices.Equal(got, []string{"weather"}) {
		t.Errorf("shared requirement for w: %v, %v", got, err)
	}
}

// TestRollbackRefusesAReleaseItCannotRun: with no module policy, a release
// whose executable is a directory, a file no site user may execute, or a
// FIFO (which must not hang the check) is refused before any snapshot,
// switch or restart, by name and by default.
func TestRollbackRefusesAReleaseItCannotRun(t *testing.T) {
	for _, kind := range []string{"directory", "not executable", "fifo", "unreadable"} {
		t.Run(kind, func(t *testing.T) {
			if kind == "unreadable" {
				skipAsRoot(t) // root reads it anyway
			}
			ctx := context.Background()
			env := newTestEnv(t)
			site, _ := env.addSite(t, "a")
			for _, build := range []string{"v1", "v2"} {
				env.now = env.now.Add(time.Minute)
				if err := env.install(t, build, site); err != nil {
					t.Fatal(err)
				}
			}
			releases, err := env.Releases()
			if err != nil {
				t.Fatal(err)
			}
			broken := env.sharedTrack().binary(releases[0], env.Name)
			switch kind {
			case "directory":
				err = errors.Join(os.Remove(broken), os.Mkdir(broken, 0o755))
			case "not executable":
				err = os.Chmod(broken, 0o644)
			case "fifo":
				err = errors.Join(os.Remove(broken), syscall.Mkfifo(broken, 0o755))
			case "unreadable": // executable, but its bytes cannot be read
				err = os.Chmod(broken, 0o111)
			}
			if err != nil {
				t.Fatal(err)
			}
			current, calls := env.Current(), len(env.host.systemctlCalls())
			for _, to := range []string{"", releases[0]} {
				if err := env.Rollback(ctx, to, []Site{site}); err == nil || !strings.Contains(err.Error(), releases[0]) {
					t.Errorf("rollback --to %q onto a %s: %v", to, kind, err)
				}
			}
			if env.Current() != current || len(env.host.systemctlCalls()) != calls {
				t.Error("a refused rollback switched or restarted")
			}
		})
	}
}

// TestSitePinReadsWhatSystemdWillLaunch: a share stopped after removing a
// site's managed drop-in, before the reload, leaves systemd launching the
// old track. site pin reloads first, so it finishes the move back onto the
// site's own track instead of reporting a pin systemd no longer has.
func TestSitePinReadsWhatSystemdWillLaunch(t *testing.T) {
	ctx := context.Background()
	env, sites := sharedWeatherServer(t)
	w := sites["w"]
	if err := os.Remove(filepath.Join(env.SystemdDir, "app@w.service.d", managedReleaseDropIn)); err != nil {
		t.Fatal(err)
	}
	if err := env.PinSite(ctx, w, nil); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if err := env.CheckReleaseTargets(ctx, []Site{w}, ""); err != nil {
		t.Errorf("w after site pin: %v", err)
	}
	if track, err := env.track(w); err != nil || track.site == nil || !slices.Equal(track.required, []string{"weather"}) {
		t.Errorf("w's own track: %+v, %v", track, err)
	}
}

// TestMigratePlanUsesTheNamedRequirement: a half pin's leftover policy is
// carried unless --require-module names the site's modules; the plan of
// the layout after it must predict what apply records.
func TestMigratePlanUsesTheNamedRequirement(t *testing.T) {
	env, sites := legacyServerWithoutP(t)
	policy := env.siteTrack(sites["a"]).policy()
	writeFiles(t, filepath.Dir(policy), map[string]string{filepath.Base(policy): `["weather"]`})
	o := MigrateOpts{Target: "shared", Pin: []string{"w"}, Required: map[string][]string{"a": {"bookmarks"}}}
	o.Plan = true
	if err := env.Migrate(context.Background(), o); err != nil {
		t.Fatalf("plan: %v\n%s", err, env.out)
	}
	o.Plan = false
	if err := env.Migrate(context.Background(), o); err != nil {
		t.Fatalf("apply: %v\n%s", err, env.out)
	}
}

// TestRetryNamesTheReleaseInUseBeforeTheSwitch: after a deploy of C failed
// and the group went back to B, a switch from B that fails twice names B
// both times, not C, the newest release, which failed already.
func TestRetryNamesTheReleaseInUseBeforeTheSwitch(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	group := []Site{sites["a"], sites["b"], sites["c"]}
	for _, build := range []string{"core+weather", "core v2"} { // the first: w's bytes
		env.now = env.now.Add(time.Minute)
		if err := env.install(t, build, group...); err != nil {
			t.Fatal(err)
		}
	}
	working := env.Current()
	env.health["b"].set(false)
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core v3", group...); err == nil {
		t.Fatal("a deploy whose site is unhealthy succeeded")
	}
	env.health["b"].set(true)
	if err := env.Rollback(ctx, working, group); err != nil {
		t.Fatal(err)
	}
	env.host.fail["systemctl stop app@b"] = true
	o := LayoutOpts{Target: "shared", SharedFrom: "w", Restart: true}
	for try := range 2 {
		env.now = env.now.Add(time.Minute)
		env.out.Reset()
		if err := env.Layout(ctx, o); err == nil {
			t.Fatal("a layout whose site did not stop succeeded")
		}
		if want := "rollback --shared-sites --to " + working; !strings.Contains(env.out.String(), want) {
			t.Fatalf("try %d does not print %q:\n%s", try+1, want, env.out)
		}
	}
}

// TestMigratePlanMatchesApplyForANamedReplacement: a half pin's leftover
// policy is replaced by --require-module; with --shared-from switching the
// shared release, the plan must accept what apply accepts.
func TestMigratePlanMatchesApplyForANamedReplacement(t *testing.T) {
	env, sites := legacyServerWithoutP(t)
	policy := env.siteTrack(sites["a"]).policy()
	writeFiles(t, filepath.Dir(policy), map[string]string{filepath.Base(policy): `["weather"]`})
	o := MigrateOpts{Target: "shared", SharedFrom: "w", Restart: true, Required: map[string][]string{"a": {"bookmarks"}}}
	o.Plan = true
	if err := env.Migrate(context.Background(), o); err != nil {
		t.Fatalf("plan: %v\n%s", err, env.out)
	}
	o.Plan = false
	env.now = env.now.Add(time.Minute)
	if err := env.Migrate(context.Background(), o); err != nil {
		t.Fatalf("apply: %v\n%s", err, env.out)
	}
	if got, err := env.sharedRequirement("a"); err != nil || !slices.Equal(got, []string{"bookmarks"}) {
		t.Errorf("shared requirement for a: %v, %v", got, err)
	}
}

// TestMigrateKeepsWhatADisabledSiteRequires: an entry of a site the
// registry no longer lists guards the release migrate adopts as the shared
// file, in the plan and before anything changes.
func TestMigrateKeepsWhatADisabledSiteRequires(t *testing.T) {
	env, _ := legacyServerWithoutP(t)
	path := env.sharedTrack().policy()
	writeFiles(t, filepath.Dir(path), map[string]string{filepath.Base(path): `{"gone":["weather"]}`})
	tree := serverTree(t, env)
	for _, plan := range []bool{true, false} {
		err := env.Migrate(context.Background(), MigrateOpts{Plan: plan})
		if err == nil || !strings.Contains(err.Error(), "missing required custom module weather") {
			t.Fatalf("plan=%v: adopting a release without what gone requires: %v", plan, err)
		}
	}
	if !maps.Equal(serverTree(t, env), tree) {
		t.Error("a refused migration changed the server")
	}
}

// TestRetryHintFollowsTheCurrentPolicy: a site's own track keeps its
// previous release across a failed retry of the same bytes, but offers it
// only while the site's policy accepts it.
func TestRetryHintFollowsTheCurrentPolicy(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	p := sites["p"]
	adopted := linkedRelease(env.siteTrack(p).link)
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core+weather", p); err != nil {
		t.Fatal(err)
	}
	if err := env.PinSite(ctx, p, []string{"weather"}); err != nil {
		t.Fatal(err)
	}
	env.health["p"].set(false)
	env.now = env.now.Add(time.Minute)
	env.out.Reset()
	if err := env.install(t, "core+weather", p); err == nil {
		t.Fatal("install of an unhealthy release succeeded")
	}
	if strings.Contains(env.out.String(), "rollback p --to "+adopted) {
		t.Errorf("the hint offers %s, which lacks weather:\n%s", adopted, env.out)
	}
}

// TestSiteRemoveKeepsARegisteredSiteWhole: a removal stopped at any step
// leaves a site the registry still lists with the drop-ins that set the
// user it runs as and with its shared requirement, and running it again
// finishes; once the registry entry is gone, only cleanup is left.
func TestSiteRemoveKeepsARegisteredSiteWhole(t *testing.T) {
	skipAsRoot(t)
	for _, step := range []string{"disable", "unregister", "policy", "drop-ins", "reload"} {
		t.Run(step, func(t *testing.T) {
			ctx := context.Background()
			env, sites := sharedWeatherServer(t)
			w := sites["w"]
			if err := env.ShareSite(ctx, w); err != nil {
				t.Fatal(err)
			}
			policy := env.sharedTrack().policy()
			undo := func() {}
			switch step {
			case "disable":
				env.host.fail["systemctl disable --now app@w"] = true
				undo = func() { delete(env.host.fail, "systemctl disable --now app@w") }
			case "unregister":
				if err := os.Chmod(env.ConfDir, 0o555); err != nil {
					t.Fatal(err)
				}
				undo = func() { _ = os.Chmod(env.ConfDir, 0o755) }
			case "policy":
				data, err := os.ReadFile(policy)
				if err != nil {
					t.Fatal(err)
				}
				if err := errors.Join(os.Remove(policy), os.Mkdir(policy, 0o755)); err != nil {
					t.Fatal(err)
				}
				undo = func() {
					_ = os.Remove(policy)
					writeFiles(t, filepath.Dir(policy), map[string]string{filepath.Base(policy): string(data)})
				}
			case "drop-ins":
				if err := os.Chmod(env.SystemdDir, 0o555); err != nil {
					t.Fatal(err)
				}
				undo = func() { _ = os.Chmod(env.SystemdDir, 0o755) }
			case "reload":
				env.host.fail["systemctl daemon-reload"] = true
				undo = func() { delete(env.host.fail, "systemctl daemon-reload") }
			}
			if err := env.RemoveSite(ctx, w); err == nil {
				t.Fatal("a removal stopped by a failure succeeded")
			}
			undo()
			if _, err := env.Site("w"); err != nil {
				return // only cleanup is left: nothing may select the site
			}
			if _, err := os.Stat(filepath.Join(env.SystemdDir, "app@w.service.d", "instance.conf")); err != nil {
				t.Errorf("registered w lost the drop-in that sets its user: %v", err)
			}
			if got, err := env.sharedRequirement("w"); err != nil || !slices.Equal(got, []string{"weather"}) {
				t.Errorf("registered w lost its shared requirement: %v, %v", got, err)
			}
			if err := env.RemoveSite(ctx, w); err != nil {
				t.Fatalf("running the removal again: %v", err)
			}
		})
	}
}

// TestReleaseDirectoriesAreOpenWhateverTheUmask: under root's umask 0077
// the release directories ocmsctl creates still let every site user reach
// the executable.
func TestReleaseDirectoriesAreOpenWhateverTheUmask(t *testing.T) {
	ctx := context.Background()
	env, sites := legacyServerWithoutP(t)
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core 2", sites["a"], sites["b"], sites["c"]); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	// a's snapshot directory came first; its pin must still be reachable.
	if err := env.PinSite(ctx, sites["a"], nil); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	for _, dir := range []string{env.releasesDir(), env.siteTrack(sites["w"]).dir, filepath.Dir(env.siteTrack(sites["a"]).dir)} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return err
			}
			info, err := d.Info()
			if err == nil && d.Name() != "backups" && info.Mode().Perm() != 0o755 {
				t.Errorf("%s is mode %o", path, info.Mode().Perm())
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestAdoptionRefusesAnExecutableNotEveryUserMayRun: a legacy executable
// that not every user may execute is refused, not changed: the adopted
// release is the same file.
func TestAdoptionRefusesAnExecutableNotEveryUserMayRun(t *testing.T) {
	env, _ := legacyServerWithoutP(t)
	weather := filepath.Join(env.releasesDir(), "v1-weather", "app")
	if err := os.Chmod(weather, 0o700); err != nil {
		t.Fatal(err)
	}
	tree := serverTree(t, env)
	err := env.Migrate(context.Background(), MigrateOpts{Target: "separate", Plan: true})
	if err == nil || !strings.Contains(err.Error(), "every user may execute") {
		t.Fatalf("adopting an executable of mode 700: %v", err)
	}
	if info, err := os.Stat(weather); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the legacy executable changed: %v, %v", info.Mode(), err)
	}
	if !maps.Equal(serverTree(t, env), tree) {
		t.Error("a refused migration changed the server")
	}
}

// TestStartSkipsASiteRemovedSinceItsSelection: sites are selected before
// the deploy lock; a site removed in between is not started (its unit,
// without its drop-ins, would run as root), by start or by restart.
func TestStartSkipsASiteRemovedSinceItsSelection(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	site, _ := env.addSite(t, "a")
	if err := env.unregister("a"); err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func() error{
		"start":   func() error { return env.Start(ctx, []Site{site}) },
		"restart": func() error { return env.Restart(ctx, []Site{site}) },
	} {
		calls := len(env.host.systemctlCalls())
		if err := run(); err == nil || !strings.Contains(err.Error()+env.out.String(), "not started") {
			t.Errorf("%s of a removed site: %v", name, err)
		}
		if slices.Contains(env.host.systemctlCalls()[calls:], "start app@a") {
			t.Errorf("%s started the removed site", name)
		}
	}
}

// TestRollbackToTheSameBytesKeepsHistory: a rollback between two releases
// holding the same bytes is no step in history: the release before them
// stays the previous one.
func TestRollbackToTheSameBytesKeepsHistory(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	p := sites["p"]
	adopted := linkedRelease(env.siteTrack(p).link)
	var twins []string
	for range 2 {
		env.now = env.now.Add(time.Minute)
		if err := env.install(t, "p2", p); err != nil {
			t.Fatal(err)
		}
		twins = append(twins, linkedRelease(env.siteTrack(p).link))
	}
	if err := env.Rollback(ctx, twins[0], []Site{p}); err != nil {
		t.Fatal(err)
	}
	if got := linkedRelease(env.siteTrack(p).previous); got != adopted {
		t.Errorf("after a rollback to the same bytes, previous is %s, not %s", got, adopted)
	}
}

// TestHistoryStaysWhenTheOutgoingReleaseCannotBeRead: only a release that
// is gone loses its place in history; one that cannot be read leaves the
// history as it is, and the rollback away from it goes on.
func TestHistoryStaysWhenTheOutgoingReleaseCannotBeRead(t *testing.T) {
	skipAsRoot(t)
	ctx := context.Background()
	env := newTestEnv(t)
	site, _ := env.addSite(t, "a")
	for _, build := range []string{"v1", "v2", "v3"} {
		env.now = env.now.Add(time.Minute)
		if err := env.install(t, build, site); err != nil {
			t.Fatal(err)
		}
	}
	releases, err := env.Releases()
	if err != nil {
		t.Fatal(err)
	}
	previous := linkedRelease(env.sharedTrack().previous)
	locked := filepath.Join(env.releasesDir(), env.Current())
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(locked, 0o755) }()
	if err := env.Rollback(ctx, releases[0], []Site{site}); err != nil {
		t.Fatalf("a rollback away from a release that cannot be read: %v", err)
	}
	if got := linkedRelease(env.sharedTrack().previous); got != previous {
		t.Errorf("the shared previous is %q, not %s", got, previous)
	}
}

// TestSiteAddRefusesAReusedIDWithPolicies: a new site with the ID of a
// removed or disabled one must not inherit its policies.
func TestSiteAddRefusesAReusedIDWithPolicies(t *testing.T) {
	for _, where := range []string{"shared", "own"} {
		t.Run(where, func(t *testing.T) {
			env := newTestEnv(t)
			if err := os.MkdirAll(env.Root, 0o755); err != nil {
				t.Fatal(err)
			}
			id := "example_com"
			if where == "shared" {
				if err := env.setSharedRequirement(id, []string{"weather"}); err != nil {
					t.Fatal(err)
				}
			} else {
				policy := env.siteTrack(Site{ID: id}).policy()
				writeFiles(t, filepath.Dir(policy), map[string]string{filepath.Base(policy): `["weather"]`})
			}
			if err := os.MkdirAll(filepath.Join(env.SitesBase, "example.com"), 0o755); err != nil {
				t.Fatal(err)
			}
			err := env.AddSite(context.Background(), SiteSpec{Domain: "example.com", User: currentUser(t)})
			if err == nil || !strings.Contains(err.Error(), "policy") {
				t.Fatalf("site add over a leftover %s policy: %v", where, err)
			}
		})
	}
}

// TestEverySharedSwitchKeepsItsPredecessor: a switch of the shared file
// that restarts nothing still records the release it replaces, so a later
// failure offers that one, not an older failed release.
func TestEverySharedSwitchKeepsItsPredecessor(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	group := []Site{sites["a"], sites["b"], sites["c"]}
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core v2", group...); err != nil {
		t.Fatal(err)
	}
	working := env.Current()
	env.health["b"].set(false)
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core v3", group...); err == nil {
		t.Fatal("a deploy whose site is unhealthy succeeded")
	}
	env.health["b"].set(true)
	if err := env.Rollback(ctx, working, group); err != nil {
		t.Fatal(err)
	}
	if err := env.Layout(ctx, LayoutOpts{Target: "separate"}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	env.now = env.now.Add(time.Minute)
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", SharedFrom: "p", Pin: []string{"a", "b", "c", "w"}}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if got := linkedRelease(env.sharedTrack().previous); got != working {
		t.Errorf("after a switch without restarts the shared previous is %q, not %s", got, working)
	}
}

// TestRecoveryWorksWhenTheCurrentExecutableIsGone: a rollback to a good
// release does not depend on the outgoing one's executable.
func TestRecoveryWorksWhenTheCurrentExecutableIsGone(t *testing.T) {
	env := newTestEnv(t)
	site, _ := env.addSite(t, "a")
	for _, build := range []string{"v1", "v2"} {
		env.now = env.now.Add(time.Minute)
		if err := env.install(t, build, site); err != nil {
			t.Fatal(err)
		}
	}
	releases, err := env.Releases()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(env.sharedTrack().binary(env.Current(), env.Name)); err != nil {
		t.Fatal(err)
	}
	if err := env.Rollback(context.Background(), releases[0], []Site{site}); err != nil || env.Current() != releases[0] {
		t.Fatalf("rollback with the current executable gone: %v, now %s\n%s", err, env.Current(), env.out)
	}
	if got := linkedRelease(env.sharedTrack().previous); got == env.Current() {
		t.Errorf("after the rollback, previous names the current release %s", got)
	}
}

// TestFreshServerOpensWhatItCreates: on a server with nothing yet and
// root's umask restrictive, what init creates on the launch path lets
// every site user reach a release, and the first deploy goes through.
func TestFreshServerOpensWhatItCreates(t *testing.T) {
	for _, mask := range []int{0o077, 0o027} {
		t.Run(fmt.Sprintf("umask %04o", mask), func(t *testing.T) {
			old := syscall.Umask(mask)
			defer syscall.Umask(old)
			env := newTestEnv(t)
			if err := env.Init(context.Background()); err != nil {
				t.Fatal(err)
			}
			site, _ := env.addSite(t, "a")
			if err := env.install(t, "v1", site); err != nil {
				t.Fatalf("first deploy: %v\n%s", err, env.out)
			}
			for _, dir := range []string{env.Root, env.binDir(), env.releasesDir(), filepath.Dir(env.sharedTrack().binary(env.Current(), env.Name))} {
				if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o755 {
					t.Errorf("%s: %v, %v", dir, info.Mode(), err)
				}
			}
		})
	}
}

// TestLayoutChecksTheSitesMayRunTheSharedFile: the release that becomes
// the shared file must be one every site user may execute.
func TestLayoutChecksTheSitesMayRunTheSharedFile(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	weather := linkedRelease(env.siteTrack(sites["w"]).link)
	if err := os.Chmod(env.siteTrack(sites["w"]).binary(weather, env.Name), 0o611); err != nil {
		t.Fatal(err)
	}
	tree := serverTree(t, env)
	err := env.Layout(ctx, LayoutOpts{Target: "shared", SharedFrom: "w", Restart: true, Plan: true})
	if err == nil || !strings.Contains(err.Error(), "every user may execute") {
		t.Fatalf("a shared file not every user may execute: %v", err)
	}
	if !maps.Equal(serverTree(t, env), tree) {
		t.Error("a refused layout changed the server")
	}
}

// TestLayoutChecksTheFileTheSitesWillStart: --shared-from naming bytes
// equal to the shared file keeps the shared file, and that is the file to
// check, not the named site's own copy.
func TestLayoutChecksTheFileTheSitesWillStart(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core", sites["p"]); err != nil { // p's own copy of the shared bytes
		t.Fatal(err)
	}
	shared, err := filepath.EvalSymlinks(env.binary())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	err = env.Layout(ctx, LayoutOpts{Target: "shared", SharedFrom: "p", Pin: []string{"w"}, Plan: true})
	if err == nil || !strings.Contains(err.Error(), "every user may execute") {
		t.Fatalf("a shared file of mode 700, kept for p's equal bytes: %v", err)
	}
}

// TestMigrateChecksTheLinkItKeeps: on a migrated server migrate keeps
// bin/<Name> as it is; it checks that file, not an older release with the
// same bytes.
func TestMigrateChecksTheLinkItKeeps(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core", sites["a"], sites["b"], sites["c"]); err != nil {
		t.Fatal(err)
	}
	current, err := filepath.EvalSymlinks(env.binary())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(current, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := env.Migrate(ctx, MigrateOpts{Plan: true}); err == nil || !strings.Contains(err.Error(), "every user may execute") {
		t.Fatalf("migrate over a shared file of mode 700: %v", err)
	}
}

// TestReleaseCheckWalksTheLaunchPath: the directories that lead to the
// launch link count too, a target outside the root is refused, and a
// sibling of the root is not inside it.
func TestReleaseCheckWalksTheLaunchPath(t *testing.T) {
	ctx := context.Background()
	env, sites := sharedWeatherServer(t)
	if err := os.Chmod(env.binDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	err := env.ShareSite(ctx, sites["w"])
	_ = os.Chmod(env.binDir(), 0o755)
	if err == nil || !strings.Contains(err.Error(), "not every user may enter") {
		t.Errorf("a share through a bin/ of mode 700: %v", err)
	}
	sibling := env.Root + "2"
	writeFiles(t, sibling, map[string]string{"app": "\x7fELFoutside"})
	outside := filepath.Join(sibling, "app")
	if err := os.Chmod(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := env.checkReleaseFile(outside); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Errorf("a release in %s, beside the root: %v", sibling, err)
	}
}

// TestReleaseDirectoriesKeepTheirModes: ocmsctl opens the directories it
// creates, and leaves an existing one alone (it may be a store managed
// elsewhere).
func TestReleaseDirectoriesKeepTheirModes(t *testing.T) {
	env := newTestEnv(t)
	if err := os.MkdirAll(env.releasesDir(), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(env.releasesDir(), 0o750); err != nil {
		t.Fatal(err)
	}
	data, sum := binaryFixture("v1")
	if err := env.Stage(bytes.NewReader(data), sum); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(env.releasesDir()); err != nil || info.Mode().Perm() != 0o750 {
		t.Errorf("staging an upload changed %s to %v (%v)", env.releasesDir(), info.Mode(), err)
	}
}

// TestPinChecksTheReleaseItLinks: a pin whose release directory exists
// already (an earlier pin in the same second) checks the file it makes
// current.
func TestPinChecksTheReleaseItLinks(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	a := sites["a"]
	core, err := filepath.EvalSymlinks(env.binary())
	if err != nil {
		t.Fatal(err)
	}
	planted := env.siteTrack(a).binary(env.releaseID(digestOf(t, core)), env.Name)
	writeFiles(t, filepath.Dir(planted), map[string]string{env.Name: readFile(t, core)})
	if err := os.Chmod(planted, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := env.PinSite(ctx, a, nil); err == nil || !strings.Contains(err.Error(), "every user may execute") {
		t.Fatalf("a pin onto a release of mode 700: %v", err)
	}
}

// TestUnreadableOutgoingReleaseKeepsHistory: a rollback away from a
// release whose bytes cannot be read keeps the predecessor it had.
func TestUnreadableOutgoingReleaseKeepsHistory(t *testing.T) {
	skipAsRoot(t)
	ctx := context.Background()
	env := newTestEnv(t)
	site, _ := env.addSite(t, "a")
	for _, build := range []string{"v1", "v2", "v3"} {
		env.now = env.now.Add(time.Minute)
		if err := env.install(t, build, site); err != nil {
			t.Fatal(err)
		}
	}
	releases, err := env.Releases()
	if err != nil {
		t.Fatal(err)
	}
	previous := linkedRelease(env.sharedTrack().previous)
	unreadable := env.sharedTrack().binary(env.Current(), env.Name)
	if err := os.Chmod(unreadable, 0o111); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(unreadable, 0o755) }()
	if err := env.Rollback(ctx, releases[0], []Site{site}); err != nil {
		t.Fatal(err)
	}
	if got := linkedRelease(env.sharedTrack().previous); got != previous {
		t.Errorf("the shared previous is %q, not %s", got, previous)
	}
}

// TestMigrateOpensTheBinDirectoryItCreates: on a server whose sites start
// from releases outside bin/, migrate creates bin/ for the shared link,
// and with root's umask restrictive the site users must still reach it.
func TestMigrateOpensTheBinDirectoryItCreates(t *testing.T) {
	ctx := context.Background()
	env, sites, _ := legacyServer(t)
	// p starts the core build too, and bin/ goes.
	core := filepath.Join(env.releasesDir(), "v1-core", "app")
	writeFiles(t, filepath.Join(env.SystemdDir, "app@p.service.d"), map[string]string{"zzzzzzz-app-v1.conf": "[Service]\nExecStart=\nExecStart=" + core + "\n"})
	if err := os.RemoveAll(env.binDir()); err != nil {
		t.Fatal(err)
	}
	if err := env.systemctl(ctx, "daemon-reload"); err != nil {
		t.Fatal(err)
	}
	if err := env.Restart(ctx, []Site{sites["p"]}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(env.binDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("bin/ before migrate: %v", err)
	}
	old := syscall.Umask(0o077)
	err := env.Migrate(ctx, MigrateOpts{})
	syscall.Umask(old)
	if err != nil {
		t.Fatalf("migrate: %v\n%s", err, env.out)
	}
	info, err := os.Stat(env.binDir())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("migrate created bin/ with mode %o", info.Mode().Perm())
	}
	if err := env.checkReleaseFile(env.binary()); err != nil {
		t.Errorf("the shared link migrate set up: %v", err)
	}
}

// TestRollbackRestartsWhenPreviousCannotBeCleared: once the link has
// moved, a previous link that cannot be removed is reported, and the sites
// still restart onto the release they now launch.
func TestRollbackRestartsWhenPreviousCannotBeCleared(t *testing.T) {
	skipAsRoot(t)
	env := newTestEnv(t)
	site, _ := env.addSite(t, "a")
	for _, build := range []string{"v1", "v2"} {
		env.now = env.now.Add(time.Minute)
		if err := env.install(t, build, site); err != nil {
			t.Fatal(err)
		}
	}
	releases, err := env.Releases()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(env.sharedTrack().binary(env.Current(), env.Name)); err != nil {
		t.Fatal(err)
	}
	pid := env.host.pids[env.unit(site.ID)]
	if err := os.Chmod(env.releasesDir(), 0o555); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(env.releasesDir(), 0o755) }()
	err = env.Rollback(context.Background(), releases[0], []Site{site})
	if err != nil || env.Current() != releases[0] {
		t.Fatalf("rollback: %v, now %s\n%s", err, env.Current(), env.out)
	}
	if env.host.pids[env.unit(site.ID)] == pid {
		t.Error("the site was not restarted onto the release it now launches")
	}
	if !strings.Contains(env.out.String(), "still names the current release") {
		t.Errorf("the previous link left in place is not reported:\n%s", env.out)
	}
}

// TestBootstrapOpensWhatItCreates: the line bootstrap runs on a fresh
// server creates the root and bin/, which are on every site's launch path:
// open to the site users whatever root's umask. The test runs that line.
func TestBootstrapOpensWhatItCreates(t *testing.T) {
	env := newTestEnv(t)
	if _, err := os.Lstat(env.Root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("root before bootstrap: %v", err)
	}
	tool := filepath.Join(t.TempDir(), "appctl")
	if err := os.WriteFile(tool, elfstub.Linux("amd64", "tool"), 0o600); err != nil {
		t.Fatal(err)
	}
	ran := false
	env.Exec = func(ctx context.Context, c Cmd) error {
		if c.Name != "ssh" || len(c.Args) != 3 || !strings.HasPrefix(c.Args[2], "set -e;") {
			return fmt.Errorf("unexpected command: %s", c)
		}
		ran = true
		// The server test-runs the upload: here, a script that runs.
		return runInstallLine(ctx, c, strings.NewReader("#!/bin/sh\nexit 0\n"))
	}
	old := syscall.Umask(0o077)
	err := env.UpdateController(context.Background(), "root@server", ToolInstall{Binary: tool, Arch: "amd64"}, false)
	syscall.Umask(old)
	if err != nil || !ran {
		t.Fatalf("bootstrap: %v (line run: %v)", err, ran)
	}
	for _, path := range []string{env.Root, env.binDir(), env.ctl()} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o755 {
			t.Errorf("bootstrap left %s with mode %o", path, info.Mode().Perm())
		}
	}
}

// TestASwitchReadsItsReleaseOnce: a deploy or rollback reads the release
// it switches to once, in its verification, and decides its history from
// that digest. A read of the release failing after its verification (here:
// its bytes hidden from the module check until systemd starts it) must not
// cost the way back to the outgoing release.
func TestASwitchReadsItsReleaseOnce(t *testing.T) {
	skipAsRoot(t)
	ctx := context.Background()
	env, sites := layoutServer(t)
	w := sites["w"]
	track := env.siteTrack(w)
	armed, hidden := false, ""
	verify := env.VerifyModules
	env.VerifyModules = func(path string, required []string) error {
		err := verify(path, required)
		if err == nil && armed && filepath.Dir(filepath.Dir(path)) == track.dir {
			hidden, err = path, os.Chmod(path, 0o111)
		}
		return err
	}
	base := env.Exec
	env.Exec = func(ctx context.Context, c Cmd) error {
		if hidden != "" && c.Name == "systemctl" {
			if err := os.Chmod(hidden, 0o755); err != nil {
				return err
			}
			hidden = ""
		}
		return base(ctx, c)
	}
	// Each switch must leave previous naming the release it left.
	switched := func(what string, change func() error) {
		t.Helper()
		outgoing := linkedRelease(track.link)
		armed = true
		err := change()
		armed = false
		if err != nil || linkedRelease(track.link) == outgoing {
			t.Fatalf("%s: %v, now %s\n%s", what, err, linkedRelease(track.link), env.out)
		}
		if got := linkedRelease(track.previous); got != outgoing {
			t.Errorf("after the %s, previous is %q, not the outgoing %s", what, got, outgoing)
		}
	}
	adopted := linkedRelease(track.link)
	env.now = env.now.Add(time.Minute)
	switched("deploy", func() error { return env.install(t, "core+weather v2", w) })
	deployed := linkedRelease(track.link)
	// The rollback alone, from a history the deploy left right.
	if err := setReleaseLink(track.previous, track.binary(adopted, env.Name)); err != nil {
		t.Fatal(err)
	}
	switched("rollback", func() error { return env.Rollback(ctx, "", []Site{w}) })
	if err := env.Rollback(ctx, "", []Site{w}); err != nil || linkedRelease(track.link) != deployed {
		t.Errorf("the way back: %v, now %s", err, linkedRelease(track.link))
	}
}

// TestSiteRollbackRefusesAPreviousNamingTheCurrentRelease: a previous
// link a switch could not remove names the release now current. A site's
// rollback without --to refuses, as with no previous release, instead of
// restarting the sites onto what they run.
func TestSiteRollbackRefusesAPreviousNamingTheCurrentRelease(t *testing.T) {
	env, sites := layoutServer(t)
	w := sites["w"]
	track := env.siteTrack(w)
	if err := setReleaseLink(track.previous, track.binary(linkedRelease(track.link), env.Name)); err != nil {
		t.Fatal(err)
	}
	calls := len(env.host.calls)
	err := env.Rollback(context.Background(), "", []Site{w})
	if err == nil || !strings.Contains(err.Error(), "no previous release") {
		t.Fatalf("rollback with previous naming the current release: %v\n%s", err, env.out)
	}
	for _, c := range env.host.calls[calls:] {
		if strings.HasPrefix(c, "systemctl stop") || strings.HasPrefix(c, "systemctl start") || strings.HasPrefix(c, "systemctl restart") {
			t.Errorf("a refused rollback ran %s", c)
		}
	}
}
