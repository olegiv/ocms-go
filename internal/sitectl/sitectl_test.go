// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/olegiv/ocms-go/internal/dbfile"
)

// fakeHost stands in for the server's systemd and for every other external
// command: it records each call and keeps a unit's state.
type fakeHost struct {
	mu      sync.Mutex
	calls   []string
	stdout  string            // configured systemd StandardOutput
	config  string            // unit and drop-ins returned by systemctl cat
	systemd string            // drop-ins answer show and cat when stdout and config are empty
	state   map[string]string // unit -> what `systemctl is-active` prints
	fail    map[string]bool   // exact command line -> fails
	binary  string
	proc    string
	pids    map[string]int
	nextPID int
	launch  map[string]string
	// followDropIns: a unit without a launch entry runs the last ExecStart
	// of its drop-ins as systemd loaded them at the last daemon-reload.
	followDropIns bool
	loaded        map[string]string // unit -> its drop-ins at the last daemon-reload
	// loadedProps: show answers, and a start uses, a unit's settings as
	// systemd loaded them at the last daemon-reload, as systemd does; an
	// edit on disk waits for the next reload.
	loadedProps bool
	props       map[string]string // unit -> its drop-ins at the last daemon-reload
	crontab     *string           // root's crontab; nil: none
}

func (h *fakeHost) exec(_ context.Context, c Cmd) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	line := c.String()
	if c.Name != "systemctl" || !slices.Contains([]string{"is-active", "show", "cat", "list-units"}, c.Args[0]) {
		h.calls = append(h.calls, line)
	}
	if h.fail[line] {
		return errors.New("exit status 1")
	}
	if c.Name == "crontab" {
		return h.crontabCmd(c)
	}
	if c.Name != "systemctl" {
		if c.Name == "ssh" && slices.Contains(c.Args, "_deploy-check") {
			_, _ = fmt.Fprintln(c.Stdout, DeployProtocol)
		}
		return nil
	}
	unit := c.Args[len(c.Args)-1]
	switch c.Args[0] {
	case "daemon-reload":
		if h.loadedProps {
			h.props = map[string]string{}
			entries, _ := os.ReadDir(h.systemd)
			for _, entry := range entries {
				if name, ok := strings.CutSuffix(entry.Name(), ".service.d"); ok {
					h.props[name] = h.dropIns(name)
				}
			}
		}
		if h.followDropIns {
			if h.loaded == nil {
				h.loaded = map[string]string{}
			}
			for name := range h.state {
				h.loaded[name] = h.dropIns(name)
			}
		}
	case "start", "restart":
		h.state[unit] = "active"
		h.nextPID++
		h.pids[unit] = h.nextPID
		dir := filepath.Join(h.proc, strconv.Itoa(h.nextPID))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		path := h.executable(unit)
		if target, err := filepath.EvalSymlinks(path); err == nil {
			path = target
		}
		if err := os.WriteFile(filepath.Join(dir, "environ"), []byte(h.environ(unit)), 0o600); err != nil {
			return err
		}
		// The process sees the host's files: no mount of its own.
		if err := os.Symlink("/", filepath.Join(dir, "root")); err != nil {
			return err
		}
		return os.Symlink(path, filepath.Join(dir, "exe"))
	case "stop", "disable":
		h.state[unit] = "inactive"
		delete(h.pids, unit)
	case "show":
		switch c.Args[1] {
		case "--property=ExecStart":
			path := h.executable(unit)
			_, _ = fmt.Fprintf(c.Stdout, "{ path=%s ; argv[]=%s ; ignore_errors=no ; }\n", path, path)
		case "--property=MainPID":
			_, _ = fmt.Fprintln(c.Stdout, h.pids[unit])
		case "-p":
			if c.Args[2] == "EnvironmentFiles" {
				for _, file := range envFiles(h.unitConfig(unit)) {
					_, _ = fmt.Fprintf(c.Stdout, "%s (ignore_errors=no)\n", file)
				}
				return nil
			}
			fallthrough
		default:
			stdout := h.stdout
			if stdout == "" && h.config == "" {
				stdout, _, _ = strings.Cut(unitSetting(h.unitConfig(unit), c.Args[2]), ":")
			}
			_, _ = fmt.Fprintln(c.Stdout, stdout)
		}
	case "cat":
		config := h.config
		if config == "" {
			config = h.dropIns(unit)
		}
		_, _ = fmt.Fprintln(c.Stdout, config)
	case "show-environment":
		_, _ = fmt.Fprintln(c.Stdout, "LANG=C.UTF-8\nPATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin")
	case "list-units":
		for name, state := range h.state {
			_, _ = fmt.Fprintf(c.Stdout, "%s.service loaded %s running unit\n", name, state)
		}
	case "is-active":
		state := h.state[unit]
		if state == "" {
			state = "inactive"
		}
		_, _ = fmt.Fprintln(c.Stdout, state)
		if state != "active" {
			return errors.New("exit status 3")
		}
	}
	return nil
}

