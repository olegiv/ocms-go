// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"bytes"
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

// sharedWeatherServer migrates the legacy server and makes the weather
// build the shared release, so w can join a, b and c on it.
func sharedWeatherServer(t *testing.T) (*testEnv, map[string]Site) {
	t.Helper()
	env, sites, _ := legacyServer(t)
	if err := env.Migrate(context.Background(), MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core+weather", sites["a"], sites["b"], sites["c"]); err != nil {
		t.Fatal(err)
	}
	return env, sites
}

// TestSharedPolicyGuardsTheSharedFile: a site's module requirement goes
// with it onto the shared file, and from then on no install or rollback
// makes the shared file a build without that module, until the site has
// its own track again and takes the requirement back.
func TestSharedPolicyGuardsTheSharedFile(t *testing.T) {
	ctx := context.Background()
	env, sites := sharedWeatherServer(t)
	group := []Site{sites["a"], sites["b"], sites["c"], sites["w"]}
	if err := env.ShareSite(ctx, sites["w"]); err != nil {
		t.Fatal(err)
	}
	if policy, err := env.readSharedPolicy(); err != nil || !maps.EqualFunc(policy, map[string][]string{"w": {"weather"}}, slices.Equal) {
		t.Fatalf("shared policy after w joined: %v, %v", policy, err)
	}
	if _, err := os.Stat(env.siteTrack(sites["w"]).policy()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("w keeps its own policy: %v", err)
	}
	weather := readFile(t, env.binary())
	pids := maps.Clone(env.host.pids)

	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "core", group...); err == nil || !strings.Contains(err.Error(), "missing required custom module weather") {
		t.Fatalf("a build without weather became the shared file: %v", err)
	}
	data, sum := binaryFixture("core")
	if err := env.Stage(bytes.NewReader(data), sum); err != nil {
		t.Fatal(err)
	}
	if err := env.InstallStaged(ctx, sum, group, nil); err == nil || !strings.Contains(err.Error(), "missing required custom module weather") {
		t.Fatalf("a staged build without weather became the shared file: %v", err)
	}
	if err := env.Rollback(ctx, "", group); err == nil || !strings.Contains(err.Error(), "carries the required modules [weather]") {
		t.Fatalf("rollback to a build without weather: %v", err)
	}
	releases, err := env.Releases()
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Rollback(ctx, releases[0], group); err == nil || !strings.Contains(err.Error(), "missing required custom module weather") {
		t.Fatalf("rollback --to a build without weather: %v", err)
	}
	if readFile(t, env.binary()) != weather || !maps.Equal(env.host.pids, pids) {
		t.Fatal("a refused operation changed the shared file or restarted a site")
	}

	if err := env.PinSite(ctx, sites["w"], nil); err != nil {
		t.Fatal(err)
	}
	if track, err := env.track(sites["w"]); err != nil || track.site == nil || !slices.Equal(track.required, []string{"weather"}) {
		t.Fatalf("w did not take its requirement back: %+v, %v", track, err)
	}
	if _, err := os.Stat(env.sharedTrack().policy()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the shared policy still holds w back: %v", err)
	}
	if err := env.install(t, "core", sites["a"], sites["b"], sites["c"]); err != nil {
		t.Fatalf("the shared sites alone may run a build without weather: %v", err)
	}
}

