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

// managedLogDropIn routes a unit's output to its site log. Like the release
// pin's drop-in, it sorts after the drop-ins a site was set up with.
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
	config := fmt.Sprintf("# Written by %s. systemd opens this file as root, so it stays out of\n"+
		"# the site's tree, in a directory only root can change.\n"+
		"[Service]\nStandardOutput=append:%[2]s\nStandardError=append:%[2]s\n", filepath.Base(a.ctl()), path)
	if err := writeFileAtomic(filepath.Join(dir, managedLogDropIn), []byte(config), 0o644); err != nil {
		return err
	}
	if err := a.systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	if err := a.checkSiteLog(ctx, site); err != nil {
		return fmt.Errorf("%w (a drop-in after %s may override it)", err, managedLogDropIn)
	}
	return a.writeLogrotate()
}

// MoveSiteLogs sends each site's output to its site log and leaves its
// release track as it is. A running site writes there from its next start.
func (a *App) MoveSiteLogs(ctx context.Context, sites []Site) error {
	return a.WithDeployLock(func() error {
		return a.each(sites, func(site Site) error {
			if err := a.moveSiteLog(ctx, site); err != nil {
				return err
			}
			a.logf("%s: output goes to %s from its next start", site.ID, a.siteLog(site))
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
// site log, or whose site log another user could swap: systemd opens that
// file as root when the unit next starts. Output to the journal passes. It
// checks only what the site user cannot change, so that user cannot block a
// deploy or a rollback.
func (a *App) checkSiteLog(ctx context.Context, site Site) error {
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
