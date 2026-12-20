// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"database/sql"
	"fmt"
	"slices"
	"testing"
	"time"
)

func blogIDs(posts []Page) []int64 {
	ids := make([]int64, len(posts))
	for i, p := range posts {
		ids[i] = p.ID
	}
	return ids
}

func TestBlogEligibility(t *testing.T) {
	db, cleanup, ctx, q := testSetup(t)
	defer cleanup()
	author := createTestUser(t, q, ctx, "blog@example.test")
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	add := func(id int64, lang, status, kind string, excluded int, stamp any) {
		t.Helper()
		_, err := db.ExecContext(ctx, "INSERT INTO pages (id,slug,title,status,author_id,language_code,page_type,exclude_from_lists,published_at) VALUES (?,?,?,?,?,?,?,?,?)",
			id, fmt.Sprintf("item-%d", id), "Article", status, author.ID, lang, kind, excluded, stamp)
		if err != nil {
			t.Fatal(err)
		}
	}
	add(202, "en", "published", "post", 0, nil)
	add(203, "en", "published", "post", 0, at.Add(-time.Hour))
	add(204, "en", "published", "post", 0, at.Add(-time.Nanosecond))
	add(205, "en", "published", "post", 0, at.In(time.FixedZone("UTC+1", 3600)))
	add(206, "en", "published", "post", 0, at.Add(time.Nanosecond))
	add(207, "ru", "published", "post", 0, at)
	add(208, "en", "draft", "post", 0, at)
	add(209, "en", "published", "page", 0, at)
	add(210, "en", "published", "post", 1, at)
	add(211, "en", "published", "post", 0, "2026-12-19 10:00:00")
	for _, tc := range []struct {
		name, lang string
		cutoff     time.Time
		want       []int64
	}{
		{"before", "en", at.Add(-time.Nanosecond), []int64{204, 203, 202}},
		{"exact", "en", at, []int64{211, 205, 204, 203, 202}},
		{"after", "en", at.Add(time.Nanosecond), []int64{206, 211, 205, 204, 203, 202}},
		{"all languages", "", at.In(time.FixedZone("UTC-1", -3600)), []int64{211, 207, 205, 204, 203, 202}},
		{"only future", "ru", at.Add(-time.Nanosecond), nil},
		{"year one", "en", time.Time{}, []int64{202}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for p := int64(1); p <= 4; p++ {
				got, err := ReadBlogPage(ctx, db, tc.lang, tc.cutoff, p, 2)
				if err != nil {
					t.Fatal(err)
				}
				n := len(tc.want)
				start := min(n, int(p-1)*2)
				want := tc.want[start:min(n, start+2)]
				if ids := blogIDs(got.Posts); got.Total != int64(n) || !slices.Equal(ids, want) {
					t.Errorf("page %d: got %v of %d, want %v of %d", p, ids, got.Total, want, n)
				}
				if ids := blogIDs(got.Recent); !slices.Equal(ids, tc.want[:min(n, 5)]) {
					t.Errorf("page %d: wrong sidebar %v", p, ids)
				}
			}
		})
	}
	for _, args := range [][2]int64{{0, 10}, {-1, 10}, {1, 0}, {1, -1}} {
		if _, err := ReadBlogPage(ctx, db, "en", at, args[0], args[1]); err == nil {
			t.Errorf("accepted page and size %v", args)
		}
	}
}

func TestBlogReadSnapshot(t *testing.T) {
	db, cleanup, ctx, q := testSetup(t)
	defer cleanup()
	author := createTestUser(t, q, ctx, "blog@example.test")
	publish := func(id int64) {
		t.Helper()
		if _, err := db.ExecContext(ctx, "INSERT INTO pages (id,slug,title,status,author_id,language_code,page_type) VALUES (?,?,'Post','published',?,'en','post')", id, fmt.Sprintf("post-%d", id), author.ID); err != nil {
			t.Fatal(err)
		}
	}
	publish(1)
	publish(2)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	snapshot := q.WithTx(tx)
	at := time.Now()
	first, err := snapshot.blogPage(ctx, "en", at, 1, 1)
	if err != nil || !slices.Equal(blogIDs(first.Posts), []int64{2}) {
		t.Fatalf("first page %v, %v", blogIDs(first.Posts), err)
	}
	publish(3)
	second, err := snapshot.blogPage(ctx, "en", at, 2, 1)
	if err != nil || second.Total != 2 || !slices.Equal(blogIDs(second.Posts), []int64{1}) || !slices.Equal(blogIDs(second.Recent), []int64{2, 1}) {
		t.Fatalf("pinned page %v, recent %v, total %d, %v", blogIDs(second.Posts), blogIDs(second.Recent), second.Total, err)
	}
	fresh, err := ReadBlogPage(ctx, db, "en", at, 1, 1)
	if err != nil || fresh.Total != 3 || !slices.Equal(blogIDs(fresh.Posts), []int64{3}) {
		t.Fatalf("fresh page %v of %d, %v", blogIDs(fresh.Posts), fresh.Total, err)
	}
}