// environ is the environment systemd starts the unit with: its own
// variables, then those of the environment files it loaded, read as root.
func (h *fakeHost) environ(unit string) string {
	config, ok := h.loaded[unit]
	if !ok {
		config = h.unitConfig(unit)
	}
	env := "PATH=/usr/bin\x00HOME=/nonexistent\x00LANG=C.UTF-8\x00INVOCATION_ID=0123\x00"
	for _, file := range envFiles(config) {
		data, err := os.ReadFile(file)
		if err != nil {
			return env
		}
		for _, entry := range systemdEnv(string(data)) {
			env += entry + "\x00"
		}
	}
	return env
}

// envFiles returns the EnvironmentFile= entries of a unit's configuration,
// an empty assignment resetting the list, as systemd reads them.
func envFiles(config string) []string {
	var files []string
	section := ""
	for line := range strings.SplitSeq(config, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			section = line
		}
		value, ok := strings.CutPrefix(line, "EnvironmentFile=")
		if !ok || section != "[Service]" {
			continue
		}
		if value = strings.TrimSpace(value); value == "" {
			files = nil
		} else {
			files = append(files, strings.TrimPrefix(value, "-"))
		}
	}
	return files
}

// systemdEnv parses an environment file as systemd does, for what the tests
// write: KEY=VALUE lines, # and ; comments only at a line's start, one pair
// of surrounding quotes, no $ expansion and no comment after a value.
func systemdEnv(data string) []string {
	var env []string
	for line := range strings.SplitSeq(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		env = append(env, strings.TrimSpace(key)+"="+value)
	}
	return env
}

// unitConfig is the unit's configuration as show reports it: as loaded at
// the last daemon-reload with loadedProps, else as on disk.
func (h *fakeHost) unitConfig(unit string) string {
	if config, ok := h.props[unit]; h.loadedProps && ok {
		return config
	}
	return h.dropIns(unit)
}

// dropIns returns the unit's drop-ins on disk in systemd's order, as
// `systemctl cat` shows them; none when the directory is missing.
func (h *fakeHost) dropIns(unit string) string {
	dir := filepath.Join(h.systemd, unit+".service.d")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var config strings.Builder
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return "unreadable drop-in " + entry.Name()
		}
		config.Write(data)
		config.WriteString("\n")
	}
	return config.String()
}

func (h *fakeHost) executable(unit string) string {
	if path := h.launch[unit]; path != "" {
		return path
	}
	if h.followDropIns {
		config, ok := h.loaded[unit]
		if !ok {
			config = h.dropIns(unit)
		}
		if path := unitSetting(config, "ExecStart"); path != "" {
			return path
		}
	}
	return h.binary
}

// launchOnDisk is what the unit would launch after the next daemon-reload.
func (h *fakeHost) launchOnDisk(unit string) string {
	if path := unitSetting(h.dropIns(unit), "ExecStart"); path != "" {
		return path
	}
	return h.binary
}

