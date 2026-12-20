// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type blogReferenceCase struct {
	Name       string
	Page, Size int64
	IDs        []int64
}

// Keys are [signed ID, dated flag, Unix seconds, nanoseconds]. These inputs
// have already passed the visibility filter. TestBlogEligibility tests that step.
type blogReferenceSet struct {
	Keys  [][4]int64
	Cases []blogReferenceCase
}

// TestBlogRattleReference runs without a compiler or VM in ordinary Go CI.
// OCMS_RATTLE_FEED additionally runs the original checked CLI on each input.
func TestBlogRattleReference(t *testing.T) {
	data, err := os.ReadFile("testdata/blog_rattle.json")
	if err != nil {
		t.Fatal(err)
	}
	var sets []blogReferenceSet
	if err := json.Unmarshal(data, &sets); err != nil {
		t.Fatal(err)
	}
	db, cleanup, ctx, q := testSetup(t)
	defer cleanup()
	author := createTestUser(t, q, ctx, "blog@example.test")
	feed := os.Getenv("OCMS_RATTLE_FEED")
	cutoff := time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)
	tested := 0
	for _, set := range sets {
		if _, err := db.ExecContext(ctx, "DELETE FROM pages"); err != nil {
			t.Fatal(err)
		}
		for _, key := range set.Keys {
			_, err := db.ExecContext(ctx,
				"INSERT INTO pages (id,slug,title,status,author_id,page_type,language_code,published_at) "+
					"VALUES (?,?,'Reference post','published',?,'post','en',?)",
				key[0], "post-"+strconv.FormatInt(key[0], 10), author.ID, blogReferenceTime(key))
			if err != nil {
				t.Fatalf("insert %v: %v", key, err)
			}
		}
		for _, tc := range set.Cases {
			if feed != "" {
				checkRattleReply(t, feed, set.Keys, tc)
			}
			got, err := ReadBlogPage(ctx, db, "en", cutoff, tc.Page, tc.Size)
			if err != nil {
				t.Fatalf("%s: %v", tc.Name, err)
			}
			if ids := blogIDs(got.Posts); got.Total != int64(len(set.Keys)) || !slices.Equal(ids, tc.IDs) {
				t.Errorf("%s: SQLite %v of %d, Rattle %v of %d", tc.Name, ids, got.Total, tc.IDs, len(set.Keys))
			}
			// A first page large enough for the widget also specifies its full order.
			if tc.Page == 1 && tc.Size >= RecentPostsLimit {
				recent, err := q.ListRecentBlogPosts(ctx, "en", cutoff, RecentPostsLimit)
				if err != nil {
					t.Fatalf("%s: recent posts: %v", tc.Name, err)
				}
				want := tc.IDs[:min(len(tc.IDs), RecentPostsLimit)]
				if ids := blogIDs(recent); !slices.Equal(ids, want) {
					t.Errorf("%s: sidebar %v, Rattle %v", tc.Name, ids, want)
				}
			}
			tested++
		}
	}
	if tested != 302 {
		t.Fatalf("incomplete Rattle corpus: got %d cases", tested)
	}
	t.Logf("%d requests across %d eligible snapshots, live Rattle comparison: %t", tested, len(sets), feed != "")
}

func blogReferenceTime(key [4]int64) any {
	if key[1] == 0 {
		return nil
	}
	sec := key[2]
	// Extreme i64 seconds have no SQLite calendar representation. Map just
	// those two endpoints outside all other fixture dates, preserving order
	// and fractions. The Rattle driver always gets the original seconds.
	switch sec {
	case math.MinInt64:
		sec = time.Date(1000, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	case math.MaxInt64:
		sec = time.Date(9000, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	}
	return time.Unix(sec, key[3]).UTC()
}

func checkRattleReply(t *testing.T, feed string, keys [][4]int64, tc blogReferenceCase) {
	t.Helper()
	args := []string{"1", strconv.FormatInt(tc.Page, 10), strconv.FormatInt(tc.Size, 10), strconv.Itoa(len(keys))}
	for _, key := range keys {
		for _, x := range key {
			args = append(args, strconv.FormatInt(x, 10))
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, feed, args...)
	cmd.Env = []string{"LANG=C"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: Rattle: %v", tc.Name, err)
	}
	var ids []int64
	for _, token := range strings.Fields(string(out)) {
		id, err := strconv.ParseInt(token, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if !slices.Equal(ids, tc.IDs) {
		t.Fatalf("%s: live Rattle %v, recorded %v", tc.Name, ids, tc.IDs)
	}
}
