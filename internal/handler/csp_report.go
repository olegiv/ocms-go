// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/olegiv/ocms-go/internal/util"
)

const (
	// maxCSPReportBytes bounds a report request; browsers send well under 4 KiB
	// per violation and batch only a few.
	maxCSPReportBytes = 16 << 10
	// maxCSPReportsPerRequest bounds how many reports one request can log.
	maxCSPReportsPerRequest = 10
)

// CSPReport handles POST /csp-report, where browsers send
// Content-Security-Policy violation reports through report-uri; the Reporting
// API format is accepted too. Each report is logged with bounded, sanitized
// fields, so a blocked script or a missing module host shows up in the logs
// instead of failing silently in the browser. Anyone can post here, so the
// route is rate-limited per IP and the request writes nothing but a log line.
func CSPReport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxCSPReportBytes)
	var raw json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	for _, report := range cspReports(raw) {
		directive, hadNonce := cspReportDirective(report)
		slog.Warn("csp violation",
			"document", cspReportURL(report, "document-uri", "documentURL"),
			"directive", directive,
			"blocked", cspReportURL(report, "blocked-uri", "blockedURL"),
			"source", cspReportURL(report, "source-file", "sourceFile"),
			"line", cspReportField(report, "line-number", "lineNumber"),
			"disposition", cspReportField(report, "disposition"),
			"directive_had_nonce", hadNonce,
		)
	}
	w.WriteHeader(http.StatusNoContent)
}

// cspReports extracts violation bodies from either format: the legacy
// {"csp-report": {...}} object, or a Reporting API array of
// {"type": "csp-violation", "body": {...}} entries.
func cspReports(raw json.RawMessage) []map[string]any {
	var legacy struct {
		Report map[string]any `json:"csp-report"`
	}
	if json.Unmarshal(raw, &legacy) == nil && legacy.Report != nil {
		return []map[string]any{legacy.Report}
	}

	var batch []struct {
		Type string         `json:"type"`
		Body map[string]any `json:"body"`
	}
	if json.Unmarshal(raw, &batch) != nil {
		return nil
	}
	var reports []map[string]any
	for _, entry := range batch {
		if entry.Type == "csp-violation" && entry.Body != nil {
			reports = append(reports, entry.Body)
			if len(reports) == maxCSPReportsPerRequest {
				break
			}
		}
	}
	return reports
}

var (
	cspDirectiveName = regexp.MustCompile(`^[a-zA-Z0-9-]+$`)
	cspNonceSource   = regexp.MustCompile(`^'(?i:nonce-)[a-zA-Z0-9+/_-]+={0,2}'$`)
)

// cspReportDirective logs only the name and whether its discarded source
// list contained a nonce. A nonce in another directive or policy doesn't count.
func cspReportDirective(report map[string]any) (name string, hadNonce bool) {
	for _, key := range []string{"effective-directive", "effectiveDirective", "violated-directive"} {
		value, _ := report[key].(string)
		directive, _, _ := strings.Cut(value, ";")
		fields := strings.Fields(directive)
		if len(fields) == 0 {
			continue
		}
		// A malformed report can put a quoted source in the name position.
		if !cspDirectiveName.MatchString(fields[0]) {
			return "", false
		}
		return util.BoundedLogField(fields[0]), slices.ContainsFunc(fields[1:], cspNonceSource.MatchString)
	}
	return "", false
}

// cspReportURL is cspReportField for URL-valued fields, without the query
// and fragment: a page such as /oauth/authorize carries OAuth state and PKCE
// values in its URL, and those must not reach the logs.
func cspReportURL(report map[string]any, keys ...string) string {
	value := cspReportField(report, keys...)
	if i := strings.IndexAny(value, "?#"); i >= 0 {
		value = value[:i]
	}
	return value
}

// cspReportField returns the first of keys present in report as a string
// without control characters, truncated to the shared log field limit.
func cspReportField(report map[string]any, keys ...string) string {
	for _, key := range keys {
		var value string
		switch v := report[key].(type) {
		case string:
			value = v
		case float64:
			value = strconv.FormatFloat(v, 'f', -1, 64)
		default:
			continue
		}
		return util.BoundedLogField(value)
	}
	return ""
}
