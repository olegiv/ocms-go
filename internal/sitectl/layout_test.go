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
	"time"
)

func groupIDs(t *testing.T, env *testEnv) []string {
	t.Helper()
	group, err := env.SharedGroup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, site := range group {
		ids = append(ids, site.ID)
	}
	slices.Sort(ids)
	return ids
}

// restartedSites lists the sites whose process changed since before.
func restartedSites(env *testEnv, before map[string]int) []string {
	var ids []string
	for unit, pid := range env.host.pids {
		if before[unit] != pid {
			ids = append(ids, strings.TrimSuffix(strings.TrimPrefix(unit, "app@"), ".service"))
		}
	}
	slices.Sort(ids)
	return ids
}

// requirePoliciesHold is the layouts' invariant: the shared file carries
// every module the shared policy requires, and each site's own track
// carries what its policy requires.
func requirePoliciesHold(t *testing.T, env *testEnv, sites map[string]Site) {
	t.Helper()
	shared, err := env.loadedSharedTrack()
	if err != nil {
		t.Fatal(err)
	}
	if len(shared.required) > 0 {
		if err := env.VerifyModules(env.binary(), shared.required); err != nil {
			t.Errorf("shared file: %v", err)
		}
	}
	for id, site := range sites {
		track, err := env.track(site)
		if err != nil {
			t.Fatal(err)
		}
		if track.site != nil && len(track.required) > 0 {
			if err := env.VerifyModules(track.link, track.required); err != nil {
				t.Errorf("%s: %v", id, err)
			}
		}
	}
}

// TestLayoutMovesBetweenTheLayouts walks a migrated server through every
// layout: some sites on the shared file, all of them on one shared file
// with the weather build, back, every site on its own track, and back onto
// the shared file. Only the moves that need it restart a site, only with
// --restart, and the weather requirement follows w wherever it goes.
func TestLayoutMovesBetweenTheLayouts(t *testing.T) {
	ctx := context.Background()
	env, sites, _ := legacyServer(t)
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	if got := groupIDs(t, env); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("after migrate: shared group %v", got)
	}
	// The fake's /proc link names the path p launched, bin/app, which now is
	// the core release; a real process keeps its file. A restart makes p run
	// its own track's stale build, as it would on a server.
	if err := env.Restart(ctx, []Site{sites["p"]}); err != nil {
		t.Fatal(err)
	}

	// Split: w keeps its own track; p, on another build, joins after a restart.
	before, tree := maps.Clone(env.host.pids), serverTree(t, env)
	err := env.Layout(ctx, LayoutOpts{Target: "shared", Pin: []string{"w"}})
	if err == nil || !strings.Contains(err.Error(), "restarts p; run it again with --restart") {
		t.Fatalf("a restart without --restart: %v\n%s", err, env.out)
	}
	if !maps.Equal(env.host.pids, before) || !maps.Equal(serverTree(t, env), tree) {
		t.Fatal("a refused layout changed the server")
	}
	env.now = env.now.Add(time.Minute)
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", Pin: []string{"w"}, Restart: true}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	requirePoliciesHold(t, env, sites)
	if got := restartedSites(env, before); !slices.Equal(got, []string{"p"}) {
		t.Errorf("split restarted %v, want p alone", got)
	}
	if got := groupIDs(t, env); !slices.Equal(got, []string{"a", "b", "c", "p"}) {
		t.Errorf("split: shared group %v", got)
	}
	if _, err := os.Stat(env.siteTrack(sites["p"]).policy()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("p kept its own policy: %v", err)
	}

	// All on one file: the current shared release lacks weather.
	before, tree = maps.Clone(env.host.pids), serverTree(t, env)
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", Restart: true}); err == nil || !strings.Contains(err.Error(), "missing required custom module weather") {
		t.Fatalf("shared release without weather for w: %v", err)
	}
	if !maps.Equal(env.host.pids, before) || !maps.Equal(serverTree(t, env), tree) {
		t.Fatal("a refused layout changed the server")
	}
	weather := digestOf(t, env.siteTrack(sites["w"]).link)
	env.now = env.now.Add(time.Minute)
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", SharedFrom: "w", Restart: true}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	requirePoliciesHold(t, env, sites)
	if got := restartedSites(env, before); !slices.Equal(got, []string{"a", "b", "c", "p"}) {
		t.Errorf("all on one file restarted %v, want a, b, c and p", got)
	}
	if got := groupIDs(t, env); !slices.Equal(got, []string{"a", "b", "c", "p", "w"}) {
		t.Errorf("all on one file: shared group %v", got)
	}
	if got := digestOf(t, env.binary()); got != weather {
		t.Errorf("the shared file is %s, not w's weather build", got[:8])
	}
	if got, err := env.sharedRequirement("w"); err != nil || !slices.Equal(got, []string{"weather"}) {
		t.Errorf("shared requirement for w: %v, %v", got, err)
	}
	all := []Site{sites["a"], sites["b"], sites["c"], sites["p"], sites["w"]}
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core", all...); err == nil || !strings.Contains(err.Error(), "weather") {
		t.Errorf("a build without weather for the whole server: %v", err)
	}

	// Back to split, without a restart: w takes weather to its own track.
	before = maps.Clone(env.host.pids)
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", Pin: []string{"w"}}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	requirePoliciesHold(t, env, sites)
	if got := restartedSites(env, before); len(got) != 0 {
		t.Errorf("back to split restarted %v", got)
	}
	if track, err := env.track(sites["w"]); err != nil || !slices.Equal(track.required, []string{"weather"}) {
		t.Errorf("w's own track: %+v, %v", track, err)
	}
	if policy, err := env.readSharedPolicy(); err != nil || len(policy) != 0 {
		t.Errorf("shared policy after w left: %v, %v", policy, err)
	}

	// Separate: every site its own track, no restart.
	if err := env.Layout(ctx, LayoutOpts{Target: "separate"}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	requirePoliciesHold(t, env, sites)
	if got := restartedSites(env, before); len(got) != 0 {
		t.Errorf("separate restarted %v", got)
	}
	if got := groupIDs(t, env); len(got) != 0 {
		t.Errorf("separate: shared group %v", got)
	}
	for _, site := range all {
		if err := env.CheckDeployTargets(ctx, []Site{site}, "auto"); err != nil {
			t.Errorf("%s deploys on its own: %v", site.ID, err)
		}
	}

	// And back: the core sites run the shared release's bytes, so they join
	// without a restart.
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", Pin: []string{"w"}}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	requirePoliciesHold(t, env, sites)
	if got := restartedSites(env, before); len(got) != 0 {
		t.Errorf("rejoining restarted %v", got)
	}
	if got := groupIDs(t, env); !slices.Equal(got, []string{"a", "b", "c", "p"}) {
		t.Errorf("rejoined: shared group %v", got)
	}
}

