// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestLayoutRetryRequiresReadiness: a restart onto the new shared release
// that fails its readiness check leaves the site running those bytes, so
// the next run would not restart it. That run restarts it again, as a
// repair, only with --restart; without, it refuses and changes nothing.
// It never reports the layout done, or moves a site, while one is not
// ready.
func TestLayoutRetryRequiresReadiness(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	o := LayoutOpts{Target: "shared", SharedFrom: "w", Restart: true}
	env.healthFor(t, "a").setReady(false)
	env.now = env.now.Add(time.Minute)
	if err := env.Layout(ctx, o); err == nil {
		t.Fatal("a layout whose restart failed its readiness check succeeded")
	}
	before, tree := maps.Clone(env.host.pids), serverTree(t, env)
	env.out.Reset()
	err := env.Layout(ctx, LayoutOpts{Target: "shared", SharedFrom: "w"})
	if err == nil || !strings.Contains(err.Error(), ", a; run it again with --restart") || !strings.Contains(env.out.String(), "fails /health/ready") {
		t.Fatalf("retry without --restart while a is not ready: %v\n%s", err, env.out)
	}
	if !maps.Equal(env.host.pids, before) || !maps.Equal(serverTree(t, env), tree) {
		t.Fatal("a refused retry changed the server")
	}
	env.now = env.now.Add(time.Minute)
	if err := env.Layout(ctx, o); err == nil {
		t.Fatal("the repair of a site still not ready succeeded")
	}
	if got := restartedSites(env, before); !slices.Equal(got, []string{"a"}) {
		t.Errorf("the repair restarted %v, want a alone", got)
	}
	if got := groupIDs(t, env); slices.Contains(got, "w") {
		t.Errorf("w joined the shared file while a is not ready: %v", got)
	}
	env.healthFor(t, "a").setReady(true)
	env.now = env.now.Add(time.Minute)
	if err := env.Layout(ctx, o); err != nil {
		t.Fatalf("retry once a is ready: %v\n%s", err, env.out)
	}
	if got := groupIDs(t, env); !slices.Equal(got, []string{"a", "b", "c", "p", "w"}) {
		t.Errorf("shared group %v", got)
	}
	requirePoliciesHold(t, env, sites)
}

func TestCheckSiteReadyPreservesProbeError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	app := &App{Name: "ocms", ReadyPath: "/health/ready"}
	err := app.checkSiteReady(ctx, Site{ID: "demo", Port: 8080})
	if err == nil || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "demo does not answer /health/ready") ||
		!strings.Contains(err.Error(), "see ocmsctl logs demo") {
		t.Fatalf("expected probe cause and site log hint, got %v", err)
	}
}

// TestShareRequiresReadiness: a deploy onto a site's own track that fails
// its readiness check leaves the site running the new bytes; site share
// must not put it on the shared file until it is ready.
func TestShareRequiresReadiness(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	env.healthFor(t, "p").setReady(false)
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core", sites["p"]); err == nil {
		t.Fatal("a deploy that failed its readiness check succeeded")
	}
	tree := serverTree(t, env)
	err := env.ShareSite(ctx, sites["p"])
	if err == nil || !strings.Contains(err.Error(), "p does not answer /health/ready") {
		t.Fatalf("share while p is not ready: %v\n%s", err, env.out)
	}
	if !maps.Equal(serverTree(t, env), tree) {
		t.Fatal("a refused share changed the server")
	}
	env.healthFor(t, "p").setReady(true)
	if err := env.ShareSite(ctx, sites["p"]); err != nil {
		t.Fatalf("share once p is ready: %v\n%s", err, env.out)
	}
	if got := groupIDs(t, env); !slices.Equal(got, []string{"a", "b", "c", "p"}) {
		t.Errorf("shared group %v", got)
	}
}