// TestShareFinishesAPolicyLeftBehind: a share that stopped after systemd
// followed bin/<Name> but before the site's policy went is finished by the
// next site share, which moves the policy to the shared release.
func TestShareFinishesAPolicyLeftBehind(t *testing.T) {
	ctx := context.Background()
	env, sites := sharedWeatherServer(t)
	dropIn := filepath.Join(env.SystemdDir, "app@w.service.d", managedReleaseDropIn)
	if err := os.Remove(dropIn); err != nil {
		t.Fatal(err)
	}
	if err := env.systemctl(ctx, "daemon-reload"); err != nil {
		t.Fatal(err)
	}
	if err := env.CheckReleaseTargets(ctx, []Site{sites["w"]}, ""); err == nil {
		t.Fatal("the half-shared site passed the release checks")
	}
	if err := env.ShareSite(ctx, sites["w"]); err != nil {
		t.Fatal(err)
	}
	if got, err := env.sharedRequirement("w"); err != nil || !slices.Equal(got, []string{"weather"}) {
		t.Errorf("shared requirement for w: %v, %v", got, err)
	}
	if err := env.CheckReleaseTargets(ctx, []Site{sites["w"]}, ""); err != nil {
		t.Errorf("w after the finished share: %v", err)
	}
}

// TestRemovedSiteNoLongerHoldsTheSharedReleaseBack: removing a site drops
// its entry from the shared policy.
func TestRemovedSiteNoLongerHoldsTheSharedReleaseBack(t *testing.T) {
	ctx := context.Background()
	env, sites := sharedWeatherServer(t)
	if err := env.ShareSite(ctx, sites["w"]); err != nil {
		t.Fatal(err)
	}
	if err := env.RemoveSite(ctx, sites["w"]); err != nil {
		t.Fatal(err)
	}
	if policy, err := env.readSharedPolicy(); err != nil || len(policy) != 0 {
		t.Errorf("shared policy after removing w: %v, %v", policy, err)
	}
}

// TestSharedFileSwitchesForTheWholeGroup: an install or rollback on the
// shared track names every site that runs the shared file, so none starts
// a release it was not snapshotted and health-checked for; the preflight
// refuses the same, and themes of one checkout never go to several sites.
func TestSharedFileSwitchesForTheWholeGroup(t *testing.T) {
	ctx := context.Background()
	env, sites, _ := legacyServer(t)
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	a, b, c := sites["a"], sites["b"], sites["c"]
	group, err := env.SharedGroup(ctx)
	if err != nil || !slices.EqualFunc(group, []Site{a, b, c}, func(x, y Site) bool { return x.ID == y.ID }) {
		t.Fatalf("shared group: %v, %v", group, err)
	}
	current, pids := env.Current(), maps.Clone(env.host.pids)
	env.now = env.now.Add(time.Minute)
	for name, err := range map[string]error{
		"install a b":  env.install(t, "v2", a, b),
		"install none": env.install(t, "v2"),
		"rollback a":   env.Rollback(ctx, "", []Site{a}),
		"preflight a":  env.CheckDeployTargets(ctx, []Site{a}, "auto"),
	} {
		if err == nil || !strings.Contains(err.Error(), "also runs") {
			t.Errorf("%s: %v", name, err)
		}
	}
	data, sum := binaryFixture("v2")
	if err := env.Stage(bytes.NewReader(data), sum); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"staged install a b": env.InstallStaged(ctx, sum, []Site{a, b}, nil),
		"activate a":         env.Activate(ctx, current, []Site{a}),
	} {
		if err == nil || !strings.Contains(err.Error(), "also runs") {
			t.Errorf("%s: %v", name, err)
		}
	}
	themes := strings.NewReader("not read")
	if err := env.InstallStaged(ctx, sum, []Site{a, b, c}, themes); err == nil || !strings.Contains(err.Error(), "themes would replace those of all 3 sites") {
		t.Errorf("one checkout's themes for the group: %v", err)
	}
	if err := env.CheckDeployTargets(ctx, []Site{a, b, c}, "binary-themes"); err == nil || !strings.Contains(err.Error(), "themes would replace") {
		t.Errorf("binary-themes preflight for the group: %v", err)
	}
	if env.Current() != current || !maps.Equal(env.host.pids, pids) || themes.Len() != len("not read") {
		t.Fatal("a refused switch changed the shared file, the themes or a process")
	}
	if err := env.CheckDeployTargets(ctx, []Site{a, b, c}, "shared"); err != nil {
		t.Error(err)
	}
	if err := env.install(t, "v2", a, b, c); err != nil {
		t.Fatal(err)
	}
	if err := env.Rollback(ctx, "", []Site{a, b, c}); err != nil {
		t.Fatal(err)
	}
	// A site with its own track stays its own business.
	if err := env.CheckDeployTargets(ctx, []Site{sites["w"]}, "auto"); err != nil {
		t.Error(err)
	}
}