// TestLayoutPlanChangesNothing: --plan prints every move and restart and
// leaves the server as it is.
func TestLayoutPlanChangesNothing(t *testing.T) {
	ctx := context.Background()
	env, _, _ := legacyServer(t)
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	before, tree := maps.Clone(env.host.pids), serverTree(t, env)
	env.out.Reset()
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", SharedFrom: "w", Plan: true}); err != nil {
		t.Fatal(err)
	}
	out := env.out.String()
	for _, want := range []string{
		"Layout plan (nothing changes",
		"restarts onto the new shared release",
		"w                    runs",
		"becomes",
		"needs --restart",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("plan lacks %q:\n%s", want, out)
		}
	}
	if !maps.Equal(env.host.pids, before) || !maps.Equal(serverTree(t, env), tree) {
		t.Fatal("the plan changed the server")
	}
}

// TestLayoutRefusesBeforeChangingAnything: a server the shell scripts still
// run, an unknown site and contradictory options change nothing.
func TestLayoutRefusesBeforeChangingAnything(t *testing.T) {
	ctx := context.Background()
	env, _, _ := legacyServer(t)
	tree := serverTree(t, env)
	if err := env.Layout(ctx, LayoutOpts{Target: "separate"}); err == nil || !strings.Contains(err.Error(), "migrate first") {
		t.Errorf("before the migration: %v", err)
	}
	if !maps.Equal(serverTree(t, env), tree) {
		t.Error("a layout before the migration changed the server")
	}
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	tree = serverTree(t, env)
	for name, o := range map[string]LayoutOpts{
		"unknown layout":     {Target: "mixed"},
		"unknown pin":        {Target: "shared", Pin: []string{"x"}},
		"unknown source":     {Target: "shared", SharedFrom: "x"},
		"separate with pins": {Target: "separate", Pin: []string{"w"}},
		"another policy":     {Target: "shared", Pin: []string{"w"}, Required: map[string][]string{"w": {"other"}}},
	} {
		if err := env.Layout(ctx, o); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if !maps.Equal(serverTree(t, env), tree) {
		t.Error("a refused layout changed the server")
	}
}

// layoutServer is the migrated legacy server with p restarted onto its own
// track (see TestLayoutMovesBetweenTheLayouts on the fake's /proc).
func layoutServer(t *testing.T) (*testEnv, map[string]Site) {
	t.Helper()
	ctx := context.Background()
	env, sites, _ := legacyServer(t)
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := env.Restart(ctx, []Site{sites["p"]}); err != nil {
		t.Fatal(err)
	}
	return env, sites
}

// isLayoutStep reports the systemctl calls a layout can be stopped at.
func isLayoutStep(c Cmd) bool {
	return c.Name == "systemctl" && len(c.Args) > 0 && slices.Contains([]string{"daemon-reload", "stop", "start"}, c.Args[0])
}

// stopLayoutOpts is the move TestLayoutFinishesWhereverItStops stops: every
// site onto w's weather build, raising what a, already there, requires.
func stopLayoutOpts() LayoutOpts {
	return LayoutOpts{Target: "shared", SharedFrom: "w", Required: map[string][]string{"a": {"weather"}}, Restart: true}
}

// TestLayoutFinishesWhereverItStops: a move to one shared file stopped at
// any reload, stop or start (by an error or a kill) leaves a module policy
// the shared file carries, and is finished by running it again, once the
// operator has started a site the failure left down.
func TestLayoutFinishesWhereverItStops(t *testing.T) {
	env, _ := layoutServer(t)
	steps, base := 0, env.Exec
	env.Exec = func(ctx context.Context, c Cmd) error {
		if isLayoutStep(c) {
			steps++
		}
		return base(ctx, c)
	}
	env.now = env.now.Add(time.Minute)
	if err := env.Layout(context.Background(), stopLayoutOpts()); err != nil {
		t.Fatal(err)
	}
	if steps < 10 {
		t.Fatalf("only %d steps", steps)
	}
	for _, kill := range []bool{false, true} {
		for stopAt := 1; stopAt <= steps; stopAt++ {
			t.Run(fmt.Sprintf("kill=%v/%d", kill, stopAt), func(t *testing.T) {
				stopLayoutAt(t, stopAt, kill)
			})
		}
	}
}

func stopLayoutAt(t *testing.T, stopAt int, kill bool) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	weather := digestOf(t, env.siteTrack(sites["w"]).link)
	n, base := 0, env.Exec
	env.Exec = func(ctx context.Context, c Cmd) error {
		if isLayoutStep(c) {
			if n++; n == stopAt {
				if kill {
					runtime.Goexit()
				}
				return errors.New("interrupted")
			}
		}
		return base(ctx, c)
	}
	env.now = env.now.Add(time.Minute)
	o := stopLayoutOpts()
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- env.Layout(ctx, o)
	}()
	if err, finished := <-done; finished && err == nil {
		t.Fatal("an interrupted layout succeeded")
	}
	env.Exec = base
	if shared, err := env.loadedSharedTrack(); err != nil {
		t.Fatal(err)
	} else if err := env.verifyRequired(shared, env.binary()); err != nil {
		t.Errorf("where it stopped, the shared file lacks what its policy requires: %v", err)
	}
	for _, site := range sites {
		if env.host.pids[env.unit(site.ID)] == 0 {
			if err := env.Start(ctx, []Site{site}); err != nil {
				t.Fatal(err)
			}
		}
	}
	env.now = env.now.Add(time.Minute)
	if err := env.Layout(ctx, o); err != nil {
		t.Fatalf("second run: %v\n%s", err, env.out)
	}
	if got := groupIDs(t, env); !slices.Equal(got, []string{"a", "b", "c", "p", "w"}) {
		t.Errorf("shared group %v", got)
	}
	for id, site := range sites {
		pid := env.host.pids[env.unit(site.ID)]
		if got := digestOf(t, env.procExecutable(pid)); got != weather {
			t.Errorf("%s runs %s, not the weather build", id, got[:8])
		}
		if err := env.CheckReleaseTargets(ctx, []Site{site}, ""); err != nil {
			t.Error(err)
		}
	}
	for _, id := range []string{"a", "w"} {
		if got, err := env.sharedRequirement(id); err != nil || !slices.Equal(got, []string{"weather"}) {
			t.Errorf("shared requirement for %s: %v, %v", id, got, err)
		}
	}
	requirePoliciesHold(t, env, sites)
}

