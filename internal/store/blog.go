// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// RecentPostsLimit is the number of articles in the Recent Posts sidebar.
const RecentPostsLimit = 5

// BlogPage contains the articles and sidebar from the same SQLite snapshot.
type BlogPage struct {
	Posts  []Page
	Recent []Page
	Total  int64
}

// ReadBlogPage reads a one-based page. An empty language selects all languages.
// The caller supplies a single publication cutoff for the entire request.
func ReadBlogPage(ctx context.Context, db *sql.DB, language string, asOf time.Time, page, size int64) (BlogPage, error) {
	if page < 1 || size < 1 {
		return BlogPage{}, errors.New("invalid blog page or size")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return BlogPage{}, err
	}
	defer func() { _ = tx.Rollback() }()

	result, err := New(tx).blogPage(ctx, language, asOf, page, size)
	if err != nil {
		return BlogPage{}, err
	}
	if err := tx.Commit(); err != nil {
		return BlogPage{}, err
	}
	return result, nil
}

func blogCutoff(asOf time.Time) string {
	return asOf.UTC().Format("2006-01-02 15:04:05.999999999")
}

// ListRecentBlogPosts uses the blog's eligibility and order without counting the archive.
// An empty language selects posts in all languages.
func (q *Queries) ListRecentBlogPosts(ctx context.Context, language string, asOf time.Time, limit int64) ([]Page, error) {
	return q.ListBlogPosts(ctx, ListBlogPostsParams{
		LanguageCode: language, AsOf: blogCutoff(asOf), ResultLimit: limit,
	})
}

func (q *Queries) blogPage(ctx context.Context, language string, asOf time.Time, page, size int64) (BlogPage, error) {
	cutoff := blogCutoff(asOf)
	total, err := q.CountBlogPosts(ctx, CountBlogPostsParams{LanguageCode: language, AsOf: cutoff})
	if err != nil {
		return BlogPage{}, err
	}
	result := BlogPage{Total: total}
	if total == 0 {
		return result, nil
	}

	list := func(limit, offset int64) ([]Page, error) {
		return q.ListBlogPosts(ctx, ListBlogPostsParams{
			LanguageCode: language, AsOf: cutoff, ResultLimit: limit, ResultOffset: offset,
		})
	}
	// Check the range before multiplying. A huge page must never wrap to page one.
	if page-1 <= (total-1)/size {
		result.Posts, err = list(size, (page-1)*size)
		if err != nil {
			return BlogPage{}, err
		}
	}
	if page == 1 && size >= RecentPostsLimit {
		result.Recent = result.Posts[:min(len(result.Posts), RecentPostsLimit)]
	} else {
		result.Recent, err = list(RecentPostsLimit, 0)
		if err != nil {
			return BlogPage{}, err
		}
	}
	return result, nil
}
