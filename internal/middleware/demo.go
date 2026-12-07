// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package middleware

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
)

// Demo mode configuration
var (
	demoMode     bool
	demoModeOnce sync.Once
)

// IsDemoMode returns true if the application is running in demo mode.
// Demo mode is enabled when OCMS_DEMO_MODE=true environment variable is set.
func IsDemoMode() bool {
	demoModeOnce.Do(func() {
		demoMode = os.Getenv("OCMS_DEMO_MODE") == "true"
	})
	return demoMode
}

// MaskIPInDemoMode returns ip unchanged outside demo mode. In demo mode it
// keeps only the first IPv4 octet and hides IPv6 and anything else entirely.
// A demo publishes its admin credentials, so the admin views that show a
// visitor's address, which is personal data, use it: the Event Log (column
// and details), the Sentinel ban list and form submissions
// (TestAdminViewIPFieldsAreMasked). The submissions export is blocked in
// demo mode.
func MaskIPInDemoMode(ip string) string {
	if !IsDemoMode() {
		return ip
	}
	// IPv6 (multiple colons)
	if strings.Count(ip, ":") > 1 {
		return "****:****:****:****"
	}
	// Strip a port (single colon = host:port)
	host := ip
	if idx := strings.LastIndex(ip, ":"); idx != -1 {
		host = ip[:idx]
	}
	if parts := strings.Split(host, "."); len(parts) == 4 {
		return parts[0] + ".*.*.*"
	}
	return "***"
}

// DemoRestriction defines a type of restriction in demo mode.
type DemoRestriction string

// Demo mode restrictions - operations that are blocked in demo mode.

const (
	// RestrictionContentReadOnly blocks all content modifications in demo mode.
	RestrictionContentReadOnly  DemoRestriction = "content_read_only"
	RestrictionUnpublishContent DemoRestriction = "unpublish_content"
	RestrictionDeletePage       DemoRestriction = "delete_page"
	RestrictionDeleteMedia      DemoRestriction = "delete_media"
	RestrictionDeleteCategory   DemoRestriction = "delete_category"
	RestrictionDeleteTag        DemoRestriction = "delete_tag"
	RestrictionDeleteMenu       DemoRestriction = "delete_menu"
	RestrictionDeleteMenuItem   DemoRestriction = "delete_menu_item"
	RestrictionDeleteForm       DemoRestriction = "delete_form"
	RestrictionDeleteWidget     DemoRestriction = "delete_widget"

	// RestrictionCreateUser blocks user management in demo mode.
	RestrictionCreateUser DemoRestriction = "create_user"
	RestrictionDeleteUser DemoRestriction = "delete_user"
	RestrictionEditUser   DemoRestriction = "edit_user"
	RestrictionChangeRole DemoRestriction = "change_role"

	// RestrictionEditConfig blocks system configuration changes in demo mode.
	RestrictionEditConfig    DemoRestriction = "edit_config"
	RestrictionEditLanguages DemoRestriction = "edit_languages"

	// RestrictionAPIKeys blocks security-sensitive operations in demo mode.
	RestrictionAPIKeys         DemoRestriction = "api_keys"
	RestrictionWebhooks        DemoRestriction = "webhooks"
	RestrictionExportData      DemoRestriction = "export_data"
	RestrictionImportData      DemoRestriction = "import_data"
	RestrictionModules         DemoRestriction = "modules"
	RestrictionModuleSettings  DemoRestriction = "module_settings"
	RestrictionThemeSettings   DemoRestriction = "theme_settings"
	RestrictionThemeManagement DemoRestriction = "theme_management"
	RestrictionClearCache      DemoRestriction = "clear_cache"

	// RestrictionSQLExecution blocks direct SQL execution in demo mode.
	RestrictionSQLExecution DemoRestriction = "sql_execution"

	// RestrictionScheduler blocks scheduler management in demo mode.
	RestrictionScheduler DemoRestriction = "scheduler"

	// RestrictionSentinel blocks Sentinel bans, auto-ban paths, whitelist
	// entries and settings in demo mode: the admin login is published, and
	// one visitor's entry would apply to every other visitor.
	RestrictionSentinel DemoRestriction = "sentinel"

	// RestrictionTwoFactor blocks two-factor enrollment in demo mode: the
	// seeded accounts are shared, so one visitor's authenticator would lock
	// every other visitor out.
	RestrictionTwoFactor DemoRestriction = "two_factor"
)

