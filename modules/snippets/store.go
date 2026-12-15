// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package snippets

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/html/atom"

	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/provenance"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/modules/snippets/audit"
)

// Count stored UTF-8 bytes, after normalizing browser line endings.
const maxFieldBytes = 64 << 10

// Values is a single independently versioned pair. An absent record starts at zero.
type Values struct {
	Head, Footer string
	Version      int64
}

var (
	// ErrForbidden covers revoked administrators and disabled modules.
	ErrForbidden = errors.New("snippet editing unavailable")
	// ErrConflict prevents stale snippet saves even when the page revision is unchanged.
	ErrConflict = errors.New("snippet settings changed")
	// ErrForm rejects partial and ambiguous submissions instead of clearing stored values.
	ErrForm = errors.New("invalid snippet form")
	// ErrTooLarge leaves submitted values available for correction.
	ErrTooLarge          = errors.New("snippet exceeds field size limit")
	errFragment          = errors.New("snippet is not a complete HTML fragment")
	errStylesheetOrigins = errors.New("snippet exceeds stylesheet origin limit")
)

// IsFieldError reports whether the submitted text can be redisplayed for correction.
func IsFieldError(err error) bool {
	var fields *fieldErrors
	return errors.As(err, &fields)
}

type fieldErrors struct {
	head, footer error
}

func (e *fieldErrors) Error() string { return e.Unwrap().Error() }
func (e *fieldErrors) Unwrap() error { return errors.Join(e.head, e.footer) }

func (v Values) validate(site, old Values) error {
	var budget stylesheetBudget
	reserved := make(map[string]struct{})
	overflow := false
	// Reserve origins from site and unchanged fields first. Invalid stored
	// fragments grant no origins, and a duplicate stays free even if a
	// reserved origin did not fit in the response budget.
	for _, field := range []struct {
		raw       string
		placement atom.Atom
		keep      bool
	}{
		{site.Head, atom.Head, true}, {site.Footer, atom.Body, true},
		{v.Head, atom.Head, v.Head == old.Head}, {v.Footer, atom.Body, v.Footer == old.Footer},
	} {
		if !field.keep {
			continue
		}
		if inspected, err := inspectFragment(field.raw, field.placement); err == nil {
			for _, origin := range inspected.origins {
				reserved[origin] = struct{}{}
				if budget.add(origin) != "" {
					overflow = true
				}
			}
		}
	}

	validateField := func(raw, previous string, placement atom.Atom) error {
		if raw == previous {
			return nil
		}
		inspected, err := inspectFragment(raw, placement)
		if err != nil {
			return err
		}
		// Commit the field's origins only when the whole field fits, so an
		// invalid Head cannot cause an unrelated Footer error.
		next := budget
		for _, origin := range inspected.origins {
			if _, exists := reserved[origin]; exists {
				continue
			}
			if overflow || next.add(origin) != "" {
				return errStylesheetOrigins
			}
		}
		budget = next
		return nil
	}

	head := validateField(v.Head, old.Head, atom.Head)
	footer := validateField(v.Footer, old.Footer, atom.Body)
	if head != nil || footer != nil {
		return &fieldErrors{head: head, footer: footer}
	}
	return nil
}

// Parse reads only POST body fields. Older forms without snippet inputs leave settings alone.
// Save validates field contents after checking the version and changed fields.
func Parse(form url.Values) (*Values, error) {
	if !form.Has("snippet_version") && !form.Has("snippet_head") && !form.Has("snippet_footer") {
		return nil, nil
	}
	version, err := strconv.ParseInt(form.Get("snippet_version"), 10, 64)
	if err != nil || version < 0 || len(form["snippet_version"]) != 1 || len(form["snippet_head"]) != 1 || len(form["snippet_footer"]) != 1 {
		return nil, ErrForm
	}
	return &Values{
		Version: version,
		Head:    strings.ReplaceAll(form.Get("snippet_head"), "\r\n", "\n"),
		Footer:  strings.ReplaceAll(form.Get("snippet_footer"), "\r\n", "\n"),
	}, nil
}

// Load reads site settings for pageID zero, or one translation's settings otherwise.
func Load(ctx context.Context, q *store.Queries, pageID int64) (Values, error) {
	var row *sql.Row
	if pageID == 0 {
		row = q.DBHandle().QueryRowContext(ctx, "SELECT head,footer,version FROM site_snippets WHERE id=1")
	} else {
		row = q.DBHandle().QueryRowContext(ctx, "SELECT head,footer,version FROM page_snippets WHERE page_id=?", pageID)
	}
	var v Values
	err := row.Scan(&v.Head, &v.Footer, &v.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return Values{}, nil
	}
	return v, err
}

// RequireAdmin rechecks the live role before a write or an interactive
// preview, even if the request was authenticated before a demotion.
func RequireAdmin(ctx context.Context, q *store.Queries, userID int64) error {
	if middleware.IsDemoMode() || userID <= 0 {
		return ErrForbidden
	}
	user, err := q.GetUserByID(ctx, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrForbidden
	}
	if err != nil {
		return err
	}
	if user.Role != model.RoleAdmin {
		return ErrForbidden
	}
	return nil
}

// Save writes through the caller's transaction. A failed audit must roll back
// both the snippet and, for a page form, the entire content write.
func Save(ctx context.Context, q *store.Queries, userID, pageID int64, v Values) error {
	tx, ok := q.DBHandle().(*sql.Tx)
	if !ok || pageID < 0 {
		return ErrForbidden
	}
	if err := RequireAdmin(ctx, q, userID); err != nil {
		return err
	}
	active, err := q.IsModuleActive(ctx, Name)
	if err != nil {
		return err
	}
	if !active {
		return ErrForbidden
	}
	old, err := Load(ctx, q, pageID)
	if err != nil {
		return err
	}
	if v.Version != old.Version {
		return ErrConflict
	}
	head, footer := old.Head != v.Head, old.Footer != v.Footer
	if !head && !footer {
		return nil
	}
	var site Values
	if pageID != 0 {
		site, err = Load(ctx, q, 0)
		if err != nil {
			return err
		}
	}
	if err = v.validate(site, old); err != nil {
		return err
	}

	// The read and upsert run in the same SQLite transaction. Keep empty
	// records so clearing both fields never resets the concurrency check.
	if pageID == 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO site_snippets(id,head,footer,version) VALUES(1,?,?,1)
			ON CONFLICT(id) DO UPDATE SET head=excluded.head,footer=excluded.footer,version=version+1`, v.Head, v.Footer)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO page_snippets(page_id,head,footer,version) VALUES(?,?,?,1)
			ON CONFLICT(page_id) DO UPDATE SET head=excluded.head,footer=excluded.footer,version=version+1`, pageID, v.Head, v.Footer)
	}
	if err != nil {
		return err
	}
	return audit.Record(ctx, q, provenance.Principal{UserID: userID, Source: "human"}, pageID, old.Version+1, head, footer, false)
}
