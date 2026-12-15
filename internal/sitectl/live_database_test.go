// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/olegiv/ocms-go/internal/dbfile"
	"github.com/olegiv/ocms-go/internal/dbsnapshot"
)

// TestLiveDatabaseCopiesGoThroughSnapshotDB: a site's live database is read
// only through snapshotDB, which keeps a second process from writing to it
// (a running site copies itself). The chain has one way in: backupDB and
// snapshotSite call snapshotDB, it alone calls snapshotOnce, which alone
// calls vacuumInto, the one direct copy. openDB opens copies otherwise
// (checkIntegrity a snapshot, Scrub a pulled database on the developer's
// machine), and nothing but openDB calls sql.Open.
func TestLiveDatabaseCopiesGoThroughSnapshotDB(t *testing.T) {
	for name, want := range map[string][]string{
		"vacuumInto":   {"snapshotOnce"},
		"snapshotOnce": {"snapshotDB"},
		"snapshotDB":   {"backupDB", "snapshotSite"},
		"openDB":       {"Scrub", "checkIntegrity", "vacuumInto"},
		"sql.Open":     {"openDB"},
	} {
		if got := callers(t, name); !slices.Equal(got, want) {
			t.Errorf("%s called from %v, want %v", name, got, want)
		}
	}
}

// callers lists the functions of this package (tests aside) that call name:
// a function, a method (a.name) or a package function (pkg.name).
func callers(t *testing.T, name string) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || slices.Contains(found, fn.Name.Name) {
					return true
				}
				if callName(call) == name {
					found = append(found, fn.Name.Name)
				}
				return true
			})
		}
	}
	slices.Sort(found)
	return found
}

// callName is how a call names its function: f, a.f as f, sql.Open as
// "sql.Open".
func callName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		if pkg, ok := fun.X.(*ast.Ident); ok && pkg.Name == "sql" {
			return "sql." + fun.Sel.Name
		}
		return fun.Sel.Name
	}
	return ""
}

