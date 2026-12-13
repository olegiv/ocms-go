// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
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
	"syscall"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/olegiv/ocms-go/internal/sitectl"
	"github.com/olegiv/ocms-go/internal/testutil/elfstub"
)

// world is a development machine and a server joined by a fake ssh: an ssh
// call on the machine runs the real server command line in this process, so
// the tests cover the arguments and streams that cross the wire.
type world struct {
	local, server *sitectl.App
	out           *bytes.Buffer
	systemctl     []string
	rsync         []string
	environ       map[string]string // the machine's process environment
}

func newWorld(t *testing.T) *world {
	t.Helper()
	root := canonicalTempDir(t) // provisioning records canonical paths
	w := &world{out: &bytes.Buffer{}}
	euid = func() int { return 0 }
	t.Cleanup(func() { euid = os.Geteuid })

	group, err := user.LookupGroupId(strconv.Itoa(os.Getgid()))
	if err != nil {
		t.Fatal(err)
	}
	w.server = newApp()
	w.server.ServerArch = "" // the fixtures are short stubs, not executables for this machine
	w.server.Root = filepath.Join(root, "opt")
	w.server.ConfDir = filepath.Join(root, "etc")
	w.server.SystemdDir = filepath.Join(root, "systemd")
	w.server.CronFile = filepath.Join(root, "cron")
	w.server.LogrotateFile = filepath.Join(root, "logrotate")
	w.server.StateDir = filepath.Join(root, "run")
	w.server.LogDir = filepath.Join(root, "log")
	w.server.ProcDir = filepath.Join(root, "proc")
	w.server.SitesBase = filepath.Join(root, "vhosts")
	w.server.DefaultGroup = group.Name
	w.server.HealthTimeout, w.server.Settle = 0, 0
	w.server.Stdout, w.server.Stderr = w.out, w.out
	pid := 0
	binary := filepath.Join(w.server.Root, "bin", "ocms")
	w.server.Exec = func(_ context.Context, c sitectl.Cmd) error {
		if c.Name != "systemctl" {
			return fmt.Errorf("unexpected command on the server: %s", c)
		}
		if c.Args[0] == "is-active" {
			_, _ = fmt.Fprintln(c.Stdout, "active")
			return nil
		}
		if c.Args[0] == "show" {
			switch c.Args[1] {
			case "--property=ExecStart":
				_, _ = fmt.Fprintf(c.Stdout, "{ path=%s ; argv[]=%s ; ignore_errors=no ; }\n", binary, binary)
			case "--property=MainPID":
				_, _ = fmt.Fprintln(c.Stdout, pid)
			case "-p": // the output streams: their mode, as systemd prints it
				mode, _, _ := strings.Cut(lastSetting(dropIns(t, w.server, c.Args[len(c.Args)-1]), c.Args[2]), ":")
				_, _ = fmt.Fprintln(c.Stdout, mode)
			}
			return nil
		}
		if c.Args[0] == "cat" {
			_, _ = fmt.Fprint(c.Stdout, dropIns(t, w.server, c.Args[len(c.Args)-1]))
			return nil
		}
		w.systemctl = append(w.systemctl, strings.Join(c.Args, " "))
		if c.Args[0] == "start" {
			pid++
			dir := filepath.Join(w.server.ProcDir, strconv.Itoa(pid))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			path, err := filepath.EvalSymlinks(binary)
			if err != nil {
				path = binary
			}
			return os.Symlink(path, filepath.Join(dir, "exe"))
		}
		if c.Args[0] == "stop" {
			pid = 0
			// The old process directory goes away, as on Linux.
			if err := os.RemoveAll(w.server.ProcDir); err != nil {
				return err
			}
		}
		return nil
	}

	w.local = newApp()
	w.local.Root = w.server.Root // where the server's ocmsctl lives
	// The fixtures are ELF stubs, not Go builds: a file named ocmsctl* stands
	// for a build of ocmsctl (TestVersionPrintsTheRecordedModuleVersion tests
	// the real check).
	w.local.ToolVersion = func(path string) (string, error) {
		if strings.HasPrefix(filepath.Base(path), "ocmsctl") {
			return "(devel)", nil
		}
		return "", fmt.Errorf("%s is not ocmsctl", path)
	}
	w.local.Stdout, w.local.Stderr = w.out, w.out
	// Never the developer's environment: an OCMS_DB_PATH there would
	// have pull replace that database.
	w.environ = map[string]string{}
	w.local.LookupEnv = func(key string) (string, bool) {
		value, ok := w.environ[key]
		return value, ok
	}
	w.server.LookupEnv = nil
	w.local.Exec = func(ctx context.Context, c sitectl.Cmd) error {
		switch c.Name {
		case "ssh":
			if !slices.Equal(c.Args[:3], []string{"-C", "root@server", filepath.Join(w.server.Root, "bin", "ocmsctl")}) {
				return fmt.Errorf("unexpected ssh call: %s", c)
			}
			server := *w.server
			server.Stdout = c.Stdout
			return run(ctx, &server, c.Args[3:], c.Stdin)
		case "rsync":
			w.rsync = append(w.rsync, strings.Join(c.Args, " "))
			return nil
		}
		return fmt.Errorf("unexpected command on the machine: %s", c)
	}
	for _, dir := range []string{w.server.SystemdDir, filepath.Join(w.server.SitesBase, "example.com")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// canonicalTempDir returns a new temporary directory with symlinks resolved:
// on macOS t.TempDir sits behind the /var -> /private/var symlink.
// dropIns returns a unit's drop-ins on the test server, as `systemctl cat`
// shows them.
func dropIns(t *testing.T, server *sitectl.App, unit string) string {
	dir := filepath.Join(server.SystemdDir, unit+".service.d")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	} else if err != nil {
		t.Error(err)
		return ""
	}
	var config strings.Builder
	for _, entry := range entries {
		config.WriteString(read(t, filepath.Join(dir, entry.Name())) + "\n")
	}
	return config.String()
}

// lastSetting returns the last value config gives key.
func lastSetting(config, key string) string {
	var value string
	for line := range strings.SplitSeq(config, "\n") {
		if name, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok && name == key {
			value = v
		}
	}
	return value
}

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// chdirTemp makes a new canonical temporary directory the working directory.
// pull resolves symlinks in the checkout's database and uploads paths, and
// prints and uses those real paths, so a test whose working directory has
// the unresolved macOS name would expect database and uploads paths that
// pull never prints.
func chdirTemp(t *testing.T) {
	t.Helper()
	t.Chdir(canonicalTempDir(t))
}

// TestTestsStandInCanonicalDirectories keeps this package's tests in
// chdirTemp: the only Chdir call in this package's test functions must be
// the one inside chdirTemp. Linux /tmp is usually not a symlink, so CI passes a test that
// chdirs into an unresolved t.TempDir() and compares paths, while macOS
// fails it.
func TestTestsStandInCanonicalDirectories(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no test files found in the package directory")
	}
	positions := token.NewFileSet()
	var calls []string
	for _, file := range files {
		parsed, parseErr := parser.ParseFile(positions, file, nil, 0)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, isCall := node.(*ast.CallExpr)
				if !isCall {
					return true
				}
				if sel, isSel := call.Fun.(*ast.SelectorExpr); isSel && sel.Sel.Name == "Chdir" {
					calls = append(calls, fn.Name.Name+" at "+positions.Position(call.Pos()).String())
				}
				return true
			})
		}
	}
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "chdirTemp ") {
		t.Errorf("Chdir calls = %v; change directory only through chdirTemp(t)", calls)
	}
}