// TestServerChangesTakeTheDeployLock: every operation that changes the
// registry, a launch or a module policy waits its turn behind the deploy
// lock, as deploys do: site remove rewrites the shared policy, and a
// layout or deploy beside it would lose another site's requirement.
func TestServerChangesTakeTheDeployLock(t *testing.T) {
	ctx := context.Background()
	env, sites := sharedWeatherServer(t)
	w := sites["w"]
	tree := serverTree(t, env)
	for name, change := range map[string]func() error{
		"site add":    func() error { return env.AddSite(ctx, SiteSpec{Domain: "new.example.com", User: currentUser(t)}) },
		"site remove": func() error { return env.RemoveSite(ctx, w) },
		"site pin":    func() error { return env.PinSite(ctx, w, nil) },
		"site share":  func() error { return env.ShareSite(ctx, w) },
		"site log":    func() error { return env.MoveSiteLogs(ctx, []Site{w}) },
		"layout":      func() error { return env.Layout(ctx, LayoutOpts{Target: "separate"}) },
		"migrate":     func() error { return env.Migrate(ctx, MigrateOpts{}) },
	} {
		err := env.WithDeployLock(change)
		if !errors.Is(err, ErrDeployBusy) {
			t.Errorf("%s while the deploy lock is held: %v", name, err)
		}
	}
	if !maps.Equal(serverTree(t, env), tree) {
		t.Error("an operation changed the server while the deploy lock was held")
	}
}

// TestNullSharedPolicyIsEmpty: a policy file holding JSON null is no
// policy, not a crash at the next write.
func TestNullSharedPolicyIsEmpty(t *testing.T) {
	env, _ := sharedWeatherServer(t)
	path := env.sharedTrack().policy()
	writeFiles(t, filepath.Dir(path), map[string]string{filepath.Base(path): "null"})
	if err := env.setSharedRequirement("w", []string{"weather"}); err != nil {
		t.Fatal(err)
	}
	if got, err := env.sharedRequirement("w"); err != nil || !slices.Equal(got, []string{"weather"}) {
		t.Errorf("shared requirement for w: %v, %v", got, err)
	}
}

// TestDefaultRollbackPassesOverOnlyAMissingModule: rollback without --to
// passes over an older release that lacks a required module; one it
// cannot check stops it, instead of going further back unasked.
func TestDefaultRollbackPassesOverOnlyAMissingModule(t *testing.T) {
	ctx := context.Background()
	env, sites := sharedWeatherServer(t)
	group := []Site{sites["a"], sites["b"], sites["c"], sites["w"]}
	if err := env.ShareSite(ctx, sites["w"]); err != nil {
		t.Fatal(err)
	}
	for _, build := range []string{"core+weather 2", "core+weather 3"} {
		env.now = env.now.Add(time.Minute)
		if err := env.install(t, build, group...); err != nil {
			t.Fatal(err)
		}
	}
	releases, err := env.Releases()
	if err != nil {
		t.Fatal(err)
	}
	// The release before the current one can no longer be read.
	damaged := env.sharedTrack().binary(releases[len(releases)-2], env.Name)
	if err := os.Remove(damaged); err != nil {
		t.Fatal(err)
	}
	current := env.Current()
	err = env.Rollback(ctx, "", group)
	if err == nil || !strings.Contains(err.Error(), releases[len(releases)-2]) {
		t.Fatalf("rollback past a release it cannot check: %v\n%s", err, env.out)
	}
	if env.Current() != current {
		t.Errorf("rollback went back to %s", env.Current())
	}
}
