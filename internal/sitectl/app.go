// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

// Package sitectl deploys and operates several instances ("sites") of one Go
// binary on a server, each a systemd unit <name>@<site>.
//
// The same code runs in two places. On the server it provisions sites,
// installs releases, restarts sites behind a health gate, backs them up and
// monitors them. On a development machine it builds, uploads and calls the
// server half over ssh. Commands use argument lists; only initial bootstrap
// sends a fixed installer line before the server tool is available.
//
// The package knows nothing about the application it deploys; App carries
// everything specific to it. It must not import other packages of this module
// (TestSitectlIsApplicationAgnostic).
package sitectl

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// App describes the deployed application and where it lives on a server.
type App struct {
	Name string // binary and unit name: unit <Name>@<site>, tool <Name>ctl

	Root          string // releases and tools, e.g. /opt/ocms
	ConfDir       string // site registry, alert hook, e.g. /etc/ocms
	SystemdDir    string // e.g. /etc/systemd/system
	CronFile      string // e.g. /etc/cron.d/ocms
	LogrotateFile string // e.g. /etc/logrotate.d/ocms
	StateDir      string // monitor state, cleared on reboot, e.g. /run/ocms
	LogDir        string // each unit's output, <LogDir>/<site>/<Name>.log; root's alone, e.g. /var/log/ocms
	SitesBase     string // parent of every site: <SitesBase>/<domain>/...

	DefaultGroup string // group of a new site's files
	BasePort     int    // first port handed to a new site
	HealthPath   string // answers 200 when the site is up
	ReadyPath    string // answers 200 when the site can serve

	// What a site's .env, or a development checkout's configuration, may
	// set. Every path ocmsctl reads or writes for a site comes from these.
	DB         Setting // SQLite database
	Uploads    Setting // uploaded files: backed up, mirrored by pull
	Custom     Setting // the site's own files: backed up; holds ThemesPath
	ErrorLog   Setting // the application's error-only log; no Default: none
	Port       Setting // port a development checkout's server listens on
	EnvFileEnv string  // variable naming a checkout's env file instead of .env
	EnvPrefix  string  // prefix of every variable a site's .env may set: the application's own
	ThemesPath string  // themes directory, relative to Custom
	ThemeFile  string  // file every theme directory holds, e.g. theme.json
	LogsPath   string  // the site's own logs (its error log), relative to the site directory

	Unit           []byte // systemd template unit <Name>@.service
	EnvTemplate    string // a new site's .env (text/template)
	DropInTemplate string // a new site's systemd drop-in (text/template)
	ProxyTemplate  string // reverse-proxy snippet printed for a new site
	ScrubSQL       string // query returning the statements that scrub a pulled database

	Stdout    io.Writer
	Stderr    io.Writer
	Exec      func(ctx context.Context, c Cmd) error // runs external commands
	LookupEnv func(key string) (string, bool)        // the process environment (pull); nil: none
	// LockDatabase locks the database at path: exclusive, alone, refused while
	// the application runs on it; shared, beside it. A lock held elsewhere is
	// an error wrapping syscall.EWOULDBLOCK, and it never returns (nil, nil).
	// Copies of a site database need it (snapshotDB refuses without one).
	LockDatabase func(path string, exclusive bool) (io.Closer, error)
	// SnapshotDiagnostics optionally reports logical inconsistencies on the
	// read-only copy after structural validation. Findings do not veto a backup.
	SnapshotDiagnostics func(ctx context.Context, db *sql.DB, stderr io.Writer)
	// CopyRunning has the application process that runs on the database at
	// db write a copy of it to w, so ocmsctl need not open a live database.
	// An error wrapping ErrNoOwnCopy means none answered and none ever served
	// a copy there (a release without in-process copies); ErrCopyServiceDown,
	// that one served copies before and none answered now. nil: no
	// application copies itself.
	CopyRunning func(ctx context.Context, db string, w io.Writer) error
	// ToolVersion reads the version a build of this tool carries, without
	// running it, and fails for a file that is not a build of this tool.
	// Bootstrap, migrate and layout install only such a build, first asking
	// the server's tool for its version (refusing an older build unless
	// allowed, and stopping when the server does not answer); a deploy
	// refuses one as the application. nil: none of this is checked.
	ToolVersion func(binary string) (string, error)
	// ServerArch is the Go architecture this server runs (runtime.GOARCH in
	// production): an install refuses a binary built for another one before
	// it switches anything. Empty: not checked.
	ServerArch    string
	VerifyModules func(binary string, required []string) error // inspects a binary without running it
	ListModules   func(binary string) ([]string, error)        // the custom modules a binary has, without running it
	// BuiltinModules are the application's own custom modules: every build
	// carries them, so no deploy drops them, and plans do not list them as
	// unprotected.
	BuiltinModules []string
	ProcDir        string // defaults to /proc

	// Scripts in Root that the previous implementation ran from cron.
	// Migrate retires them; Init refuses to run beside them.
	LegacyScripts []string

	HealthTimeout time.Duration // how long a restarted site gets to answer
	Settle        time.Duration // pause before a healthy site is asked again
	Now           func() time.Time
}

// Cmd is one external command. It is never passed through a shell.
type Cmd struct {
	Name     string
	Args     []string
	Dir      string
	Env      []string // overrides for this command
	UnsetEnv []string // inherited names to remove before applying overrides
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
	Cred     *syscall.Credential // run as another user (root only)
	Group    bool                // own process group, all of it ended with ctx
}