// crontabCmd answers `crontab -u root -l` and `crontab -u root -`.
func (h *fakeHost) crontabCmd(c Cmd) error {
	switch strings.Join(c.Args, " ") {
	case "-u root -l":
		if h.crontab == nil {
			_, _ = fmt.Fprintln(c.Stderr, "no crontab for root")
			return errors.New("exit status 1")
		}
		_, _ = io.WriteString(c.Stdout, *h.crontab)
	case "-u root -":
		data, err := io.ReadAll(c.Stdin)
		if err != nil {
			return err
		}
		text := string(data)
		h.crontab = &text
	default:
		return fmt.Errorf("unexpected crontab %v", c.Args)
	}
	return nil
}

func (h *fakeHost) set(unit, state string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.state[unit] = state
}

// systemctlCalls returns the recorded systemctl calls without the program name.
func (h *fakeHost) systemctlCalls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var calls []string
	for _, call := range h.calls {
		if rest, ok := strings.CutPrefix(call, "systemctl "); ok {
			calls = append(calls, rest)
		}
	}
	return calls
}

func (h *fakeHost) systemctlCallsSince(t *testing.T, offset int) []string {
	t.Helper()
	calls := h.systemctlCalls()
	if len(calls) < offset {
		t.Fatalf("systemctl history shrank from %d to %d calls", offset, len(calls))
	}
	return calls[offset:]
}

type testEnv struct {
	*App
	host   *fakeHost
	out    *bytes.Buffer
	now    time.Time
	health map[string]*healthState // each site's health endpoints, by ID
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	// AddSite records canonical paths; on macOS the temporary directory
	// sits behind the /var -> /private/var symlink.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := &testEnv{host: &fakeHost{state: map[string]string{}, fail: map[string]bool{},
		pids: map[string]int{}, launch: map[string]string{}, proc: filepath.Join(root, "proc")}, out: &bytes.Buffer{}}
	env.now = time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC)
	env.App = &App{
		Name:           "app",
		Root:           filepath.Join(root, "opt"),
		ConfDir:        filepath.Join(root, "etc"),
		SystemdDir:     filepath.Join(root, "systemd"),
		CronFile:       filepath.Join(root, "cron"),
		LogrotateFile:  filepath.Join(root, "logrotate"),
		StateDir:       filepath.Join(root, "run"),
		LogDir:         filepath.Join(root, "log"),
		ProcDir:        env.host.proc,
		LockDatabase:   dbfile.Lock, // as ocmsctl sets it: backups and snapshots take the production path
		SitesBase:      filepath.Join(root, "vhosts"),
		DefaultGroup:   currentGroup(t),
		BasePort:       8081,
		HealthPath:     "/health",
		ReadyPath:      "/health/ready",
		DB:             Setting{Name: "db", Env: "APP_DB", Default: "data/app.db"},
		Uploads:        Setting{Name: "uploads", Env: "APP_UPLOADS", Default: "uploads"},
		Custom:         Setting{Name: "custom", Env: "APP_CUSTOM", Default: "custom"},
		ErrorLog:       Setting{Name: "errorlog", Env: "APP_ERROR_LOG", Default: "logs/error.log"},
		Port:           Setting{Name: "port", Env: "APP_PORT", Default: "8080"},
		EnvFileEnv:     "APP_ENV_FILE",
		EnvPrefix:      "APP_",
		ThemesPath:     "themes",
		ThemeFile:      "theme.json",
		LogsPath:       "logs",
		Unit:           []byte("[Service]\nExecStart=/opt/app/bin/app\n"),
		EnvTemplate:    "PORT={{.Port}}\nSECRET={{.Secret}}\nOTHER={{.Secret}}\nSEED={{.HexSecret}}\n",
		DropInTemplate: "[Service]\nUser={{.User}}\nGroup={{.Group}}\nWorkingDirectory={{.Dir}}\n",
		ProxyTemplate:  "proxy_pass http://127.0.0.1:{{.Port}};\n",
		ScrubSQL:       `SELECT 'DELETE FROM sessions;' WHERE EXISTS (SELECT 1 FROM sqlite_master WHERE name = 'sessions')`,
		Stdout:         env.out,
		Stderr:         env.out,
		Exec:           env.host.exec,
		HealthTimeout:  0, // one probe decides
		Settle:         0,
		Now:            func() time.Time { return env.now },
	}
	env.host.binary = env.binary()
	env.host.systemd = env.SystemdDir
	for _, dir := range []string{env.SystemdDir, env.SitesBase} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

