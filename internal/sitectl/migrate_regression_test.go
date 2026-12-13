// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// TestMigrateRecordsRequirementsBeforeTheSwitch: what a sharing site
// requires is in the shared policy before bin/<Name> becomes the shared
// release, so a migration that stops at the switch keeps it, and a run
// without --require-module still has it.
func TestMigrateRecordsRequirementsBeforeTheSwitch(t *testing.T) {
	ctx := context.Background()
	env, _ := legacyServerWithoutP(t)
	// A release directory of the name the switch would create, with other
	// bytes, stops the migration there.
	core := digestOf(t, filepath.Join(env.releasesDir(), "v1-core", "app"))
	blocker := filepath.Join(env.releasesDir(), env.releaseID(core))
	writeFiles(t, blocker, map[string]string{"app": "\x7fELFother"})
	err := env.Migrate(ctx, MigrateOpts{Required: map[string][]string{"a": {"bookmarks"}}})
	if err == nil || !strings.Contains(err.Error(), "exists and differs") {
		t.Fatalf("migration over a conflicting release: %v\n%s", err, env.out)
	}
	if got, err := env.sharedRequirement("a"); err != nil || !slices.Equal(got, []string{"bookmarks"}) {
		t.Errorf("after the stopped switch, shared requirement for a: %v, %v", got, err)
	}
	if err := os.RemoveAll(blocker); err != nil {
		t.Fatal(err)
	}
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatalf("second run: %v\n%s", err, env.out)
	}
	if got, err := env.sharedRequirement("a"); err != nil || !slices.Equal(got, []string{"bookmarks"}) {
		t.Errorf("after the second run, shared requirement for a: %v, %v", got, err)
	}
}

// TestMigrateCarriesAPolicyLeftBehind: a pin that stopped before its
// drop-in left the site's policy. When Migrate starts the site over, onto
// the shared release or its own track, the policy's modules stay required.
func TestMigrateCarriesAPolicyLeftBehind(t *testing.T) {
	ctx := context.Background()
	env, sites := legacyServerWithoutP(t)
	for _, id := range []string{"a", "w"} {
		policy := env.siteTrack(sites[id]).policy()
		writeFiles(t, filepath.Dir(policy), map[string]string{filepath.Base(policy): `["bookmarks"]`})
	}
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if got, err := env.sharedRequirement("a"); err != nil || !slices.Equal(got, []string{"bookmarks"}) {
		t.Errorf("a, sharing: shared requirement %v, %v", got, err)
	}
	track, err := env.track(sites["w"])
	if err != nil {
		t.Fatal(err)
	}
	if track.site == nil || !slices.Equal(track.required, []string{"bookmarks", "weather"}) {
		t.Errorf("w, on its own track: requires %v", track.required)
	}
}

// TestPlanNamesModulesNoPolicyRequires: a site that leaves a shared file it
// runs byte for byte derives no requirement from it; nothing keeps a later
// deploy from dropping its modules. The plan names them. (Warned, not
// enforced: only the operator knows which modules a site uses.)
func TestPlanNamesModulesNoPolicyRequires(t *testing.T) {
	ctx := context.Background()
	env, _ := layoutServer(t)
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", SharedFrom: "w", Restart: true}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	// As on a server where no one named what w requires.
	if err := env.setSharedRequirement("w", nil); err != nil {
		t.Fatal(err)
	}
	env.out.Reset()
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", Pin: []string{"w"}, Plan: true}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if !strings.Contains(env.out.String(), "w [bookmarks weather]") {
		t.Errorf("the plan does not name w's unprotected modules:\n%s", env.out)
	}
	env.out.Reset()
	all := []string{"bookmarks", "weather"}
	required := map[string][]string{"a": all, "b": all, "c": all, "p": all, "w": all}
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", Required: required, Plan: true}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if strings.Contains(env.out.String(), "no policy requires") {
		t.Errorf("the plan names modules that are required:\n%s", env.out)
	}
}

// TestMigrateRefusesAServerWithoutSites: with the registry missing or
// empty and the units stopped, nothing ties the plain binary, the cron jobs
// or the units to a site. Migrate must not retire them and report success
// for zero sites.
func TestMigrateRefusesAServerWithoutSites(t *testing.T) {
	ctx := context.Background()
	for _, registry := range []string{"missing", "empty"} {
		t.Run(registry, func(t *testing.T) {
			env, sites, _ := legacyServer(t)
			var all []Site
			for _, site := range sites {
				all = append(all, site)
			}
			if err := env.Stop(ctx, all); err != nil {
				t.Fatal(err)
			}
			if registry == "missing" {
				if err := os.Remove(env.registry()); err != nil {
					t.Fatal(err)
				}
			} else {
				writeFiles(t, filepath.Dir(env.registry()), map[string]string{filepath.Base(env.registry()): "# no sites\n"})
			}
			tree := serverTree(t, env)
			for _, plan := range []bool{true, false} {
				err := env.Migrate(ctx, MigrateOpts{Plan: plan})
				if err == nil || !strings.Contains(err.Error(), "no sites") {
					t.Fatalf("plan=%v: migration of a server without sites: %v\n%s", plan, err, env.out)
				}
			}
			if !maps.Equal(serverTree(t, env), tree) {
				t.Error("a refused migration changed the server")
			}
		})
	}
}

