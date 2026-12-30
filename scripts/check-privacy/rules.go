// Copyright (c) 2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strings"
)

const (
	demoFile = "fly.toml.example"
	// Split the keyword so the rules can scan their own source without an exemption.
	reservedMode = "stag" + "ing"
	importTest   = "internal/handler/import_" + reservedMode + "_test.go"
)

var (
	svgPath     = regexp.MustCompile(`<path d="[Mm0-9a-zA-Z., -]+"`)
	appKey      = regexp.MustCompile(`(?i)^\s*["']?app["']?\s*=`)
	environment = regexp.MustCompile(`(?i)(^|[^a-z])` + reservedMode + `([^a-z]|$)`)
	flyHost     = regexp.MustCompile(`(?i)[a-z0-9_-]+\.(fly\.dev|flycast|internal)\b`)
	appJSON     = regexp.MustCompile(`(?i)"app"\s*:\s*"[a-z0-9-]+"`)
	flyCommand  = regexp.MustCompile(`(?i)\b(?:FLY_APP(?:_NAME)?\s*[:=]\s*|(?:fly|flyctl)\s+(?:apps\s+(?:create|destroy)\s+|[^\n]*?(?:--app|-a|--name)[ =]+))["']?[a-z0-9][a-z0-9-]*\b`)
	profile     = regexp.MustCompile(`(?im)^\s*(?:\[\[?(?:http_service|services|mounts)\]|\bprimary_region\s*=)`)
	address     = regexp.MustCompile(`(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b|(?i)\b[a-f0-9]{1,4}:[a-f0-9:]*:[a-f0-9:]*`)
	target      = regexp.MustCompile(`(?i)\b(?:OCMS_SITE_URL["']?\s*[:=]\s*["']?https?://|(?:root|deploy)@)([a-z0-9.-]+)`)
	setenvCall  = regexp.MustCompile(`\bSetenv\(\s*["\x60](OCMS_[A-Z_]+|FLY_[A-Z_]+)["\x60]\s*,\s*["\x60]`)
	flyToken    = regexp.MustCompile(`(?i)\bFlyV1\s+[a-z0-9_+/=.-]{16,}`)
	credentials = regexp.MustCompile(`(?i)\b(?:FLY_(?:API|ACCESS)_TOKEN|OCMS_(?:SESSION_SECRET|MFA_KEY|SEED_ADMIN_PASSWORD)|PrivateKey)["']?\s*[:=]\s*["']?(?:FlyV1\s+)?([^\s"',;}\x60]+)`)
	privateID   = regexp.MustCompile(`(?i)\b(?:vol_|vs_)[a-z0-9]{12,}\b|-----BEGIN (?:OPENSSH |RSA |EC )?PRIVATE KEY-----`)
)

func allowedHost(file, host string) bool {
	host = strings.ToLower(host)
	if label, ok := strings.CutSuffix(host, ".internal"); ok {
		switch label {
		case "dify":
			return file == ".env.example" || file == "cmd/ocms/main_policy_test.go" || file == "internal/config/config_test.go" || file == "modules/embed/origin_policy_test.go"
		case "hop2":
			return file == "internal/handler/frontend_test.go"
		case "google":
			return file == "internal/scheduler/validation.go" || file == "internal/scheduler/validation_test.go"
		case "db":
			return file == "modules/migrator/.env.example" || file == "modules/migrator/sources/shared/dsn_test.go" || file == "modules/migrator/sources/shared/shared_test.go" || file == "modules/migrator/status_drift_test.go"
		}
	}
	if !strings.HasSuffix(host, ".fly.dev") {
		return false
	}
	switch strings.TrimSuffix(host, ".fly.dev") {
	case "example-ocms-demo":
		return file == demoFile || file == "cmd/ocms/site_url_test.go"
	case "fixture-demo", "other":
		return file == "cmd/ocms/fly_demo_deploy_test.go"
	case "ocms-demo":
		return file == "README.md" || file == "internal/config/config_test.go"
	case "demo-ocms--demo":
		return file == "README.md"
	}
	return false
}

// Existing test inputs, examples and network policy constants. Match by
// file and address so additional literals in those files still get checked.
//
//go:embed addresses.txt
var addresses string

var fixtures = func() map[string][]string {
	index := make(map[string][]string)
	for line := range strings.Lines(addresses) {
		fields := strings.Fields(line)
		if len(fields) > 1 {
			index[fields[0]] = fields[1:]
		}
	}
	return index
}()

