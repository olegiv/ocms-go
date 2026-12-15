// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/alexedwards/scs/sqlite3store"
	"github.com/alexedwards/scs/v2"
	"github.com/go-chi/chi/v5"

	"github.com/olegiv/ocms-go/internal/auth"
	"github.com/olegiv/ocms-go/internal/i18n"
	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/render"
	"github.com/olegiv/ocms-go/internal/session"
	"github.com/olegiv/ocms-go/internal/store"
	adminviews "github.com/olegiv/ocms-go/internal/views/admin"
)

func TestDemoLoginForm(t *testing.T) {
	if err := i18n.Init(nil); err != nil {
		t.Fatal(err)
	}
	for _, demoEmail := range []string{"", store.DemoAdminEmail} {
		var out bytes.Buffer
		if err := adminviews.LoginPage(adminviews.LoginData{AdminLang: "en", DemoEmail: demoEmail}).Render(t.Context(), &out); err != nil {
			t.Fatal(err)
		}
		page := out.String()
		for _, fragment := range []string{"/api/informer/demo-credentials", "Fill demo credentials", store.DemoAdminEmail} {
			if strings.Contains(page, fragment) != (demoEmail != "") {
				t.Errorf("demo=%t, unexpected presence of %q", demoEmail != "", fragment)
			}
		}
		if !strings.Contains(page, `method="POST" action="/login"`) {
			t.Error("both forms must use the regular sign-in flow")
		}
	}
}

func startDemoAuth(t *testing.T, db *sql.DB) (http.Handler, *scs.SessionManager) {
	t.Helper()
	sm := session.New(db, false)
	t.Cleanup(sm.Store.(*sqlite3store.SQLite3Store).StopCleanup)
	return authTestRouter(testAuthHandler(t, db, sm), db, sm), sm
}

