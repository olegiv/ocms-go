// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"bytes"
	"encoding/json"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// captureLogs routes slog output to a buffer for the rest of the test.
// slog.SetDefault also points the log package at the new handler, and
// restoring the default slog logger does not undo that, so the log package's
// writer and flags are restored separately.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous, writer, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	return &buf
}

func postCSPReport(body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, RouteCSPReport, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/csp-report")
	rr := httptest.NewRecorder()
	CSPReport(rr, req)
	return rr
}

// TestCSPReportLogsBothFormats checks that violations sent through report-uri
// and through the Reporting API are both logged with their key fields.
func TestCSPReportLogsBothFormats(t *testing.T) {
	logs := captureLogs(t)

	legacy := `{"csp-report":{"document-uri":"https://site.example/about","violated-directive":"script-src-elem","effective-directive":"script-src-elem","blocked-uri":"https://evil.example/x.js","source-file":"https://site.example/about","line-number":42,"disposition":"enforce"}}`
	if rr := postCSPReport(legacy); rr.Code != http.StatusNoContent {
		t.Fatalf("legacy report: status %d, want 204", rr.Code)
	}
	batch := `[{"type":"csp-violation","body":{"documentURL":"https://site.example/","effectiveDirective":"frame-src","blockedURL":"https://frames.example/","lineNumber":7,"disposition":"enforce"}},{"type":"deprecation","body":{"id":"x"}}]`
	if rr := postCSPReport(batch); rr.Code != http.StatusNoContent {
		t.Fatalf("Reporting API batch: status %d, want 204", rr.Code)
	}

	out := logs.String()
	for _, want := range []string{
		"blocked=https://evil.example/x.js", "directive=script-src-elem", "line=42",
		"blocked=https://frames.example/", "directive=frame-src", "line=7",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
	if got := strings.Count(out, "csp violation"); got != 2 {
		t.Errorf("logged %d violations, want 2 (the deprecation report is not one)", got)
	}
}

// TestCSPReportBoundsInput checks the limits that keep an anonymous endpoint
// from flooding or corrupting the log: body size, report count, field length
// and control characters.
func TestCSPReportBoundsInput(t *testing.T) {
	logs := captureLogs(t)

	if rr := postCSPReport(`{"csp-report":{"blocked-uri":"` + strings.Repeat("a", maxCSPReportBytes) + `"}}`); rr.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: status %d, want 413", rr.Code)
	}
	if rr := postCSPReport(`not json`); rr.Code != http.StatusBadRequest {
		t.Errorf("malformed body: status %d, want 400", rr.Code)
	}

	entry := `{"type":"csp-violation","body":{"blockedURL":"https://x.example/"}}`
	postCSPReport("[" + strings.TrimSuffix(strings.Repeat(entry+",", 15), ",") + "]")
	if got := strings.Count(logs.String(), "csp violation"); got != maxCSPReportsPerRequest {
		t.Errorf("logged %d reports from one request, want %d", got, maxCSPReportsPerRequest)
	}

	field := cspReportField(map[string]any{"blocked-uri": "https://a.example/\nforged=1\x1b[31m" + strings.Repeat("b", 400)}, "blocked-uri")
	if strings.ContainsAny(field, "\n\x1b") {
		t.Errorf("control characters survived: %q", field)
	}
	if n := len([]rune(field)); n != 256 {
		t.Errorf("field length %d, want 256", n)
	}
}

