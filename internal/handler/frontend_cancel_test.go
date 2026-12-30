// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/a-h/templ"

	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/store"
)

// Interrupt the real recent-posts lookup after the homepage's earlier reads.
type interruptedRecentPosts struct {
	*sql.DB
	cancel  context.CancelFunc
	failure error
	calls   int
}

func (db *interruptedRecentPosts) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.HasPrefix(query, "-- name: ListBlogPosts ") {
		db.calls++
		if db.cancel != nil {
			db.cancel()
		}
		if db.failure != nil {
			return nil, db.failure
		}
	}
	return db.DB.QueryContext(ctx, query, args...)
}

func TestHomeRecentPostsFailure(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		disconnect, dbFailure bool
	}{
		{"disconnect", true, false},
		{"database failure", false, true},
		{"database failure during disconnect", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFeedFixture(t)
			logs := captureLogs(t)
			f.handler.logger = slog.Default()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			db := &interruptedRecentPosts{DB: f.db}
			if tc.disconnect {
				db.cancel = cancel
			}
			if tc.dbFailure {
				db.failure = errors.New("recent query failed")
			}
			f.handler.queries = store.New(db)
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
			w := httptest.NewRecorder()
			w.Code = 0
			f.router.ServeHTTP(w, r)
			if db.calls != 1 {
				t.Fatalf("recent queries = %d", db.calls)
			}
			if tc.disconnect {
				if w.Code != 0 || w.Body.Len() != 0 {
					t.Errorf("response after cancellation: %d, %d bytes", w.Code, w.Body.Len())
				}
			} else if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "Internal Server Error") {
				t.Errorf("missing 500 page: %d", w.Code)
			}
			if strings.Contains(logs.String(), "recent query failed") != tc.dbFailure || strings.Contains(logs.String(), "context canceled") {
				t.Errorf("unexpected logs: %s", logs.String())
			}
		})
	}
}

func TestFrontendCanceledRender(t *testing.T) {
	for _, name := range []string{"home", "404"} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			comp := templ.ComponentFunc(func(context.Context, io.Writer) error {
				cancel()
				return http.ErrHandlerTimeout
			})
			w := httptest.NewRecorder()
			w.Code = 0
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
			new(FrontendHandler).renderTheme(w, r, nil, name, BaseTemplateData{}, comp)
			if w.Code != 0 || w.Body.Len() != 0 || logs.Len() != 0 {
				t.Fatalf("status=%d logs=%s", w.Code, logs.String())
			}
		})
	}
}

func TestFrontendListingAlreadyDone(t *testing.T) {
	f := newFeedFixture(t)
	logs := captureLogs(t)
	f.handler.logger = slog.Default()
	db := &interruptedRecentPosts{DB: f.db}
	f.handler.queries = store.New(db)
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	ctx = context.WithValue(ctx, middleware.ContextKeyLanguage, middleware.LanguageInfo{Code: "en"})
	for path, serve := range map[string]http.HandlerFunc{
		"/": f.handler.Home, "/blog": f.handler.Blog, "/search?q=example": f.handler.Search,
	} {
		w := httptest.NewRecorder()
		w.Code = 0
		serve(w, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
		if db.calls != 0 || w.Code != 0 || logs.Len() != 0 {
			t.Fatalf("%s: queries=%d status=%d logs=%s", path, db.calls, w.Code, logs.String())
		}
	}
}

func TestSidebarCancellation(t *testing.T) {
	f := newFeedFixture(t)
	logs := captureLogs(t)
	f.handler.logger = slog.Default()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db := &interruptedRecentPosts{DB: f.db, cancel: cancel}
	f.handler.queries = store.New(db)
	w := httptest.NewRecorder()
	w.Code = 0
	ctx = context.WithValue(ctx, middleware.ContextKeyLanguage, middleware.LanguageInfo{Code: "en"})
	f.handler.Search(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/search?q=example", nil))
	if db.calls != 1 || w.Code != 0 || logs.Len() != 0 {
		t.Fatalf("queries=%d status=%d logs=%s", db.calls, w.Code, logs.String())
	}
}

// Simulate a timeout writer expiring during the final buffered template write.
type interruptedErrorWriter struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
	writes int
}

func (w *interruptedErrorWriter) Write([]byte) (int, error) {
	w.writes++
	if w.cancel != nil {
		w.cancel()
	}
	return 0, http.ErrHandlerTimeout
}

func TestFrontendInternalErrorWrite(t *testing.T) {
	for _, disconnect := range []bool{true, false} {
		ctx, cancel := context.WithCancel(t.Context())
		logs := captureLogs(t)
		w := &interruptedErrorWriter{ResponseRecorder: httptest.NewRecorder()}
		if disconnect {
			w.cancel = cancel
		}
		new(FrontendHandler).renderInternalError(ctx, w)
		cancel()
		if w.Code != http.StatusInternalServerError || strings.Contains(logs.String(), "failed to render 500 page") == disconnect {
			t.Errorf("disconnect=%v status=%d logs=%s", disconnect, w.Code, logs.String())
		}
		if disconnect && w.writes != 1 {
			t.Errorf("fallback attempted after disconnect: writes=%d", w.writes)
		}
	}
}
