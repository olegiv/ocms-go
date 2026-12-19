// Copyright (c) 2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
)

// Only advertise a local URL when the actual listener is on loopback.
// Use its port even when the OS assigned it, and never launch a configured URL.
func showLocalSite(out io.Writer, addr net.Addr, host string, development, launch bool, open func(string) error) {
	tcp, ok := addr.(*net.TCPAddr)
	if !development || !ok || !tcp.IP.IsLoopback() {
		return
	}
	if host != "localhost" {
		host = tcp.IP.String()
	}
	site := "http://" + net.JoinHostPort(host, strconv.Itoa(tcp.Port)) + "/"
	admin := site + "admin/"
	_, _ = fmt.Fprintf(out, "\n  ✓ oCMS is running!\n\n  Website    %s\n  Admin      %s\n\n  Press Ctrl+C to stop the server.\n\n", site, admin)
	if !launch {
		return
	}

	// xdg-open can run as long as the browser. Reap both children independently
	// without holding up Serve, the second page or graceful shutdown.
	for _, address := range []string{site, admin} {
		go func() {
			if err := open(address); err != nil {
				slog.Warn("Could not open browser. Open the URL manually.", "url", address, "error", err)
			}
		}()
	}
}

func openLocalPage(address string) error {
	var opener string
	switch runtime.GOOS {
	case "darwin":
		opener = "/usr/bin/open"
	case "linux":
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return fmt.Errorf("no desktop display")
		}
		opener = "xdg-open"
	default:
		return fmt.Errorf("no browser opener for %s", runtime.GOOS)
	}
	cmd := exec.Command(opener, address) //nolint:gosec // Fixed desktop opener, loopback URL built above.
	cmd.Env = desktopEnv()
	return cmd.Run()
}

// Pass desktop session settings only. The server has loaded secrets from .env.
func desktopEnv() []string {
	var env []string
	for _, key := range []string{
		"HOME", "USER", "PATH", "LANG", "TMPDIR", "DISPLAY", "WAYLAND_DISPLAY",
		"XAUTHORITY", "DBUS_SESSION_BUS_ADDRESS", "XDG_RUNTIME_DIR", "XDG_CURRENT_DESKTOP",
		"XDG_SESSION_TYPE", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_DATA_DIRS",
	} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}