// TestRepinnedSiteRollsBackNoFurtherThanItsHistory: a site that goes from
// its own track to the shared file and back starts a new history on its
// track. Its old previous release is older than everything it ran since:
// rollback without --to must not go back to it.
func TestRepinnedSiteRollsBackNoFurtherThanItsHistory(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	w := sites["w"]
	adopted := linkedRelease(env.siteTrack(w).link)
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core+weather 2", w); err != nil {
		t.Fatal(err)
	}
	if got := linkedRelease(env.siteTrack(w).previous); got != adopted {
		t.Fatalf("w's previous is %q, want the adopted %s", got, adopted)
	}
	env.now = env.now.Add(time.Minute)
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", SharedFrom: "w", Restart: true}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	all := []Site{sites["a"], sites["b"], sites["c"], sites["p"], w}
	for _, build := range []string{"core+weather 3", "core+weather 4"} {
		env.now = env.now.Add(time.Minute)
		if err := env.install(t, build, all...); err != nil {
			t.Fatalf("%v\n%s", err, env.out)
		}
	}
	env.now = env.now.Add(time.Minute)
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", Pin: []string{"w"}}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	current := linkedRelease(env.siteTrack(w).link)
	err := env.Rollback(ctx, "", []Site{w})
	if err == nil || !strings.Contains(err.Error(), "w has no previous release") {
		t.Fatalf("rollback of the re-pinned w: %v\n%s", err, env.out)
	}
	if got := linkedRelease(env.siteTrack(w).link); got != current {
		t.Errorf("rollback switched w to %s", got)
	}
}

// TestFailedLayoutLeavesARollbackThatWorks: a layout that raises what a
// site on the shared file requires and fails at a snapshot or a restart
// leaves a policy that both the shared file and the printed rollback
// target carry. The same command, run again, records the raise.
func TestFailedLayoutLeavesARollbackThatWorks(t *testing.T) {
	for _, failAt := range []string{"snapshot", "restart"} {
		t.Run(failAt, func(t *testing.T) {
			ctx := context.Background()
			env, sites := layoutServer(t)
			previous := env.Current()
			db := filepath.Join(sites["b"].Dir, "data", "app.db")
			switch failAt {
			case "snapshot":
				writeFiles(t, filepath.Dir(db), map[string]string{"app.db": "not a database"})
			case "restart":
				env.healthFor(t, "b").set(false)
			}
			o := LayoutOpts{Target: "shared", SharedFrom: "w", Required: map[string][]string{"a": {"weather"}}, Restart: true}
			env.now = env.now.Add(time.Minute)
			if err := env.Layout(ctx, o); err == nil {
				t.Fatal("the layout succeeded")
			}
			shared, err := env.loadedSharedTrack()
			if err != nil {
				t.Fatal(err)
			}
			for _, binary := range []string{env.binary(), env.sharedTrack().binary(previous, env.Name)} {
				if err := env.verifyRequired(shared, binary); err != nil {
					t.Errorf("after the failed layout, %s: %v", binary, err)
				}
			}
			if want := "rollback --shared-sites --to " + previous; failAt == "restart" && !strings.Contains(env.out.String(), want) {
				t.Errorf("the failed switch does not print %q:\n%s", want, env.out)
			}

			if err := os.Remove(db); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			env.healthFor(t, "b").set(true)
			env.now = env.now.Add(time.Minute)
			if err := env.Layout(ctx, o); err != nil {
				t.Fatalf("second run: %v\n%s", err, env.out)
			}
			if got, err := env.sharedRequirement("a"); err != nil || !slices.Equal(got, []string{"weather"}) {
				t.Errorf("shared requirement for a: %v, %v", got, err)
			}
			requirePoliciesHold(t, env, sites)
		})
	}
}

// TestLayoutPlanChecksWhatLeavingSitesRequire: a site leaving the shared
// file keeps running its release, which must carry what the site will
// require. The plan checks every leaving site before any of them moves.
func TestLayoutPlanChecksWhatLeavingSitesRequire(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	tree := serverTree(t, env)
	o := LayoutOpts{Target: "shared", Pin: []string{"a", "b", "w"}, Required: map[string][]string{"b": {"weather"}}}
	for _, plan := range []bool{true, false} {
		o.Plan = plan
		err := env.Layout(ctx, o)
		if err == nil || !strings.Contains(err.Error(), "b: ") || !strings.Contains(err.Error(), "missing required custom module weather") {
			t.Fatalf("plan=%v: b leaving onto a release without weather: %v", plan, err)
		}
	}
	if !maps.Equal(serverTree(t, env), tree) {
		t.Error("a refused layout moved a site")
	}
	// What --require-module names for a leaving site becomes its own
	// track's policy.
	o = LayoutOpts{Target: "shared", Pin: []string{"a", "b", "w", "p"}, Required: map[string][]string{"b": {"bookmarks"}}}
	if err := env.Layout(ctx, o); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if track, err := env.track(sites["b"]); err != nil || track.site == nil || !slices.Equal(track.required, []string{"bookmarks"}) {
		t.Errorf("b's own track: %+v, %v", track, err)
	}
}