func allowedAddress(file string, ip netip.Addr) bool {
	if ip.IsLoopback() || ip.IsUnspecified() {
		return true
	}
	for _, block := range []string{"192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24", "2001:db8::/32"} {
		if netip.MustParsePrefix(block).Contains(ip) {
			return true
		}
	}
	return slices.Contains(fixtures[file], ip.String())
}

func pathViolation(file string) bool {
	lower := strings.ToLower(file)
	name := path.Base(lower)
	if (environment.MatchString(file) && file != importTest) ||
		flyHost.MatchString(file) || privateID.MatchString(file) || address.MatchString(file) {
		return true
	}
	if name == ".env" || strings.HasPrefix(name, ".env.") {
		return file != ".env.example" && file != ".env.example.prod" && file != "modules/migrator/.env.example"
	}
	if strings.HasPrefix(name, "fly") && strings.Contains(name, ".toml") {
		return file != demoFile
	}
	if strings.HasPrefix(lower, ".fly/") {
		return file != ".fly/README.md" && file != ".fly/scripts/deploy.sh" && file != ".fly/scripts/reset-demo.sh"
	}
	return strings.Contains(lower, "ocms-deploy-private/") || strings.HasSuffix(name, ".key") ||
		strings.HasSuffix(name, ".pem") || (strings.HasPrefix(name, "stage-") && strings.HasSuffix(name, ".sh"))
}

// These phrases refer to a supported config value or temporary files.
// Keep exceptions local to the relevant file. Every other rule still applies.
var ordinaryUses = map[string][]string{
	".gitignore":                                      {"workflow's {mode} and archives"},
	"docker-compose.yml":                              {"import {mode}, media export"},
	"internal/config/config.go":                       {`"development", "{mode}", "production"`},
	"internal/config/config_test.go":                  {`"{mode}"`, "OCMS_ENV={mode}", "{mode} did not get", "{mode} starts with"},
	"cmd/ocms/env_comparison_drift_test.go":           {`"{mode}": true`},
	"scripts/install-git-guard.py":                    {"{mode} = Path(", "{mode} / name", "{mode} / (name", "{{mode}}", "rmtree({mode})"},
	"dsh-git-guard/test_git_guard.py":                 {"test_{mode}_failure_leaves_installation_unchanged"},
	"cmd/ocmsctl/migration_test.go":                   {"private {mode} left behind"},
	importTest:                                        {"own {mode} files"},
	"internal/handler/importexport.go":                {"sessions table. {mode} is"},
	"internal/handler/importexport_test.go":           {"{mode} area (staged="},
	"internal/theme/archive.go":                       {"theme {mode} directory"},
	"internal/theme/archive_test.go":                  {"private {mode} directories"},
	"internal/sitectl/privilege_regression_test.go":   {"failed after {mode},", "{mode} made releases"},
	"internal/sitectl/recovery_regression_test.go":    {"{mode} an upload"},
	"internal/sitectl/release.go":                     {"{mode}, err :=", "RemoveAll({mode})", "Join({mode},"},
	"internal/transfer/exporter.go":                   {"keep {mode} —", "{mode} can outlast the request"},
	"internal/transfer/media_export_contract_test.go": {"want {mode} to stop"},
}

func allowedTerm(file, line string) bool {
	// Match the actual spelling once. A second mention still fails.
	line = strings.Replace(line, "S"+reservedMode[1:], reservedMode, 1)
	for _, pattern := range ordinaryUses[file] {
		phrase := strings.Replace(pattern, "{mode}", reservedMode, 1)
		if strings.Contains(line, phrase) {
			return !environment.MatchString(strings.Replace(line, phrase, "", 1))
		}
	}
	return false
}

// Ignore partial matches such as a CSS pseudo-element starting with hex digits.
func isWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
}