// TestMigrateKeepsThePlainBinaryUntilItsCopyIsKept: when no site shares,
// the plain bin/<Name> goes, but only once its copy is in pre-migration.
func TestMigrateKeepsThePlainBinaryUntilItsCopyIsKept(t *testing.T) {
	ctx := context.Background()
	env, _ := legacyServerWithoutP(t)
	plain := readFile(t, env.binary())
	keep := filepath.Join(env.preMigrationDir(), "bin")
	writeFiles(t, keep, map[string]string{env.Name: "\x7fELFsomething else"})
	if err := env.Migrate(ctx, MigrateOpts{Target: "separate"}); err == nil || !strings.Contains(err.Error(), "exists and differs") {
		t.Fatalf("migration with a conflicting copy: %v\n%s", err, env.out)
	}
	if got := readFile(t, env.binary()); got != plain {
		t.Errorf("bin/app is now %q, not the plain binary", got)
	}
}

// TestMigrateKeepsAPolicyLeftBehindWhenItStops: a migration that starts
// half-made pins over, stopped by an error or a kill at any command it
// runs, keeps each policy left behind, so the next run still carries it.
func TestMigrateKeepsAPolicyLeftBehindWhenItStops(t *testing.T) {
	env, _ := leftoverServer(t)
	calls, base := 0, env.Exec
	env.Exec = func(ctx context.Context, c Cmd) error {
		calls++
		return base(ctx, c)
	}
	if err := env.Migrate(context.Background(), MigrateOpts{}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	for _, kill := range []bool{false, true} {
		for stopAt := 1; stopAt <= calls; stopAt++ {
			t.Run(fmt.Sprintf("kill=%v/%d", kill, stopAt), func(t *testing.T) {
				stopLeftoverMigrationAt(t, stopAt, kill)
			})
		}
	}
}

// leftoverServer is the legacy server without p, where pins of a and w
// stopped before their drop-ins, leaving policies requiring bookmarks.
func leftoverServer(t *testing.T) (*testEnv, map[string]Site) {
	t.Helper()
	env, sites := legacyServerWithoutP(t)
	for _, id := range []string{"a", "w"} {
		policy := env.siteTrack(sites[id]).policy()
		writeFiles(t, filepath.Dir(policy), map[string]string{filepath.Base(policy): `["bookmarks"]`})
	}
	return env, sites
}

func stopLeftoverMigrationAt(t *testing.T, stopAt int, kill bool) {
	ctx := context.Background()
	env, sites := leftoverServer(t)
	n, base := 0, env.Exec
	env.Exec = func(ctx context.Context, c Cmd) error {
		if n++; n == stopAt {
			if kill {
				runtime.Goexit()
			}
			return errors.New("interrupted")
		}
		return base(ctx, c)
	}
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- env.Migrate(ctx, MigrateOpts{})
	}()
	// A stop at a command whose failure changes nothing may let it finish:
	// what counts is the state the next run finds.
	if err := <-done; err != nil {
		t.Logf("stopped: %v", err)
	}
	env.Exec = base
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatalf("second run: %v\n%s", err, env.out)
	}
	if got, err := env.sharedRequirement("a"); err != nil || !slices.Equal(got, []string{"bookmarks"}) {
		t.Errorf("a, sharing: shared requirement %v, %v", got, err)
	}
	if track, err := env.track(sites["w"]); err != nil || track.site == nil || !slices.Equal(track.required, []string{"bookmarks", "weather"}) {
		t.Errorf("w, on its own track: %+v, %v", track, err)
	}
}

// TestMigrateFinishesAShareThatStoppedHalfway: a share or pin that stopped
// with the site following bin/<Name> and its own policy left behind is
// finished by migrate, which moves the policy to the shared one.
func TestMigrateFinishesAShareThatStoppedHalfway(t *testing.T) {
	ctx := context.Background()
	env, sites := sharedWeatherServer(t)
	if err := os.Remove(filepath.Join(env.SystemdDir, "app@w.service.d", managedReleaseDropIn)); err != nil {
		t.Fatal(err)
	}
	if err := env.systemctl(ctx, "daemon-reload"); err != nil {
		t.Fatal(err)
	}
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if got, err := env.sharedRequirement("w"); err != nil || !slices.Equal(got, []string{"weather"}) {
		t.Errorf("shared requirement for w: %v, %v", got, err)
	}
	if _, err := os.Stat(env.siteTrack(sites["w"]).policy()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("w keeps its own policy: %v", err)
	}
	if err := env.CheckReleaseTargets(ctx, []Site{sites["w"]}, ""); err != nil {
		t.Error(err)
	}
}

// TestMigratePlanNamesModulesNoPolicyRequires: without a layout after it,
// the migration plan names the custom modules no policy will require.
func TestMigratePlanNamesModulesNoPolicyRequires(t *testing.T) {
	env, _ := legacyServerWithoutP(t)
	if err := env.Migrate(context.Background(), MigrateOpts{Plan: true}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if !strings.Contains(env.out.String(), "Custom modules no policy requires: a [bookmarks], b [bookmarks], c [bookmarks], w [bookmarks].") {
		t.Errorf("the plan does not name the unprotected modules:\n%s", env.out)
	}
}

// TestPlanLeavesOutTheApplicationsOwnModules: modules every build carries
// are no deploy's to drop: the plans do not name them, and a plan in
// which only they are unrequired has no such line.
func TestPlanLeavesOutTheApplicationsOwnModules(t *testing.T) {
	env, _ := legacyServerWithoutP(t)
	env.BuiltinModules = []string{"bookmarks"}
	if err := env.Migrate(context.Background(), MigrateOpts{Plan: true}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if strings.Contains(env.out.String(), "Custom modules no policy requires") {
		t.Errorf("the plan names modules every build carries:\n%s", env.out)
	}
	env.out.Reset()
	if err := env.Migrate(context.Background(), MigrateOpts{Plan: true, Required: map[string][]string{"w": {}}}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if !strings.Contains(env.out.String(), "Custom modules no policy requires: w [weather].") {
		t.Errorf("the plan does not name w's weather alone:\n%s", env.out)
	}
}
