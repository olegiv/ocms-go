// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package dbsnapshot

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// ReportDiagnostics checks a structurally sound, read-only snapshot.
// Keep the recovery copy even when checks fail. Report aggregates only,
// without row keys, paths, data or raw SQLite errors.
func ReportDiagnostics(ctx context.Context, db *sql.DB, stderr io.Writer) {
	var details strings.Builder
	foreign, err := snapshotForeignKeys(ctx, db, &details)
	if err != nil {
		foreign = "foreign_keys=unavailable affected_rows=unknown"
	}
	missing, err := snapshotTranslations(ctx, db, &details)
	translations := strconv.Itoa(missing)
	if err != nil {
		translations = "unavailable"
	}
	_, _ = fmt.Fprintf(stderr, "SQLite snapshot integrity=ok %s missing_translation_links=%s\n%s", foreign, translations, details.String())
}

var snapshotSchemaName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)

// Count a row once across all its failing keys. SQLite returns NULL instead
// of a rowid for WITHOUT ROWID tables. If multiple keys fail on such a table,
// their overlap cannot be recovered from the pragma.
func snapshotForeignKeys(ctx context.Context, db *sql.DB, details *strings.Builder) (string, error) {
	rows, err := db.QueryContext(ctx, `
		WITH violations AS (
			SELECT "table" AS child, rowid AS rid, parent, fkid,
		           row_number() OVER (PARTITION BY "table", rowid ORDER BY fkid) AS ordinal
			FROM pragma_foreign_key_check
		)
		SELECT v.child, f."from", v.parent, count(*),
		       count(*) FILTER (WHERE v.ordinal = 1 OR v.rid IS NULL), max(v.rid IS NULL)
		FROM violations v LEFT JOIN pragma_foreign_key_list(v.child) f ON f.id = v.fkid AND f.seq = 0
		GROUP BY v.child, v.fkid, v.parent
		ORDER BY v.child, v.fkid`)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	var total, affected int64
	var previous string
	unknown := false
	for rows.Next() {
		var table, column, parent string
		var count, distinct int64
		var noRowID bool
		if err := rows.Scan(&table, &column, &parent, &count, &distinct, &noRowID); err != nil {
			return "", err
		}
		total += count
		affected += distinct
		if noRowID && previous == table {
			unknown = true
		}
		previous = table
		if snapshotSchemaName.MatchString(table) && snapshotSchemaName.MatchString(column) && snapshotSchemaName.MatchString(parent) {
			fmt.Fprintf(details, "warning: foreign key %s.%s -> %s violations=%d\n", table, column, parent, count)
		} else {
			fmt.Fprintf(details, "warning: foreign key (unnamed relationship) violations=%d\n", count)
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	count := strconv.FormatInt(affected, 10)
	if unknown {
		count = "unknown"
	}
	return fmt.Sprintf("foreign_keys=%d affected_rows=%s", total, count), nil
}

func snapshotTranslations(ctx context.Context, db *sql.DB, details *strings.Builder) (int, error) {
	var exists bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='translations')").Scan(&exists); err != nil || !exists {
		return 0, err
	}
	total := 0
	// Only fixed schema names enter the query. Count a broken link once,
	// including when neither end of the link exists.
	for _, entity := range []struct{ kind, table string }{
		{"page", "pages"}, {"form", "forms"}, {"tag", "tags"}, {"category", "categories"},
	} {
		var n int
		query := `SELECT count(*) FROM translations t WHERE t.entity_type=? AND (
		    NOT EXISTS (SELECT 1 FROM ` + entity.table + ` WHERE id=t.entity_id) OR
		    NOT EXISTS (SELECT 1 FROM ` + entity.table + ` WHERE id=t.translation_id))`
		if err := db.QueryRowContext(ctx, query, entity.kind).Scan(&n); err != nil {
			return 0, err
		}
		if n > 0 {
			fmt.Fprintf(details, "warning: translation %s missing_links=%d\n", entity.kind, n)
			total += n
		}
	}
	return total, nil
}