// addSite provisions example.com on the server, answering health checks.
func (w *world) addSite(t *testing.T) (dir string) {
	t.Helper()
	health := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(health.Close)
	u, err := url.Parse(health.URL)
	if err != nil {
		t.Fatal(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if me.Uid == "0" {
		t.Skip("the site user would be root, which sites never run as (see TestRoot*)")
	}
	if err := run(context.Background(), w.server, []string{"site", "add", "example.com", me.Username, "--port", u.Port()}, nil); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(w.server.SitesBase, "example.com", "ocms")
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSiteAddWritesAStartableProductionConfig(t *testing.T) {
	w := newWorld(t)
	dir := w.addSite(t)

	env := map[string]string{}
	for _, line := range strings.Split(read(t, filepath.Join(dir, ".env")), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
			env[key] = value
		}
	}
	secrets := []string{env["OCMS_SESSION_SECRET"], env["OCMS_MFA_KEY"], env["OCMS_EMBED_PROXY_TOKEN"], env["OCMS_SEED_ADMIN_PASSWORD"]}
	slices.Sort(secrets)
	if len(slices.Compact(secrets)) != 4 || len(secrets[0]) < 32 {
		t.Errorf("the four secrets are not distinct values of 32+ characters: %v", secrets)
	}
	for key, want := range map[string]string{
		"OCMS_ENV":                         "production",
		"OCMS_SERVER_HOST":                 "127.0.0.1",
		"OCMS_DO_SEED":                     "false",
		"OCMS_REQUIRE_SEED_ADMIN_PASSWORD": "true",
		"OCMS_DB_PATH":                     "./data/ocms.db",
		"OCMS_EMBED_ALLOWED_ORIGINS":       "https://example.com",
	} {
		if env[key] != want {
			t.Errorf("%s = %q, want %q", key, env[key], want)
		}
	}

	for _, secret := range secrets {
		if strings.Contains(w.out.String(), secret) {
			t.Error("provisioning printed a private credential")
		}
	}

	dropIns := filepath.Join(w.server.SystemdDir, "ocms@example_com.service.d")
	dropIn := read(t, filepath.Join(dropIns, "instance.conf"))
	if !strings.Contains(dropIn, "ReadWritePaths="+dir) {
		t.Errorf("drop-in lacks ReadWritePaths=%s:\n%s", dir, dropIn)
	}
	// systemd would read an environment file as root: oCMS reads .env itself.
	if strings.Contains(dropIn, "EnvironmentFile") {
		t.Errorf("drop-in names an environment file:\n%s", dropIn)
	}
	// The unit's output goes to a file in root's log directory, created
	// before systemd would create it readable by everyone.
	logFile := filepath.Join(w.server.LogDir, "example_com", "ocms.log")
	managed := read(t, filepath.Join(dropIns, "zzzzzzzzzz-managed-log.conf"))
	for _, want := range []string{"StandardOutput=append:" + logFile, "StandardError=append:" + logFile} {
		if !strings.Contains(managed, want) {
			t.Errorf("managed log drop-in lacks %q:\n%s", want, managed)
		}
	}
	if info, err := os.Lstat(logFile); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o640 {
		t.Errorf("site log %s: %v, %v", logFile, info, err)
	}
	// nginx variables must survive the template untouched.
	for _, want := range []string{"proxy_pass http://127.0.0.1:" + env["OCMS_SERVER_PORT"] + ";", "proxy_set_header Host $host;", `location ~ /\. {`} {
		if !strings.Contains(w.out.String(), want) {
			t.Errorf("nginx snippet lacks %q:\n%s", want, w.out.String())
		}
	}
}

// TestSiteLogMovesEverySiteOutOfItsTree: `site log --all` repairs a site
// whose drop-ins send its output into its own tree, as v0.33.0's did.
func TestSiteLogMovesEverySiteOutOfItsTree(t *testing.T) {
	w := newWorld(t)
	dir := w.addSite(t)
	dropIns := filepath.Join(w.server.SystemdDir, "ocms@example_com.service.d")
	managed := filepath.Join(dropIns, "zzzzzzzzzz-managed-log.conf")
	if err := os.Remove(managed); err != nil {
		t.Fatal(err)
	}
	inTree := "[Service]\nStandardOutput=append:" + dir + "/logs/ocms.log\n"
	if err := os.WriteFile(filepath.Join(dropIns, "instance.conf"), []byte(inTree), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), w.server, []string{"site", "log", "--all"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := read(t, managed); !strings.Contains(got, "StandardOutput=append:"+filepath.Join(w.server.LogDir, "example_com", "ocms.log")) {
		t.Errorf("managed log drop-in:\n%s", got)
	}
}

func TestDeployInstallsOverSSHAndRestartsBehindTheHealthGate(t *testing.T) {
	w := newWorld(t)
	dir := w.addSite(t)
	chdirTemp(t)
	for path, content := range map[string]string{"bin/ocms-linux-amd64": string(elfstub.Linux("amd64", "new build")), "custom/themes/mine/theme.json": "{}"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w.systemctl = nil

	// Flags may follow the positional arguments.
	if err := run(context.Background(), w.local, []string{"deploy", "root@server", "example_com", "--no-build", "--themes"}, nil); err != nil {
		t.Fatalf("%v\n%s", err, w.out.String())
	}
	if got := read(t, filepath.Join(w.server.Root, "bin", "ocms")); got != string(elfstub.Linux("amd64", "new build")) {
		t.Errorf("the server runs %q", got)
	}
	if got := read(t, filepath.Join(dir, "custom", "themes", "mine", "theme.json")); got != "{}" {
		t.Errorf("theme on the server = %q", got)
	}
	if want := []string{"stop ocms@example_com", "start ocms@example_com"}; !slices.Equal(w.systemctl, want) {
		t.Errorf("systemctl calls = %v, want %v", w.systemctl, want)
	}

	// A corrupted transfer is refused by the server and nothing restarts.
	w.systemctl = nil
	exec := w.local.Exec
	w.local.Exec = func(ctx context.Context, c sitectl.Cmd) error {
		if c.Stdin != nil {
			c.Stdin = strings.NewReader("\x7fELFtampered")
		}
		return exec(ctx, c)
	}
	err := run(context.Background(), w.local, []string{"deploy", "root@server", "example_com", "--no-build"}, nil)
	if err == nil || len(w.systemctl) != 0 {
		t.Errorf("tampered upload: err = %v, systemctl calls %v", err, w.systemctl)
	}
	if got := read(t, filepath.Join(w.server.Root, "bin", "ocms")); got != string(elfstub.Linux("amd64", "new build")) {
		t.Errorf("after a refused upload the server runs %q", got)
	}
}

// TestDeployToTheSharedSites: --shared-sites names every site on the shared
// file, as the server sees it, and a deploy to some of them is refused.
func TestDeployToTheSharedSites(t *testing.T) {
	w := newWorld(t)
	w.addSite(t)
	health := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(health.Close)
	u, err := url.Parse(health.URL)
	if err != nil {
		t.Fatal(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(w.server.SitesBase, "example.org"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), w.server, []string{"site", "add", "example.org", me.Username, "--port", u.Port()}, nil); err != nil {
		t.Fatal(err)
	}
	chdirTemp(t)
	if err := os.MkdirAll("bin", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("bin/ocms-linux-amd64", elfstub.Linux("amd64", "shared build"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.systemctl = nil
	err = run(context.Background(), w.local, []string{"deploy", "root@server", "example_com", "--no-build"}, nil)
	if err == nil || !strings.Contains(err.Error(), "also runs example_org") || len(w.systemctl) != 0 {
		t.Fatalf("deploy to part of the shared file: %v, systemctl %v", err, w.systemctl)
	}
	if err := run(context.Background(), w.local, []string{"deploy", "root@server", "--shared-sites", "--no-build"}, nil); err != nil {
		t.Fatalf("%v\n%s", err, w.out.String())
	}
	for _, unit := range []string{"ocms@example_com", "ocms@example_org"} {
		if !slices.Contains(w.systemctl, "start "+unit) {
			t.Errorf("%s did not restart: %v", unit, w.systemctl)
		}
	}
	if err := run(context.Background(), w.local, []string{"deploy", "root@server", "--shared-sites", "example_com"}, nil); err == nil {
		t.Error("--shared-sites with a named site was accepted")
	}
}

// The real scrub policy must clear what a development copy must not carry.
func TestPullDeliversAScrubbedSnapshot(t *testing.T) {
	w := newWorld(t)
	dir := w.addSite(t)
	db, err := sql.Open("sqlite", filepath.Join(dir, "data", "ocms.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TABLE sessions (token TEXT)",
		"INSERT INTO sessions VALUES ('live-session')",
		"CREATE TABLE webhooks (url TEXT, secret TEXT, headers TEXT, is_active INTEGER)",
		"INSERT INTO webhooks VALUES ('https://hooks.example.com/x', 'signing-secret', '{\"A\":\"b\"}', 1)",
		"CREATE TABLE pages (title TEXT)",
		"INSERT INTO pages VALUES ('Hello')",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	chdirTemp(t)
	if err := run(context.Background(), w.local, []string{"pull", "root@server", "example_com", "--yes", "--port", "0"}, nil); err != nil {
		t.Fatalf("%v\n%s", err, w.out.String())
	}

	local, err := sql.Open("sqlite", "data/ocms.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = local.Close() }()
	var sessions, pages, active int
	var hookURL, secret string
	if err := local.QueryRow("SELECT (SELECT count(*) FROM sessions), (SELECT count(*) FROM pages)").Scan(&sessions, &pages); err != nil {
		t.Fatal(err)
	}
	if err := local.QueryRow("SELECT url, secret, is_active FROM webhooks").Scan(&hookURL, &secret, &active); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 || hookURL != "" || secret != "" || active != 0 {
		t.Errorf("local copy keeps sessions=%d webhook url=%q secret=%q active=%d", sessions, hookURL, secret, active)
	}
	if pages != 1 {
		t.Errorf("local copy has %d pages, want the content", pages)
	}
	if raw := read(t, "data/ocms.db"); strings.Contains(raw, "signing-secret") || strings.Contains(raw, "live-session") {
		t.Error("scrubbed values are still in the database file")
	}
	if leftovers, _ := filepath.Glob("data/.pull-*"); len(leftovers) > 0 {
		t.Errorf("left behind %v", leftovers)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	send := "--rsync-path=" + filepath.Join(w.server.Root, "bin", "ocmsctl") + " _send example_com "
	want := []string{
		"-rtz --checksum --delete " + send + "root@server:" + dir + "/uploads/ " + filepath.Join(cwd, "uploads") + "/",
		"-rtz " + send + "root@server:" + dir + "/logs/ " + filepath.Join(cwd, "logs") + "/",
	}
	if !slices.Equal(w.rsync, want) {
		t.Errorf("rsync calls = %v, want %v", w.rsync, want)
	}
}

func TestServerCommandsNeedRoot(t *testing.T) {
	w := newWorld(t)
	w.addSite(t)
	euid = func() int { return 1000 }
	for _, args := range [][]string{
		{"init"}, {"site", "add", "other.com", "nobody"}, {"site", "remove", "example_com"},
		{"start", "example_com"}, {"stop", "--all"}, {"restart", "example_com"},
		{"install", "--sha256", strings.Repeat("0", 64)}, {"rollback", "--all"}, {"check"},
	} {
		w.systemctl = nil
		err := run(context.Background(), w.server, args, strings.NewReader(""))
		if err == nil || !strings.Contains(err.Error(), "root") || len(w.systemctl) != 0 {
			t.Errorf("%v as a normal user: err = %v, systemctl calls %v", args, err, w.systemctl)
		}
	}
	if err := run(context.Background(), w.server, []string{"frobnicate"}, nil); err == nil {
		t.Error("an unknown command succeeded")
	}
	euid = func() int { return 0 }
	if err := run(context.Background(), w.server, []string{"restart"}, nil); err == nil || len(w.systemctl) != 0 {
		t.Errorf("restart with no site: err = %v, systemctl calls %v", err, w.systemctl)
	}
}

// rootAndNobody skips a test that needs root and a nobody account to drop
// to. With OCMS_REQUIRE_ROOT_TESTS set (CI runs these packages as root) a
// missing requirement fails it instead.
func rootAndNobody(t *testing.T) (uid, gid int) {
	t.Helper()
	nobody, err := user.Lookup("nobody")
	if os.Geteuid() != 0 || err != nil {
		if os.Getenv("OCMS_REQUIRE_ROOT_TESTS") != "" {
			t.Fatalf("OCMS_REQUIRE_ROOT_TESTS is set, but this is not root with a nobody account (euid %d, %v)", os.Geteuid(), err)
		}
		t.Skip("needs root and a nobody account")
	}
	if uid, err = strconv.Atoi(nobody.Uid); err != nil {
		t.Fatal(err)
	}
	if gid, err = strconv.Atoi(nobody.Gid); err != nil {
		t.Fatal(err)
	}
	return uid, gid
}

// nobodySite is a server whose ocmsctl is this test binary (see TestMain),
// with a registered site "site" of user nobody (call giveToNobody once its files
// are in place) and a directory only root may enter.
func nobodySite(t *testing.T) (w *world, site, rootOnly string, uid int) {
	t.Helper()
	uid, _ = rootAndNobody(t)
	w = newWorld(t)
	w.server.Exec = sitectl.RunCmd
	base := t.TempDir()
	// The test directories are root's alone by default.
	for _, dir := range []string{filepath.Dir(base), base} {
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w.server.Root = filepath.Join(base, "opt")
	w.local.Root = w.server.Root
	installTestCtl(t, w.server.Root)
	site = filepath.Join(base, "site")
	rootOnly = filepath.Join(base, "root-only")
	for dir, mode := range map[string]os.FileMode{filepath.Join(site, "data"): 0o755, rootOnly: 0o700} {
		if err := os.MkdirAll(dir, mode); err != nil {
			t.Fatal(err)
		}
	}
	writeTree(t, w.server.ConfDir, map[string]string{"sites.conf": fmt.Sprintf("site %s nobody 8081\n", site)})
	return w, site, rootOnly, uid
}

// giveToNobody hands the tree at dir to the site user.
func giveToNobody(t *testing.T, dir string) {
	t.Helper()
	u, err := user.Lookup("nobody")
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	err = filepath.Walk(dir, func(path string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(path, uid, gid)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestMain lets the test binary stand in for ocmsctl when a root ocmsctl
// re-executes itself as a site user (sitectl.SiteOpCommand).
func TestMain(m *testing.M) {
	// OCMSCTL_TEST_MAIN runs main() itself, as the installed tool would
	// (TestTheServerRunsOnWhenItsSessionEnds).
	if len(os.Args) > 1 && (os.Args[1] == sitectl.SiteOpCommand || os.Getenv("OCMSCTL_TEST_MAIN") != "") {
		main()
		return
	}
	// pull's rsync runs `ocmsctl _send` on the server (realRsync); the
	// tests' server keeps its registry in OCMSCTL_TEST_CONF.
	if len(os.Args) > 1 && os.Args[1] == sitectl.SendCommand {
		app := newApp()
		app.ConfDir = os.Getenv("OCMSCTL_TEST_CONF")
		if err := run(context.Background(), app, os.Args[1:], os.Stdin); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "ocmsctl:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// Root must not write into a site directory itself: a site user who swaps
// backups/ or custom/themes for a symlink would aim root's write anywhere.
func TestRootSiteOperationsRunAsTheSiteUser(t *testing.T) {
	w, site, rootOnly, uid := nobodySite(t)
	nobody, err := user.Lookup("nobody")
	if err != nil {
		t.Fatal(err)
	}
	wantGroups, err := nobody.GroupIds()
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(wantGroups)
	w.server.Exec = func(ctx context.Context, c sitectl.Cmd) error {
		if len(c.Args) > 0 && c.Args[0] == sitectl.SiteOpCommand {
			if c.Cred == nil || c.Cred.NoSetGroups {
				t.Fatal("site operation did not set the site user's groups")
			}
			var groups []string
			for _, gid := range c.Cred.Groups {
				groups = append(groups, strconv.FormatUint(uint64(gid), 10))
			}
			slices.Sort(groups)
			if !slices.Equal(groups, wantGroups) {
				t.Fatalf("site operation groups = %v, want %v", groups, wantGroups)
			}
		}
		return sitectl.RunCmd(ctx, c)
	}
	db, err := sql.Open("sqlite", filepath.Join(site, "data", "ocms.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE pages (title TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	giveToNobody(t, site)

	if err := run(context.Background(), w.server, []string{"backup", "site"}, nil); err != nil {
		t.Fatalf("%v\n%s", err, w.out.String())
	}
	backups, err := filepath.Glob(filepath.Join(site, "backups", "ocms_*.db.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want one", backups)
	}
	info, err := os.Stat(backups[0])
	if err != nil {
		t.Fatal(err)
	}
	if owner := info.Sys().(*syscall.Stat_t).Uid; int(owner) != uid || info.Mode().Perm() != 0o600 {
		t.Errorf("backup is owned by %d with mode %o, want nobody and 600", owner, info.Mode().Perm())
	}

	// Snapshot and theme installation use the same re-exec boundary as backups.
	w.out.Reset()
	if err := run(t.Context(), w.server, []string{"snapshot", "site"}, nil); err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(w.out.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if err := zr.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(snapshot, []byte("SQLite format 3")) {
		t.Fatal("snapshot is not SQLite")
	}
	var archive bytes.Buffer
	zw := gzip.NewWriter(&archive)
	tw := tar.NewWriter(zw)
	if err := tw.WriteHeader(&tar.Header{Name: "mine/theme.json", Typeflag: tar.TypeReg, Mode: 0644, Size: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), w.server, []string{"themes", "site"}, bytes.NewReader(archive.Bytes())); err != nil {
		t.Fatal(err)
	}
	themePath := filepath.Join(site, "custom", "themes", "mine", "theme.json")
	theme, err := os.Stat(themePath)
	if err != nil {
		t.Fatal(err)
	}
	if owner := theme.Sys().(*syscall.Stat_t).Uid; int(owner) != uid {
		t.Fatalf("theme owned by %d, want %d", owner, uid)
	}
	// Neither a redirected custom tree nor a redirected backup tree may grant root's access.
	if err := os.RemoveAll(filepath.Join(site, "custom")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rootOnly, filepath.Join(site, "custom")); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), w.server, []string{"themes", "site"}, bytes.NewReader(archive.Bytes())); err == nil {
		t.Error("themes through a redirected custom tree succeeded")
	}

	// The site user redirects backups/ at a directory only root may write.
	if err := os.RemoveAll(filepath.Join(site, "backups")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rootOnly, filepath.Join(site, "backups")); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), w.server, []string{"backup", "site"}, nil); err == nil {
		t.Error("backup through a redirected backups/ succeeded")
	}
	if err := run(t.Context(), w.server, []string{"snapshot", "site"}, nil); err == nil {
		t.Error("snapshot through a redirected backups/ succeeded")
	}

	if leaked, _ := os.ReadDir(rootOnly); len(leaked) != 0 {
		t.Errorf("root wrote %d entries where the site user pointed it", len(leaked))
	}
}
