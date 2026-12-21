// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite" // database/sql driver "sqlite"
)

const backupRetention = 30 * 24 * time.Hour

// Site operations touch files the site user controls, so they never run as
// root: a directory swapped for a symlink must not gain root's reach. Root
// runs the installed tool again as the site user (SiteOpCommand); the site
// user runs the operation directly.
const SiteOpCommand = "_site"

// siteCred returns the credentials of the site user, nil when this process
// already runs as that user. A child receives the site user's configured
// groups. UID 0 is refused even for sites registered before this check.
func (a *App) siteCred(site Site) (*syscall.Credential, error) {
	u, err := user.Lookup(site.User)
	if err != nil {
		return nil, err
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return nil, err
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return nil, err
	}
	if uid == 0 {
		return nil, fmt.Errorf("site %s runs as %s, which has uid 0: give it a user of its own", site.ID, site.User)
	}
	if uint64(os.Geteuid()) == uid {
		return nil, nil
	}
	if os.Geteuid() != 0 {
		return nil, fmt.Errorf("run this as root or as %s", site.User)
	}
	groupIDs, err := u.GroupIds()
	if err != nil {
		return nil, fmt.Errorf("list groups for %s: %w", site.User, err)
	}
	groups := make([]uint32, 0, len(groupIDs))
	for _, id := range groupIDs {
		group, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("group ID for %s: %w", site.User, err)
		}
		groups = append(groups, uint32(group))
	}
	return &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: groups}, nil
}

// asSiteUser runs a site operation with the site user's rights.
func (a *App) asSiteUser(ctx context.Context, site Site, op string, stdin io.Reader, stdout io.Writer) error {
	cred, err := a.siteCred(site)
	if err != nil {
		return err
	}
	if cred == nil {
		return a.SiteOp(ctx, op, site.Dir, stdin, stdout)
	}
	return a.siteUserChild(ctx, site, op, cred, stdin, stdout)
}

// bestEffort passes writes on to w and reports them done whatever w says: a
// child's diagnostics copied to a terminal that went away (a dropped ssh
// session) must not fail an operation that succeeded
// (TestChildDiagnosticsOnAClosedTerminalDoNotFailIt).
type bestEffort struct{ w io.Writer }

func (b bestEffort) Write(p []byte) (int, error) {
	_, _ = b.w.Write(p) // the copy to the operator's terminal only
	return len(p), nil
}

// siteOpLimits bounds each site operation root runs as the site user. The
// site controls what the operation reads (a database swapped for a FIFO
// blocks a snapshot), the nightly backup runs every site in turn, and some
// operations run under the deploy lock, which keeps the check from the
// sites. A variable for tests.
var siteOpLimits = map[string]time.Duration{
	"paths":            time.Minute,
	"env":              time.Minute,
	"release-snapshot": 10 * time.Minute, // under the deploy lock
	"themes":           10 * time.Minute, // under the deploy lock
	"snapshot":         time.Hour,        // streamed to pull over SSH
	"backup":           2 * time.Hour,
}

// siteUserChild runs op as a child with the site user's credentials, in a
// process group of its own. When the operation's limit passes, or ctx ends
// (an interrupt: the terminal no longer reaches that group), the whole group
// is killed and the operation fails.
func (a *App) siteUserChild(ctx context.Context, site Site, op string, cred *syscall.Credential, stdin io.Reader, stdout io.Writer) error {
	limit, ok := siteOpLimits[op]
	if !ok {
		return fmt.Errorf("site operation %q has no time limit", op)
	}
	opCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	// The installed tool, not os.Executable: the site user must be able to
	// run it, and a copy in root's home would not be. Its error is the last
	// line it prints; without it, an alert would say only "exit status 1".
	// The buffer first: io.MultiWriter stops at the first writer that fails,
	// and a log on a full disk would take the error with it.
	var stderr tailBuffer
	err := a.Exec(opCtx, Cmd{Name: a.ctl(), Args: []string{SiteOpCommand, op, site.Dir}, Stdin: stdin, Stdout: stdout, Stderr: io.MultiWriter(&stderr, bestEffort{a.Stderr}), Cred: cred, Group: true})
	if err != nil && ctx.Err() == nil && errors.Is(opCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s: %s did not finish within %s, so it was stopped (%w)", site.ID, op, limit, err)
	}
	if msg := stderr.childError(filepath.Base(a.ctl()) + ": "); err != nil && msg != "" {
		return fmt.Errorf("%s (%w)", msg, err)
	}
	return err
}

