// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

// managedLogDropIn routes a unit's output to its site log and resets its
// environment files (see site_env.go): what systemd would open as root on
// the site's behalf. Like the release pin's drop-in, it sorts after the
// drop-ins a site was set up with.
const managedLogDropIn = "zzzzzzzzzz-managed-log.conf"

// siteLog is the file a site's unit writes its output to. systemd opens it
// as root before the unit drops to the site user, so it lives under LogDir,
// where only root can add, remove or replace entries. In the site's own tree,
// a link the site user planted would turn that open against any file on the
// server.
func (a *App) siteLog(site Site) string {
	return filepath.Join(a.LogDir, site.ID, a.Name+".log")
}

// ensureSiteLog creates the site's log, owned by uid:gid with mode 0640, and
// routes the unit's output there. It is safe to run again. A running unit
// keeps writing where it did until it next starts.
func (a *App) ensureSiteLog(ctx context.Context, site Site, uid, gid int) error {
	if err := a.checkLogDropIn(site); err != nil {
		return err
	}
	// From the unit's next start, the application reads the site's .env
	// itself: only if that changes nothing, checked before anything here.
	if err := a.checkEnvMove(ctx, site); err != nil {
		return err
	}
	path := a.siteLog(site)
	if !filepath.IsAbs(a.LogDir) {
		return fmt.Errorf("log directory %q is not an absolute path", a.LogDir)
	}
	if err := checkArgs(path); err != nil {
		return err
	}
	if err := os.Mkdir(a.LogDir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	checked, err := os.Lstat(a.LogDir)
	if err != nil {
		return err
	}
	if err := rootOnlyDir(a.LogDir, checked); err != nil {
		return err
	}
	root, err := os.OpenRoot(a.LogDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	opened, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(checked, opened) {
		return fmt.Errorf("%s changed while opening it", a.LogDir)
	}

	if err := root.Mkdir(site.ID, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	info, err := root.Lstat(site.ID)
	if err != nil {
		return err
	}
	if err := rootOnlyDir(filepath.Dir(path), info); err != nil {
		return err
	}
	// The site user reads its log (logs, pull) through this directory.
	if err := root.Chmod(site.ID, 0o755); err != nil {
		return err
	}
	name := filepath.Join(site.ID, filepath.Base(path))
	if info, err := root.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Created here, not by systemd, which would make it readable by everyone.
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Chown(uid, gid), file.Chmod(0o640), file.Close()); err != nil {
		return err
	}

	dir := filepath.Join(a.SystemdDir, a.unit(site.ID)+".service.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	dropIn := filepath.Join(dir, managedLogDropIn)
	// An older version's drop-in, without the reset (a plain file, checked
	// above), is what a refusal below puts back, with its mode.
	previous, err := os.ReadFile(dropIn) // #nosec G304 -- root's own drop-in
	existed := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	mode := os.FileMode(0o644)
	if existed {
		info, err := os.Lstat(dropIn)
		if err != nil {
			return err
		}
		mode = info.Mode().Perm()
	}
	// Only this drop-in goes back; what ran before it stays.
	putBack := func(cause error) error {
		var undo error
		if existed {
			undo = writeFileAtomic(dropIn, previous, mode)
		} else {
			undo = os.Remove(dropIn)
		}
		if undo == nil {
			undo = a.systemctl(ctx, "daemon-reload")
		}
		if undo != nil {
			return errors.Join(cause, fmt.Errorf("putting back %s: %w; check it, then run systemctl daemon-reload", dropIn, undo))
		}
		return fmt.Errorf("%w; %s is back as it was (what ran before it stays)", cause, managedLogDropIn)
	}
	config := fmt.Sprintf("# Written by %s. systemd opens this file as root, so it stays out of\n"+
		"# the site's tree, in a directory only root can change. It reads no\n"+
		"# environment file as root: the application reads the site's .env.\n"+
		"[Service]\nStandardOutput=append:%[2]s\nStandardError=append:%[2]s\nEnvironmentFile=\n", filepath.Base(a.ctl()), path)
	if err := writeFileAtomic(dropIn, []byte(config), 0o644); err != nil {
		return err
	}
	// systemd would otherwise load the drop-in at a later reload, or start
	// the unit with it and whatever overrides it.
	if err := a.systemctl(ctx, "daemon-reload"); err != nil {
		return putBack(err)
	}
	if err := a.checkSiteLog(ctx, site); err != nil {
		return putBack(fmt.Errorf("%w (a drop-in after %s may override it)", err, managedLogDropIn))
	}
	if err := a.writeLogrotate(); err != nil {
		return fmt.Errorf("%s is converted, but its log rotation is not: %w", site.ID, err)
	}
	return nil
}

// checkLogDropIn refuses a managed log drop-in that is not a plain file, as
// this tool writes it: a refusal puts back what it replaced, and a link
// would come back as a copy of its target.
func (a *App) checkLogDropIn(site Site) error {
	path := filepath.Join(a.SystemdDir, a.unit(site.ID)+".service.d", managedLogDropIn)
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return fmt.Errorf("%s is not a plain file, as %s writes it: make it one, or remove it, first", path, filepath.Base(a.ctl()))
	}
	return nil
}

// MoveSiteLogs sends each site's output to its site log and leaves its
// release track as it is. A running site writes there from its next start.
// Every site is checked before any changes, against the units as systemd
// loads them now: a conversion reloads systemd, and an edit to a unit
// waiting for a reload would otherwise take effect unchecked.
func (a *App) MoveSiteLogs(ctx context.Context, sites []Site) error {
	if len(sites) == 0 {
		return errors.New("no site to convert: name sites, or use --all")
	}
	return a.WithDeployLock(func() error {
		if err := a.systemctl(ctx, "daemon-reload"); err != nil {
			return err
		}
		if err := a.each(sites, func(site Site) error {
			if _, _, err := a.siteLogOwner(site); err != nil {
				return err
			}
			if err := a.checkLogDropIn(site); err != nil {
				return err
			}
			if info, err := os.Lstat(a.siteLog(site)); err == nil && !info.Mode().IsRegular() {
				return fmt.Errorf("%s is not a regular file", a.siteLog(site))
			}
			return a.checkEnvMove(ctx, site)
		}); err != nil {
			return fmt.Errorf("%w\nno site was converted", err)
		}
		return a.each(sites, func(site Site) error {
			if err := a.moveSiteLog(ctx, site); err != nil {
				return err
			}
			a.logf("%s: output goes to %s, and the application reads its .env itself, from its next start", site.ID, a.siteLog(site))
			return nil
		})
	})
}

func (a *App) moveSiteLog(ctx context.Context, site Site) error {
	uid, gid, err := a.siteLogOwner(site)
	if err != nil {
		return err
	}
	return a.ensureSiteLog(ctx, site, uid, gid)
}

// siteLogOwner is who owns a site's log: the site user, and the group of the
// site's directory, which can read the site's files already.
func (a *App) siteLogOwner(site Site) (uid, gid int, err error) {
	u, err := user.Lookup(site.User)
	if err != nil {
		return 0, 0, err
	}
	if uid, err = strconv.Atoi(u.Uid); err != nil {
		return 0, 0, err
	}
	info, err := os.Stat(site.Dir)
	if err != nil {
		return 0, 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, fmt.Errorf("cannot read the group of %s", site.Dir)
	}
	return uid, int(stat.Gid), nil
}

// checkSiteLog refuses a unit that writes its output to any file but its
// site log, or whose site log another user could swap, and one for which
// systemd reads an environment file: systemd opens those files as root when
// the unit next starts. Output to the journal passes. It checks only what
// the site user cannot change, so that user cannot block a deploy or a
// rollback.
func (a *App) checkSiteLog(ctx context.Context, site Site) error {
	if err := a.checkEnvFiles(ctx, site); err != nil {
		return err
	}
	want := a.siteLog(site)
	hint := fmt.Sprintf("use %s site log %s", filepath.Base(a.ctl()), site.ID)
	used := false
	for _, key := range []string{"StandardOutput", "StandardError"} {
		kind, path, err := a.unitDestination(ctx, site, key)
		if err != nil {
			return err
		}
		if !fileDestination(kind) {
			continue
		}
		if path != want {
			return fmt.Errorf("%s sends its %s to %s, outside %s; %s", site.ID, key, path, a.LogDir, hint)
		}
		used = true
	}
	if !used {
		return nil
	}
	for _, dir := range []string{a.LogDir, filepath.Dir(want)} {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if err := rootOnlyDir(dir, info); err != nil {
			return err
		}
	}
	// Missing, systemd would create it readable by everyone.
	info, err := os.Lstat(want)
	if err != nil {
		return fmt.Errorf("%s: %w; %s", site.ID, err, hint)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file; %s", want, hint)
	}
	return nil
}

func fileDestination(kind string) bool {
	return kind == "append" || kind == "file" || kind == "truncate"
}

// rootOnlyDir refuses anything but a directory owned by this process's user
// (root, on a server) that no one else can write to.
func rootOnlyDir(path string, info fs.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(stat.Uid) != os.Geteuid() || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s must be a directory owned by uid %d that no one else can write to", path, os.Geteuid())
	}
	return nil
}
