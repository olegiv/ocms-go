// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/olegiv/ocms-go/internal/config"
	"github.com/olegiv/ocms-go/internal/testutil/dnsfixture"
	"github.com/olegiv/ocms-go/internal/util"
)

func TestEmbedStartupDNS(t *testing.T) {
	const endpoint = "https://example.com/v1"
	for _, tc := range []struct {
		name, endpoint string
		answers        []string
		wantErr        string
		elapsed        time.Duration
	}{
		{"healthy", endpoint, []string{"public"}, "", 0},
		{"boot", endpoint, []string{"unreachable", "timeout", "public"}, "", 17 * time.Second},
		{"still offline", endpoint, []string{"unreachable", "unreachable", "unreachable"}, "DNS", 12 * time.Second},
		{"timeouts", endpoint, []string{"timeout", "timeout", "timeout"}, "DNS", 27 * time.Second},
		{"unknown host", endpoint, []string{"not found"}, "DNS", 0},
		{"unsafe after retry", endpoint, []string{"unreachable", "mixed"}, "invalid or non-HTTPS", 4 * time.Second},
		{"non HTTPS", "http://example.com/v1", nil, "invalid or non-HTTPS", 0},
		{"malformed", "https://%", nil, "invalid or non-HTTPS", 0},
		{"private literal", "https://127.0.0.1/v1", nil, "invalid or non-HTTPS", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db := newPolicyTestDB(t)
				_, err := db.Exec(`INSERT INTO embed_settings (provider, settings, is_enabled)
					VALUES ('dify', json_object('api_endpoint', ?), 1)`, tc.endpoint)
				if err != nil {
					t.Fatal(err)
				}
				calls := 0
				restore := util.ReplaceLookupIPAddrForTest(func(ctx context.Context, host string) ([]net.IPAddr, error) {
					if host != "example.com" || calls >= len(tc.answers) {
						t.Fatal("unexpected lookup")
					}
					calls++
					switch tc.answers[calls-1] {
					case "unreachable":
						// A resolver without a route need not set IsTemporary.
						return nil, &net.DNSError{Name: host, Err: "network is unreachable"}
					case "timeout":
						<-ctx.Done()
						return nil, &net.DNSError{Name: host, Err: ctx.Err().Error(), IsTimeout: true}
					case "not found":
						return nil, &net.DNSError{Name: host, Err: "no such host", IsNotFound: true}
					case "mixed":
						return []net.IPAddr{{IP: net.ParseIP(dnsfixture.PublicIP)}, {IP: net.ParseIP("10.0.0.1")}}, nil
					default:
						return dnsfixture.Lookup(ctx, host)
					}
				})
				defer restore()
				start := time.Now()
				cfg := &config.Config{Env: "production", RequireHTTPSOutbound: true}
				err = runPostModulePostureAudits(t.Context(), cfg, db, nil, nil)
				t.Logf("lookups=%d elapsed=%v error=%v", calls, time.Since(start), err)
				if calls != len(tc.answers) || (err == nil) != (tc.wantErr == "") ||
					(err != nil && (!strings.Contains(err.Error(), tc.wantErr) || strings.Contains(err.Error(), "example.com"))) {
					t.Fatalf("want %d lookups and error containing %q", len(tc.answers), tc.wantErr)
				}
				if time.Since(start) != tc.elapsed {
					t.Fatalf("want startup delay %v", tc.elapsed)
				}
			})
		})
	}
}

func TestEmbedStartupDNSDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := newPolicyTestDB(t)
		if _, err := db.Exec(`INSERT INTO embed_settings (provider, settings, is_enabled)
			VALUES ('dify', '{"api_endpoint":"https://example.com/v1"}', 1)`); err != nil {
			t.Fatal(err)
		}
		for _, block := range []bool{true, false} {
			calls := 0
			restore := util.ReplaceLookupIPAddrForTest(func(ctx context.Context, host string) ([]net.IPAddr, error) {
				calls++
				if block {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return nil, &net.DNSError{Name: host, Err: "temporary failure", IsTemporary: true}
			})
			start := time.Now()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			err := auditRequiredEmbedHTTPSPosture(ctx, db)
			cancel()
			restore()
			if !errors.Is(err, context.DeadlineExceeded) || calls != 1 || time.Since(start) != time.Second {
				t.Fatalf("blocked lookup=%v: lookups=%d elapsed=%v error=%v", block, calls, time.Since(start), err)
			}
		}
	})
}
