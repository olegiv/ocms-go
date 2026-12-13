// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestScopedReleaseFromLegacyPin(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	site, health := env.addSite(t, "weather")
	other, _ := env.addSite(t, "other")
	if err := os.MkdirAll(filepath.Join(site.Dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(site.Dir, "data", "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE forecasts (id INTEGER); INSERT INTO forecasts VALUES (1);"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(env.releasesDir(), "v0.33.0-legacy-weather", "app")
	writeFiles(t, filepath.Dir(legacy), map[string]string{"app": "\x7fELFweather-v1"})
	writeFiles(t, env.binDir(), map[string]string{"app": "\x7fELFshared"})
	for _, binary := range []string{legacy, env.binary()} {
		if err := os.Chmod(binary, 0o755); err != nil { // executables, as on a server
			t.Fatal(err)
		}
	}
	env.host.launch["app@weather"] = legacy
	if err := env.Start(ctx, []Site{site, other}); err != nil {
		t.Fatal(err)
	}
	pid := env.host.pids["app@weather"]
	otherPID := env.host.pids["app@other"]
	track := env.siteTrack(site)
	baseExec := env.Exec
	env.Exec = func(ctx context.Context, c Cmd) error {
		if c.Name == "systemctl" && slices.Equal(c.Args, []string{"daemon-reload"}) {
			pin := filepath.Join(env.SystemdDir, "app@weather.service.d", "zzzzzzzzzz-managed-release.conf")
			if _, err := os.Stat(pin); err == nil {
				env.host.launch["app@weather"] = track.link
			} else if errors.Is(err, os.ErrNotExist) {
				env.host.launch["app@weather"] = legacy
			} else {
				return err
			}
		}
		return baseExec(ctx, c)
	}
	env.VerifyModules = func(path string, required []string) error {
		if !slices.Equal(required, []string{"weather"}) {
			return fmt.Errorf("wrong policy: %v", required)
		}
		data, err := os.ReadFile(path)
		if err == nil && !bytes.Contains(data, []byte("weather")) {
			err = errors.New("binary is missing Weather")
		}
		return err
	}

	if err := env.CheckReleaseTargets(ctx, []Site{site, other}, "shared"); err == nil || !strings.Contains(err.Error(), "unmanaged executable") {
		t.Fatalf("mixed preflight before adoption: %v", err)
	}
	if err := env.PinSite(ctx, site, []string{"weather"}); err != nil {
		t.Fatal(err)
	}
	if env.host.pids["app@weather"] != pid || env.host.pids["app@other"] != otherPID {
		t.Fatal("adoption restarted a site")
	}
	first := linkedRelease(track.link)
	if err := env.CheckReleaseTargets(ctx, []Site{site, other}, "shared"); err == nil || !strings.Contains(err.Error(), "scoped release") {
		t.Fatalf("shared deployment accepted a managed pin: %v", err)
	}
	env.now = env.now.Add(time.Minute)
	generic, genericSHA := binaryFixture("generic")
	if err := env.Install(ctx, bytes.NewReader(generic), genericSHA, []Site{site}); err == nil || !strings.Contains(err.Error(), "missing Weather") {
		t.Fatalf("generic upload: %v", err)
	}
	if err := env.Stage(bytes.NewReader(generic), genericSHA); err != nil {
		t.Fatal(err)
	}
	if err := env.InstallStaged(ctx, genericSHA, []Site{site}, nil); err == nil || !strings.Contains(err.Error(), "missing Weather") {
		t.Fatalf("generic staged upload: %v", err)
	}
	if env.host.pids["app@weather"] != pid || linkedRelease(track.link) != first {
		t.Fatal("rejected upload affected the site")
	}

	if err := env.install(t, "weather-v2", site); err != nil {
		t.Fatal(err)
	}
	second := linkedRelease(track.link)
	if second == first || linkedRelease(track.previous) != first {
		t.Fatal("successful install did not preserve the earlier pin")
	}
	if env.host.pids["app@other"] != otherPID || readFile(t, env.binary()) != "\x7fELFshared" {
		t.Fatal("scoped deployment affected the shared app")
	}
	env.now = env.now.Add(time.Minute)
	health.set(false)
	if err := env.install(t, "weather-v3", site); err == nil {
		t.Fatal("an unhealthy deployment passed")
	}
	if linkedRelease(track.link) == second || !strings.Contains(env.out.String(), "rollback weather --to "+second) {
		t.Fatalf("failed deploy did not retain the candidate and give the correct rollback command:\n%s", env.out)
	}
	backups, err := filepath.Glob(filepath.Join(filepath.Dir(track.dir), "backups", "*.db.gz"))
	if err != nil || len(backups) != 2 {
		t.Fatalf("snapshots = %v, %v", backups, err)
	}
	health.set(true)
	if err := env.Rollback(ctx, "", []Site{site}); err != nil || linkedRelease(track.link) != second {
		t.Fatalf("scoped rollback: %v", err)
	}
}

func TestPinRejectsReplacedExecutable(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	site, _ := env.addSite(t, "weather")
	old := filepath.Join(env.releasesDir(), "original", "app")
	path := filepath.Join(env.releasesDir(), "replaced", "app")
	writeFiles(t, filepath.Dir(old), map[string]string{"app": "old"})
	writeFiles(t, filepath.Dir(path), map[string]string{"app": "new"})
	env.host.launch["app@weather"] = old
	if err := env.Start(ctx, []Site{site}); err != nil {
		t.Fatal(err)
	}
	env.host.launch["app@weather"] = path
	if err := env.PinSite(ctx, site, nil); err == nil || !strings.Contains(err.Error(), "cannot adopt") {
		t.Fatalf("replaced binary adoption: %v", err)
	}
	if _, err := os.Stat(env.siteTrack(site).policy()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected adoption wrote a policy: %v", err)
	}
}

func TestDeploymentLockAndIndependentStages(t *testing.T) {
	env := newTestEnv(t)
	err := env.WithDeployLock(func() error {
		return env.WithDeployLock(func() error { t.Error("second deploy obtained lock"); return nil })
	})
	if !errors.Is(err, ErrDeployBusy) {
		t.Fatalf("competing deploy: %v", err)
	}
	legacyStage := filepath.Join(env.releasesDir(), ".staged-tunisie-weather.12345678")
	if err := os.MkdirAll(legacyStage, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"first", "second"} {
		binary, sum := binaryFixture(content)
		if err := env.Stage(bytes.NewReader(binary), sum); err != nil {
			t.Fatal(err)
		}
	}
	for _, content := range []string{"first", "second"} {
		_, sum := binaryFixture(content)
		if _, err := env.PlaceStaged(sum); err != nil {
			t.Fatalf("lost stage %s: %v", content, err)
		}
	}
}

func TestPrunePreservesOtherUnitRelease(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	site, _ := env.addSite(t, "shared")
	legacy, _ := env.addSite(t, "legacy")
	pinned := "20261113T010000Z-abcdef12"
	path := env.sharedTrack().binary(pinned, env.Name)
	writeFiles(t, filepath.Dir(path), map[string]string{"app": "\x7fELFlegacy"})
	env.host.launch["app@legacy"] = path
	if err := env.Start(ctx, []Site{legacy}); err != nil {
		t.Fatal(err)
	}
	pid := env.host.pids["app@legacy"]
	for idx := 0; idx < keepReleases+1; idx++ {
		env.now = env.now.Add(time.Minute)
		if err := env.install(t, fmt.Sprintf("shared-%d", idx), site); err != nil {
			t.Fatal(err)
		}
	}
	if err := env.sameExecutable(pid, path); err != nil {
		t.Fatalf("prune damaged the other service's release: %v", err)
	}
	releases, err := env.Releases()
	if err != nil || len(releases) != keepReleases+1 || !slices.Contains(releases, pinned) {
		t.Fatalf("retained releases %v, error %v", releases, err)
	}
}
