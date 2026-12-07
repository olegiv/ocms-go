// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"syscall"

	"github.com/olegiv/ocms-go/internal/dbfile"
	"github.com/olegiv/ocms-go/internal/store"
)

// migrateCommands are the goose commands `ocms migrate` runs.
var migrateCommands = []string{"up", "down", "status", "version"}

// runMigrate runs the database migrations without starting the server. It
// knows the Go migrations, which the goose CLI does not: run against a
// database that has applied one, `goose down` fails, and `goose up` can apply
// newer SQL migrations first, leaving the Go migration to run out of order.
// The Makefile's migrate targets use it. Like
// serve, it reads .env or the file OCMS_ENV_FILE names, so it migrates the
// database the server opens unless -db names another. Only up creates a
// database: the other commands refuse a path where there is none, which a
// mistyped path would otherwise become.
func runMigrate(args []string) error {
	if err := loadEnvFile(); err != nil {
		return err
	}
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	dbPath := dbPathFlag(fs)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(os.Stderr, "Usage: ocms migrate [options] %s\n\n", strings.Join(migrateCommands, "|"))
		_, _ = fmt.Fprintf(os.Stderr, "Run the database migrations without starting the server.\n\n")
		_, _ = fmt.Fprintf(os.Stderr, "Options:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 1 || !slices.Contains(migrateCommands, fs.Arg(0)) {
		fs.Usage()
		return fmt.Errorf("migrate takes one command: %s", strings.Join(migrateCommands, ", "))
	}
	command := fs.Arg(0)
	if command != "up" {
		if err := requireDatabase(*dbPath, command); err != nil {
			return err
		}
	}
	slog.Info("running migrations", "command", command, "db", *dbPath)
	lock, err := lockDatabaseAlone(*dbPath, "migrate")
	if err != nil {
		return err
	}
	if lock != nil {
		defer func() { _ = lock.Close() }()
	}
	db, err := store.NewDB(*dbPath)
	if err != nil {
		return fmt.Errorf("opening %s: %w", *dbPath, err)
	}
	defer func() { _ = db.Close() }()
	return store.RunMigrationCommand(context.Background(), db, command)
}

// dbPathFlag registers the -db flag of a command that works on the server's
// database without starting it.
func dbPathFlag(fs *flag.FlagSet) *string {
	defaultPath := os.Getenv("OCMS_DB_PATH")
	if defaultPath == "" {
		defaultPath = "./data/ocms.db"
	}
	return fs.String("db", defaultPath, "SQLite database path; OCMS_DB_PATH from the environment or env file, else ./data/ocms.db")
}

// requireDatabase refuses a path where there is no database, which a
// mistyped path would otherwise become. purpose names what was to be done.
func requireDatabase(dbPath, purpose string) error {
	target := dbPath
	if path, ok := dbfile.Path(target); ok {
		target = path // a file: URI names its file without the scheme and query
	}
	if _, err := os.Stat(target); err != nil {
		return fmt.Errorf("no database to %s at %s: %w", purpose, dbPath, err)
	}
	return nil
}

// lockDatabaseAlone holds the database at dbPath alone for command, which
// opens it itself: it refuses while a server (the site, or a dev server)
// uses it, so no two processes open a live database
// (TestDatabaseCommandsRefuseWhileTheServerRuns). The flock keeps out the
// releases that take it; the SQLite lock check, every other process,
// releases before v0.33.0 included.
func lockDatabaseAlone(dbPath, command string) (io.Closer, error) {
	stop := fmt.Sprintf("%s: %s is in use by a running oCMS server or another program: stop the site (or the dev server) first", command, dbPath)
	path, ok := dbfile.Path(dbPath)
	if !ok {
		return nil, nil // an in-memory database: nothing to share
	}
	lock, err := dbfile.Lock(path, true)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, fmt.Errorf("%s: %w", stop, err)
	}
	if err != nil {
		return nil, fmt.Errorf("locking database: %w", err)
	}
	open, err := dbfile.OpenBySQLite(path)
	if err == nil && open {
		err = errors.New(stop)
	}
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	return lock, nil
}
