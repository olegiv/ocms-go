// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

// Package dbsnapshot lets the running oCMS server copy its own SQLite
// database for ocmsctl, so that ocmsctl need not open a live database.
// The server keeps a private directory beside the database (mode 0700) for
// its socket and the copies it is sending; a client asks for a copy and
// receives the file over the same connection, so it never names a path for
// the server to write.
package dbsnapshot

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// dirSuffix names the private directory after the database, beside its
	// .ocms-lock; it holds the socket and the copies being sent.
	dirSuffix = ".ocms-copy"
	// socketName is the socket inside it.
	socketName = "socket"
	// copyPrefix names a copy's directory inside it; one a crash left behind
	// is removed when the next server owns the socket.
	copyPrefix = "copy-"
	// request is the one request the protocol knows, with its version.
	request = "copy 1"
	// maxLine bounds a request or a reply header.
	maxLine = 4096
	// maxSocketPath allows for the terminating NUL in the smallest sun_path
	// in use (104 bytes on macOS, 108 on Linux).
	maxSocketPath = 103
	// requestTimeout bounds the wait for a client's request line.
	requestTimeout = 10 * time.Second
	// sendTimeout bounds sending one copy to a client that stopped reading.
	sendTimeout = time.Hour
	// maxWaiting bounds the requests queued behind the copy in progress.
	maxWaiting = 4
)

// ErrNotServing means no process answered at the database's socket: the
// site is not running, or runs a release without in-process copies.
var ErrNotServing = errors.New("no oCMS process serves copies of this database")

// Dir is the private directory of the database at dbPath.
func Dir(dbPath string) string { return dbPath + dirSuffix }

// HasServed reports whether a server has served copies of the database at
// dbPath: its private directory exists. Then a copy that nothing answers for
// is a broken or restarting service, not a release without copies.
func HasServed(dbPath string) bool {
	info, err := os.Lstat(Dir(dbPath))
	if err != nil {
		return false
	}
	return info.IsDir()
}

// SocketPath is the socket's location on disk. Use Copy to reach it even
// when its absolute name is too long for a Unix socket address.
func SocketPath(dbPath string) string { return filepath.Join(Dir(dbPath), socketName) }

// socketAddress gives bind or connect a short name for the same socket.
// Each process can use its own private /tmp (including systemd PrivateTmp).
// Only the link is temporary. The socket and service marker stay beside
// the database, even when two sites use the same database filename.
func socketAddress(path string) (string, func(), error) {
	if len(path) <= maxSocketPath {
		return path, func() {}, nil
	}
	// TMPDIR itself can exceed sun_path on macOS.
	tmp, err := os.MkdirTemp("/tmp", "ocms-copy-")
	if err != nil {
		return "", nil, fmt.Errorf("shorten socket path %s: create a private directory in /tmp: %w", path, err)
	}
	cleanup := func() {
		if err := os.RemoveAll(tmp); err != nil {
			slog.Warn("database copies: temporary link not removed", "dir", tmp, "error", err)
		}
	}
	link := filepath.Join(tmp, "dir")
	if err := os.Symlink(filepath.Dir(path), link); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("shorten socket path %s: create a temporary directory link: %w", path, err)
	}
	return filepath.Join(link, socketName), cleanup, nil
}

// Server answers copy requests for one database until Close.
type Server struct {
	db      *sql.DB
	dbPath  string // for the log
	dir     string
	ln      net.Listener
	ctx     context.Context
	cancel  context.CancelFunc
	one     chan struct{} // one copy at a time
	waiting atomic.Int32  // requests queued behind it
	wg      sync.WaitGroup
	once    sync.Once
}