// currentUser is the site user of the tests' sites. Sites never run as
// root, so as root these tests skip (the privilege drops are TestRoot* in
// cmd/ocmsctl).
func currentUser(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if u.Uid == "0" {
		t.Skip("the site user would be root, which sites never run as")
	}
	return u.Username
}

func currentGroup(t *testing.T) string {
	t.Helper()
	group, err := user.LookupGroupId(strconv.Itoa(os.Getgid()))
	if err != nil {
		t.Fatal(err)
	}
	return group.Name
}

// addSite registers a site owned by the current user whose health endpoints
// are served by the returned handler state: set healthy to change the answer.
func (env *testEnv) addSite(t *testing.T, id string) (Site, *healthState) {
	t.Helper()
	health := &healthState{ok: true}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		health.mu.Lock()
		ok, hook := health.ok && (!health.notReady || r.URL.Path != env.ReadyPath), health.onProbe
		health.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		if hook != nil {
			hook()
		}
	}))
	t.Cleanup(server.Close)
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	site := Site{ID: id, Dir: filepath.Join(env.SitesBase, id), User: currentUser(t), Port: port}
	if err := os.MkdirAll(site.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := env.register(site); err != nil {
		t.Fatal(err)
	}
	env.host.set(env.unit(id), "active")
	if env.health == nil {
		env.health = map[string]*healthState{}
	}
	env.health[id] = health
	return site, health
}

func (env *testEnv) healthFor(t *testing.T, id string) *healthState {
	t.Helper()
	health := env.health[id]
	if health == nil {
		t.Fatalf("no health state for site %q", id)
	}
	return health
}

func (env *testEnv) rollbackReleases(t *testing.T) []string {
	t.Helper()
	releases, err := env.Releases()
	if err != nil {
		t.Fatal(err)
	}
	if len(releases) < 2 {
		t.Fatalf("rollback needs at least two releases, got %v", releases)
	}
	return releases
}

type healthState struct {
	mu       sync.Mutex
	ok       bool
	notReady bool // alive and healthy, but the readiness check fails
	onProbe  func()
}

// setReady makes the readiness check pass or fail; /health still answers.
func (h *healthState) setReady(ready bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notReady = !ready
}

func (h *healthState) set(ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ok = ok
}

// binaryFixture returns a fake Linux executable and its SHA-256.
func binaryFixture(content string) (data []byte, sum string) {
	data = []byte("\x7fELF" + content)
	digest := sha256.Sum256(data)
	return data, hex.EncodeToString(digest[:])
}

func (env *testEnv) install(t *testing.T, content string, sites ...Site) error {
	t.Helper()
	data, sum := binaryFixture(content)
	return env.Install(context.Background(), bytes.NewReader(data), sum, sites)
}