// legacyServerWithoutP is the legacy server without p, whose launch of the
// plain bin/app the fake's /proc cannot follow through a migration.
func legacyServerWithoutP(t *testing.T) (*testEnv, map[string]Site) {
	t.Helper()
	env, sites, _ := legacyServer(t)
	if err := env.Stop(context.Background(), []Site{sites["p"]}); err != nil {
		t.Fatal(err)
	}
	if err := env.unregister("p"); err != nil {
		t.Fatal(err)
	}
	delete(sites, "p")
	return env, sites
}

// TestMigrateLayoutReachesEveryLayout: from the shell scripts' server, one
// migrate --layout reaches each layout. The adoption restarts nothing; only
// putting every site on the weather build restarts the core sites.
func TestMigrateLayoutReachesEveryLayout(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		opts      MigrateOpts
		group     []string
		restarted []string
		weather   string // where w's weather requirement is: "own" or "shared"
	}{
		{"separate", MigrateOpts{Target: "separate"}, nil, nil, "own"},
		{"split", MigrateOpts{Target: "shared", Pin: []string{"w"}}, []string{"a", "b", "c"}, nil, "own"},
		{"shared", MigrateOpts{Target: "shared", SharedFrom: "w", Restart: true}, []string{"a", "b", "c", "w"}, []string{"a", "b", "c"}, "shared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, sites := legacyServerWithoutP(t)
			before := maps.Clone(env.host.pids)
			env.now = env.now.Add(time.Minute)
			if err := env.Migrate(ctx, tc.opts); err != nil {
				t.Fatalf("%v\n%s", err, env.out)
			}
			if got := groupIDs(t, env); !slices.Equal(got, tc.group) {
				t.Errorf("shared group %v, want %v", got, tc.group)
			}
			if got := restartedSites(env, before); !slices.Equal(got, tc.restarted) {
				t.Errorf("restarted %v, want %v", got, tc.restarted)
			}
			own, err := env.track(sites["w"])
			if err != nil {
				t.Fatal(err)
			}
			shared, err := env.sharedRequirement("w")
			if err != nil {
				t.Fatal(err)
			}
			switch tc.weather {
			case "own":
				if own.site == nil || !slices.Equal(own.required, []string{"weather"}) || len(shared) != 0 {
					t.Errorf("w: own %+v, shared %v", own, shared)
				}
			case "shared":
				if own.site != nil || !slices.Equal(shared, []string{"weather"}) {
					t.Errorf("w: own %+v, shared %v", own, shared)
				}
			}
			for _, site := range sites {
				if err := env.CheckReleaseTargets(ctx, []Site{site}, ""); err != nil {
					t.Error(err)
				}
			}
			// Again: everything is in place, nothing changes.
			before, tree := maps.Clone(env.host.pids), serverTree(t, env)
			if err := env.Migrate(ctx, tc.opts); err != nil {
				t.Fatalf("second run: %v\n%s", err, env.out)
			}
			if !maps.Equal(env.host.pids, before) || !maps.Equal(serverTree(t, env), tree) {
				t.Error("a second run changed the server")
			}
		})
	}
}

