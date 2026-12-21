// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alexedwards/scs/v2"

	"github.com/olegiv/ocms-go/internal/cache"
	"github.com/olegiv/ocms-go/internal/pagewrite"
	"github.com/olegiv/ocms-go/internal/session"
	"github.com/olegiv/ocms-go/internal/store"
)

type translationFixture struct {
	db             *sql.DB
	sm             *scs.SessionManager
	user           store.User
	manager        *cache.Manager
	lang           store.Language
	kind, table    string
	source         int64
	create, remove http.HandlerFunc
	tax            *TaxonomyHandler
}

func newTranslationFixture(t *testing.T, kind string) *translationFixture {
	t.Helper()
	db := openShortBusyDB(t)
	q := store.New(db)
	sm := session.New(db, true)
	rd := newStatusTestRenderer(t, db, sm)
	cm := cache.NewManager(q)
	t.Cleanup(cm.Stop)
	createTestLanguage(t, db, "de", true)
	lang, err := q.GetLanguageByCode(t.Context(), "de")
	if err != nil {
		t.Fatal(err)
	}
	tax := NewTaxonomyHandler(db, rd, sm)
	tax.SetCacheManager(cm)
	f := &translationFixture{db: db, sm: sm, user: createTestAdminUser(t, db), manager: cm, lang: lang, kind: kind, table: adminEntityPath(kind), tax: tax}
	switch kind {
	case "form":
		forms := NewFormsHandler(db, rd, sm, nil, nil, cm, nil, nil)
		f.create, f.remove = forms.TranslateForm, forms.Delete
		f.exec(t, "INSERT INTO forms(name,slug,title,language_code) VALUES ('Source','source','Source','en')")
	case "tag":
		f.create, f.remove = tax.TranslateTag, tax.DeleteTag
		f.exec(t, "INSERT INTO tags(name,slug,language_code) VALUES ('Source','source','en')")
	case "category":
		f.create, f.remove = tax.TranslateCategory, tax.DeleteCategory
		f.exec(t, "INSERT INTO categories(name,slug,language_code) VALUES ('Source','source','en')")
	default:
		t.Fatal(kind)
	}
	if err := db.QueryRowContext(t.Context(), "SELECT id FROM "+f.table+" WHERE slug='source'").Scan(&f.source); err != nil {
		t.Fatal(err)
	}
	if kind == "form" {
		f.exec(t, `INSERT INTO form_fields(form_id,type,name,label,position,language_code) VALUES
            (?,'text','first','First',1,'en'),(?,'text','last','Last',2,'en')`, f.source, f.source)
	}
	return f
}

func (f *translationFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *translationFixture) count(t *testing.T, want int, from string, args ...any) {
	t.Helper()
	var n int
	if err := f.db.QueryRowContext(t.Context(), "SELECT count(*) FROM "+from, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != want {
		t.Fatalf("%s: got %d rows, want %d", from, n, want)
	}
}

func (f *translationFixture) translate(t *testing.T, flash string) int64 {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/%s/%d/translate/de", f.table, f.source), nil)
	r = requestWithURLParams(r, map[string]string{"id": fmt.Sprint(f.source), "langCode": "de"})
	// Writing the redirect commits the SQLite session on a second connection.
	// A transaction still holding the write lock would turn it into a 500.
	var got string
	w := httptest.NewRecorder()
	f.sm.LoadAndSave(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.create(w, addUserToContext(r, &f.user))
		got = f.sm.GetString(r.Context(), "flash_type")
	})).ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther || got != flash {
		t.Fatalf("translate: status %d, flash %q, want redirect with %q", w.Code, got, flash)
	}
	id := f.source
	if flash != "error" {
		tr, err := store.New(f.db).GetTranslation(t.Context(), store.GetTranslationParams{EntityType: f.kind, EntityID: f.source, LanguageID: f.lang.ID})
		if err != nil {
			t.Fatal(err)
		}
		id = tr.TranslationID
		f.count(t, 1, f.table+" WHERE id=? AND language_code='de'", id)
		if f.kind == "form" {
			f.count(t, 2, "form_fields WHERE form_id=? AND language_code='de'", id)
		}
	}
	if got, want := w.Header().Get("Location"), fmt.Sprintf("/admin/%s/%d", f.table, id); got != want {
		t.Fatalf("redirect to %q, want %q", got, want)
	}
	return id
}

func (f *translationFixture) deleteObject(t *testing.T, id int64, status int) {
	t.Helper()
	r, w := newAuthenticatedDeleteRequest(t, f.sm, fmt.Sprintf("/admin/%s/%d", f.table, id), map[string]string{"id": fmt.Sprint(id)}, &f.user)
	r.Header.Set("HX-Request", "true")
	f.remove(w, r)
	if w.Code != status {
		t.Fatalf("delete: status %d, want %d: %s", w.Code, status, w.Body.String())
	}
}

func (f *translationFixture) checkCache(t *testing.T, want int64) {
	t.Helper()
	got, found, err := f.manager.Translation.GetForLanguage(t.Context(), f.kind, f.source, "de")
	if err != nil || found != (want != 0) || got != want {
		t.Fatalf("cached target %d, found=%t, error=%v, want %d", got, found, err, want)
	}
}

