// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/olegiv/ocms-go/internal/dbsnapshot"
)

func TestSnapshotDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name               string
		foreign, endpoints bool
	}{
		{"clean", false, false},
		{"foreign", true, false},
		{"endpoints", false, true},
		{"mixed", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			env.SnapshotDiagnostics = dbsnapshot.ReportDiagnostics
			site, _ := env.addSite(t, "example")
			src := createSiteDB(t, site)
			db, err := sql.Open("sqlite", src)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			db.SetMaxOpenConns(1)
			exec := func(stmt string) {
				t.Helper()
				if _, err := db.ExecContext(t.Context(), stmt); err != nil {
					t.Fatal(err)
				}
			}
			exec(`PRAGMA foreign_keys=OFF;
				CREATE TABLE users(id INTEGER PRIMARY KEY);
				CREATE TABLE events(id INTEGER PRIMARY KEY, message TEXT, user_id INTEGER REFERENCES users(id), editor_id INTEGER REFERENCES users(id));
				CREATE TABLE forms(id INTEGER PRIMARY KEY);
				CREATE TABLE tags(id INTEGER PRIMARY KEY);
				CREATE TABLE categories(id INTEGER PRIMARY KEY);
				CREATE TABLE translations(entity_type TEXT, entity_id INTEGER, translation_id INTEGER);
				INSERT INTO forms VALUES(1),(2);
				INSERT INTO tags VALUES(1);
				INSERT INTO categories VALUES(1);
				INSERT INTO translations VALUES('form',1,2);`)
			references, links := 0, 1
			wantFK := "foreign_keys=0 affected_rows=0"
			wantLinks := "missing_translation_links=0"
			if tc.foreign {
				exec(`INSERT INTO events VALUES (12345,'private message',23456,34567),(45678,'private message',23456,NULL);`)
				references = 3
				wantFK = "foreign_keys=3 affected_rows=2"
			}
			if tc.endpoints {
				exec(`INSERT INTO translations VALUES ('page',1,12345),('form',23456,34567),('tag',45678,1),('category',1,12345);`)
				links += 4
				wantLinks = "missing_translation_links=4"
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			var stderr, stream bytes.Buffer
			env.Stderr = &stderr
			env.Stdout = &stream
			check := func(archive string) {
				t.Helper()
				got := stderr.String()
				for _, part := range []string{"integrity=ok", wantFK, wantLinks} {
					if !strings.Contains(got, part) {
						t.Errorf("missing %q in %q", part, got)
					}
				}
				if tc.foreign {
					for _, part := range []string{"events.user_id -> users violations=2", "events.editor_id -> users violations=1"} {
						if !strings.Contains(got, part) {
							t.Errorf("missing %q in %q", part, got)
						}
					}
				}
				if tc.endpoints {
					for _, kind := range []string{"page", "form", "tag", "category"} {
						if !strings.Contains(got, "translation "+kind+" missing_links=1") {
							t.Errorf("missing %s in %q", kind, got)
						}
					}
				}
				for _, private := range []string{"private message", "12345", "23456", "34567", "45678", site.Dir, ".db", "backups"} {
					if strings.Contains(got, private) {
						t.Errorf("snapshot details leaked: %q", got)
					}
				}
				restored := filepath.Join(t.TempDir(), "restored.db")
				if err := gunzipFile(archive, restored); err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{src, restored} {
					if n := queryInt(t, path, "SELECT count(*) FROM pragma_foreign_key_check"); n != references {
						t.Fatalf("foreign keys %d, want %d", n, references)
					}
					if n := queryInt(t, path, "SELECT count(*) FROM translations"); n != links {
						t.Fatalf("translations %d, want %d", n, links)
					}
				}
				stderr.Reset()
			}
			if err := env.Snapshot(t.Context(), site); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(t.TempDir(), "stream.db.gz")
			if err := os.WriteFile(file, stream.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			check(file)
			if tc.name == "mixed" {
				path, err := env.releaseSnapshot(t.Context(), site, "test")
				if err != nil {
					t.Fatal(err)
				}
				check(path)
				nightly := filepath.Join(t.TempDir(), "nightly.db.gz")
				if err := env.backupDB(t.Context(), src, nightly); err != nil {
					t.Fatal(err)
				}
				check(nightly)
			}
		})
	}
}

func TestSnapshotDiagnosticsIncompleteCounts(t *testing.T) {
	// Two failing references to the same WITHOUT ROWID row cannot be
	// distinguished from failures in separate rows. An incompatible
	// translation schema must not be reported as clean either.
	src := filepath.Join(t.TempDir(), "partial.db")
	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), `PRAGMA foreign_keys=OFF;
		CREATE TABLE users(id INTEGER PRIMARY KEY);
		CREATE TABLE items(key TEXT PRIMARY KEY, owner INTEGER REFERENCES users(id),
			editor INTEGER REFERENCES users(id)) WITHOUT ROWID;
		INSERT INTO items VALUES('private key',1,2);
		CREATE TABLE translations(private_column INTEGER);`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	app := App{Stderr: &stderr, SnapshotDiagnostics: dbsnapshot.ReportDiagnostics}
	if err := app.checkIntegrity(t.Context(), src); err != nil {
		t.Fatal(err)
	}
	if got := stderr.String(); !strings.Contains(got, "foreign_keys=2 affected_rows=unknown missing_translation_links=unavailable") ||
		strings.Contains(got, "private") || strings.Contains(got, src) {
		t.Fatalf("incomplete report: %q", got)
	}
}
