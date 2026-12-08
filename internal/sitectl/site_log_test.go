// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// startLegacy runs site from a hand-named release, as a server set up before
// managed pins does, with the unit's output in the site's own tree.
func startLegacy(t *testing.T, env *testEnv, site Site) {
	t.Helper()
	unit := env.unit(site.ID)
	legacy := filepath.Join(env.releasesDir(), "legacy-"+site.ID, "app")
	writeFiles(t, filepath.Dir(legacy), map[string]string{"app": "\x7fELF" + site.ID})
	if err := os.Chmod(legacy, 0o755); err != nil { // an executable, as on a server
		t.Fatal(err)
	}
	inTree := filepath.Join(site.Dir, "logs", "app.log")
	writeFiles(t, filepath.Join(env.SystemdDir, unit+".service.d"), map[string]string{
		"instance.conf": "[Service]\nStandardOutput=append:" + inTree + "\nStandardError=append:" + inTree + "\n",
	})
	env.host.launch[unit] = legacy
	if err := env.Start(context.Background(), []Site{site}); err != nil {
		t.Fatal(err)
	}
	// systemd takes the managed launch on its next reload.
	link := env.siteTrack(site).link
	base := env.Exec
	env.Exec = func(ctx context.Context, c Cmd) error {
		if c.Name == "systemctl" && slices.Equal(c.Args, []string{"daemon-reload"}) {
			_, err := os.Stat(filepath.Join(env.SystemdDir, unit+".service.d", "zzzzzzzzzz-managed-release.conf"))
			if err == nil {
				env.host.launch[unit] = link
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return base(ctx, c)
	}
}

// TestPinMovesLegacyOutputOutOfTheSiteTree: a site set up before ocmsctl
// sends its output into its own tree, where systemd opens the file as root.
// Pinning moves it to root's log directory without a restart, and every
// release operation refuses a site whose log has left it or could be swapped
// or read by other users.
func TestPinMovesLegacyOutputOutOfTheSiteTree(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	site, _ := env.addSite(t, "legacy")
	startLegacy(t, env, site)
	pid := env.host.pids["app@legacy"]

	if err := env.PinSite(ctx, site, nil); err != nil {
		t.Fatal(err)
	}
	if env.host.pids["app@legacy"] != pid {
		t.Fatal("pinning restarted the site")
	}
	log := env.siteLog(site)
	for _, key := range []string{"StandardOutput", "StandardError"} {
		if kind, path, err := env.unitDestination(ctx, site, key); err != nil || kind != "append" || path != log {
			t.Errorf("%s = %s:%s, %v; want append:%s", key, kind, path, err, log)
		}
	}
	if info, err := os.Lstat(log); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o640 {
		t.Fatalf("site log: %v, %v", info, err)
	}
	if logrotate := readFile(t, env.LogrotateFile); !strings.Contains(logrotate, filepath.Join(env.LogDir, "*", "*.log")+" {\n    su root "+env.groupOf(env.LogDir)+"\n    daily\n") {
		t.Errorf("logrotate does not rotate the units' output as root:\n%s", logrotate)
	}
	if err := env.CheckReleaseTargets(ctx, []Site{site}, ""); err != nil {
		t.Fatalf("pinned site refused: %v", err)
	}

	refused := func(why, want string) {
		t.Helper()
		if err := env.CheckReleaseTargets(ctx, []Site{site}, ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: preflight = %v, want it to mention %q", why, err, want)
		}
	}
	// The site user owns the log: its mode is theirs to choose, and no
	// reason to refuse a deploy or a rollback.
	if err := os.Chmod(log, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := env.CheckReleaseTargets(ctx, []Site{site}, ""); err != nil {
		t.Fatalf("the site user's chmod blocked the preflight: %v", err)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	refused("a missing log, which systemd would create readable by everyone", "site log legacy")
	if err := env.PinSite(ctx, site, nil); err != nil {
		t.Fatalf("pinning again: %v", err)
	}
	if err := env.CheckReleaseTargets(ctx, []Site{site}, ""); err != nil {
		t.Fatalf("pinning again did not restore the log: %v", err)
	}
	if err := os.Chmod(filepath.Dir(log), 0o775); err != nil {
		t.Fatal(err)
	}
	refused("a log directory others can write to", "no one else can write")
	if err := os.Chmod(filepath.Dir(log), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), log); err != nil {
		t.Fatal(err)
	}
	refused("a log replaced by a link", "regular file")
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := env.PinSite(ctx, site, nil); err != nil {
		t.Fatalf("pinning again: %v", err)
	}
	writeFiles(t, filepath.Join(env.SystemdDir, "app@legacy.service.d"), map[string]string{
		"zzzzzzzzzzz-late.conf": "[Service]\nStandardOutput=append:" + filepath.Join(site.Dir, "logs", "app.log") + "\n",
	})
	refused("a later override back into the site's tree", "outside "+env.LogDir)
	if err := env.PinSite(ctx, site, nil); err == nil || !strings.Contains(err.Error(), "may override it") {
		t.Errorf("pin under a later override: %v", err)
	}
}

// TestSiteLogRepairsASharedSiteInPlace: a site that v0.33.0's `site add` set
// up writes its output into its own tree and runs the shared release. The
// preflight refuses it, and `site log` repairs it without a restart and
// without moving it off the shared track, which `site pin` would do.
func TestSiteLogRepairsASharedSiteInPlace(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	site, _ := env.addSite(t, "shared")
	inTree := filepath.Join(site.Dir, "logs", "app.log")
	writeFiles(t, filepath.Join(env.SystemdDir, "app@shared.service.d"), map[string]string{
		"instance.conf": "[Service]\nStandardOutput=append:" + inTree + "\nStandardError=append:" + inTree + "\n",
	})
	if err := env.Start(ctx, []Site{site}); err != nil {
		t.Fatal(err)
	}
	pid := env.host.pids["app@shared"]
	if err := env.CheckReleaseTargets(ctx, []Site{site}, "shared"); err == nil || !strings.Contains(err.Error(), "site log shared") {
		t.Fatalf("preflight of an in-tree log = %v, want it to name site log", err)
	}

	if err := env.MoveSiteLogs(ctx, []Site{site}); err != nil {
		t.Fatal(err)
	}
	if err := env.CheckReleaseTargets(ctx, []Site{site}, "shared"); err != nil {
		t.Fatalf("repaired shared site refused: %v", err)
	}
	if track, err := env.track(site); err != nil || track.site != nil {
		t.Errorf("site log moved the site off the shared track: %+v, %v", track, err)
	}
	if env.host.pids["app@shared"] != pid {
		t.Error("site log restarted the site")
	}
}

// TestSiteLogRefusesWhatAnotherUserCouldSwap: systemd's root open follows
// links, so every step to the site log must be root's own. A link or a
// directory others can write to is refused before anything is written, and
// the file it points at is left as it was.
func TestSiteLogRefusesWhatAnotherUserCouldSwap(t *testing.T) {
	ctx := context.Background()
	for name, plant := range map[string]func(t *testing.T, env *testEnv, site Site, outside string){
		"linked log directory": func(t *testing.T, env *testEnv, _ Site, outside string) {
			if err := os.Symlink(outside, env.LogDir); err != nil {
				t.Fatal(err)
			}
		},
		"linked site directory": func(t *testing.T, env *testEnv, site Site, outside string) {
			if err := os.MkdirAll(env.LogDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(env.LogDir, site.ID)); err != nil {
				t.Fatal(err)
			}
		},
		"linked log file": func(t *testing.T, env *testEnv, site Site, outside string) {
			if err := os.MkdirAll(filepath.Join(env.LogDir, site.ID), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(outside, "app.log"), env.siteLog(site)); err != nil {
				t.Fatal(err)
			}
		},
		"log directory others can write to": func(t *testing.T, env *testEnv, _ Site, _ string) {
			if err := os.MkdirAll(env.LogDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(env.LogDir, 0o777); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := newTestEnv(t)
			site, _ := env.addSite(t, "victim")
			outside := t.TempDir()
			target := filepath.Join(outside, "app.log")
			writeFiles(t, outside, map[string]string{"app.log": "precious\n"})
			if err := os.Chmod(target, 0o600); err != nil {
				t.Fatal(err)
			}
			plant(t, env, site, outside)

			uid, gid, err := env.siteLogOwner(site)
			if err != nil {
				t.Fatal(err)
			}
			if err := env.ensureSiteLog(ctx, site, uid, gid); err == nil {
				t.Fatal("ensureSiteLog accepted it")
			}
			entries, err := os.ReadDir(outside)
			if err != nil || len(entries) != 1 {
				t.Errorf("something was created beside the target: %v, %v", entries, err)
			}
			info, err := os.Stat(target)
			if err != nil || info.Mode().Perm() != 0o600 || readFile(t, target) != "precious\n" {
				t.Errorf("the target changed: %v, %v", info, err)
			}
			if _, err := os.Lstat(filepath.Join(env.SystemdDir, env.unit(site.ID)+".service.d", managedLogDropIn)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the managed drop-in was written anyway: %v", err)
			}
		})
	}
}

// TestEveryLogrotateStanzaNamesWhoRotates: logrotate skips a log whose
// directory a group other than root can write unless the stanza says who
// rotates it (su), and Ubuntu's /var/log, where the backup log lives, is
// root:syslog 775. So every stanza ocmsctl generates names its user and
// group, whatever directory its logs are in: the site's user and its
// directory's group for a site's logs, root and the directory's group for
// the units' output and the backup log.
func TestEveryLogrotateStanzaNamesWhoRotates(t *testing.T) {
	env := newTestEnv(t)
	env.addSite(t, "one_example")
	env.addSite(t, "two_example")
	if err := env.writeLogrotate(); err != nil {
		t.Fatal(err)
	}
	sites, err := env.Sites()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		filepath.Join(env.LogDir, "*", "*.log"): "root " + env.groupOf(env.LogDir),
		"/var/log/" + env.Name + "-backup.log":  "root " + env.groupOf("/var/log"),
	}
	for _, site := range sites {
		want[filepath.Join(site.Dir, env.LogsPath, "*.log")] = site.User + " " + env.groupOf(site.Dir)
	}
	seen := map[string]int{}
	var path string
	var su []string
	for line := range strings.Lines(readFile(t, env.LogrotateFile)) {
		line = strings.TrimRight(line, "\n")
		switch {
		case strings.HasSuffix(line, " {"):
			path, su = strings.TrimSuffix(line, " {"), nil
		case line == "}":
			seen[path]++
			if len(su) != 1 || su[0] != want[path] {
				t.Errorf("%s: su lines %q, want one: %q", path, su, want[path])
			}
		case strings.HasPrefix(strings.TrimSpace(line), "su"):
			if f := strings.Fields(line); len(f) == 3 && f[0] == "su" {
				su = append(su, f[1]+" "+f[2])
			} else {
				t.Errorf("%s: malformed %q", path, line)
			}
		}
	}
	// Exactly one stanza per site's own logs, the units' output and the
	// backup log, and no other.
	for p := range want {
		if seen[p] != 1 {
			t.Errorf("%s: %d stanzas, want one", p, seen[p])
		}
	}
	for p := range seen {
		if _, ok := want[p]; !ok {
			t.Errorf("unexpected stanza %s", p)
		}
	}
}