// SendCommand is the internal command pull's rsync runs on the server
// (through --rsync-path) to read a site's files: see Send.
const SendCommand = "_send"

// Send serves the sending half of one rsync for pull, as the site user, so
// it reads only what that user can: neither a path in the site's .env nor a
// symlink in its tree reaches another site's files or root's. args are the
// server arguments rsync passes; only a sender that removes nothing runs.
func (a *App) Send(ctx context.Context, site Site, args []string, stdin io.Reader) error {
	if len(args) < 2 || args[0] != "--server" || args[1] != "--sender" {
		return errors.New("only a sending rsync server runs here")
	}
	for _, arg := range args {
		if strings.HasPrefix(arg, "--remove-") {
			return fmt.Errorf("refused rsync option %s", arg)
		}
	}
	cred, err := a.siteCred(site)
	if err != nil {
		return err
	}
	return a.Exec(ctx, Cmd{Name: "rsync", Args: args, Stdin: stdin, Stdout: a.Stdout, Stderr: a.Stderr, Cred: cred})
}

var siteOps = []string{"backup", "snapshot", "release-snapshot", "themes", "paths", "env"}

// SiteOp runs one site operation in dir with the caller's own rights.
func (a *App) SiteOp(ctx context.Context, op, dir string, stdin io.Reader, stdout io.Writer) error {
	if !slices.Contains(siteOps, op) {
		return fmt.Errorf("unknown site operation %q", op)
	}
	// The site's configuration is read here, with the site user's rights
	// also when root re-ran this tool as that user.
	paths, values, data, err := a.readSitePaths(dir)
	if err != nil {
		return err
	}
	switch op {
	case "backup":
		return a.backupSite(ctx, dir, paths)
	case "snapshot":
		return a.snapshotSite(ctx, dir, paths.DB, stdout)
	case "release-snapshot":
		// Before a release: a site that has not started yet has no
		// database, and writes nothing.
		if _, err := os.Stat(paths.DB); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return a.snapshotSite(ctx, dir, paths.DB, stdout)
	case "themes":
		return installThemes(paths.themes(a), stdin)
	case "env":
		// The file itself, not a link: the unit sees its own /tmp
		// (PrivateTmp), and this check runs outside the unit's sandbox.
		if info, err := os.Lstat(filepath.Join(dir, ".env")); err != nil || !info.Mode().IsRegular() {
			return errors.New("site configuration: .env must be a regular file, not a link")
		}
		if data == nil {
			return errors.New("site configuration: no .env")
		}
		return a.writeEnvDigests(data, values, stdin, stdout)
	default:
		return a.writePaths(stdout, paths)
	}
}

// Backup backs up the sites pick selects and reports every failure. Cron
// appends the run to a log nobody reads, so each failure, the selection's
// included (as site ServerSite), also goes to the alert hook as BACKUP
// FAILED; what the hook does not take waits for the next check.
func (a *App) Backup(ctx context.Context, pick func() ([]Site, error)) error {
	s := &sender{a: a}
	sites, err := pick()
	if err != nil {
		s.send(ctx, a.serverEvent("BACKUP FAILED", err.Error()))
	} else {
		err = a.each(sites, func(site Site) error {
			a.logf("Backing up %s", site.ID)
			err := a.copyable(ctx, site)
			if err == nil {
				err = a.asSiteUser(ctx, site, "backup", nil, a.Stdout)
			}
			if err != nil {
				s.send(ctx, a.siteEvent(site, "BACKUP FAILED", err.Error()))
			}
			return err
		})
	}
	if len(s.pending) > 0 {
		if keepErr := a.keepAlerts(s.pending); keepErr != nil {
			a.logf("alert hook: %d alerts lost: %v", len(s.pending), keepErr)
		}
	}
	return err
}