// Serve starts answering copy requests for db, the database at dbPath. Its
// directory must be this user's own; a socket another server still answers
// at, or one that may not be stale, is refused, never removed.
func Serve(db *sql.DB, dbPath string) (*Server, error) {
	path, err := filepath.Abs(SocketPath(dbPath))
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err := ownDir(dir); err != nil {
		return nil, err
	}
	addr, cleanup, err := socketAddress(path)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	if err := clearStaleSocket(path, addr); err != nil {
		return nil, err
	}
	// The directory is the owner's alone, so nobody else can reach the
	// socket even before the chmod.
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: addr})
	if err != nil {
		return nil, fmt.Errorf("listen for database copies at %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, errors.Join(err, ln.Close())
	}
	// The temporary address is gone by Close. Unlink by the real name.
	ln.SetUnlinkOnClose(false)
	// This server owns the socket now, so no other one is sending a copy.
	removeLeftovers(dir)
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{db: db, dbPath: dbPath, dir: dir, ln: ln, ctx: ctx, cancel: cancel, one: make(chan struct{}, 1)}
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

// ownDir makes dir a directory of this user's alone (0700), refusing a link,
// a file or another user's directory in its place.
func ownDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(stat.Uid) != os.Geteuid() {
		return fmt.Errorf("%s is not a directory of this user's own", dir)
	}
	return os.Chmod(dir, 0o700)
}

// Close stops accepting requests, cancels a copy in progress, waits for the
// connections to end, and removes the socket and the private directory: a
// release without copies that runs on the database next must not look like
// a broken service (HasServed). A server that was killed leaves them; the
// next one cleans up.
func (s *Server) Close() error {
	var err error
	s.once.Do(func() {
		s.cancel()
		path := filepath.Join(s.dir, socketName)
		if unlinkErr := syscall.Unlink(path); unlinkErr != nil && !errors.Is(unlinkErr, fs.ErrNotExist) {
			err = fmt.Errorf("remove socket %s: %w", path, unlinkErr)
		}
		err = errors.Join(err, s.ln.Close())
		s.wg.Wait()
		removeLeftovers(s.dir)
		if rmErr := os.Remove(s.dir); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			err = errors.Join(err, rmErr)
		}
	})
	return err
}

// removeLeftovers removes the copy directories a crashed server left in dir,
// the database's private directory.
// It lists the directory itself: a pattern would read the database's name
// as one, and site[1].db would reach site1.db's copies.
func removeLeftovers(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		slog.Warn("database copies: leftovers not listed", "dir", dir, "error", err)
		return
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), copyPrefix) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if err := os.RemoveAll(path); err != nil {
			slog.Warn("database copies: leftover not removed", "path", path, "error", err)
		}
	}
}

// clearStaleSocket removes a socket the kernel refuses connections to, as a
// server that was killed leaves one. Anything else stays: a live server, or
// a socket it cannot tell about.
func clearStaleSocket(path, addr string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("%s exists and is not a socket", path)
	}
	conn, err := net.DialTimeout("unix", addr, time.Second)
	if err == nil {
		_ = conn.Close() // nothing was sent; the other server only logs a short read
		return fmt.Errorf("another process already serves copies at %s", path)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("cannot tell whether the socket %s is stale: %w", path, err)
	}
	return os.Remove(path)
}

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if s.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			slog.Warn("database copies: accept failed", "error", err)
			select {
			case <-time.After(100 * time.Millisecond):
			case <-s.ctx.Done():
				return
			}
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.handle(conn)
		}()
	}
}

// handle answers one request. The client sends one line and then waits, so
// a read that returns means it hung up (a killed ocmsctl, say): the copy is
// cancelled and its file removed.
func (s *Server) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	// Close ends every connection at once, also one still sending its request.
	closing := context.AfterFunc(s.ctx, func() { _ = conn.Close() })
	defer closing()
	if err := conn.SetReadDeadline(time.Now().Add(requestTimeout)); err != nil {
		return
	}
	r := bufio.NewReaderSize(conn, maxLine)
	line, err := readLine(r)
	if err != nil {
		return
	}
	if line != request {
		reply(conn, fmt.Errorf("unsupported request %q", truncate(line)))
		return
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	go func() {
		_, _ = r.ReadByte()
		cancel()
	}()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if s.waiting.Add(1) > maxWaiting {
		s.waiting.Add(-1)
		reply(conn, errors.New("busy: too many copies are waiting"))
		return
	}
	select {
	case s.one <- struct{}{}:
		s.waiting.Add(-1)
		defer func() { <-s.one }()
	case <-ctx.Done():
		s.waiting.Add(-1)
		return
	}
	if err := s.send(ctx, conn); err != nil && ctx.Err() == nil {
		slog.Warn("database copy failed", "db", s.dbPath, "error", err)
	}
}