// shortSiteDir is a temporary directory short enough for the copy socket
// (t.TempDir can exceed sun_path on macOS).
func shortSiteDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ldb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// liveSiteDB writes a WAL database with rows rows at dir/app.db.
func liveSiteDB(t *testing.T, dir string, rows int) string {
	t.Helper()
	path := filepath.Join(dir, "app.db")
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT)"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < rows; i++ {
		if _, err := db.Exec("INSERT INTO t(v) VALUES ('x')"); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func rowsOf(t *testing.T, path string) int {
	t.Helper()
	db, err := openDB(path, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM t").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// heldUntilCopied records whether the copy was complete before the lock was
// released, and whether the site could have started while it was held.
type heldUntilCopied struct {
	lock        io.Closer
	db, dst     string
	copied      bool
	startDenied bool
}

func (h *heldUntilCopied) Close() error {
	info, err := os.Stat(h.dst)
	if err != nil {
		h.copied = false
	} else {
		h.copied = info.Size() > 0
	}
	start, err := dbfile.Lock(h.db, false) // the site starting
	h.startDenied = errors.Is(err, syscall.EWOULDBLOCK)
	if err == nil {
		_ = start.Close()
	}
	return h.lock.Close()
}

func TestSnapshotDBNeverWritesToARunningSitesDatabase(t *testing.T) {
	ctx := context.Background()
	dir := shortSiteDir(t)
	src := liveSiteDB(t, dir, 7)
	marker := liveSiteDB(t, shortSiteDir(t), 3) // what a running site's own copy holds here
	var stdout, stderr bytes.Buffer
	app := &App{Stdout: &stdout, Stderr: &stderr}
	dst := func(name string) string { return filepath.Join(t.TempDir(), name) }

	t.Run("not running: copied here under its lock", func(t *testing.T) {
		target := dst("stopped.db")
		var held *heldUntilCopied
		app.LockDatabase = func(path string, exclusive bool) (io.Closer, error) {
			if !exclusive {
				t.Error("a stopped site was copied under a shared lock")
			}
			lock, err := dbfile.Lock(path, true)
			if err != nil {
				return nil, err
			}
			held = &heldUntilCopied{lock: lock, db: path, dst: target}
			return held, nil
		}
		app.CopyRunning = func(context.Context, string, io.Writer) error {
			t.Error("asked a site that is not running for its copy")
			return nil
		}
		if err := app.snapshotDB(ctx, src, target); err != nil {
			t.Fatal(err)
		}
		if held == nil || !held.copied || !held.startDenied {
			t.Fatalf("lock released before the copy, or the site could start meanwhile: %+v", held)
		}
		if n := rowsOf(t, target); n != 7 {
			t.Errorf("copy has %d rows, want 7", n)
		}
	})

	// The running site holds its shared lock.
	running, err := dbfile.Lock(src, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = running.Close() }()
	app.LockDatabase = dbfile.Lock

	t.Run("running: the site copies itself", func(t *testing.T) {
		data, err := os.ReadFile(marker)
		if err != nil {
			t.Fatal(err)
		}
		app.CopyRunning = func(_ context.Context, db string, w io.Writer) error {
			if db != src {
				t.Errorf("asked for %s, want %s", db, src)
			}
			_, err := w.Write(data)
			return err
		}
		target := dst("own.db")
		if err := app.snapshotDB(ctx, src, target); err != nil {
			t.Fatal(err)
		}
		if n := rowsOf(t, target); n != 3 {
			t.Errorf("copy has %d rows, want the site's own copy (3), not one read here", n)
		}
	})

	t.Run("running, real copy server", func(t *testing.T) {
		db, err := sql.Open("sqlite", src+"?_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		server, err := dbsnapshot.Serve(db, src)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = server.Close() }()
		app.CopyRunning = func(ctx context.Context, db string, w io.Writer) error {
			err := dbsnapshot.Copy(ctx, db, w)
			if errors.Is(err, dbsnapshot.ErrNotServing) {
				return errors.Join(ErrNoOwnCopy, err)
			}
			return err
		}
		stderr.Reset()
		target := dst("served.db")
		if err := app.snapshotDB(ctx, src, target); err != nil {
			t.Fatal(err)
		}
		if n := rowsOf(t, target); n != 7 || stderr.Len() != 0 {
			t.Errorf("copy has %d rows (want 7), notices %q", n, stderr.String())
		}
	})

	t.Run("running an older release: read-only copy", func(t *testing.T) {
		app.CopyRunning = func(context.Context, string, io.Writer) error {
			return fmt.Errorf("%w: no socket", ErrNoOwnCopy)
		}
		stdout.Reset()
		stderr.Reset()
		target := dst("readonly.db")
		if err := app.snapshotDB(ctx, src, target); err != nil {
			t.Fatal(err)
		}
		if n := rowsOf(t, target); n != 7 {
			t.Errorf("copy has %d rows, want 7", n)
		}
		if !strings.Contains(stderr.String(), "copying it read-only") || stdout.Len() != 0 {
			t.Errorf("notice on stderr %q, stdout %q (a snapshot streams on stdout)", stderr.String(), stdout.String())
		}
	})

	t.Run("a maintenance command holds it alone: nothing copied", func(t *testing.T) {
		maintenance := liveSiteDB(t, shortSiteDir(t), 1)
		alone, err := dbfile.Lock(maintenance, true) // ocms migrate, say
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = alone.Close() }()
		app.CopyRunning = func(context.Context, string, io.Writer) error {
			return fmt.Errorf("%w: no socket", ErrNoOwnCopy)
		}
		target := dst("maintenance.db")
		if err := app.snapshotDB(ctx, maintenance, target); err == nil || !strings.Contains(err.Error(), "maintenance command") {
			t.Fatalf("err = %v, want a refusal naming the maintenance command", err)
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Errorf("copied beside a maintenance command: %v", err)
		}
	})

	t.Run("a failed own copy leaves nothing", func(t *testing.T) {
		app.CopyRunning = func(_ context.Context, _ string, w io.Writer) error {
			_, _ = w.Write([]byte("partial"))
			return errors.New("the site could not copy its database: disk full")
		}
		target := dst("failed.db")
		if err := app.snapshotDB(ctx, src, target); err == nil || !strings.Contains(err.Error(), "disk full") {
			t.Fatalf("err = %v, want the site's error", err)
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Errorf("partial copy left behind: %v", err)
		}
	})

	t.Run("an unexpected lock error copies nothing", func(t *testing.T) {
		app.LockDatabase = func(string, bool) (io.Closer, error) { return nil, syscall.EACCES }
		app.CopyRunning = func(context.Context, string, io.Writer) error {
			t.Error("copied without knowing whether the site runs")
			return nil
		}
		target := dst("denied.db")
		if err := app.snapshotDB(ctx, src, target); err == nil || !strings.Contains(err.Error(), "database lock") {
			t.Fatalf("err = %v, want a lock error", err)
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Errorf("copy made anyway: %v", err)
		}
	})
}

// startUnit starts the site's fake unit and returns its process directory.
func startUnit(t *testing.T, env *testEnv, site Site) string {
	t.Helper()
	if err := env.host.exec(context.Background(), Cmd{Name: "systemctl", Args: []string{"start", env.unit(site.ID)}}); err != nil {
		t.Fatal(err)
	}
	env.host.mu.Lock()
	pid := env.host.pids[env.unit(site.ID)]
	env.host.mu.Unlock()
	return filepath.Join(env.host.proc, strconv.Itoa(pid))
}

const deletedShmMap = "7f1c2a000000-7f1c2a008000 rw-s 00000000 103:01 46006304                   /var/www/site/data/app.db-shm (deleted)\n"

func TestStoppingASiteThatUsesADeletedShmIsRefused(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	site, health := env.addSite(t, "a")
	proc := startUnit(t, env, site)
	maps := filepath.Join(proc, "maps")
	if err := os.WriteFile(maps, []byte("55d0c0000000-55d0c1000000 r-xp 00000000 103:01 123 /opt/app/bin/app\n"+deletedShmMap), 0o644); err != nil {
		t.Fatal(err)
	}
	stops := func() int {
		n := 0
		for _, call := range env.host.systemctlCalls() {
			if strings.HasPrefix(call, "stop ") || strings.HasPrefix(call, "restart ") || strings.HasPrefix(call, "disable ") {
				n++
			}
		}
		return n
	}

	if err := env.Stop(ctx, []Site{site}); err == nil || !strings.Contains(err.Error(), "app.db-shm, which has been deleted") {
		t.Errorf("Stop: %v, want a refusal naming the deleted -shm", err)
	}
	env.out.Reset()
	if err := env.Restart(ctx, []Site{site}); err == nil || !strings.Contains(env.out.String(), "not stopped") {
		t.Errorf("Restart: %v, output:\n%s", err, env.out)
	}
	if err := env.RemoveSite(ctx, site); err == nil || !strings.Contains(err.Error(), "not removed") {
		t.Errorf("RemoveSite: %v, want a refusal", err)
	}
	if _, err := env.Site(site.ID); err != nil {
		t.Errorf("the refused removal unregistered the site: %v", err)
	}

	// The monitor finds it down and does not restart it: it says why, once.
	health.set(false)
	out, _ := runCheck(env, sitesOf(site))
	if !strings.Contains(out, "NEEDS ATTENTION") || !strings.Contains(out, "not restarted") || strings.Contains(out, "restarting (") {
		t.Errorf("first check:\n%s", out)
	}
	if out, _ := runCheck(env, sitesOf(site)); strings.Contains(out, "NEEDS ATTENTION") || strings.Contains(out, "restarting (") {
		t.Errorf("second check repeated itself or restarted:\n%s", out)
	}
	if n := stops(); n != 0 {
		t.Fatalf("%d stop, restart or disable calls despite the refusal: %v", n, env.host.systemctlCalls())
	}

	// Once the process no longer uses a deleted -shm, stopping works.
	if err := os.WriteFile(maps, []byte("55d0c0000000-55d0c1000000 r-xp 00000000 103:01 123 /opt/app/bin/app\n"+liveShmMap), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := env.Stop(ctx, []Site{site}); err != nil {
		t.Fatalf("Stop without a deleted -shm: %v", err)
	}
	if n := stops(); n != 1 {
		t.Errorf("%d stop calls, want 1", n)
	}
}

// TestEveryStopIsGuarded: every systemctl stop, restart, disable or kill in
// this package comes after a usesDeletedShm check in the same function, so
// no ocmsctl command gracefully stops a process that uses a deleted -shm.
func TestEveryStopIsGuarded(t *testing.T) {
	stops := map[string]bool{"stop": true, "restart": true, "disable": true, "kill": true, "try-restart": true, "reload-or-restart": true}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			guard := token.NoPos
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if callName(call) == "usesDeletedShm" && !guard.IsValid() {
					guard = call.Pos()
				}
				verb := systemctlVerb(call)
				if !stops[verb] {
					return true
				}
				found++
				if !guard.IsValid() || guard > call.Pos() {
					t.Errorf("%s: %s runs systemctl %s without a usesDeletedShm check before it", fset.Position(call.Pos()), fn.Name.Name, verb)
				}
				return true
			})
		}
	}
	if found < 4 {
		t.Fatalf("found %d stopping systemctl calls, want at least 4 (Stop, restart, the monitor, removeSite)", found)
	}
}