var backupStampRe = regexp.MustCompile(`^[0-9]{8}_[0-9]{6}$`)

// backupKind is one kind of archive backupSite writes: <prefix><stamp><suffix>.
type backupKind struct{ prefix, suffix string }

func (k backupKind) name(stamp string) string { return k.prefix + stamp + k.suffix }

// matches reports whether name is an archive of this kind. Retention removes
// nothing else: other files in backups/ are the operator's.
func (k backupKind) matches(name string) bool {
	stamp, ok := strings.CutPrefix(name, k.prefix)
	if !ok {
		return false
	}
	stamp, ok = strings.CutSuffix(stamp, k.suffix)
	return ok && backupStampRe.MatchString(stamp)
}

// backupSite writes a database snapshot and archives of the uploads and
// custom directories the site configures into <dir>/backups (owner-only).
// Only when all of them succeed does it drop archives older than
// backupRetention, of the kinds it just wrote. Anything it cannot read is an
// error, never "nothing to back up".
func (a *App) backupSite(ctx context.Context, dir string, paths sitePaths) error {
	// Creating backups/ below would otherwise recreate a missing site.
	if info, err := os.Stat(dir); err != nil {
		return fmt.Errorf("site directory: %w", err)
	} else if !info.IsDir() {
		return fmt.Errorf("site directory %s is not a directory", dir)
	}
	backups := filepath.Join(dir, "backups")
	if err := os.MkdirAll(backups, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(backups, 0o700); err != nil {
		return err
	}
	stamp := a.Now().Format("20060102_150405")
	var errs []error
	var written []backupKind

	dbKind := backupKind{a.Name + "_", ".db.gz"}
	if err := a.backupDB(ctx, paths.DB, filepath.Join(backups, dbKind.name(stamp))); err != nil {
		errs = append(errs, err)
	} else {
		written = append(written, dbKind)
	}
	for _, content := range []struct {
		setting Setting
		path    string
	}{{a.Uploads, paths.Uploads}, {a.Custom, paths.Custom}} {
		name := content.setting.Name
		kind := backupKind{name + "_", ".tar.gz"}
		root, err := contentRoot(content.path)
		if err == nil && root != "" && within(resolved(backups), root) {
			// Each run would archive every earlier archive again.
			err = fmt.Errorf("%s holds the backups directory %s", root, backups)
		}
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		case root == "":
			a.logf("  %s: nothing to back up", name)
		default:
			err := writeNew(filepath.Join(backups, kind.name(stamp)), func(w io.Writer) error {
				return writeTarGz(w, root, name, false)
			})
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			} else {
				written = append(written, kind)
			}
		}
	}

	// Failed backups must leave the existing recovery copies intact.
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return a.expireBackups(backups, written)
}

// backupDB writes a gzipped, integrity-checked snapshot of the database db to
// the new file dst. A missing database is an error: a registered site without
// one is broken or names the wrong file in its configuration.
func (a *App) backupDB(ctx context.Context, db, dst string) error {
	if _, err := os.Stat(db); err != nil {
		return fmt.Errorf("database: %w", err)
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dst), ".snapshot-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	snapshot := filepath.Join(tmp, "snapshot.db")
	if err := a.snapshotDB(ctx, db, snapshot); err != nil {
		return err
	}
	if err := a.checkIntegrity(ctx, snapshot); err != nil {
		// Kept uncompressed for inspection; retention never matches it.
		return errors.Join(err, os.Rename(snapshot, strings.TrimSuffix(dst, ".gz")+".failed"))
	}
	return gzipFile(snapshot, dst)
}