// TestSitePinChangesAPinnedSitesPolicy: site pin again, without modules,
// keeps what a site on its own track requires; with --require-module it
// changes it, once its current release carries the modules. The layout
// error for a policy change names this command.
func TestSitePinChangesAPinnedSitesPolicy(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	w := sites["w"]
	required := func() []string {
		track, err := env.track(w)
		if err != nil || track.site == nil {
			t.Fatalf("w's track: %+v, %v", track, err)
		}
		return track.required
	}
	err := env.Layout(ctx, LayoutOpts{Target: "shared", Pin: []string{"w"}, Required: map[string][]string{"w": {"bookmarks", "weather"}}})
	if err == nil || !strings.Contains(err.Error(), "site pin w --require-module") {
		t.Fatalf("layout changing w's own policy: %v", err)
	}
	if err := env.PinSite(ctx, w, nil); err != nil || !slices.Equal(required(), []string{"weather"}) {
		t.Fatalf("site pin w again: %v, requires %v", err, required())
	}
	if err := env.PinSite(ctx, w, []string{"weather", "bookmarks"}); err != nil || !slices.Equal(required(), []string{"bookmarks", "weather"}) {
		t.Fatalf("site pin w --require-module bookmarks,weather: %v, requires %v", err, required())
	}
	if err := env.PinSite(ctx, w, []string{"radar"}); err == nil || !strings.Contains(err.Error(), "missing required custom module radar") {
		t.Fatalf("site pin w --require-module radar: %v", err)
	}
	if got := required(); !slices.Equal(got, []string{"bookmarks", "weather"}) {
		t.Errorf("a refused change left w requiring %v", got)
	}
}

// TestPlanWarnsOfRestartsOntoTheKeptRelease: without --shared-from the
// shared release stays, and sites that run other bytes restart onto it.
// After time on their own tracks, theirs may be newer and have migrated
// the database: the plan says so.
func TestPlanWarnsOfRestartsOntoTheKeptRelease(t *testing.T) {
	ctx := context.Background()
	env, _ := layoutServer(t)
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", Pin: []string{"w"}, Plan: true}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if !strings.Contains(env.out.String(), "Without --shared-from the shared release stays c5652e60: p restarts onto it") {
		t.Errorf("the plan does not warn that p restarts onto the kept release:\n%s", env.out)
	}
}

// TestSwitchOnlyAddsWhatSitesRequire: while the shared file becomes
// another release, --require-module for a site on it may add modules but
// not drop recorded ones: a failed switch would leave the new release
// guarded by a policy it does not carry.
func TestSwitchOnlyAddsWhatSitesRequire(t *testing.T) {
	ctx := context.Background()
	env, _ := layoutServer(t)
	if err := env.setSharedRequirement("a", []string{"bookmarks"}); err != nil {
		t.Fatal(err)
	}
	tree := serverTree(t, env)
	o := LayoutOpts{Target: "shared", SharedFrom: "w", Required: map[string][]string{"a": {"weather"}}, Restart: true}
	err := env.Layout(ctx, o)
	if err == nil || !strings.Contains(err.Error(), "--require-module a drops [bookmarks]") {
		t.Fatalf("a switch dropping a's bookmarks: %v", err)
	}
	if !maps.Equal(serverTree(t, env), tree) {
		t.Error("a refused layout changed the server")
	}
	o.Required["a"] = []string{"bookmarks", "weather"}
	if err := env.Layout(ctx, o); err != nil {
		t.Fatalf("a switch adding weather for a: %v\n%s", err, env.out)
	}
}