// send writes a copy of the database into a new directory inside the private
// one, then sends its size and its bytes.
func (s *Server) send(ctx context.Context, conn net.Conn) error {
	tmp, err := os.MkdirTemp(s.dir, copyPrefix+"*")
	if err != nil {
		reply(conn, err)
		return err
	}
	defer func() {
		if err := os.RemoveAll(tmp); err != nil {
			slog.Warn("database copies: copy not removed", "path", tmp, "error", err)
		}
	}()
	path := filepath.Join(tmp, "copy.db")
	// VACUUM INTO reads one consistent snapshot while writers carry on.
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", path); err != nil {
		err = fmt.Errorf("copy: %w", err)
		reply(conn, err)
		return err
	}
	f, err := os.Open(path) // #nosec G304 -- the file VACUUM INTO just wrote in a directory this call created
	if err != nil {
		reply(conn, err)
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		reply(conn, err)
		return err
	}
	if err := conn.SetWriteDeadline(time.Now().Add(sendTimeout)); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(conn, "ok %d\n", info.Size()); err != nil {
		return err
	}
	_, err = io.Copy(conn, f)
	return err
}

// reply sends an error to the client; its message stays on one line.
func reply(conn net.Conn, err error) {
	message := strings.ReplaceAll(err.Error(), "\n", " ")
	_, _ = fmt.Fprintf(conn, "error %s\n", truncate(message)) // the client may be gone
}

// Copy asks the server of the database at dbPath for a copy and writes it
// to w. An error wrapping ErrNotServing means nothing answered at its
// socket. Cancelling ctx hangs up, which cancels the copy on the server.
func Copy(ctx context.Context, dbPath string, w io.Writer) error {
	path, err := filepath.Abs(SocketPath(dbPath))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotServing, err)
	}
	// A release without a copy service needs no temporary link. Preserve
	// its read-only fallback even if the client cannot write to /tmp.
	if len(path) > maxSocketPath {
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %w", ErrNotServing, err)
		}
	}
	addr, cleanup, err := socketAddress(path)
	if err != nil {
		return err
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", addr)
	cleanup()
	if err != nil {
		err = fmt.Errorf("connect to database copy socket %s: %w", path, err)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
			return fmt.Errorf("%w (%w)", ErrNotServing, err)
		}
		return err
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if _, err := io.WriteString(conn, request+"\n"); err != nil {
		return orCanceled(ctx, err)
	}
	r := bufio.NewReaderSize(conn, maxLine)
	line, err := readLine(r)
	if err != nil {
		return orCanceled(ctx, fmt.Errorf("reading the reply: %w", err))
	}
	if message, ok := strings.CutPrefix(line, "error "); ok {
		return fmt.Errorf("the site could not copy its database: %s", message)
	}
	sizeText, ok := strings.CutPrefix(line, "ok ")
	size, err := strconv.ParseInt(sizeText, 10, 64)
	if !ok || err != nil || size <= 0 {
		return fmt.Errorf("unexpected reply %q", truncate(line))
	}
	n, err := io.Copy(w, io.LimitReader(r, size))
	if err != nil {
		return orCanceled(ctx, err)
	}
	if n != size {
		return orCanceled(ctx, fmt.Errorf("copy cut short: %d of %d bytes", n, size))
	}
	return nil
}

// orCanceled reports a cancellation as such, not as the closed connection it
// causes.
func orCanceled(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// readLine reads one line of at most maxLine bytes, without its newline.
func readLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadSlice('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(line), "\n"), nil
}

func truncate(s string) string {
	const limit = 512
	if len(s) > limit {
		return s[:limit] + "…"
	}
	return s
}
