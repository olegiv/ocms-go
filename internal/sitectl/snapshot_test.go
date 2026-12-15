// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func createSiteDB(t *testing.T, site Site) string {
	t.Helper()
	path := filepath.Join(site.Dir, "data", "app.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE pages (id INTEGER); INSERT INTO pages VALUES (1);"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func snapshotsOf(t *testing.T, env *testEnv, site Site) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(env.snapshotDir(site), "*.db.gz"))
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

// TestEveryDeployTargetGetsASnapshot: a shared deploy, like a scoped one,
// keeps each target's database from before the switch, and each site keeps
// as many snapshots as releases (the Leon rehearsal's F4 and F9). A site
// that has no database yet deploys without one; a snapshot that fails stops
// the deploy before anything switches or restarts.
func TestEveryDeployTargetGetsASnapshot(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	a, _ := env.addSite(t, "a")
	b, _ := env.addSite(t, "b")
	fresh, _ := env.addSite(t, "fresh")
	createSiteDB(t, a)
	dbB := createSiteDB(t, b)

	var firstRelease string
	for i := 1; i <= keepReleases; i++ {
		env.now = env.now.Add(time.Minute)
		if err := env.install(t, fmt.Sprintf("v%d", i), a, b, fresh); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			firstRelease = env.Current()
		}
	}
	for _, site := range []Site{a, b} {
		if got := snapshotsOf(t, env, site); len(got) != keepReleases {
			t.Errorf("%s: snapshots %v, want one per release", site.ID, got)
		}
	}
	if got := snapshotsOf(t, env, fresh); len(got) != 0 || !strings.Contains(env.out.String(), "fresh has no database yet") {
		t.Errorf("site without a database: snapshots %v\n%s", got, env.out)
	}
	if info, err := os.Stat(env.snapshotDir(a)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("snapshot directory: %v, %v", info, err)
	}

	// Rolling back names its snapshot after the older release; it is still
	// the newest one and stays, and the oldest one goes. The oldest is
	// renamed to sort after any other name of its release.
	var oldest string
	for _, path := range snapshotsOf(t, env, a) {
		if strings.HasPrefix(filepath.Base(path), firstRelease+"-") {
			oldest = filepath.Join(filepath.Dir(path), firstRelease+"-9999999999.db.gz")
			if err := os.Rename(path, oldest); err != nil {
				t.Fatal(err)
			}
		}
	}
	before := snapshotsOf(t, env, a)
	if err := env.Rollback(ctx, firstRelease, []Site{a, b, fresh}); err != nil {
		t.Fatal(err)
	}
	after := snapshotsOf(t, env, a)
	var rollback string
	for _, path := range after {
		if !slices.Contains(before, path) {
			rollback = path
		}
	}
	if len(after) != keepReleases || !strings.HasPrefix(filepath.Base(rollback), firstRelease+"-") || slices.Contains(after, oldest) {
		t.Errorf("after the rollback: %v (new %q), want %d with the rollback's and without %s", after, rollback, keepReleases, oldest)
	}

	if err := os.WriteFile(dbB, []byte("not a database"), 0o644); err != nil {
		t.Fatal(err)
	}
	current, calls := env.Current(), len(env.host.systemctlCalls())
	env.now = env.now.Add(time.Minute)
	if err := env.install(t, "broken", a, b, fresh); err == nil || !strings.Contains(err.Error(), "b: database snapshot") {
		t.Fatalf("deploy over an unreadable database: %v", err)
	}
	if added := env.host.systemctlCallsSince(t, calls); env.Current() != current || len(added) != 0 {
		t.Errorf("a failed snapshot switched or restarted: current %s, systemctl %v", env.Current(), added)
	}
}