// The production-mode tests require fixed valid keys. Scope exceptions to
// their exact test inputs without duplicating those literals here.
func fixtureCredential(file, value string) bool {
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(value)))
	switch file {
	case "cmd/ocms/claude_workflow_drift_test.go":
		return value == "[" // start of a regex character class
	case "cmd/ocms/fly_private_profiles_test.go":
		return value == ")" // end of the empty-assignment assertion
	case "cmd/ocms/browser_test.go":
		return value == "private"
	case "internal/config/config_test.go":
		return value == "a" // prose about a short password
	case "cmd/ocms/config_docs_drift_test.go":
		return sum == "54a8da7b0aafd143983649be5645f9ae5cdaa2576af0d86a810fca574a6b7210" ||
			sum == "7bdeccb7acd8088cc3250a9cbd60880bb1caecc10e20fd7b828d1f0dbc0bad0d"
	case "modules/migrator/secrets_drift_test.go":
		return sum == "7bdeccb7acd8088cc3250a9cbd60880bb1caecc10e20fd7b828d1f0dbc0bad0d" ||
			sum == "220b72a8c7f631302f83b91c8c051448ac75c50643a52534fde345ab69b414cc"
	default:
		return false
	}
}

func violation(file string, line []byte) string {
	if environment.Match(line) && !allowedTerm(file, string(line)) {
		return "private environment reference"
	}
	for _, ix := range flyHost.FindAllIndex(line, -1) {
		if ix[0] > 0 && line[ix[0]-1] == '$' {
			continue
		}
		if !allowedHost(file, string(line[ix[0]:ix[1]])) {
			return "literal Fly hostname"
		}
	}
	if bytes.Contains(line, []byte("Setenv(")) {
		line = setenvCall.ReplaceAll(line, []byte(`$1="`))
	}
	if flyToken.Match(line) {
		return "literal credential"
	}
	if privateID.Match(line) {
		return "private key or resource ID"
	}
	if file == demoFile && appKey.Match(line) {
		switch string(bytes.TrimSpace(line)) {
		case "app = '/app/ocms'", "app = 'example-ocms-demo'":
		default:
			return "changed sample app name"
		}
	}
	if flyCommand.Match(line) || file != demoFile && (profile.Match(line) ||
		strings.HasSuffix(strings.ToLower(file), ".toml") && appKey.Match(line) ||
		strings.HasSuffix(strings.ToLower(file), ".json") && appJSON.Match(line)) {
		return "embedded Fly profile or deployment target"
	}
	if file == "cmd/ocmsctl/templates/env.tmpl" {
		line = bytes.ReplaceAll(line, []byte("{{.HexSecret}}"), nil)
		line = bytes.ReplaceAll(line, []byte("{{.Secret}}"), nil)
	}
	for _, m := range credentials.FindAllSubmatch(line, -1) {
		value := string(m[1])
		// Shell expansions, format strings and example placeholders.
		switch value {
		case "$OCMS_SESSION_SECRET", "$(openssl", "-", "...", "%s", `%s\n`:
			continue
		}
		if fixtureCredential(file, value) {
			continue
		}
		if file == "cmd/ocmsctl/tagged.go" && value == "ocmsctl-tagged-test-secret-32-bytes" {
			continue
		}
		if !strings.HasPrefix(value, "replace-with-") && !strings.HasPrefix(value, "change-me-") && !strings.HasPrefix(value, "your-") && value != "test-secret-key-32-bytes-long!!!" && !strings.HasPrefix(value, "${") {
			return "literal credential"
		}
	}
	for _, m := range target.FindAllSubmatch(line, -1) {
		host := strings.ToLower(string(m[1]))
		if !strings.Contains(host, ".") || host == "127.0.0.1" || strings.HasSuffix("."+host, ".example.com") ||
			strings.HasSuffix(host, ".test") || allowedHost(file, host) {
			continue
		}
		return "literal site or server hostname"
	}
	// The data table is itself reviewed alongside this rule.
	if file == "scripts/check-privacy/addresses.txt" {
		return ""
	}
	if file == "internal/views/components/icon/icon_data.go" {
		line = svgPath.ReplaceAll(line, nil)
	}
	for _, pos := range address.FindAllIndex(line, -1) {
		s := line[pos[0]:pos[1]]
		if pos[1] < len(line) && isWordByte(line[pos[1]]) {
			continue
		}
		ip, err := netip.ParseAddr(string(s))
		// Only strip prose punctuation when the full IPv6 literal was invalid.
		if err != nil && bytes.HasSuffix(s, []byte(":")) {
			ip, err = netip.ParseAddr(string(s[:len(s)-1]))
		}
		if err == nil && !allowedAddress(file, ip.Unmap()) {
			return "literal IP address"
		}
	}
	return ""
}
