// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package dbsnapshot

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// shortDir is a temporary directory short enough for a Unix socket path
// (t.TempDir can exceed sun_path on macOS).
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dbs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// liveDB opens a WAL database at dir/ocms.db as the server does, with rows.
func liveDB(t *testing.T, dir string, rows int) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(dir, "ocms.db")
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec("CREATE TABLE t(id INTEGER PRIMARY KEY AUTOINCREMENT, v BLOB)"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < rows; i++ {
		if _, err := db.Exec("INSERT INTO t(v) VALUES (randomblob(512))"); err != nil {
			t.Fatal(err)
		}
	}
	return db, path
}

func serve(t *testing.T, db *sql.DB, path string) *Server {
	t.Helper()
	s, err := Serve(db, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// rowsIn opens a received copy and counts its rows after an integrity check.
func rowsIn(t *testing.T, data []byte) int {
	t.Helper()
	path := filepath.Join(t.TempDir(), "copy.db")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var check string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&check); err != nil || check != "ok" {
		t.Fatalf("copy integrity: %q, %v", check, err)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM t").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func leftovers(t *testing.T, dir string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(Dir(filepath.Join(dir, "ocms.db")), copyPrefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// noLeftovers waits for the server to remove its copy: it does so after
// its last write, which can come just after the client has everything.
func noLeftovers(t *testing.T, dir, when string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for len(leftovers(t, dir)) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("copy files left %s: %v", when, leftovers(t, dir))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCopyIsTheLiveDatabaseWhileWritesGoOn(t *testing.T) {
	dir := shortDir(t)
	db, path := liveDB(t, dir, 500)
	serve(t, db, path)

	ctx, stop := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var writeErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ctx.Err() == nil {
			if _, err := db.Exec("INSERT INTO t(v) VALUES (randomblob(512))"); err != nil {
				writeErr = err
				return
			}
		}
	}()
	var buf bytes.Buffer
	err := Copy(context.Background(), path, &buf)
	stop()
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if writeErr != nil {
		t.Fatalf("a write failed during the copy: %v", writeErr)
	}
	if n := rowsIn(t, buf.Bytes()); n < 500 {
		t.Fatalf("copy has %d rows, want at least 500", n)
	}
	noLeftovers(t, dir, "behind")
}

func TestSocketIsOwnerOnly(t *testing.T) {
	dir := shortDir(t)
	db, path := liveDB(t, dir, 1)
	serve(t, db, path)
	info, err := os.Lstat(SocketPath(path))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 || info.Mode().Type() != os.ModeSocket {
		t.Fatalf("socket mode %v, want an owner-only socket", info.Mode())
	}
}

func TestCopyWithoutServerIsNotServing(t *testing.T) {
	dir := shortDir(t)
	path := filepath.Join(dir, "ocms.db")
	if err := Copy(context.Background(), path, io.Discard); !errors.Is(err, ErrNotServing) {
		t.Fatalf("no socket: %v, want ErrNotServing", err)
	}
	// A killed server leaves its socket file behind.
	if err := os.Mkdir(Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", SocketPath(path))
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close()
	if err := Copy(context.Background(), path, io.Discard); !errors.Is(err, ErrNotServing) {
		t.Fatalf("stale socket: %v, want ErrNotServing", err)
	}
}

func TestServeReplacesAStaleSocketOnly(t *testing.T) {
	dir := shortDir(t)
	db, path := liveDB(t, dir, 3)
	if err := os.Mkdir(Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", SocketPath(path))
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close()
	serve(t, db, path)
	var buf bytes.Buffer
	if err := Copy(context.Background(), path, &buf); err != nil {
		t.Fatalf("after replacing a stale socket: %v", err)
	}

	// A second server for the same database refuses while the first answers.
	if s, err := Serve(db, path); err == nil {
		_ = s.Close()
		t.Fatal("a second server replaced a live one")
	}

	// A regular file in the socket's place is not removed.
	other := filepath.Join(shortDir(t), "ocms.db")
	if err := os.Mkdir(Dir(other), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(SocketPath(other), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := Serve(db, other); err == nil {
		_ = s.Close()
		t.Fatal("served over a regular file")
	}
	if data, err := os.ReadFile(SocketPath(other)); err != nil || string(data) != "keep" {
		t.Fatalf("regular file changed: %q, %v", data, err)
	}
}

func TestServeRemovesLeftoversAndRefusesALongPath(t *testing.T) {
	dir := shortDir(t)
	db, path := liveDB(t, dir, 1)
	left := filepath.Join(Dir(path), copyPrefix+"crashed")
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(left, "copy.db"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	serve(t, db, path)
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Fatalf("leftover still there: %v", err)
	}

	long := filepath.Join(dir, strings.Repeat("d", 120), "ocms.db")
	if s, err := Serve(db, long); err == nil || !strings.Contains(err.Error(), "too long") {
		if s != nil {
			_ = s.Close()
		}
		t.Fatalf("long socket path: %v, want a refusal", err)
	}
	// No server can listen there, so a client finds none, rather than
	// failing on the path.
	if err := Copy(context.Background(), long, io.Discard); !errors.Is(err, ErrNotServing) {
		t.Fatalf("Copy at a long socket path: %v, want ErrNotServing", err)
	}
}

func TestUnsupportedRequestIsRefused(t *testing.T) {
	dir := shortDir(t)
	db, path := liveDB(t, dir, 1)
	serve(t, db, path)
	conn, err := net.Dial("unix", SocketPath(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "copy 2\n"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "error unsupported request") {
		t.Fatalf("reply %q, %v", line, err)
	}
}

func TestCloseRemovesTheSocket(t *testing.T) {
	dir := shortDir(t)
	db, path := liveDB(t, dir, 1)
	s, err := Serve(db, path)
	if err != nil {
		t.Fatal(err)
	}
	if !HasServed(path) {
		t.Error("missing private directory while serving")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(SocketPath(path)); !os.IsNotExist(err) {
		t.Fatalf("socket after Close: %v", err)
	}
	// Nor the private directory: a release without copies that runs on the
	// database next is not taken for a broken service.
	if HasServed(path) {
		t.Fatal("the private directory outlived Close")
	}
	if err := Copy(context.Background(), path, io.Discard); !errors.Is(err, ErrNotServing) {
		t.Fatalf("after Close: %v, want ErrNotServing", err)
	}
}

// blockingWriter takes the first write and then blocks until released.
type blockingWriter struct {
	got     chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.got) })
	<-w.release
	return 0, errors.New("released")
}

func TestHangingUpCancelsTheCopyAndLeavesNothing(t *testing.T) {
	dir := shortDir(t)
	db, path := liveDB(t, dir, 20000) // about 12 MB: the copy is still being sent
	serve(t, db, path)
	w := &blockingWriter{got: make(chan struct{}), release: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Copy(ctx, path, w) }()
	select {
	case <-w.got:
	case <-time.After(30 * time.Second):
		t.Fatal("no data arrived")
	}
	cancel()
	close(w.release)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Copy after cancel: %v, want context.Canceled", err)
	}
	noLeftovers(t, dir, "after the client hung up")
	// The server answers the next request.
	var buf bytes.Buffer
	if err := Copy(context.Background(), path, &buf); err != nil {
		t.Fatalf("next copy: %v", err)
	}
}

// TestServeTouchesOnlyItsOwnDirectory: a database whose own name looks like
// a copy is never cleaned up, and a link, a file or a directory of another
// user in the private directory's place is refused (Codex review: the
// startup cleanup could unlink the live database).
func TestServeTouchesOnlyItsOwnDirectory(t *testing.T) {
	dir := shortDir(t)
	path := filepath.Join(dir, ".ocms-copy-main.db")
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("CREATE TABLE t(id INTEGER PRIMARY KEY, v BLOB); INSERT INTO t(v) VALUES (x'00')"); err != nil {
		t.Fatal(err)
	}
	serve(t, db, path)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the database is gone: %v", err)
	}
	var buf bytes.Buffer
	if err := Copy(context.Background(), path, &buf); err != nil || rowsIn(t, buf.Bytes()) != 1 {
		t.Fatalf("copy of a database named like a copy: %v", err)
	}

	// A name a pattern would misread reaches only its own directory.
	other := filepath.Join(dir, "site1.db")
	busy := filepath.Join(Dir(other), copyPrefix+"in-progress")
	if err := os.MkdirAll(busy, 0o700); err != nil {
		t.Fatal(err)
	}
	patterned := filepath.Join(dir, "site[1].db")
	pdb, err := sql.Open("sqlite", patterned)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pdb.Close() }()
	serve(t, pdb, patterned)
	if _, err := os.Stat(busy); err != nil {
		t.Fatalf("another database's copy was removed: %v", err)
	}

	link := filepath.Join(shortDir(t), "ocms.db")
	if err := os.Symlink(t.TempDir(), Dir(link)); err != nil {
		t.Fatal(err)
	}
	if s, err := Serve(db, link); err == nil {
		_ = s.Close()
		t.Fatal("served from a linked directory")
	}
}

func TestBusyAndClosingAreBounded(t *testing.T) {
	dir := shortDir(t)
	db, path := liveDB(t, dir, 1)
	s := serve(t, db, path)

	// More waiting requests than allowed: the extra ones are refused at once.
	s.one <- struct{}{} // a copy in progress
	var conns []net.Conn
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()
	busy := 0
	for i := 0; i < maxWaiting+2; i++ {
		c, err := net.Dial("unix", SocketPath(path))
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		if _, err := io.WriteString(c, request+"\n"); err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		if line, _ := bufio.NewReader(c).ReadString('\n'); strings.HasPrefix(line, "error busy") {
			busy++
		}
	}
	if busy != 2 {
		t.Errorf("%d requests refused as busy, want 2", busy)
	}
	<-s.one

	// An idle connection does not hold up Close.
	idle, err := net.Dial("unix", SocketPath(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idle.Close() }()
	start := time.Now()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited > 2*time.Second {
		t.Errorf("Close waited %v for an idle connection", waited)
	}
}

// TestCopyRejectsAShortCopy: a copy that ends before the size the server
// announced is an error, not a truncated database.
func TestCopyRejectsAShortCopy(t *testing.T) {
	dir := shortDir(t)
	path := filepath.Join(dir, "ocms.db")
	if err := os.Mkdir(Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", SocketPath(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = bufio.NewReader(conn).ReadString('\n')
		_, _ = io.WriteString(conn, "ok 100\n0123456789")
	}()
	var buf bytes.Buffer
	if err := Copy(context.Background(), path, &buf); err == nil || !strings.Contains(err.Error(), "cut short") {
		t.Fatalf("short copy: %v, want an error", err)
	}
}
