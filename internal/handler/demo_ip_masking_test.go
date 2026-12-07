// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/render"
	"github.com/olegiv/ocms-go/internal/store"
)

// TestDemoModeMasksVisitorIPs fails when an admin page shows a visitor's full
// IP address in demo mode. The demo publishes its admin credentials, and
// trusting Fly's proxy made it record real client addresses, which are
// personal data: form submissions and Event Log details showed them in full.
//
// IsDemoMode reads OCMS_DEMO_MODE once per process, so the checks run in a
// child process started with it set.
func TestDemoModeMasksVisitorIPs(t *testing.T) {
	if os.Getenv("OCMS_HANDLER_DEMO_IP_CHILD") != "1" {
		pattern := "^" + regexp.QuoteMeta(t.Name()) + "$"
		cmd := exec.Command(os.Args[0], "-test.run="+pattern, "-test.count=1", "-test.v") // #nosec G204 -- re-runs this test binary
		cmd.Env = append(os.Environ(), "OCMS_DEMO_MODE=true", "OCMS_HANDLER_DEMO_IP_CHILD=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("demo-mode run failed: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "--- PASS: "+t.Name()) {
			t.Fatalf("demo-mode run did not run %s:\n%s", t.Name(), out)
		}
		return
	}
	if !middleware.IsDemoMode() {
		t.Fatal("the child run must be in demo mode")
	}
	const visitor4, visitor6 = "198.51.100.7", "2001:db8::7"

	details := formatMetadata(fmt.Sprintf(`{"ip":%q,"peer":%q,"addr":"%s:443","path":"/.env"}`, visitor4, visitor6, visitor4))
	if strings.Contains(details, visitor4) || strings.Contains(details, visitor6) {
		t.Errorf("Event Log details show a visitor address: %s", details)
	}
	if !strings.Contains(details, "path: /.env") {
		t.Errorf("Event Log details lost a non-address value: %s", details)
	}
	nested := formatMetadata(fmt.Sprintf(`{"client":{"ip":%q,"hops":[%q,"edge"]}}`, visitor4, visitor6))
	if strings.Contains(nested, visitor4) || strings.Contains(nested, visitor6) || !strings.Contains(nested, "edge") {
		t.Errorf("nested Event Log details = %s, want the addresses masked and the rest kept", nested)
	}

	events := convertEventItems([]EventWithUser{{IPAddress: visitor4}}, &render.Renderer{}, false)
	if events[0].IPAddress == visitor4 || events[0].RawIPAddress != "" {
		t.Errorf("Event Log row shows %q (raw %q)", events[0].IPAddress, events[0].RawIPAddress)
	}

	submission := store.FormSubmission{ID: 1, IpAddress: sql.NullString{String: visitor6, Valid: true}}
	list := convertSubmissionsListViewData(SubmissionsListData{
		Form:        store.Form{ID: 7, Name: "Contact", Slug: "contact"},
		Submissions: []SubmissionListItem{{Submission: submission}},
		Pagination:  BuildAdminPagination(1, 1, 20, "/admin/forms/7/submissions", nil),
	}, &render.Renderer{}, "en")
	if got := list.Submissions[0].IPAddress; strings.Contains(got, "2001:db8") {
		t.Errorf("submission list shows %q", got)
	}
	view := convertSubmissionViewViewData(SubmissionViewData{
		Form:       store.Form{ID: 7, Name: "Contact"},
		Submission: submission,
	}, &render.Renderer{}, "en")
	if strings.Contains(view.IPAddress, "2001:db8") {
		t.Errorf("submission view shows %q", view.IPAddress)
	}

	// Every field of the view data, not only IPAddress: any field the
	// template renders, attributes included, comes from here.
	for name, data := range map[string]any{"events": events, "submission list": list, "submission view": view} {
		encoded, err := json.Marshal(data)
		if err != nil {
			t.Fatalf("encoding %s: %v", name, err)
		}
		if strings.Contains(string(encoded), visitor4) || strings.Contains(string(encoded), visitor6) {
			t.Errorf("%s view data carries a visitor address: %s", name, encoded)
		}
	}
}

// TestAdminViewIPFieldsAreMasked fails when handler code fills an admin view's
// IPAddress field without middleware.MaskIPInDemoMode. Every such field is
// shown to whoever holds the demo's published admin login.
//
// Bug state: set IPAddress: s.Submission.IpAddress.String in
// convertSubmissionsListViewData again and this names the line.
func TestAdminViewIPFieldsAreMasked(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || !isAdminViewType(lit.Type) {
				return true
			}
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if key, ok := kv.Key.(*ast.Ident); !ok || key.Name != "IPAddress" {
					continue
				}
				checked++
				if !isMaskCall(kv.Value) {
					t.Errorf("%s: admin view IPAddress is not passed through middleware.MaskIPInDemoMode",
						fset.Position(kv.Pos()))
				}
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("found no admin view IPAddress fields; the scan is broken and this test is vacuous")
	}
}

// isAdminViewType reports whether expr names a type from the adminviews package.
func isAdminViewType(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "adminviews"
}

// isMaskCall reports whether expr is a middleware.MaskIPInDemoMode(...) call.
func isMaskCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "MaskIPInDemoMode"
}