// TestMigrateLayoutStopsBeforeRestartsWithoutConsent: a layout that needs
// restarts stops after the adoption, which restarts nothing, and says what
// it would restart; with --restart, the same command finishes it. Its plan
// shows both parts and changes nothing.
func TestMigrateLayoutStopsBeforeRestartsWithoutConsent(t *testing.T) {
	ctx := context.Background()
	env, _ := legacyServerWithoutP(t)
	tree := serverTree(t, env)
	env.out.Reset()
	o := MigrateOpts{Target: "shared", SharedFrom: "w", Plan: true}
	if err := env.Migrate(ctx, o); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Migration plan", "Then layout shared:", "restarts onto the new shared release", "needs --restart"} {
		if !strings.Contains(env.out.String(), want) {
			t.Errorf("plan lacks %q:\n%s", want, env.out)
		}
	}
	if !maps.Equal(serverTree(t, env), tree) {
		t.Fatal("the plan changed the server")
	}
	before := maps.Clone(env.host.pids)
	o.Plan = false
	if err := env.Migrate(ctx, o); err == nil || !strings.Contains(err.Error(), "restarts a, b, c; run it again with --restart") {
		t.Fatalf("without --restart: %v", err)
	}
	if got := restartedSites(env, before); len(got) != 0 {
		t.Errorf("restarted %v without --restart", got)
	}
	if got := groupIDs(t, env); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("after the adoption: shared group %v", got)
	}
	o.Restart = true
	env.now = env.now.Add(time.Minute)
	if err := env.Migrate(ctx, o); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if got := groupIDs(t, env); !slices.Equal(got, []string{"a", "b", "c", "w"}) {
		t.Errorf("finished: shared group %v", got)
	}
}