// expireBackups removes this tool's archives older than backupRetention, of
// the given kinds.
func (a *App) expireBackups(backups string, kinds []backupKind) error {
	entries, err := os.ReadDir(backups)
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		if !slices.ContainsFunc(kinds, func(k backupKind) bool { return k.matches(entry.Name()) }) {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if info.Mode().IsRegular() && a.Now().Sub(info.ModTime()) >= backupRetention {
			errs = append(errs, os.Remove(filepath.Join(backups, entry.Name())))
		}
	}
	return errors.Join(errs...)
}

// contentRoot returns the directory to archive for path, the target when path
// is a symlink, or "" when path does not exist or holds no file.
func contentRoot(path string) (string, error) {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	// Backups run as the site user, so following the site's own link
	// reaches nothing that user cannot already read. A dangling link is
	// an error: its content is gone.
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	found, err := hasFiles(resolved)
	if err != nil || !found {
		return "", err
	}
	return resolved, nil
}

// Snapshot writes a gzipped snapshot of the site's database to the app's
// standard output; `pull` reads it over ssh.
func (a *App) Snapshot(ctx context.Context, site Site) error {
	if err := a.copyable(ctx, site); err != nil {
		return err
	}
	return a.asSiteUser(ctx, site, "snapshot", nil, a.Stdout)
}

// copyable refuses a copy of the site's database while its process uses a
// deleted -shm (usesDeletedShm): a copy from another process, the read-only
// fallback included, creates a new -shm beside the deleted one. Every copy
// of a live database asks first (TestCopiesOfASiteThatUsesADeletedShmAreRefused).
func (a *App) copyable(ctx context.Context, site Site) error {
	if err := a.usesDeletedShm(ctx, site); err != nil {
		return fmt.Errorf("database not copied: %w", err)
	}
	return nil
}