func TestDeleteTranslationEndpoint(t *testing.T) {
	for _, kind := range []string{"form", "tag", "category"} {
		for _, endpoint := range []string{"source", "target"} {
			t.Run(kind+"/"+endpoint, func(t *testing.T) {
				f := newTranslationFixture(t, kind)
				target := f.translate(t, "success")
				f.checkCache(t, target)
				id, survivor := f.source, target
				if endpoint == "target" {
					id, survivor = target, f.source
				}
				// The same numeric IDs in another namespace must be left alone.
				f.exec(t, `INSERT INTO translations(entity_type,entity_id,translation_id,language_id)
                    SELECT 'page',?,?,id FROM languages WHERE code='en'`, f.source, target)
				f.exec(t, "CREATE TRIGGER refuse_delete BEFORE DELETE ON "+f.table+" BEGIN SELECT RAISE(ABORT,'refused'); END")
				f.deleteObject(t, id, http.StatusInternalServerError)
				f.count(t, 2, f.table+" WHERE id IN (?,?)", f.source, target)
				f.count(t, 1, "translations WHERE entity_type=?", kind)
				if f.manager.Translation.Stats().Items == 0 {
					t.Fatal("rolled back deletion cleared cache")
				}
				f.exec(t, "DROP TRIGGER refuse_delete")
				f.deleteObject(t, id, http.StatusOK)
				f.count(t, 0, f.table+" WHERE id=?", id)
				f.count(t, 1, f.table+" WHERE id=?", survivor)
				f.count(t, 0, "translations WHERE entity_type=?", kind)
				f.count(t, 1, "translations WHERE entity_type='page' AND entity_id=? AND translation_id=?", f.source, target)
				f.checkCache(t, 0)
				if endpoint == "target" {
					f.checkCache(t, f.translate(t, "success"))
					return
				}
				languages := NewLanguagesHandler(f.db, nil, f.sm)
				var used *languageInUseError
				if err := languages.deleteLanguageIfUnused(t.Context(), f.lang); !errors.As(err, &used) {
					t.Fatalf("live target did not protect language: %v", err)
				}
				f.deleteObject(t, survivor, http.StatusOK)
				if err := languages.deleteLanguageIfUnused(t.Context(), f.lang); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestTranslationWriteAtomic(t *testing.T) {
	for _, kind := range []string{"form", "tag", "category"} {
		for _, scenario := range []string{"duplicate", "stale", "link", "field"} {
			if scenario == "field" && kind != "form" {
				continue
			}
			t.Run(kind+"/"+scenario, func(t *testing.T) {
				f := newTranslationFixture(t, kind)
				links := 0
				switch scenario {
				case "duplicate":
					f.checkCache(t, 0)
					target := f.translate(t, "success")
					f.checkCache(t, target)
					if f.translate(t, "info") != target {
						t.Fatal("duplicate redirected to a different translation")
					}
					f.count(t, 1, f.table+" WHERE language_code='de'")
					f.count(t, 1, "translations WHERE entity_type=?", kind)
					return
				case "stale":
					f.exec(t, "INSERT INTO translations(entity_type,entity_id,translation_id,language_id) VALUES (?,?,99999,?)", kind, f.source, f.lang.ID)
					links = 1
				case "link":
					f.exec(t, "CREATE TRIGGER refuse_link BEFORE INSERT ON translations BEGIN SELECT RAISE(ABORT,'refused'); END")
				case "field":
					f.exec(t, "CREATE TRIGGER refuse_field BEFORE INSERT ON form_fields WHEN NEW.position=2 BEGIN SELECT RAISE(ABORT,'refused'); END")
				}
				f.checkCache(t, 0)
				f.translate(t, "error")
				f.count(t, 0, f.table+" WHERE language_code='de'")
				f.count(t, 1, f.table+" WHERE id=? AND name='Source'", f.source)
				f.count(t, links, "translations WHERE entity_type=?", kind)
				if kind == "form" {
					f.count(t, 2, "form_fields WHERE form_id=?", f.source)
					f.count(t, 0, "form_fields WHERE form_id<>?", f.source)
				}
				if f.manager.Translation.Stats().Items == 0 {
					t.Fatal("failed translation cleared cache")
				}
			})
		}
	}
}

func TestTranslationCleanupBulkAndRollback(t *testing.T) {
	for _, kind := range []string{"tag", "category"} {
		t.Run(kind, func(t *testing.T) {
			f := newTranslationFixture(t, kind)
			target := f.translate(t, "success")
			if err := pagewrite.DeleteTermFromQueries(t.Context(), store.New(f.db), kind, target); err != nil {
				t.Fatal(err)
			}
			f.count(t, 0, "translations WHERE entity_type=?", kind)
			if kind != "tag" {
				return
			}
			f.checkCache(t, f.translate(t, "success"))
			r := httptest.NewRequest(http.MethodPost, "/admin/tags/bulk-delete", strings.NewReader(fmt.Sprintf(`{"ids":[%d]}`, f.source)))
			w := httptest.NewRecorder()
			f.tax.BulkDeleteTags(w, addUserToContext(requestWithSession(f.sm, r), &f.user))
			if w.Code != http.StatusOK {
				t.Fatal(w.Body.String())
			}
			f.count(t, 0, "translations WHERE entity_type='tag'")
			f.checkCache(t, 0)
		})
	}
}