// TestLayoutRestartsOnlySitesThatLogOutsideTheirTree: a site whose output
// still goes into its own tree is not restarted by a layout, as no deploy
// restarts it: root would open that file at the start.
func TestLayoutRestartsOnlySitesThatLogOutsideTheirTree(t *testing.T) {
	ctx := context.Background()
	env, _ := layoutServer(t)
	if err := os.Remove(filepath.Join(env.SystemdDir, "app@a.service.d", "zzzzzzzzzz-managed-log.conf")); err != nil {
		t.Fatal(err)
	}
	if err := env.systemctl(ctx, "daemon-reload"); err != nil {
		t.Fatal(err)
	}
	before, tree := maps.Clone(env.host.pids), serverTree(t, env)
	for _, plan := range []bool{true, false} {
		err := env.Layout(ctx, LayoutOpts{Target: "shared", SharedFrom: "w", Restart: true, Plan: plan})
		if err == nil || !strings.Contains(err.Error(), "site log a") {
			t.Errorf("plan=%v: %v", plan, err)
		}
	}
	if !maps.Equal(env.host.pids, before) || !maps.Equal(serverTree(t, env), tree) {
		t.Fatal("a refused layout changed the server")
	}
}

// TestLayoutRefusesAStaleSiteLeavingTheSharedFile: a site that still runs
// an earlier shared release cannot be adopted from bin/<Name>; the layout
// says so before changing anything.
func TestLayoutRefusesAStaleSiteLeavingTheSharedFile(t *testing.T) {
	ctx := context.Background()
	env, _ := layoutServer(t)
	data, _ := binaryFixture("newer")
	newer := env.sharedTrack().binary("20261113T110000Z-0000000a", env.Name)
	writeFiles(t, filepath.Dir(newer), map[string]string{env.Name: string(data)})
	if err := setReleaseLink(env.binary(), newer); err != nil {
		t.Fatal(err)
	}
	tree := serverTree(t, env)
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", Pin: []string{"a"}}); err == nil || !strings.Contains(err.Error(), "restart it before it leaves") {
		t.Errorf("a stale site leaving: %v", err)
	}
	if !maps.Equal(serverTree(t, env), tree) {
		t.Fatal("a refused layout changed the server")
	}
}

// TestLayoutBuildsASharedFileFromNone: after every site got its own track,
// --shared-from creates the shared file again; without it there is none to
// keep.
func TestLayoutBuildsASharedFileFromNone(t *testing.T) {
	ctx := context.Background()
	env, _ := legacyServerWithoutP(t)
	if err := env.Migrate(ctx, MigrateOpts{Target: "separate"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(env.binary()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("bin/app after migrate --layout separate: %v", err)
	}
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", Restart: true}); err == nil || !strings.Contains(err.Error(), "no shared release yet") {
		t.Errorf("without --shared-from: %v", err)
	}
	before := maps.Clone(env.host.pids)
	env.now = env.now.Add(time.Minute)
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", SharedFrom: "w", Restart: true}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if got := groupIDs(t, env); !slices.Equal(got, []string{"a", "b", "c", "w"}) {
		t.Errorf("shared group %v", got)
	}
	if got := restartedSites(env, before); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("restarted %v", got)
	}
}

// TestMigrateRecordsWhatASharingSiteRequires: --require-module for a site
// that shares goes into the shared policy, and one the shared build lacks
// stops the migration before any change.
func TestMigrateRecordsWhatASharingSiteRequires(t *testing.T) {
	ctx := context.Background()
	env, _ := legacyServerWithoutP(t)
	tree := serverTree(t, env)
	if err := env.Migrate(ctx, MigrateOpts{Required: map[string][]string{"a": {"weather"}}}); err == nil || !strings.Contains(err.Error(), "missing required custom module weather") {
		t.Errorf("a requirement the shared build lacks: %v", err)
	}
	if !maps.Equal(serverTree(t, env), tree) {
		t.Fatal("a refused migration changed the server")
	}
	if err := env.Migrate(ctx, MigrateOpts{Required: map[string][]string{"a": {"bookmarks"}}}); err != nil {
		t.Fatal(err)
	}
	if policy, err := env.readSharedPolicy(); err != nil || !maps.EqualFunc(policy, map[string][]string{"a": {"bookmarks"}}, slices.Equal) {
		t.Errorf("shared policy: %v, %v", policy, err)
	}
}
