// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestSiteUserChildrenStopAtTheirLimit: root runs a site operation as the
// site user in a process group of its own, under the operation's limit, and
// reports a child that outlives it (B1: a site's database swapped for a
// FIFO hung the release snapshot under the deploy lock, or the nightly
// backup of every later site, with no end). An interrupt is not reported as
// the limit.
//
// Bug state: drop Group or the deadline from siteUserChild, and this fails.
func TestSiteUserChildrenStopAtTheirLimit(t *testing.T) {
	env := newTestEnv(t)
	site, _ := env.addSite(t, "a")
	saved := siteOpLimits["release-snapshot"]
	siteOpLimits["release-snapshot"] = 20 * time.Millisecond
	t.Cleanup(func() { siteOpLimits["release-snapshot"] = saved })
	cred := &syscall.Credential{Uid: 4242, Gid: 4242}
	var ran Cmd
	env.Exec = func(ctx context.Context, c Cmd) error {
		ran = c
		if _, ok := ctx.Deadline(); !ok {
			t.Error("the child runs without a deadline")
		}
		<-ctx.Done() // a child that never answers
		return ctx.Err()
	}

	err := env.siteUserChild(context.Background(), site, "release-snapshot", cred, nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "a: release-snapshot did not finish within 20ms, so it was stopped") {
		t.Errorf("a child past its limit: %v", err)
	}
	if !ran.Group || ran.Cred != cred || ran.String() != env.ctl()+" "+SiteOpCommand+" release-snapshot "+site.Dir {
		t.Errorf("ran %q, group %v, credentials %v", ran, ran.Group, ran.Cred)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := env.siteUserChild(ctx, site, "release-snapshot", cred, nil, io.Discard); err == nil || strings.Contains(err.Error(), "did not finish") {
		t.Errorf("an interrupted child: %v", err)
	}
	if err := env.siteUserChild(context.Background(), site, "no-such-op", cred, nil, io.Discard); err == nil {
		t.Error("an operation without a limit ran")
	}
}

// TestEverySiteOperationHasALimit: a site operation added later gets a
// limit, and those that run under the deploy lock end well before the check
// reports the lock as held too long.
func TestEverySiteOperationHasALimit(t *testing.T) {
	for _, op := range siteOps {
		if siteOpLimits[op] <= 0 {
			t.Errorf("site operation %s has no limit", op)
		}
	}
	for _, op := range []string{"paths", "env", "release-snapshot", "themes"} {
		if siteOpLimits[op] > busyAlertAfter/2 {
			t.Errorf("%s, run under the deploy lock, may take %s of the %s before the check reports the lock", op, siteOpLimits[op], busyAlertAfter)
		}
	}
}

// TestCheckReportsADeployLockHeldTooLong: while another operation holds the
// deploy lock, the check skips the sites without a word; once checks have
// found it held for busyAlertAfter, MONITOR FAILED goes out once, and
// "recovered" when a check runs again. A short hold sends neither and starts
// no count (B1: a hung deploy, layout or migration left every site unwatched
// and the check exiting 0).
//
// Bug state: return nil on ErrDeployBusy again, or drop the reset of
// BusySince, and this fails.
func TestCheckReportsADeployLockHeldTooLong(t *testing.T) {
	env := newTestEnv(t)
	site, _ := env.addSite(t, "a")
	hook := writeHook(t, env, 0o755)
	pick := sitesOf(site)
	start := env.now
	looked := 0
	env.Exec = func(ctx context.Context, c Cmd) error {
		if c.String() == "systemctl is-active "+env.unit("a") {
			looked++
		}
		return env.host.exec(ctx, c)
	}
	looks := func() int { return looked }

	held := func(steps ...time.Duration) []error {
		var errs []error
		if err := env.WithDeployLock(func() error {
			for _, step := range steps {
				env.now = start.Add(step)
				_, err := runCheck(env, pick)
				errs = append(errs, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return errs
	}

	before := looks()
	errs := held(0, busyAlertAfter-time.Minute, busyAlertAfter, busyAlertAfter+5*time.Minute)
	if errs[0] != nil || errs[1] != nil || errs[2] == nil || errs[3] == nil {
		t.Errorf("checks while the lock is held: %v", errs)
	}
	if looks() != before {
		t.Error("a check looked at the sites while the deploy lock was held")
	}
	failed := hookCalls(env, hook, ServerSite+" MONITOR FAILED")
	if len(failed) != 1 || !strings.Contains(failed[0], "no site has been checked since 2026-11-13T10:00:00Z: the deploy lock is held") {
		t.Errorf("MONITOR FAILED calls: %q", failed)
	}

	env.now = start.Add(busyAlertAfter + 10*time.Minute)
	if _, err := runCheck(env, pick); err != nil {
		t.Fatal(err)
	}
	if got := hookCalls(env, hook, ServerSite+" recovered"); len(got) != 1 || looks() == before {
		t.Errorf("after the lock is released: recovered %q, sites looked at: %v", got, looks() != before)
	}

	// A hold shorter than busyAlertAfter, then another: neither reports,
	// and the second counts from its own start.
	start = env.now.Add(time.Minute)
	errs = held(0, 10*time.Minute)
	env.now = start.Add(15 * time.Minute)
	if _, err := runCheck(env, pick); err != nil {
		t.Fatal(err)
	}
	start = env.now.Add(time.Minute)
	errs = append(errs, held(0, busyAlertAfter-time.Minute)...)
	for _, err := range errs {
		if err != nil {
			t.Errorf("a short hold: %v", err)
		}
	}
	if got := hookCalls(env, hook, ServerSite+" "); len(got) != 2 {
		t.Errorf("after short holds the hook has %q, want only the two of the long one", got)
	}
}

// TestCheckReportsADeployLockItCannotTake: a lock failure other than another
// holder is a failure of the check, not a skip.
func TestCheckReportsADeployLockItCannotTake(t *testing.T) {
	env := newTestEnv(t)
	site, _ := env.addSite(t, "a")
	hook := writeHook(t, env, 0o755)
	if _, err := runCheck(env, sitesOf(site)); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(env.StateDir, "deploy.lock")
	if err := replaceWithDir(lock); err != nil {
		t.Fatal(err)
	}
	if _, err := runCheck(env, sitesOf(site)); err == nil {
		t.Error("the check passed without the deploy lock")
	}
	if got := hookCalls(env, hook, ServerSite+" MONITOR FAILED"); len(got) != 1 || !strings.Contains(got[0], "deploy.lock") {
		t.Errorf("MONITOR FAILED calls: %q", got)
	}

	// Fixed, but held by a deployment: the check has not run again, so it
	// has not recovered. Released: it has.
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := env.WithDeployLock(func() error {
		_, err := runCheck(env, sitesOf(site))
		return err
	}); err != nil {
		t.Errorf("a check while the lock is held: %v", err)
	}
	if got := hookCalls(env, hook, ServerSite+" recovered"); len(got) != 0 {
		t.Errorf("recovered while no check ran: %q", got)
	}
	if _, err := runCheck(env, sitesOf(site)); err != nil {
		t.Fatal(err)
	}
	if got := hookCalls(env, hook, ServerSite+" recovered"); len(got) != 1 {
		t.Errorf("recovered calls once the check runs: %q", got)
	}
}

// replaceWithDir replaces the file at path with a directory.
func replaceWithDir(path string) error {
	if err := os.Remove(path); err != nil {
		return err
	}
	return os.Mkdir(path, 0o700)
}

// TestMigrateNeedsACronFileThatRunsBothJobs: while the scripts' jobs are
// still to be retired, a cron file other than the one this tool writes stops
// the plan and the migration before any change, however good its lines
// look (cron ignores a whole file for a missing final newline, a line it
// cannot parse, or others' write access); the migration writes its own
// schedule before it retires the scripts', so stopped at the retirement the
// server keeps both, and a rerun finishes; and an Init failing after it says
// how to finish (C7).
//
// Bug state: check the lines only (checkCron) before the retirement, write
// the cron file after the retirement again, or drop the hint, and this
// fails.
func TestMigrateNeedsACronFileThatRunsBothJobs(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		cron    func(env *testEnv) string
		mode    os.FileMode
		prepare func(t *testing.T, env *testEnv)
		ok      bool
	}{
		"no backup": {cron: func(env *testEnv) string { return "*/5 * * * * root " + env.ctl() + " check --all\n" }},
		// Lines for root's crontab, copied into cron.d: no user field.
		"no user field": {cron: func(env *testEnv) string {
			return "0 3 * * * " + env.ctl() + " backup --all\n*/5 * * * * " + env.ctl() + " check --all\n"
		}},
		"no final newline": {cron: func(env *testEnv) string { return strings.TrimSuffix(env.cronContent(), "\n") }},
		"an assignment": {cron: func(env *testEnv) string {
			return env.cronContent() + "SAVED=0 3 * * * root " + env.ctl() + " backup --all\n"
		}},
		"others can write": {cron: func(env *testEnv) string { return env.cronContent() }, mode: 0o664},
		"the tool's own":   {cron: func(env *testEnv) string { return env.cronContent() }, ok: true},
		// cron skips a file with a second hard link.
		"a second link": {cron: func(env *testEnv) string { return env.cronContent() }, prepare: func(t *testing.T, env *testEnv) {
			if err := os.Link(env.CronFile, env.CronFile+".bak"); err != nil {
				t.Fatal(err)
			}
		}},
		// Refused, not read: a FIFO without a writer would block.
		"a FIFO": {cron: func(env *testEnv) string { return "" }, prepare: func(t *testing.T, env *testEnv) {
			if err := os.Remove(env.CronFile); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(env.CronFile, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		env, _, _ := legacyServer(t)
		writeFiles(t, filepath.Dir(env.CronFile), map[string]string{filepath.Base(env.CronFile): c.cron(env)})
		if c.mode != 0 {
			if err := os.Chmod(env.CronFile, c.mode); err != nil {
				t.Fatal(err)
			}
		}
		if c.prepare != nil {
			c.prepare(t, env)
		}
		before := serverTree(t, env)
		crontab := *env.host.crontab
		err := env.Migrate(ctx, MigrateOpts{Plan: true})
		if c.ok {
			if err != nil {
				t.Errorf("%s: plan: %v", name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "is there, and is not the file appctl writes") {
			t.Errorf("%s: plan: %v", name, err)
		}
		if err := env.Migrate(ctx, MigrateOpts{}); err == nil || !strings.Contains(err.Error(), "is not the file appctl writes") {
			t.Errorf("%s: migrate: %v", name, err)
		}
		if after := serverTree(t, env); !maps.Equal(before, after) || *env.host.crontab != crontab {
			t.Errorf("%s: the refused migration changed something", name)
		}
	}

	// Stopped where it retires root's crontab: the new schedule is in place
	// already, the old one untouched.
	env, _, _ := legacyServer(t)
	crontab := *env.host.crontab
	retire := "crontab -u root -"
	env.Exec = func(ctx context.Context, c Cmd) error {
		if c.String() == retire {
			return errors.New("killed")
		}
		return env.host.exec(ctx, c)
	}
	if err := env.Migrate(ctx, MigrateOpts{}); err == nil {
		t.Fatal("migrate went on after the retirement failed")
	}
	if err := cronInPlace(env); err != nil || *env.host.crontab != crontab {
		t.Errorf("stopped at the retirement: cron file %v; root's crontab changed: %v", err, *env.host.crontab != crontab)
	}
	env.Exec = env.host.exec
	if err := env.Migrate(ctx, MigrateOpts{}); err != nil {
		t.Errorf("the rerun after a stop at the retirement: %v", err)
	}

	// Init fails after the retirement: the error says how to finish, and
	// the schedule runs meanwhile.
	env, _, _ = legacyServer(t)
	retired := false
	env.Exec = func(ctx context.Context, c Cmd) error {
		if c.String() == retire {
			retired = true
		} else if retired && c.String() == "systemctl daemon-reload" {
			return errors.New("exit status 1")
		}
		return env.host.exec(ctx, c)
	}
	err := env.Migrate(ctx, MigrateOpts{})
	if err == nil || !strings.Contains(err.Error(), "fix the cause, then run appctl init to finish setting up this server") {
		t.Errorf("init failing after the retirement: %v", err)
	}
	if err := cronInPlace(env); err != nil || !retired {
		t.Errorf("after init failed: cron file %v, retired %v", err, retired)
	}
}

// cronInPlace returns an error unless the cron file is there and runs both
// jobs as root.
func cronInPlace(env *testEnv) error {
	if _, err := os.Stat(env.CronFile); err != nil {
		return err
	}
	return env.checkCron()
}
