// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package dbfile

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// SQLite's unix VFS read-locks this byte range of the database file for as
// long as a connection holds a SHARED lock, which in WAL mode is as long as
// the connection is open (PENDING_BYTE + 2, SHARED_SIZE bytes).
const (
	sqlitePendingByte = 0x40000000
	sqliteSharedFirst = sqlitePendingByte + 2
	sqliteSharedSize  = 510
)

// OpenBySQLite reports whether another process has the database at path
// open through SQLite at this moment: it holds SQLite's shared lock on the
// file. Unlike the .ocms-lock flock, it sees releases and programs that take
// no flock. It reads the file's locks without opening it through SQLite and
// without locking it; the caller must not have it open through SQLite yet
// (closing this file drops the calling process's own locks on it).
func OpenBySQLite(path string) (bool, error) {
	f, err := os.Open(path) // #nosec G304 -- the database the caller names; only its locks are read
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	lock := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0, Start: sqliteSharedFirst, Len: sqliteSharedSize}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lock); err != nil {
		return false, err
	}
	return lock.Type != syscall.F_UNLCK, nil
}