// TestSecondFailedSwitchPrintsARealRollback: when a site on the shared
// file does not stop, it keeps the old release while the link points at
// the new one. A retry that fails again must print a rollback to the
// release before, not to the failed release itself, and that rollback
// must work.
func TestSecondFailedSwitchPrintsARealRollback(t *testing.T) {
	ctx := context.Background()
	env, _ := layoutServer(t)
	before := env.Current()
	o := LayoutOpts{Target: "shared", SharedFrom: "w", Restart: true}
	env.host.fail["systemctl stop app@b"] = true
	env.now = env.now.Add(time.Minute)
	if err := env.Layout(ctx, o); err == nil {
		t.Fatal("a layout whose site did not stop succeeded")
	}
	failed := env.Current()
	env.out.Reset()
	env.now = env.now.Add(time.Minute)
	if err := env.Layout(ctx, o); err == nil {
		t.Fatal("the retry succeeded while b still does not stop")
	}
	want := "rollback --shared-sites --to " + before
	if !strings.Contains(env.out.String(), want) || strings.Contains(env.out.String(), "--to "+failed) {
		t.Fatalf("the retry prints no rollback to %s:\n%s", before, env.out)
	}
	delete(env.host.fail, "systemctl stop app@b")
	group, err := env.SharedGroup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Rollback(ctx, before, group); err != nil {
		t.Fatalf("the printed rollback: %v\n%s", err, env.out)
	}
	if env.Current() != before {
		t.Errorf("after the rollback the shared file is %s, not %s", env.Current(), before)
	}
}

// TestMigratePlanNamesUnreadySites: migrate --layout --plan predicts the
// repair restart of a site that fails its readiness check, before the
// adoption changes anything.
func TestMigratePlanNamesUnreadySites(t *testing.T) {
	ctx := context.Background()
	env, _ := layoutServer(t)
	env.healthFor(t, "a").setReady(false)
	env.now = env.now.Add(time.Minute)
	if err := env.Layout(ctx, LayoutOpts{Target: "shared", SharedFrom: "w", Restart: true}); err == nil {
		t.Fatal("a layout whose restart failed its readiness check succeeded")
	}
	env.out.Reset()
	if err := env.Migrate(ctx, MigrateOpts{Plan: true, Target: "shared", SharedFrom: "w"}); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if !strings.Contains(env.out.String(), "fails /health/ready: restarts onto the shared release") {
		t.Errorf("the plan does not name a's repair restart:\n%s", env.out)
	}
}

// TestRepairKeepsTheCurrentRelease: a repair restart onto the shared
// release keeps bin/<Name> on the release it names, though an older one
// holds the same bytes; a failed repair prints no rollback to the same
// bytes, and the plan does not warn of a newer build for it.
func TestRepairKeepsTheCurrentRelease(t *testing.T) {
	ctx := context.Background()
	env, sites := layoutServer(t)
	group := []Site{sites["a"], sites["b"], sites["c"]}
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core", group...); err != nil {
		t.Fatal(err)
	}
	current := env.Current()
	env.healthFor(t, "a").setReady(false)
	env.out.Reset()
	o := LayoutOpts{Target: "shared", Pin: []string{"w", "p"}, Restart: true}
	if err := env.Layout(ctx, o); err == nil {
		t.Fatal("the repair of a site still not ready succeeded")
	}
	if env.Current() != current {
		t.Errorf("the repair moved %s to %s, not %s", env.binary(), env.Current(), current)
	}
	if strings.Contains(env.out.String(), "rollback --shared-sites --to") || strings.Contains(env.out.String(), "Without --shared-from") {
		t.Errorf("the failed repair offers a rollback to the same bytes, or warns of a newer build:\n%s", env.out)
	}
	if err := env.Rollback(ctx, "", group); err == nil || !strings.Contains(err.Error(), "with other bytes") {
		t.Errorf("rollback to a release with the same bytes: %v", err)
	}
	env.healthFor(t, "a").setReady(true)
	if err := env.Layout(ctx, o); err != nil || env.Current() != current {
		t.Fatalf("layout once a is ready: %v, release %s\n%s", err, env.Current(), env.out)
	}
}
