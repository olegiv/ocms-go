// Copyright (c) 2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestLocalSiteBanner(t *testing.T) {
	for _, tc := range []struct{ host, ip, want string }{
		{"localhost", "127.0.0.1", "http://localhost:8081/"},
		{"127.0.0.2", "127.0.0.2", "http://127.0.0.2:8081/"},
		{"[::1]", "::1", "http://[::1]:8081/"},
		{"0.0.0.0", "0.0.0.0", ""},
	} {
		var out bytes.Buffer
		showLocalSite(&out, &net.TCPAddr{IP: net.ParseIP(tc.ip), Port: 8081}, tc.host, true, tc.want == "", nil)
		if tc.want == "" {
			if out.Len() != 0 {
				t.Errorf("unexpected banner: %q", out.String())
			}
			continue
		}
		if !strings.Contains(out.String(), tc.want+"\n") || !strings.Contains(out.String(), tc.want+"admin/\n") || !strings.Contains(out.String(), "Ctrl+C") {
			t.Errorf("wrong banner: %q", out.String())
		}
	}
}

func TestNoProductionBanner(t *testing.T) {
	var out bytes.Buffer
	showLocalSite(&out, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080}, "localhost", false, true, nil)
	if out.Len() != 0 {
		t.Fatal("production must not advertise a local development URL")
	}
}

func TestOpenLocalSite(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var out bytes.Buffer
	calls := make(chan string, 2)
	unblock := make(chan struct{})
	defer close(unblock)
	showLocalSite(&out, l.Addr(), "127.0.0.1", true, true, func(url string) error {
		calls <- url
		if strings.HasSuffix(url, "/admin/") {
			return errors.New("no browser")
		}
		<-unblock
		return nil
	})
	base := "http://" + l.Addr().String() + "/"
	want := map[string]bool{base: true, base + "admin/": true}
	for len(want) > 0 {
		select {
		case u := <-calls:
			if !want[u] || !strings.Contains(out.String(), u+"\n") {
				t.Fatalf("unexpected opener %s, banner %q", u, out.String())
			}
			delete(want, u)
		case <-time.After(2 * time.Second):
			t.Fatalf("missing requests %v", want)
		}
	}
}

func TestDesktopEnv(t *testing.T) {
	t.Setenv("OCMS_SESSION_SECRET", "private")
	t.Setenv("OTHER_API_KEY", "private")
	t.Setenv("DISPLAY", ":7")
	env := strings.Join(desktopEnv(), "\n")
	if strings.Contains(env, "private") || !strings.Contains(env, "DISPLAY=:7") {
		t.Fatal("unexpected desktop environment")
	}
}