// A wake rotates the public login password while the mounted database survives.
// A daily reset instead seeds another database, including an empty session store.
func TestDemoAdminSessionAcrossRestartAndReset(t *testing.T) {
	t.Setenv("OCMS_DEMO_MODE", "true")
	db := testDB(t)
	user := testUser{Email: store.DemoAdminEmail, Role: model.RoleAdmin, Name: "Demo"}
	createTestUser(t, db, user)
	password, err := store.RotateDemoAdminPassword(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	router, sm := startDemoAuth(t, db)
	login := authRequest(router, http.MethodPost, "/login", url.Values{"email": {user.Email}, "password": {password}})
	if login.Header().Get("Location") != "/admin" {
		t.Fatalf("demo login returned %d, location %q", login.Code, login.Header().Get("Location"))
	}
	cookie := sessionCookie(t, login, sm)

	rotated, err := store.RotateDemoAdminPassword(t.Context(), db)
	if err != nil || rotated == password || rotated == "" {
		t.Fatal("restart failed to rotate the public password", err)
	}
	// Account for nine minutes of idle time in the persisted session expiry
	// without sleeping or changing the SQLite clock used by the session store.
	if _, err := db.Exec("UPDATE sessions SET expiry = expiry - 9.0 / (24 * 60)"); err != nil {
		t.Fatal(err)
	}
	router, _ = startDemoAuth(t, db)
	if got := authRequest(router, http.MethodGet, "/admin", nil, cookie); got.Code != http.StatusNoContent {
		t.Fatalf("surviving session after rotation and idle interval: %d %q", got.Code, got.Header().Get("Location"))
	}
	resetDB := testDB(t)
	createTestUser(t, resetDB, user)
	router, _ = startDemoAuth(t, resetDB)
	if got := authRequest(router, http.MethodGet, "/admin", nil, cookie); got.Code != http.StatusSeeOther || got.Header().Get("Location") != "/login" {
		t.Fatalf("session after database replacement: %d %q", got.Code, got.Header().Get("Location"))
	}
}

func TestLoginRoleRedirect(t *testing.T) {
	if err := i18n.Init(nil); err != nil {
		t.Fatal(err)
	}
	const password = "Login-test-password!"
	passwordHash, err := auth.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		role string
		want string
	}{
		{model.RoleAdmin, "/admin"},
		{model.RoleEditor, "/admin"},
		{model.RolePublic, "/account"},
		{"unknown", "/"},
	} {
		t.Run(tt.role, func(t *testing.T) {
			h, db, sm := newAuthTestHandler(t)
			user := createTestUser(t, db, testUser{
				Email: "login@example.com", Name: "Login user", Role: tt.role, PasswordHash: passwordHash,
			})
			form := url.Values{"email": {user.Email}, "password": {password}, "redirect": {"https://evil.example/"}}
			req := httptest.NewRequest(http.MethodPost, "/login?next=//evil.example/", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req = requestWithSession(sm, req)
			rr := httptest.NewRecorder()
			h.Login(rr, req)
			if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != tt.want {
				t.Errorf("login = %d %q, want 303 %q", rr.Code, rr.Header().Get("Location"), tt.want)
			}
			if got := sm.GetInt64(req.Context(), middleware.SessionKeyUserID); got != user.ID {
				t.Errorf("session user = %d, want %d", got, user.ID)
			}
			rr = httptest.NewRecorder()
			h.LoginForm(rr, req)
			if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != tt.want {
				t.Errorf("authenticated login form = %d %q, want 303 %q", rr.Code, rr.Header().Get("Location"), tt.want)
			}
		})
	}
}

func TestUnknownLoginEventBoundsSubmittedEmail(t *testing.T) {
	h, db, sm := newAuthTestHandler(t)
	router := authTestRouter(h, db, sm)
	attempt := func(email, source string) { failedLoginFrom(t, router, email, source) }
	normal := "unknown@example.test"
	attempt(normal, "192.0.2.1:80")
	attempt("another@example.test", "192.0.2.1:81")
	attempt(strings.Repeat("界", 3000)+"@example.test", "[2001:db8::1]:80")
	attempt("another@example.test", "[2001:db8::2]:80")

	hash, err := auth.HashPassword("test-password")
	if err != nil {
		t.Fatal(err)
	}
	user := createTestUser(t, db, testUser{Email: "known@example.test", Name: "Known user",
		Role: model.RolePublic, PasswordHash: hash})
	attempt(user.Email, "192.0.2.1:80")
	attempt(user.Email, "192.0.2.1:80")
	rows, err := db.Query("SELECT message, metadata FROM events ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var messages, emails []string
	for rows.Next() {
		var message, raw string
		if err := rows.Scan(&message, &raw); err != nil {
			t.Fatal(err)
		}
		var metadata map[string]string
		if err := json.Unmarshal([]byte(raw), &metadata); err != nil {
			t.Fatal(err)
		}
		messages = append(messages, message)
		emails = append(emails, metadata["email"])
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	wantMessages := []string{"Login failed: user not found", "Login failed: user not found",
		"Login failed: invalid password", "Login failed: invalid password"}
	if !slices.Equal(messages, wantMessages) ||
		!slices.Equal(emails, []string{normal, strings.Repeat("界", 256), user.Email, user.Email}) {
		t.Fatalf("unexpected audit rows: %v, got %d email values", messages, len(emails))
	}
}

func failedLoginFrom(t *testing.T, router http.Handler, email, source string) {
	t.Helper()
	form := url.Values{"email": {email}, "password": {"invalid"}}
	r := httptest.NewRequest(http.MethodPost, RouteLogin, strings.NewReader(form.Encode()))
	r.RemoteAddr = source
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("failed login status = %d, want 303", w.Code)
	}
}

func TestLockedLoginSamplesRepeatedIPv6Denials(t *testing.T) {
	h, db, sm := newAuthTestHandler(t)
	if _, err := db.Exec(`CREATE TABLE login_protection (
		email TEXT PRIMARY KEY, attempt_count INTEGER NOT NULL DEFAULT 0,
		first_failed_at DATETIME NOT NULL, locked_until DATETIME,
		lockout_count INTEGER NOT NULL DEFAULT 0, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`); err != nil {
		t.Fatal(err)
	}
	h.loginProtection = middleware.NewLoginProtection(db, middleware.DefaultLoginProtectionConfig())
	router := authTestRouter(h, db, sm)
	hash, err := auth.HashPassword("test-password")
	if err != nil {
		t.Fatal(err)
	}
	user := createTestUser(t, db, testUser{Email: "locked@example.test", Name: "Locked user",
		Role: model.RolePublic, PasswordHash: hash})
	for i := 1; i <= 25; i++ {
		failedLoginFrom(t, router, user.Email, fmt.Sprintf("[2001:db8::%x]:80", i))
	}
	for message, want := range map[string]int{
		"Login failed: invalid password":        5,
		"Account locked due to failed attempts": 1,
		"Login attempt on locked account":       1,
	} {
		var got int
		if err := db.QueryRow("SELECT COUNT(*) FROM events WHERE message = ?", message).Scan(&got); err != nil || got != want {
			t.Errorf("%q recorded %d times, want %d, err=%v", message, got, want, err)
		}
	}
}

func newAuthTestHandler(t *testing.T) (*AuthHandler, *sql.DB, *scs.SessionManager) {
	t.Helper()
	db, sm := testHandlerSetup(t)
	return testAuthHandler(t, db, sm), db, sm
}

func testAuthHandler(t *testing.T, db *sql.DB, sm *scs.SessionManager) *AuthHandler {
	t.Helper()
	if err := i18n.Init(nil); err != nil {
		t.Fatal(err)
	}
	middleware.SetSessionManager(sm)
	t.Cleanup(func() { middleware.SetSessionManager(nil) })
	renderer, err := render.New(render.Config{TemplatesFS: fstest.MapFS{}, SessionManager: sm, DB: db})
	if err != nil {
		t.Fatal(err)
	}
	return NewAuthHandler(db, renderer, sm, nil, nil, testMFAService(t, db))
}

func authTestRouter(h *AuthHandler, db *sql.DB, sm *scs.SessionManager) http.Handler {
	r := chi.NewRouter()
	r.Use(sm.LoadAndSave)
	r.Use(middleware.CSRF(middleware.DefaultCSRFConfig([]byte("test-secret-key-32-bytes-long!!!"), true)))
	r.Get("/login", h.LoginForm)
	r.Post("/login", h.Login)
	r.Post("/logout", h.Logout)
	r.Post("/language", h.SetLanguage)
	r.Get("/anonymous", func(w http.ResponseWriter, r *http.Request) {
		sm.Put(r.Context(), "anonymous", true)
		w.WriteHeader(http.StatusNoContent)
	})
	r.Group(func(r chi.Router) {
		r.Use(middleware.Auth(sm), middleware.LoadUser(sm, db), middleware.LoadSiteConfig(db, nil))
		r.Get("/account", h.Account)
		admin := NewAdminHandler(db, h.renderer, sm, nil)
		r.With(middleware.RequireEditor()).Post("/admin/language", admin.SetLanguage)
		r.With(middleware.RequireEditor()).Get("/admin", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
		r.With(middleware.RequireAdmin()).Get("/admin/users", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
	})
	return r
}

func authRequest(router http.Handler, method, target string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	return rr
}

func sessionCookie(t *testing.T, rr *httptest.ResponseRecorder, sm *scs.SessionManager) *http.Cookie {
	t.Helper()
	response := rr.Result()
	defer func() { _ = response.Body.Close() }()
	for _, cookie := range response.Cookies() {
		if cookie.Name == sm.Cookie.Name {
			return cookie
		}
	}
	t.Fatal("response did not set a session cookie")
	return nil
}

func TestLoginSessionAndAuthorization(t *testing.T) {
	const password = "Login-test-password!"
	hash, err := auth.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{model.RoleAdmin, model.RoleEditor, model.RolePublic, "unknown"} {
		t.Run(role, func(t *testing.T) {
			h, db, sm := newAuthTestHandler(t)
			user := createTestUser(t, db, testUser{Email: "user@example.com", Name: "Account user", Role: role, PasswordHash: hash})
			router := authTestRouter(h, db, sm)
			anonymous := sessionCookie(t, authRequest(router, http.MethodGet, "/anonymous", nil), sm)
			login := authRequest(router, http.MethodPost, "/login", url.Values{"email": {user.Email}, "password": {password}}, anonymous)
			cookie := sessionCookie(t, login, sm)
			if cookie.Value == anonymous.Value {
				t.Fatal("successful login did not rotate session token")
			}
			oldSession := authRequest(router, http.MethodGet, "/account", nil, anonymous)
			if oldSession.Header().Get("Location") != "/login" {
				t.Errorf("old session retained access: %d", oldSession.Code)
			}
			for _, target := range []string{"/account", "/admin", "/admin/users"} {
				want := http.StatusForbidden
				switch target {
				case "/account":
					if role != "unknown" {
						want = http.StatusOK
					}
				case "/admin":
					if role == model.RoleAdmin || role == model.RoleEditor {
						want = http.StatusNoContent
					}
				case "/admin/users":
					if role == model.RoleAdmin {
						want = http.StatusNoContent
					}
				}
				rr := authRequest(router, http.MethodGet, target, nil, cookie)
				if rr.Code != want {
					t.Errorf("%s = %d, want %d", target, rr.Code, want)
				}
				if target == "/account" && rr.Code == http.StatusOK {
					body := rr.Body.String()
					if !strings.Contains(body, `class="admin-layout"`) || strings.Contains(body, `href="/admin`) || strings.Contains(body, `action="/admin`) {
						t.Error("account did not use the shared shell with account-only navigation")
					}
				}
			}
			logout := authRequest(router, http.MethodPost, "/logout", nil, cookie)
			if logout.Code != http.StatusSeeOther || logout.Header().Get("Location") != "/login" {
				t.Errorf("logout = %d %q", logout.Code, logout.Header().Get("Location"))
			}
			if rr := authRequest(router, http.MethodGet, "/account", nil, cookie); rr.Header().Get("Location") != "/login" {
				t.Error("logged-out session retained account access")
			}
		})
	}
}

func TestLoginFailureDoesNotAuthenticate(t *testing.T) {
	h, db, sm := newAuthTestHandler(t)
	hash, err := auth.HashPassword("Correct-password!")
	if err != nil {
		t.Fatal(err)
	}
	createTestUser(t, db, testUser{Email: "user@example.com", Name: "User", Role: model.RolePublic, PasswordHash: hash})
	router := authTestRouter(h, db, sm)
	for _, email := range []string{"user@example.com", "missing@example.com", ""} {
		rr := authRequest(router, http.MethodPost, "/login", url.Values{"email": {email}, "password": {"Wrong-password!"}})
		if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != "/login" {
			t.Errorf("failed login = %d %q", rr.Code, rr.Header().Get("Location"))
		}
		cookie := sessionCookie(t, rr, sm)
		if rr := authRequest(router, http.MethodGet, "/account", nil, cookie); rr.Header().Get("Location") != "/login" {
			t.Error("failed login created an authenticated session")
		}
	}
}

func TestAccountSessionChanges(t *testing.T) {
	for _, change := range []string{"demoted", "deleted", "stale"} {
		t.Run(change, func(t *testing.T) {
			h, db, sm := newAuthTestHandler(t)
			user := createTestUser(t, db, testUser{Email: "editor@example.com", Name: "Editor", Role: model.RoleEditor})
			router := authTestRouter(h, db, sm)
			ctx, err := sm.Load(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			sm.Put(ctx, middleware.SessionKeyUserID, user.ID)
			token, _, err := sm.Commit(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cookie := &http.Cookie{Name: sm.Cookie.Name, Value: token}
			var query string
			switch change {
			case "demoted":
				query = "UPDATE users SET role = 'public' WHERE id = ?"
			case "deleted":
				query = "DELETE FROM users WHERE id = ?"
			case "stale":
				query = "UPDATE users SET session_version = session_version + 1 WHERE id = ?"
			}
			if _, err := db.Exec(query, user.ID); err != nil {
				t.Fatal(err)
			}
			account := authRequest(router, http.MethodGet, "/account", nil, cookie)
			admin := authRequest(router, http.MethodGet, "/admin", nil, cookie)
			if change == "demoted" {
				login := authRequest(router, http.MethodGet, "/login", nil, cookie)
				if account.Code != http.StatusOK || admin.Code != http.StatusForbidden || login.Header().Get("Location") != "/account" {
					t.Errorf("demotion: account=%d admin=%d login=%q", account.Code, admin.Code, login.Header().Get("Location"))
				}
			} else if account.Header().Get("Location") != "/login" || admin.Header().Get("Location") != "/login" {
				t.Errorf("invalidated session: account=%d admin=%d", account.Code, admin.Code)
			}
		})
	}
}

func TestAccountOverview(t *testing.T) {
	for _, lang := range []string{"en", "ru"} {
		t.Run(lang, func(t *testing.T) {
			h, db, sm := newAuthTestHandler(t)
			user := createTestUser(t, db, testUser{Email: "owner@example.com", Name: "<script>alert('name')</script>", Role: model.RolePublic})
			other := createTestUser(t, db, testUser{Email: "other@example.com", Name: "Other private user", Role: model.RoleAdmin})
			req := requestWithSession(sm, httptest.NewRequest(http.MethodGet, "/account?user_id=2", nil))
			req.Header.Set("Accept-Language", lang)
			req = addUserToContext(req, &user)
			sm.Put(req.Context(), "flash", "<img src=x onerror=alert('flash')>")
			for _, lastLogin := range []bool{false, true} {
				user.LastLoginAt = sql.NullTime{Time: time.Date(2026, time.October, 10, 9, 30, 0, 0, time.UTC), Valid: lastLogin}
				req = addUserToContext(req, &user)
				rr := httptest.NewRecorder()
				h.Account(rr, req)
				body := rr.Body.String()
				if rr.Code != http.StatusOK || !strings.Contains(body, i18n.T(lang, "account.title")) || !strings.Contains(body, `lang="`+lang+`"`) {
					t.Errorf("account language or status: %d %s", rr.Code, body)
				}
				date := i18n.T(lang, "account.no_login")
				if lastLogin {
					date = h.renderer.FormatDateTimeLocale(user.LastLoginAt.Time, lang)
				}
				for _, want := range []string{user.Email, "&lt;script&gt;", date, h.renderer.FormatDateTimeLocale(user.CreatedAt, lang), `action="/logout" method="POST"`, `content="noindex, nofollow"`} {
					if !strings.Contains(body, want) {
						t.Errorf("account missing %q", want)
					}
				}
				for _, secret := range []string{user.Name, user.PasswordHash, other.Email, other.Name, `href="/admin`, `action="/admin`, "<img src=x"} {
					if strings.Contains(body, secret) {
						t.Errorf("account leaked or failed to escape %q", secret)
					}
				}
				if !lastLogin && !strings.Contains(body, "&lt;img") {
					t.Error("success flash was not rendered and escaped")
				}
				if lastLogin && strings.Contains(body, "&lt;img") {
					t.Error("flash was displayed more than once")
				}
				if rr.Header().Get("Cache-Control") != "private, no-store" || rr.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
					t.Error("missing private account headers")
				}
			}
		})
	}
}

func TestAccountAnonymousAndLogoutCSRF(t *testing.T) {
	h, db, sm := newAuthTestHandler(t)
	router := authTestRouter(h, db, sm)
	if rr := authRequest(router, http.MethodGet, "/account", nil); rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != "/login" {
		t.Errorf("anonymous account access = %d %q", rr.Code, rr.Header().Get("Location"))
	}
	if rr := authRequest(router, http.MethodGet, "/logout", nil); rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET logout = %d", rr.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/logout", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Origin", "https://evil.example")
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("cross-site logout = %d", rr.Code)
	}
}

func TestAccountLanguagePreference(t *testing.T) {
	h, db, sm := newAuthTestHandler(t)
	user := createTestUser(t, db, testUser{Email: "language@example.com", Name: "Language user", Role: model.RolePublic})
	req := requestWithSession(sm, httptest.NewRequest(http.MethodGet, "/account", nil))
	req.Header.Set("Accept-Language", "en")
	req = addUserToContext(req, &user)
	sm.Put(req.Context(), middleware.SessionKeyAdminLang, "ru")
	rr := httptest.NewRecorder()
	h.Account(rr, req)
	if !strings.Contains(rr.Body.String(), `lang="ru"`) || !strings.Contains(rr.Body.String(), "Моя учётная запись") {
		t.Error("saved language preference did not override Accept-Language")
	}
}

// TestLoginFormShowsFormToStaleSession checks that a session the protected
// routes would refuse, here one from before a password change, gets the
// login form rather than a redirect to a dashboard that signs it out.
func TestLoginFormShowsFormToStaleSession(t *testing.T) {
	h, db, sm := newAuthTestHandler(t)
	user := createTestUser(t, db, testUser{Email: "editor@example.com", Name: "Editor", Role: model.RoleEditor})
	if _, err := db.Exec(`UPDATE users SET session_version = 1 WHERE id = ?`, user.ID); err != nil {
		t.Fatal(err)
	}
	router := authTestRouter(h, db, sm)
	for version, want := range map[int64]int{0: http.StatusOK, 1: http.StatusSeeOther} {
		ctx, err := sm.Load(t.Context(), "")
		if err != nil {
			t.Fatal(err)
		}
		sm.Put(ctx, middleware.SessionKeyUserID, user.ID)
		sm.Put(ctx, middleware.SessionKeyUserSessionVersion, version)
		token, _, err := sm.Commit(ctx)
		if err != nil {
			t.Fatal(err)
		}
		rr := authRequest(router, http.MethodGet, "/login", nil, &http.Cookie{Name: sm.Cookie.Name, Value: token})
		if rr.Code != want {
			t.Errorf("GET /login with session version %d = %d %q, want %d", version, rr.Code, rr.Header().Get("Location"), want)
		}
	}
}