// systemctlVerb is the verb of a systemctl call made through a.systemctl,
// a.systemctlOutput or a.run(ctx, "systemctl", ...), or "".
func systemctlVerb(call *ast.CallExpr) string {
	literal := func(e ast.Expr) string {
		if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if v, err := strconv.Unquote(lit.Value); err == nil {
				return v
			}
		}
		return ""
	}
	switch callName(call) {
	case "systemctl", "systemctlOutput":
		if len(call.Args) > 1 {
			return literal(call.Args[1])
		}
	case "run":
		if len(call.Args) > 2 && literal(call.Args[1]) == "systemctl" {
			return literal(call.Args[2])
		}
	}
	return ""
}

func TestCopiesOfASiteThatUsesADeletedShmAreRefused(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	site, _ := env.addSite(t, "a")
	if err := os.MkdirAll(filepath.Join(site.Dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	liveSiteDB(t, filepath.Join(site.Dir, "data"), 3)
	maps := filepath.Join(startUnit(t, env, site), "maps")
	if err := os.WriteFile(maps, []byte(deletedShmMap), 0o644); err != nil {
		t.Fatal(err)
	}
	backups := func() int {
		found, _ := filepath.Glob(filepath.Join(site.Dir, "backups", "app_*.db.gz"))
		return len(found)
	}
	if err := env.Backup(ctx, sitesOf(site)); err == nil || !strings.Contains(err.Error(), "database not copied") {
		t.Errorf("Backup: %v, want a refusal", err)
	}
	if err := env.Snapshot(ctx, site); err == nil || !strings.Contains(err.Error(), "database not copied") {
		t.Errorf("Snapshot: %v, want a refusal", err)
	}
	if _, err := env.releaseSnapshot(ctx, site, "r1"); err == nil || !strings.Contains(err.Error(), "database not copied") {
		t.Errorf("releaseSnapshot: %v, want a refusal", err)
	}
	if n := backups(); n != 0 {
		t.Fatalf("%d backups written despite the refusal", n)
	}
	// With its -shm alive, the same site is backed up.
	if err := os.WriteFile(maps, []byte(liveShmMap), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := env.Backup(ctx, sitesOf(site)); err != nil {
		t.Fatalf("Backup with a live -shm: %v", err)
	}
	if n := backups(); n != 1 {
		t.Errorf("%d backups, want 1", n)
	}
}

const liveShmMap = "7f1c2a000000-7f1c2a008000 rw-s 00000000 103:01 46006304                   /var/www/site/data/app.db-shm\n"

// TestSnapshotDBNeverWritesTheDatabase: the copy reads a database that a
// killed process left with its WAL (frames not yet checkpointed) and changes
// neither file; a read-write copy would checkpoint and remove the WAL.
func TestSnapshotDBNeverWritesTheDatabase(t *testing.T) {
	ctx := context.Background()
	live := shortSiteDir(t)
	db, err := sql.Open("sqlite", filepath.Join(live, "app.db")+"?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT)"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if _, err := db.Exec("INSERT INTO t(v) VALUES ('x')"); err != nil {
			t.Fatal(err)
		}
	}
	// The files as a killed process leaves them: copied while still open.
	crashed := shortSiteDir(t)
	for _, name := range []string{"app.db", "app.db-wal"} {
		data, err := os.ReadFile(filepath.Join(live, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(crashed, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	digest := func(name string) string {
		data, err := os.ReadFile(filepath.Join(crashed, name))
		if err != nil {
			return "missing: " + err.Error()
		}
		return fmt.Sprintf("%x", sha256.Sum256(data))
	}
	before := digest("app.db") + digest("app.db-wal")
	app := &App{Stdout: io.Discard, Stderr: io.Discard, LockDatabase: dbfile.Lock}
	dst := filepath.Join(t.TempDir(), "copy.db")
	if err := app.snapshotDB(ctx, filepath.Join(crashed, "app.db"), dst); err != nil {
		t.Fatal(err)
	}
	if n := rowsOf(t, dst); n != 50 {
		t.Errorf("copy has %d rows, want the 50 in the WAL", n)
	}
	if after := digest("app.db") + digest("app.db-wal"); after != before {
		t.Error("the copy changed the database or its WAL")
	}
}

func TestMonitorStillReportsFailedRestartsAfterARefusal(t *testing.T) {
	env := newTestEnv(t)
	site, health := env.addSite(t, "a")
	maps := filepath.Join(startUnit(t, env, site), "maps")
	if err := os.WriteFile(maps, []byte(deletedShmMap), 0o644); err != nil {
		t.Fatal(err)
	}
	health.set(false)
	if out, _ := runCheck(env, sitesOf(site)); !strings.Contains(out, "not restarted") {
		t.Fatalf("refusal not reported:\n%s", out)
	}
	// Repaired by hand, still unhealthy: the restarts run and, when they
	// fail, end in the alert a refusal must not swallow.
	if err := os.WriteFile(maps, []byte(liveShmMap), 0o644); err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for i := 0; i < maxRestarts+1; i++ {
		out, _ := runCheck(env, sitesOf(site))
		all.WriteString(out)
	}
	if !strings.Contains(all.String(), fmt.Sprintf("restarting (%d/%d)", maxRestarts, maxRestarts)) || !strings.Contains(all.String(), "still down after") {
		t.Errorf("restarts or their final alert missing after a refusal:\n%s", all.String())
	}
}

func TestSnapshotsOfADamagedDatabaseFail(t *testing.T) {
	ctx := context.Background()
	dir := shortSiteDir(t)
	src := filepath.Join(dir, "app.db")
	// Damage that VACUUM INTO copies as it is and only the integrity check
	// finds: a NULL in a column the schema now declares NOT NULL.
	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT)",
		"INSERT INTO t(v) VALUES ('x'), (NULL)",
		"PRAGMA writable_schema = ON",
		"UPDATE sqlite_master SET sql = 'CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT NOT NULL)' WHERE name = 't'",
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	app := &App{Stdout: io.Discard, Stderr: io.Discard, LockDatabase: dbfile.Lock}
	var out bytes.Buffer
	err = app.snapshotSite(ctx, dir, src, &out)
	if err == nil || !strings.Contains(err.Error(), "integrity check") {
		t.Fatalf("snapshot of a damaged database: %v, want an integrity check failure", err)
	}
	if out.Len() != 0 {
		t.Errorf("%d bytes of a damaged snapshot written", out.Len())
	}
}

func TestACopyServiceThatDoesNotAnswerIsRetriedThenFails(t *testing.T) {
	ctx := context.Background()
	defer func(d time.Duration) { copyServiceRetry = d }(copyServiceRetry)
	copyServiceRetry = 0
	src := liveSiteDB(t, shortSiteDir(t), 4)
	running, err := dbfile.Lock(src, false)
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	app := &App{Stdout: io.Discard, Stderr: io.Discard, LockDatabase: dbfile.Lock,
		CopyRunning: func(context.Context, string, io.Writer) error {
			asked++
			return fmt.Errorf("%w: no socket", ErrCopyServiceDown)
		}}
	dst := filepath.Join(t.TempDir(), "down.db")
	if err := app.snapshotDB(ctx, src, dst); !errors.Is(err, ErrCopyServiceDown) || asked != 2 {
		t.Fatalf("err = %v after %d requests, want ErrCopyServiceDown after 2", err, asked)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Errorf("copied anyway: %v", err)
	}

	// The site was stopping: on the second try it has stopped, and the copy
	// is made here under its lock.
	asked = 0
	app.CopyRunning = func(context.Context, string, io.Writer) error {
		asked++
		_ = running.Close() // it stops
		return fmt.Errorf("%w: no socket", ErrCopyServiceDown)
	}
	dst = filepath.Join(t.TempDir(), "stopped.db")
	if err := app.snapshotDB(ctx, src, dst); err != nil || asked != 1 {
		t.Fatalf("err = %v after %d requests, want a copy after 1", err, asked)
	}
	if n := rowsOf(t, dst); n != 4 {
		t.Errorf("copy has %d rows, want 4", n)
	}
}

// failingWriter is a terminal that went away.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, syscall.EPIPE }

// TestChildDiagnosticsOnAClosedTerminalDoNotFailIt: a site-user child that
// succeeds while its diagnostics cannot reach the operator's terminal (a
// dropped ssh session) is a success, not a failed backup.
func TestChildDiagnosticsOnAClosedTerminalDoNotFailIt(t *testing.T) {
	root := t.TempDir()
	ctl := filepath.Join(root, "bin", "appctl")
	if err := os.MkdirAll(filepath.Dir(ctl), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ctl, []byte("#!/bin/sh\necho 'a notice for the operator' >&2\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	app := &App{Name: "app", Root: root, Stdout: io.Discard, Stderr: failingWriter{}, Exec: RunCmd}
	if err := app.siteUserChild(context.Background(), Site{ID: "a", Dir: t.TempDir()}, "backup", nil, nil, io.Discard); err != nil {
		t.Fatalf("a successful child reported as failed: %v", err)
	}
}