// DemoModeMessage is the user-friendly message shown when an action is blocked.
const DemoModeMessage = "This action is disabled in demo mode"

// DemoModeMessageDetailed returns a detailed message for a specific restriction.
func DemoModeMessageDetailed(restriction DemoRestriction) string {
	messages := map[DemoRestriction]string{
		RestrictionContentReadOnly:  "Content is read-only in demo mode",
		RestrictionUnpublishContent: "Unpublishing content is disabled in demo mode",
		RestrictionDeletePage:       "Deleting pages is disabled in demo mode",
		RestrictionDeleteMedia:      "Deleting media is disabled in demo mode",
		RestrictionDeleteCategory:   "Deleting categories is disabled in demo mode",
		RestrictionDeleteTag:        "Deleting tags is disabled in demo mode",
		RestrictionDeleteMenu:       "Deleting menus is disabled in demo mode",
		RestrictionDeleteMenuItem:   "Deleting menu items is disabled in demo mode",
		RestrictionDeleteForm:       "Deleting forms is disabled in demo mode",
		RestrictionDeleteWidget:     "Deleting widgets is disabled in demo mode",
		RestrictionCreateUser:       "Creating users is disabled in demo mode",
		RestrictionDeleteUser:       "Deleting users is disabled in demo mode",
		RestrictionEditUser:         "Editing users is disabled in demo mode",
		RestrictionChangeRole:       "Changing user roles is disabled in demo mode",
		RestrictionEditConfig:       "Editing site configuration is disabled in demo mode",
		RestrictionEditLanguages:    "Editing languages is disabled in demo mode",
		RestrictionAPIKeys:          "API key management is disabled in demo mode",
		RestrictionWebhooks:         "Webhook management is disabled in demo mode",
		RestrictionExportData:       "Data export is disabled in demo mode",
		RestrictionImportData:       "Data import is disabled in demo mode",
		RestrictionModules:          "Module management is disabled in demo mode",
		RestrictionModuleSettings:   "Changing module settings is disabled in demo mode",
		RestrictionThemeSettings:    "Changing theme settings is disabled in demo mode",
		RestrictionThemeManagement:  "Importing and deleting themes is disabled in demo mode",
		RestrictionClearCache:       "Clearing cache is disabled in demo mode",
		RestrictionSQLExecution:     "SQL execution is disabled in demo mode",
		RestrictionScheduler:        "Scheduler management is disabled in demo mode",
		RestrictionSentinel:         "Sentinel is read-only in demo mode",
		RestrictionTwoFactor:        "Two-factor authentication is disabled in demo mode",
	}

	if msg, ok := messages[restriction]; ok {
		return msg
	}
	return DemoModeMessage
}

// BlockInDemoMode creates middleware that blocks the request in demo mode.
// Use this to wrap entire routes that should be completely disabled.
func BlockInDemoMode(restriction DemoRestriction) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !IsDemoMode() {
				next.ServeHTTP(w, r)
				return
			}

			// Check if this is an API request
			if strings.HasPrefix(r.URL.Path, "/api/") {
				http.Error(w, DemoModeMessageDetailed(restriction), http.StatusForbidden)
				return
			}

			// For web requests, redirect with flash message
			// Set a cookie that the handler can read to show a flash message
			http.SetCookie(w, &http.Cookie{
				Name:     "demo_blocked",
				Value:    string(restriction),
				Path:     "/",
				MaxAge:   5, // Short-lived cookie
				HttpOnly: true,
				SameSite: http.SameSiteLaxMode,
				Secure:   true,
			})

			// Redirect back to referrer or admin dashboard
			SafeRefererRedirect(w, r, "/admin/")
		})
	}
}