func (c Cmd) String() string { return strings.Join(append([]string{c.Name}, c.Args...), " ") }

// RunCmd is the default App.Exec.
func RunCmd(ctx context.Context, c Cmd) error {
	cmd := exec.CommandContext(ctx, c.Name, c.Args...) // #nosec G204 -- argument list, no shell
	cmd.Dir = c.Dir
	if len(c.UnsetEnv) != 0 {
		cmd.Env = slices.DeleteFunc(cmd.Environ(), func(entry string) bool {
			key, _, _ := strings.Cut(entry, "=")
			return slices.Contains(c.UnsetEnv, key)
		})
		cmd.Env = append(cmd.Env, c.Env...)
	} else if len(c.Env) != 0 {
		cmd.Env = append(os.Environ(), c.Env...)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = c.Stdin, c.Stdout, c.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: c.Cred, Setpgid: c.Group}
	if c.Group {
		cmd.Cancel = func() error { return killGroup(cmd.Process.Pid) }
		cmd.WaitDelay = time.Second // for output pipes a stray child still holds
	}
	return cmd.Run()
}

// killGroup ends the process group pid leads. A group that is gone already
// ended as its time ran out: that is no failure of the command.
func killGroup(pid int) error {
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

// run executes a command with the app's output streams.
func (a *App) run(ctx context.Context, name string, args ...string) error {
	c := Cmd{Name: name, Args: args, Stdout: a.Stdout, Stderr: a.Stderr}
	if err := a.Exec(ctx, c); err != nil {
		return fmt.Errorf("%s: %w", c, err)
	}
	return nil
}

// systemctlOutput returns the trimmed standard output of a systemctl command.
func (a *App) systemctlOutput(ctx context.Context, args ...string) (string, error) {
	var out bytes.Buffer
	err := a.Exec(ctx, Cmd{Name: "systemctl", Args: args, Stdout: &out, Stderr: a.Stderr})
	return strings.TrimSpace(out.String()), err
}

// tailBuffer keeps the first KiB and the last 4 KiB written to it: an
// error is at the end, a panic's message at the start of a long trace.
type tailBuffer struct {
	head, tail []byte
	total      int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.total += len(p)
	if room := 1024 - len(t.head); room > 0 {
		t.head = append(t.head, p[:min(room, len(p))]...)
	}
	t.tail = append(t.tail, p...)
	if extra := len(t.tail) - 4096; extra > 0 {
		t.tail = t.tail[extra:]
	}
	return len(p), nil
}

// text returns what was kept, in order.
func (t *tailBuffer) text() string {
	if overlap := len(t.head) + len(t.tail) - t.total; overlap >= 0 {
		return string(t.head) + string(t.tail[overlap:])
	}
	return string(t.head) + "\n...\n" + string(t.tail)
}

// childError returns the error a child ocmsctl printed: from its first line
// that starts with prefix ("ocmsctl: ") to the end, joined with "; " (a
// joined error goes on over several lines). The first, not the last: a file
// name a site chose, inside the error, must not pass for its start. Without
// such a line, the message of a panic or a runtime fatal error; otherwise
// the last line.
func (t *tailBuffer) childError(prefix string) string {
	lines := strings.Split(strings.TrimSpace(t.text()), "\n")
	for i, line := range lines {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			parts := []string{strings.TrimSpace(rest)}
			for _, more := range lines[i+1:] {
				if more = strings.TrimSpace(more); more != "" {
					parts = append(parts, more)
				}
			}
			return strings.Join(parts, "; ")
		}
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "panic: ") || strings.HasPrefix(line, "fatal error: ") {
			return line
		}
	}
	return t.lastLine()
}

// lastLine returns the last non-empty line written.
func (t *tailBuffer) lastLine() string {
	text := strings.TrimSpace(t.text())
	if i := strings.LastIndexByte(text, '\n'); i >= 0 {
		text = text[i+1:]
	}
	return strings.TrimSpace(text)
}

func (a *App) logf(format string, args ...any) {
	_, _ = fmt.Fprintf(a.Stdout, format+"\n", args...)
}

func (a *App) binDir() string      { return filepath.Join(a.Root, "bin") }
func (a *App) binary() string      { return filepath.Join(a.binDir(), a.Name) }
func (a *App) ctl() string         { return filepath.Join(a.binDir(), a.Name+"ctl") }
func (a *App) releasesDir() string { return filepath.Join(a.Root, "releases") }
func (a *App) registry() string    { return filepath.Join(a.ConfDir, "sites.conf") }
func (a *App) unit(id string) string {
	return a.Name + "@" + id
}

var (
	siteIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_]*$`)
	// safeArgRe is what may cross ssh. ssh hands the remote shell one string,
	// so an argument is sent only when the shell reads it as a single word.
	safeArgRe = regexp.MustCompile(`^[A-Za-z0-9._@:/=-]+$`)
)

func checkArgs(args ...string) error {
	for _, arg := range args {
		if !safeArgRe.MatchString(arg) {
			return fmt.Errorf("unsafe argument %q: letters, digits and ._@:/=- only", arg)
		}
	}
	return nil
}

// createFile writes a new file and leaves one that exists alone.
func createFile(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Chmod(mode), f.Close()) // Chmod: the umask narrowed mode
}

// writeFileAtomic writes data beside path and renames it into place.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