// TestCSPReportDropsURLQueries checks that URL-valued report fields are
// logged without their query and fragment. A violation on the OAuth consent
// page otherwise wrote its state and PKCE challenge to the log (2026-11-03
// audit A-2).
//
// Bug state: log document-uri, blocked-uri or source-file with
// cspReportField and this fails.
func TestCSPReportDropsURLQueries(t *testing.T) {
	logs := captureLogs(t)
	const page = "https://cms.test/oauth/authorize?client_id=x&state=SECRET-STATE&code_challenge=SECRET-CHALLENGE#SECRET-FRAGMENT"
	report := `{"csp-report":{"document-uri":"` + page + `","blocked-uri":"` + page + `","source-file":"` + page + `","effective-directive":"script-src-elem"}}`
	if rr := postCSPReport(report); rr.Code != http.StatusNoContent {
		t.Fatalf("report: status %d, want 204", rr.Code)
	}
	out := logs.String()
	if strings.Contains(out, "SECRET") {
		t.Fatalf("URL query or fragment reached the log:\n%s", out)
	}
	for _, want := range []string{"document=https://cms.test/oauth/authorize", "blocked=https://cms.test/oauth/authorize", "source=https://cms.test/oauth/authorize"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
}

func TestCSPReportDirectiveNameOnly(t *testing.T) {
	logs := captureLogs(t)
	postCSPReport(`{"csp-report":{"document-uri":"https://site.example/download","violated-directive":"script-src 'self' 'nonce-PRIVATE' https://private.example"}}`)
	postCSPReport(`[{"type":"csp-violation","body":{"effectiveDirective":"style-src 'nonce-PRIVATE'"}}]`)
	out := logs.String()
	if strings.Contains(out, "PRIVATE") || strings.Contains(out, "private.example") || !strings.Contains(out, "directive=script-src ") || !strings.Contains(out, "directive=style-src ") {
		t.Error("expected only directive names without policy values")
	}
	if got := strings.Count(out, "directive_had_nonce=true"); got != 2 {
		t.Errorf("nonce flagged in %d reports, want both formats", got)
	}
}

func TestCSPReportDirectiveHadNonce(t *testing.T) {
	logs := captureLogs(t)
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, nil)))
	const batch = `[
		{"type":"csp-violation","body":{"effectiveDirective":"script-src 'self' 'Nonce-PRIVATE+g/=='"}},
		{"type":"csp-violation","body":{"effectiveDirective":"style-src","originalPolicy":"style-src 'nonce-PRIVATE'"}},
		{"type":"csp-violation","body":{"effectiveDirective":"img-src https://example.org/nonce-PRIVATE 'nonce-' 'nonce-PRIVATE'junk"}},
		{"type":"csp-violation","body":{"effectiveDirective":"default-src 'self'; script-src 'nonce-PRIVATE'"}},
		{"type":"csp-violation","body":{"effectiveDirective":"'nonce-PRIVATE'"}},
		{"type":"csp-violation","body":{}}
	]`
	postCSPReport(batch)
	postCSPReport(`{"csp-report":{"effective-directive":"script-src-elem","violated-directive":"script-src 'nonce-PRIVATE'"}}`)
	postCSPReport(`{"csp-report":{"effective-directive":" ","violated-directive":"script-src 'nonce-PRIVATE_-A';"}}`)
	postCSPReport(`{"csp-report":{"effective-directive":"style-src 'nonce-PRIVATEa'","violated-directive":"script-src"}}`)
	if strings.Contains(logs.String(), "PRIVATE") {
		t.Fatal("directive source reached the log")
	}

	decoder := json.NewDecoder(logs)
	for i, want := range []struct {
		directive string
		hadNonce  bool
	}{
		{"script-src", true},
		{"style-src", false},
		{"img-src", false},
		{"default-src", false},
		{"", false},
		{"", false},
		{"script-src-elem", false},
		{"script-src", true},
		{"style-src", true},
	} {
		var entry map[string]any
		if err := decoder.Decode(&entry); err != nil {
			t.Fatalf("report %d: %v", i, err)
		}
		if entry["directive"] != want.directive || entry["directive_had_nonce"] != want.hadNonce {
			t.Errorf("report %d: want directive %q and boolean directive_had_nonce=%t", i, want.directive, want.hadNonce)
		}
	}
}

func TestCSPReportSparseLegacyFields(t *testing.T) {
	logs := captureLogs(t)
	const sparse = `{"csp-report":{"document-uri":"https://site.example/download?private","effective-directive":"","violated-directive":"script-src 'self'"}}`
	if postCSPReport(sparse).Code != http.StatusNoContent || !strings.Contains(logs.String(), `document=https://site.example/download directive=script-src blocked="" source="" line="" disposition=""`) {
		t.Error("expected legacy directive fallback and empty missing fields")
	}
}