// BlockDeleteInDemoMode creates middleware that blocks DELETE requests in demo mode.
// Allows GET, POST (for create/edit), but blocks DELETE operations.
func BlockDeleteInDemoMode(restriction DemoRestriction) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !IsDemoMode() {
				next.ServeHTTP(w, r)
				return
			}

			// Block DELETE method and POST requests to /delete paths
			if r.Method == http.MethodDelete ||
				(r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/delete")) {

				if strings.HasPrefix(r.URL.Path, "/api/") {
					http.Error(w, DemoModeMessageDetailed(restriction), http.StatusForbidden)
					return
				}

				http.SetCookie(w, &http.Cookie{
					Name:     "demo_blocked",
					Value:    string(restriction),
					Path:     "/",
					MaxAge:   5,
					Secure:   true,
					HttpOnly: true,
					SameSite: http.SameSiteLaxMode,
				})

				SafeRefererRedirect(w, r, "/admin/")
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// BlockWriteInDemoMode creates middleware that blocks POST/PUT/DELETE in demo mode.
// Use for routes where all modifications should be blocked.
func BlockWriteInDemoMode(restriction DemoRestriction) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !IsDemoMode() {
				next.ServeHTTP(w, r)
				return
			}

			// Allow GET requests (viewing)
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				next.ServeHTTP(w, r)
				return
			}

			// Block all write operations
			if strings.HasPrefix(r.URL.Path, "/api/") {
				http.Error(w, DemoModeMessageDetailed(restriction), http.StatusForbidden)
				return
			}

			http.SetCookie(w, &http.Cookie{
				Name:     "demo_blocked",
				Value:    string(restriction),
				Path:     "/",
				MaxAge:   5,
				HttpOnly: true,
				SameSite: http.SameSiteLaxMode,
				Secure:   true,
			})

			SafeRefererRedirect(w, r, "/admin/")
		})
	}
}

// SafeRefererRedirect issues a 303 to the Referer header when it is same-origin
// (relative path or absolute URL on r.Host with http(s) scheme), or to the
// fallback path otherwise. Without this guard the bare Referer would be a
// phishing pivot: an attacker can plant a link to an action that redirects
// back (a blocked demo-mode action, the language switch), and the response
// forwards the visitor's browser to an arbitrary URL the attacker controls.
// Every redirect to the Referer must go through it
// (TestRefererRedirectsUseSafeHelper).
func SafeRefererRedirect(w http.ResponseWriter, r *http.Request, fallback string) {
	target := fallback
	if raw := r.Header.Get("Referer"); raw != "" {
		if u, err := url.Parse(raw); err == nil {
			relative := u.Host == "" && (u.Scheme == "" || u.Scheme == "http" || u.Scheme == "https")
			absoluteSameOrigin := u.Host == r.Host && (u.Scheme == "http" || u.Scheme == "https")
			if relative || absoluteSameOrigin {
				// A same-origin Referer can still smuggle a cross-origin
				// destination via a Path that starts with a literal "//":
				// http.Redirect would emit a scheme-relative Location
				// (e.g. "//evil.example/x") and the browser would navigate
				// to the embedded host. Reject any RequestURI whose first
				// two bytes are "//".
				reqURI := u.RequestURI()
				if reqURI != "" && !strings.HasPrefix(reqURI, "//") {
					target = reqURI
				}
			}
		}
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// GetDemoBlockedMessage reads and clears the demo_blocked cookie,
// returning the restriction message if present.
func GetDemoBlockedMessage(w http.ResponseWriter, r *http.Request) string {
	cookie, err := r.Cookie("demo_blocked")
	if err != nil {
		return ""
	}

	// Clear the cookie
	http.SetCookie(w, &http.Cookie{
		Name:     "demo_blocked",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   true,
	})

	return DemoModeMessageDetailed(DemoRestriction(cookie.Value))
}