// snapshotSite writes a gzipped, consistent, integrity-checked copy of the
// site's database db to w, for pull and for the snapshot before a release.
// The site keeps running (see snapshotDB). A damaged copy is an error: a
// release must not switch, and a pull must not land, on a snapshot nobody
// can restore.
func (a *App) snapshotSite(ctx context.Context, dir, db string, w io.Writer) error {
	backups := filepath.Join(dir, "backups")
	if err := os.MkdirAll(backups, 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(backups, ".snapshot-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	snapshot := filepath.Join(tmp, "snapshot.db")
	if err := a.snapshotDB(ctx, db, snapshot); err != nil {
		return err
	}
	if err := a.checkIntegrity(ctx, snapshot); err != nil {
		return err
	}
	src, err := os.Open(snapshot) // #nosec G304 -- file this function just created
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	zw := gzip.NewWriter(w)
	if _, err := io.Copy(zw, src); err != nil {
		return err
	}
	return zw.Close()
}

func openDB(path, mode string) (*sql.DB, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: absolute, RawQuery: "mode=" + mode + "&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // PRAGMAs are per connection
	return db, nil
}

// ErrNoOwnCopy means no application process answered for a copy of its
// database, and none ever served one there: a release without in-process
// copies (CopyRunning). The copy falls back to a read-only one.
var ErrNoOwnCopy = errors.New("the running site does not copy its own database")

// ErrCopyServiceDown means the site has served copies of its database before
// but none answered now: its copy service is broken, or the site is just
// stopping or starting. It is no reason to fall back to a read-only copy.
var ErrCopyServiceDown = errors.New("the site's copy service did not answer")

// copyServiceRetry is the pause before snapshotDB asks again after
// ErrCopyServiceDown, for a site that was stopping or starting.
var copyServiceRetry = 2 * time.Second

// snapshotDB copies the site's database src into the new file dst (0600).
// It is ocmsctl's only reader of a site's live database
// (TestLiveDatabaseCopiesGoThroughSnapshotDB), and no second process writes
// to one: a site that is not running is copied here while its exclusive
// database lock keeps it from starting; a running site copies its database
// itself; and a running release without that is copied read-only under a
// shared lock, which cannot checkpoint its WAL or remove its -wal and -shm
// files. Two production databases were damaged in December 2026 after a
// second process opened them; the cause is not proven, and this removes that
// suspect.
func (a *App) snapshotDB(ctx context.Context, src, dst string) error {
	if a.LockDatabase == nil {
		return errors.New("no database lock: the application gave none (LockDatabase)")
	}
	err := a.snapshotOnce(ctx, src, dst)
	if !errors.Is(err, ErrCopyServiceDown) {
		return err
	}
	if err := sleep(ctx, copyServiceRetry); err != nil {
		return err
	}
	return a.snapshotOnce(ctx, src, dst)
}

func (a *App) snapshotOnce(ctx context.Context, src, dst string) error {
	lock, err := a.LockDatabase(src, true)
	if err == nil {
		return errors.Join(vacuumInto(ctx, src, dst), lock.Close())
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		return fmt.Errorf("database lock: %w", err)
	}
	if a.CopyRunning != nil {
		err := a.copyRunning(ctx, src, dst)
		if !errors.Is(err, ErrNoOwnCopy) {
			return err
		}
	}
	// No process answered and none ever served copies here: the site runs a
	// release without its own copies. The shared lock admits a running site
	// but not a maintenance command holding the database alone, and it keeps
	// one from starting during the copy.
	shared, err := a.LockDatabase(src, false)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return fmt.Errorf("%s is held by a maintenance command (ocms migrate, mfa-reset or another copy); try again when it ends: %w", src, err)
	}
	if err != nil {
		return fmt.Errorf("database lock: %w", err)
	}
	// Standard output may carry the copy (snapshot): the notice goes to
	// standard error, and a write that fails there changes nothing.
	_, _ = fmt.Fprintf(a.Stderr, "%s: the running release does not copy its own database; copying it read-only\n", src)
	return errors.Join(vacuumInto(ctx, src, dst), shared.Close())
}

// copyRunning has the running site write a copy of its database src to the
// new file dst (0600).
func (a *App) copyRunning(ctx context.Context, src, dst string) error {
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- dst is in a directory the caller just created
	if err != nil {
		return err
	}
	err = errors.Join(a.CopyRunning(ctx, src, f), f.Sync())
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return errors.Join(err, os.Remove(dst))
	}
	return nil
}

// vacuumInto copies the database src into the new file dst (0600) through a
// read-only connection of this process. Only snapshotDB calls it.
func vacuumInto(ctx context.Context, src, dst string) error {
	db, err := openDB(src, "ro")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", dst); err != nil {
		return fmt.Errorf("snapshot of %s: %w", src, err)
	}
	return os.Chmod(dst, 0o600)
}

func (a *App) checkIntegrity(ctx context.Context, path string) error {
	db, err := openDB(path, "ro")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("integrity check of %s: %s", path, result)
	}
	if a.SnapshotDiagnostics != nil && a.Stderr != nil {
		a.SnapshotDiagnostics(ctx, db, a.Stderr)
	}
	return ctx.Err()
}

// hasFiles reports whether dir holds a regular file or a symlink that can be
// archived. An unreadable entry is an error.
func hasFiles(dir string) (bool, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("%s is not a directory", dir)
	}
	found := false
	err = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if kind := entry.Type(); kind.IsRegular() || kind&fs.ModeSymlink != 0 {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found, err
}

// gzipFile writes src gzipped to the new file dst (0600).
func gzipFile(src, dst string) error {
	in, err := os.Open(src) // #nosec G304 -- backup file this process created
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	return writeNew(dst, func(w io.Writer) error {
		zw := gzip.NewWriter(w)
		_, err := io.Copy(zw, in)
		return errors.Join(err, zw.Close())
	})
}