// sitesOf selects the given sites, as a command's site arguments would.
func sitesOf(sites ...Site) func() ([]Site, error) {
	return func() ([]Site, error) { return sites, nil }
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSitesSkipsDisabledAndRejectsMalformedLines(t *testing.T) {
	env := newTestEnv(t)
	if err := os.MkdirAll(env.ConfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(content string) {
		if err := os.WriteFile(env.registry(), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write("# header\n\na_com /srv/a alice 8081\n#old_com /srv/old bob 8082\nb_com /srv/b bob 8083\n")
	sites, err := env.Sites()
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) != 2 || sites[0].ID != "a_com" || sites[1].Port != 8083 {
		t.Fatalf("got %v, want a_com and b_com", sites)
	}
	if _, err := env.Pick([]string{"old_com"}, false); err == nil {
		t.Error("a disabled site was picked")
	}
	if _, err := env.Site("old_com"); err == nil {
		t.Error("a disabled site was returned by ID")
	}

	for _, bad := range []string{"a_com /srv/a alice", "a_com /srv/a alice http", "a;b /srv/a alice 80", "a_com relative alice 80"} {
		write(bad + "\n")
		if _, err := env.Sites(); err == nil {
			t.Errorf("registry line %q was accepted", bad)
		}
	}
}

func TestRegisterAndUnregisterKeepOtherLines(t *testing.T) {
	env := newTestEnv(t)
	for _, site := range []Site{{"a", "/srv/a", "alice", 8081}, {"ab", "/srv/ab", "bob", 8082}} {
		if err := env.register(site); err != nil {
			t.Fatal(err)
		}
	}
	if err := env.unregister("a"); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, env.registry())
	if !strings.HasPrefix(got, registryHeader) || !strings.HasSuffix(got, "ab /srv/ab bob 8082\n") || strings.Contains(got, "/srv/a ") {
		t.Errorf("registry after removing a:\n%s", got)
	}
}

func TestInstallVerifiesTheUploadBeforeTouchingAnything(t *testing.T) {
	env := newTestEnv(t)
	site, _ := env.addSite(t, "a")
	if err := env.install(t, "v1", site); err != nil {
		t.Fatal(err)
	}
	before, calls := env.Current(), len(env.host.systemctlCalls())

	data, sum := binaryFixture("v2")
	script := []byte("#!/bin/sh\n")
	scriptSum := sha256.Sum256(script)
	cases := map[string]struct {
		data []byte
		sum  string
	}{
		"truncated upload": {data[:len(data)-1], sum},
		"malformed digest": {data, "abc"},
		"not an ELF file":  {script, hex.EncodeToString(scriptSum[:])},
	}
	for name, c := range cases {
		if err := env.Install(context.Background(), bytes.NewReader(c.data), c.sum, []Site{site}); err == nil {
			t.Errorf("%s: installed", name)
		}
	}
	if env.Current() != before {
		t.Errorf("current release changed from %s to %s", before, env.Current())
	}
	if got := len(env.host.systemctlCalls()); got != calls {
		t.Errorf("a rejected upload ran %d systemctl calls", got-calls)
	}
	releases, err := env.Releases()
	if err != nil || len(releases) != 1 {
		t.Errorf("releases = %v, %v; want only the first", releases, err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(env.releasesDir(), ".upload-*"))
	if len(leftovers) > 0 {
		t.Errorf("rejected uploads left behind: %v", leftovers)
	}
}

func TestInstallSwitchesAndPrunes(t *testing.T) {
	env := newTestEnv(t)
	a, _ := env.addSite(t, "a")
	b, _ := env.addSite(t, "b")

	if err := env.install(t, "v1", a, b); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop app@a", "stop app@b", "start app@a", "start app@b"}
	if got := env.host.systemctlCalls(); !slices.Equal(got, want) {
		t.Errorf("systemctl calls = %v, want %v", got, want)
	}
	if got := readFile(t, env.binary()); got != "\x7fELFv1" {
		t.Errorf("bin/app runs %q, want the new release", got)
	}
	if info, err := os.Lstat(env.binary()); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("bin/app is not a symlink to a release: %v", err)
	}
	releases, _ := env.Releases()
	if len(releases) != 1 || releases[0] != env.Current() {
		t.Fatalf("releases = %v, current %s; want the new one", releases, env.Current())
	}

	for i := 2; i <= 6; i++ {
		env.now = env.now.Add(time.Minute)
		if err := env.install(t, "v"+strconv.Itoa(i), a, b); err != nil {
			t.Fatal(err)
		}
	}
	releases, _ = env.Releases()
	if len(releases) != keepReleases || releases[len(releases)-1] != env.Current() {
		t.Errorf("after six installs: releases %v, current %s; want the newest %d", releases, env.Current(), keepReleases)
	}
	// What pruning removes, it says.
	if got := strings.Count(env.out.String(), "Removed release "); got != 3 {
		t.Errorf("pruning reported %d removals, want 3:\n%s", got, env.out)
	}
}

func TestRestartReportsEachFailureAndCarriesOn(t *testing.T) {
	env := newTestEnv(t)
	stuck, _ := env.addSite(t, "stuck")
	sick, sickHealth := env.addSite(t, "sick")
	fine, _ := env.addSite(t, "fine")
	env.host.fail["systemctl stop app@stuck"] = true
	sickHealth.set(false)

	err := env.Restart(context.Background(), []Site{stuck, sick, fine})
	if err == nil || !strings.Contains(err.Error(), "stuck, sick") || strings.Contains(err.Error(), "fine") {
		t.Fatalf("Restart error = %v; want stuck and sick, not fine", err)
	}
	calls := env.host.systemctlCalls()
	// A site that did not stop may still hold its port: it is not started.
	if slices.Contains(calls, "start app@stuck") {
		t.Error("started a site that did not stop")
	}
	for _, want := range []string{"start app@sick", "start app@fine"} {
		if !slices.Contains(calls, want) {
			t.Errorf("missing %q in %v", want, calls)
		}
	}
	if out := env.out.String(); !strings.Contains(out, "fine") || !strings.Contains(out, "OK") {
		t.Errorf("the healthy site was not reported:\n%s", out)
	}
	// The failure output carries the site's last log lines.
	if !slices.Contains(env.host.calls, "journalctl -u app@sick -n 5 --no-pager") {
		t.Errorf("the unhealthy site's log was not shown: %v", env.host.calls)
	}
}

// A unit that exits right after its first answer is restarted by systemd and
// would pass a single health check.
func TestRestartCatchesASiteThatDiesAfterItsFirstAnswer(t *testing.T) {
	env := newTestEnv(t)
	site, health := env.addSite(t, "a")
	health.onProbe = func() { env.host.set("app@a", "activating") }

	err := env.Restart(context.Background(), []Site{site})
	if err == nil || !strings.Contains(env.out.String(), "keeps exiting") {
		t.Fatalf("Restart = %v, output:\n%s", err, env.out.String())
	}
}

func TestInstallFailureKeepsTheReleaseAndSaysHowToGoBack(t *testing.T) {
	env := newTestEnv(t)
	site, health := env.addSite(t, "a")
	if err := env.install(t, "v1", site); err != nil {
		t.Fatal(err)
	}
	first := env.Current()
	env.now = env.now.Add(time.Minute)
	health.set(false)

	if err := env.install(t, "v2", site); err == nil {
		t.Fatal("install of an unhealthy release succeeded")
	}
	if env.Current() == first {
		t.Error("the failed release was rolled back automatically; migrations may already have run")
	}
	if want := "rollback --shared-sites --to " + first; !strings.Contains(env.out.String(), want) {
		t.Errorf("output does not offer %q:\n%s", want, env.out.String())
	}

	health.set(true)
	if err := env.Rollback(context.Background(), "", []Site{site}); err != nil {
		t.Fatal(err)
	}
	if env.Current() != first || readFile(t, env.binary()) != "\x7fELFv1" {
		t.Errorf("after rollback current = %s, want %s", env.Current(), first)
	}
	if err := env.Rollback(context.Background(), "", nil); err == nil {
		t.Error("rollback past the oldest release succeeded")
	}
}

func TestAddSiteProvisionsAPrivateSite(t *testing.T) {
	env := newTestEnv(t)
	if err := os.MkdirAll(filepath.Join(env.SitesBase, "example.com"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := SiteSpec{Domain: "example.com", User: currentUser(t)}
	if err := env.AddSite(context.Background(), spec); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(env.SitesBase, "example.com", "app")
	modes := map[string]os.FileMode{"": 0o750, ".env": 0o600, "backups": 0o700, "data": 0o755, "uploads": 0o755, "logs": 0o755, "custom/themes": 0o755}
	for sub, want := range modes {
		info, err := os.Stat(filepath.Join(dir, sub))
		if err != nil {
			t.Errorf("%s: %v", sub, err)
		} else if info.Mode().Perm() != want {
			t.Errorf("%s has mode %o, want %o", sub, info.Mode().Perm(), want)
		}
	}

	values := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(readFile(t, filepath.Join(dir, ".env"))), "\n") {
		key, value, _ := strings.Cut(line, "=")
		values[key] = value
	}
	if values["PORT"] != "8081" {
		t.Errorf("PORT = %q, want the base port", values["PORT"])
	}
	if len(values["SECRET"]) < 40 || values["SECRET"] == values["OTHER"] || len(values["SEED"]) != 48 {
		t.Errorf("secrets are not distinct random values: %v", values)
	}

	dropIn := readFile(t, filepath.Join(env.SystemdDir, "app@example_com.service.d", "instance.conf"))
	if !strings.Contains(dropIn, "WorkingDirectory="+dir) || !strings.Contains(dropIn, "User="+spec.User) {
		t.Errorf("drop-in:\n%s", dropIn)
	}
	if site, err := env.Site("example_com"); err != nil || site.Dir != dir || site.Port != 8081 {
		t.Errorf("registry entry = %v, %v", site, err)
	}
	logrotate := readFile(t, env.LogrotateFile)
	if !strings.Contains(logrotate, dir+"/logs/*.log") || !strings.Contains(logrotate, "su "+spec.User+" "+env.DefaultGroup) {
		t.Errorf("logrotate:\n%s", logrotate)
	}
	if !slices.Contains(env.host.systemctlCalls(), "daemon-reload") {
		t.Error("systemd was not reloaded")
	}
	if !strings.Contains(env.out.String(), "proxy_pass http://127.0.0.1:8081;") {
		t.Errorf("no proxy snippet in the output:\n%s", env.out.String())
	}

	// The next site gets the next port; clashes and escapes are refused.
	if err := os.MkdirAll(filepath.Join(env.SitesBase, "second.example.com"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := env.AddSite(context.Background(), SiteSpec{Domain: "second.example.com", User: spec.User}); err != nil {
		t.Fatal(err)
	}
	if site, _ := env.Site("second_example_com"); site.Port != 8082 {
		t.Errorf("second site got port %d, want 8082", site.Port)
	}
	if err := os.MkdirAll(filepath.Join(env.SitesBase, "third.com"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]SiteSpec{
		"registered twice":       spec,
		"port in use":            {Domain: "third.com", User: spec.User, Port: 8082},
		"negative port":          {Domain: "third.com", User: spec.User, Port: -1},
		"port too large":         {Domain: "third.com", User: spec.User, Port: 65536},
		"directory outside base": {Domain: "third.com", User: spec.User, Dir: filepath.Join(env.SitesBase, "third.com", "..", "elsewhere")},
		"unknown user":           {Domain: "third.com", User: "no-such-user-here"},
		"bad domain":             {Domain: "Third.com;x", User: spec.User},
	} {
		if err := env.AddSite(context.Background(), bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := os.Stat(filepath.Join(env.SitesBase, "third.com", "app")); err == nil {
		t.Error("a refused site left a directory behind")
	}
	if sites, err := env.Sites(); err != nil || len(sites) != 2 {
		t.Errorf("after refused sites, registry = %v, %v", sites, err)
	}
}

func TestRemoveSiteLeavesTheData(t *testing.T) {
	env := newTestEnv(t)
	site, _ := env.addSite(t, "a")
	dropIn := filepath.Join(env.SystemdDir, "app@a.service.d")
	if err := os.MkdirAll(dropIn, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := env.RemoveSite(context.Background(), site); err != nil {
		t.Fatal(err)
	}
	if _, err := env.Site("a"); err == nil {
		t.Error("site is still registered")
	}
	if _, err := os.Stat(dropIn); err == nil {
		t.Error("drop-in is still there")
	}
	if _, err := os.Stat(site.Dir); err != nil {
		t.Errorf("site data was removed: %v", err)
	}
	if !slices.Contains(env.host.systemctlCalls(), "disable --now app@a") {
		t.Errorf("unit was not disabled: %v", env.host.systemctlCalls())
	}
}

func TestInitInstallsUnitAndKeepsAnExistingCronFile(t *testing.T) {
	env := newTestEnv(t)
	if err := env.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(env.SystemdDir, "app@.service")); got != string(env.Unit) {
		t.Errorf("unit = %q", got)
	}
	cron := readFile(t, env.CronFile)
	if !strings.Contains(cron, env.ctl()+" backup --all") || !strings.Contains(cron, env.ctl()+" check --all") {
		t.Errorf("cron file:\n%s", cron)
	}
	// An edited file that still runs both jobs as root stays as it is:
	// another schedule, an @word, the path quoted.
	for _, mine := range []string{
		"# mine\n30 2 * * * root " + env.ctl() + " backup a b || echo failed\n*/10 * * * * root " + env.ctl() + " check --all\n",
		"@daily root \"" + env.ctl() + "\" backup --all || echo failed\n*/5 * * * * root '" + env.ctl() + "' check\n",
	} {
		if err := os.WriteFile(env.CronFile, []byte(mine), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := env.Init(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, env.CronFile); got != mine {
			t.Errorf("init replaced an edited cron file with:\n%s", got)
		}
	}
	// One that runs neither, has them commented out, runs them without
	// the user field (lines for root's crontab) or as another user, is
	// refused and kept: the server would have no backup or check (C7).
	for _, edited := range []string{"# mine\n", "#0 3 * * * root " + env.ctl() + " backup --all\n# */5 * * * * root " + env.ctl() + " check --all\n",
		"*/5 * * * * root " + env.ctl() + " check --all\n",
		"0 3 * * * " + env.ctl() + " backup --all\n*/5 * * * * " + env.ctl() + " check --all\n",
		"0 3 * * * ocms " + env.ctl() + " backup --all\n*/5 * * * * ocms " + env.ctl() + " check --all\n"} {
		if err := os.WriteFile(env.CronFile, []byte(edited), 0o644); err != nil {
			t.Fatal(err)
		}
		err := env.Init(context.Background())
		if err == nil || !strings.Contains(err.Error(), "has no active line that runs "+env.ctl()+" backup") {
			t.Errorf("init with %q: %v", edited, err)
		}
		if got := readFile(t, env.CronFile); got != edited {
			t.Errorf("init changed a refused cron file to:\n%s", got)
		}
	}

	// It refuses before it changes anything.
	fresh := newTestEnv(t)
	writeFiles(t, filepath.Dir(fresh.CronFile), map[string]string{filepath.Base(fresh.CronFile): "# mine\n"})
	if err := fresh.Init(context.Background()); err == nil {
		t.Fatal("init accepted a cron file without the jobs")
	}
	if _, err := os.Stat(filepath.Join(fresh.SystemdDir, "app@.service")); !errors.Is(err, os.ErrNotExist) || len(fresh.host.calls) != 0 {
		t.Errorf("a refused init changed something: unit %v, calls %v", err, fresh.host.calls)
	}
}

// createDB makes a SQLite database with a sessions table holding one row.
func createDB(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, statement := range []string{
		"PRAGMA journal_mode = WAL",
		"CREATE TABLE sessions (token TEXT)",
		"CREATE TABLE pages (title TEXT)",
		"INSERT INTO sessions VALUES ('secret-session-token')",
		"INSERT INTO pages VALUES ('Hello')",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}

func queryInt(t *testing.T, path, query string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// A unit systemd gave up on is reported at once, not after the full wait.
func TestRestartDoesNotWaitForAUnitThatIsGone(t *testing.T) {
	env := newTestEnv(t)
	site, health := env.addSite(t, "a")
	health.set(false)
	health.onProbe = func() { env.host.set("app@a", "failed") }
	env.HealthTimeout = time.Hour

	done := make(chan error, 1)
	go func() { done <- env.Restart(context.Background(), []Site{site}) }()
	select {
	case err := <-done:
		// The probe's error says why it never answered.
		if err == nil || !strings.Contains(env.out.String(), "unit is failed: HTTP 503") {
			t.Errorf("Restart = %v, output:\n%s", err, env.out.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Restart kept waiting for a failed unit")
	}
}