// writeNew creates the file path (0600) holding what fill writes. The content
// goes to a temporary name beside path first, so path only ever appears
// complete; a failure leaves nothing behind, and an existing path is never
// replaced.
func writeNew(path string, fill func(io.Writer) error) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".partial-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	// On disk before it gets its name: a backup reported as written must
	// survive a power cut.
	if err := errors.Join(fill(tmp), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	// A link, unlike a rename, fails when path already exists.
	if err := os.Link(tmp.Name(), path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// syncDir makes the entries just created or renamed in dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir) // #nosec G304 -- a directory this tool writes
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// writeTarGz writes the tree at root to w as a gzipped tar whose entries
// start with prefix. With follow set, symlinks are replaced by what they
// point to (a site repository may link its themes in); otherwise they are
// stored as links.
func writeTarGz(w io.Writer, root, prefix string, follow bool) error {
	var confined *os.Root
	var base string
	if follow {
		// A shared theme may live beside themes/, but a pulled symlink must
		// never export developer files or compiled module sources.
		// Abs first: it builds on $PWD, which may itself pass through a
		// symlink, and addToTar compares fully resolved paths against base.
		var err error
		base, err = filepath.Abs(filepath.Dir(filepath.Clean(root)))
		if err != nil {
			return err
		}
		base, err = filepath.EvalSymlinks(base)
		if err != nil {
			return err
		}
		confined, err = os.OpenRoot(base)
		if err != nil {
			return err
		}
		defer func() { _ = confined.Close() }()
		root = filepath.Join(base, filepath.Base(filepath.Clean(root)))
	}
	zw := gzip.NewWriter(w)
	tw := tar.NewWriter(zw)
	err := addToTar(tw, root, prefix, confined, base, 0)
	return errors.Join(err, tw.Close(), zw.Close())
}

func addToTar(tw *tar.Writer, path, name string, confined *os.Root, base string, depth int) error {
	if depth > 64 {
		return fmt.Errorf("%s: nested too deep (a symlink loop?)", path)
	}
	var file *os.File
	var info os.FileInfo
	var err error
	if confined != nil {
		// Canonicalization permits absolute links that stay in custom/.
		// The actual open below independently refuses changed symlinks.
		resolved, resolveErr := filepath.EvalSymlinks(path)
		if resolveErr != nil {
			return resolveErr
		}
		rel, relErr := filepath.Rel(base, resolved)
		first, _, _ := strings.Cut(rel, string(filepath.Separator))
		// Case aliases name the same directory on common macOS volumes.
		if relErr != nil || !filepath.IsLocal(rel) || strings.EqualFold(first, "modules") {
			return fmt.Errorf("theme path %q must stay inside %s and outside modules", path, base)
		}
		file, err = openArchiveFile(confined, rel)
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		info, err = file.Stat()
	} else {
		info, err = os.Lstat(path)
	}
	if err != nil {
		return err
	}
	link := ""
	if info.Mode()&fs.ModeSymlink != 0 {
		if link, err = os.Readlink(path); err != nil {
			return err
		}
	} else if !info.IsDir() && !info.Mode().IsRegular() {
		return nil // sockets, devices, pipes
	}
	header, err := tar.FileInfoHeader(info, link)
	if err != nil {
		return err
	}
	header.Name = filepath.ToSlash(name)
	if info.IsDir() {
		header.Name += "/"
	}
	if err := tw.WriteHeader(header); err != nil {
		return err
	}
	switch {
	case info.IsDir():
		var entries []os.DirEntry
		if file != nil {
			entries, err = file.ReadDir(-1)
			sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		} else {
			entries, err = os.ReadDir(path)
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := addToTar(tw, filepath.Join(path, entry.Name()), filepath.Join(name, entry.Name()), confined, base, depth+1); err != nil {
				return err
			}
		}
	case info.Mode().IsRegular():
		if file == nil {
			file, err = os.Open(path) // #nosec G304 -- backup runs as the site user
			if err != nil {
				return err
			}
		}
		_, err = io.Copy(tw, file)
		return errors.Join(err, file.Close())
	}
	return nil
}

// openArchiveFile opens a canonical relative name without following another
// symlink at any component. Each descriptor is checked against its no-follow
// metadata, so a replacement cannot redirect reads after the policy check.
func openArchiveFile(root *os.Root, path string) (*os.File, error) {
	parts := strings.Split(filepath.ToSlash(path), "/")
	for _, part := range parts[:len(parts)-1] {
		info, err := root.Lstat(part)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("archive directory %q changed", part)
		}
		next, err := root.OpenRoot(part)
		if err != nil {
			return nil, err
		}
		defer func() { _ = next.Close() }()
		opened, err := next.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			return nil, fmt.Errorf("archive directory %q changed while opening", part)
		}
		root = next
	}
	leaf := parts[len(parts)-1]
	info, err := root.Lstat(leaf)
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("archive path %q changed to a symlink", path)
	}
	file, err := root.OpenFile(leaf, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		_ = file.Close()
		return nil, fmt.Errorf("archive path %q changed while opening", path)
	}
	return file, nil
}

// InstallThemes replaces a site's themes with the gzipped tar read from r.
func (a *App) InstallThemes(ctx context.Context, site Site, r io.Reader) error {
	if err := a.asSiteUser(ctx, site, "themes", r, a.Stdout); err != nil {
		return err
	}
	a.logf("Themes of %s replaced", site.ID)
	return nil
}

// DeployThemes swaps themes and restarts while the caller holds the deploy lock.
func (a *App) DeployThemes(ctx context.Context, sites []Site, r io.Reader) error {
	if err := a.replaceDeploymentThemes(ctx, sites, r); err != nil {
		return err
	}
	return a.Restart(ctx, sites)
}

func (a *App) replaceDeploymentThemes(ctx context.Context, sites []Site, r io.Reader) error {
	if len(sites) == 0 || r == nil {
		return errors.New("theme deployment needs named sites and a theme archive")
	}
	if len(sites) == 1 {
		return a.InstallThemes(ctx, sites[0], r)
	}
	// Each site user needs a fresh reader for the same archive.
	file, err := os.CreateTemp("", a.Name+"-themes-upload-*")
	if err != nil {
		return err
	}
	defer func() { _ = file.Close(); _ = os.Remove(file.Name()) }()
	size, err := io.Copy(file, r)
	if err != nil {
		return err
	}
	for _, site := range sites {
		if err := a.InstallThemes(ctx, site, io.NewSectionReader(file, 0, size)); err != nil {
			return err
		}
	}
	return nil
}

// installThemes unpacks the archive beside the themes directory and swaps
// the two, so a broken upload leaves the old themes in place.
func installThemes(themes string, r io.Reader) error {
	parent := filepath.Dir(themes)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	fresh, err := os.MkdirTemp(parent, ".themes-new-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(fresh) }()
	if err := extractTarGz(r, fresh); err != nil {
		return fmt.Errorf("unpacking themes: %w", err)
	}
	if err := os.Chmod(fresh, 0o755); err != nil {
		return err
	}
	old := fresh + ".old"
	if err := os.Rename(themes, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(fresh, themes); err != nil {
		return errors.Join(err, os.Rename(old, themes))
	}
	return os.RemoveAll(old)
}

// extractTarGz unpacks directories and regular files into dir. Anything
// else, and any name that would leave dir, is an error.
func extractTarGz(r io.Reader, dir string) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	tr := tar.NewReader(zr)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if !filepath.IsLocal(header.Name) {
			return fmt.Errorf("unsafe path %q in archive", header.Name)
		}
		target := filepath.Join(dir, header.Name)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) // #nosec G304 -- IsLocal name under a fresh directory
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr) // #nosec G110 -- the operator's own upload
			if err = errors.Join(err, f.Close()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported entry %q in archive", header.Name)
		}
	}
}
