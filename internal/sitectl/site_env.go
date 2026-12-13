// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

// systemd reads a unit's EnvironmentFile= as root when the unit starts,
// before it drops to the site user, and hands the values to the site's
// process. In the site's own tree, a link the site user planted there would
// give it any KEY=VALUE file on the server: another site's .env, another
// service's keys. The application reads the site's .env itself, from its
// working directory and with the site user's rights, so the managed drop-in
// resets EnvironmentFile= and systemd reads nothing there as root.
//
// systemd and the application parse a .env differently ($, quotes,
// backslashes, comments, carriage returns), and the application keeps what
// systemd sets. So a unit moves only when every line of its .env is in a
// form both read alike (envLines), names only the application's variables
// (EnvPrefix), and systemd passes none of those otherwise; and, while the
// site runs, when its process has those values now and no other.

// maxEnvSize bounds what is read of a site's .env.
const maxEnvSize = 1 << 20

var (
	// The forms both systemd's environment-file parser and the
	// application's (godotenv) read as the same literal value: plain,
	// single-quoted without ' or \, double-quoted without " \ $ or `.
	envPlainRe  = regexp.MustCompile(`^[A-Za-z0-9_.,:/+=@%~?&*!^()\[\]{}|<>;-]*$`)
	envSingleRe = regexp.MustCompile(`^'[\x20-\x26\x28-\x5B\x5D-\x7E]*'$`)
	envDoubleRe = regexp.MustCompile(`^"[\x20\x21\x23\x25-\x5B\x5D-\x5F\x61-\x7E]*"$`)
	envSaltRe   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	envDigestRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// A comment: printable ASCII after #, without a backslash, which would
	// make systemd join the next line to it.
	envCommentRe = regexp.MustCompile(`^#[\x20-\x5B\x5D-\x7E]*$`)
)

// envProblem is a line of a .env outside the forms, by its number only:
// until the whole file has passed, a name-shaped part of a line may be part
// of a value (a quoted value can span lines for the application).
func envProblem(line int, why string) string {
	return fmt.Sprintf("line %d: %s", line, why)
}

// envLines reads a .env as both readers do, or names, by line, what is
// outside the forms they read alike: blank lines, # comments from the first
// column in printable ASCII without a backslash, and NAME=VALUE with the
// prefix's own variables (not the one naming the file to read), each set
// once, with a value in one of the forms above. Any other byte (a NUL,
// which makes systemd refuse the whole file, a carriage return, anything
// beyond ASCII) is refused. Neither its errors nor its messages hold a
// value or a name.
func envLines(data []byte, prefix, fileVariable string) (map[string]string, error) {
	nameRe := regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + `[A-Z0-9_]+$`)
	values := map[string]string{}
	var problems []string
	for i, line := range strings.Split(string(data), "\n") {
		n := i + 1
		switch {
		case strings.ContainsFunc(line, func(r rune) bool { return r != '\t' && (r < 0x20 || r > 0x7E) }):
			problems = append(problems, envProblem(n, "a byte outside printable ASCII (a carriage return, a NUL, a control character or non-ASCII text)"))
			continue
		case strings.Trim(line, " \t") == "":
			continue
		case strings.HasPrefix(line, "#"):
			if !envCommentRe.MatchString(line) {
				problems = append(problems, envProblem(n, `a comment with a backslash or a tab (systemd joins the next line to a backslash)`))
			}
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		switch {
		case !ok || !nameRe.MatchString(name):
			problems = append(problems, envProblem(n, "not NAME=value with a name starting "+prefix+" (another variable belongs in the unit)"))
			continue
		case name == fileVariable:
			problems = append(problems, envProblem(n, "names the file to read, which only the unit may"))
			continue
		}
		if _, dup := values[name]; dup {
			problems = append(problems, envProblem(n, "a variable set twice"))
			continue
		}
		switch {
		case envPlainRe.MatchString(value):
			values[name] = value
		case envSingleRe.MatchString(value), envDoubleRe.MatchString(value):
			values[name] = value[1 : len(value)-1]
		default:
			problems = append(problems, envProblem(n, "a value outside the forms both readers read alike: plain (letters, digits and _.,:/+=@%~?&*!^()[]{}|<>;-), or in single quotes without ' or \\, or in double quotes without \" \\ $ or `"))
		}
	}
	if len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, "; "))
	}
	return values, nil
}

// readSiteEnv reads a site's .env: a regular file of at most maxEnvSize
// bytes, opened without blocking, so a FIFO put in its place cannot hold
// the caller (and the deployment lock it may hold).
func readSiteEnv(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // #nosec G304 -- the site's own .env, read as the site user
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxEnvSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxEnvSize {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxEnvSize)
	}
	return data, nil
}

// unitEnvFiles returns the environment files systemd reads for the unit at
// its next start, as systemctl prints them for the unit it has loaded.
func (a *App) unitEnvFiles(ctx context.Context, site Site) (string, error) {
	out, err := a.systemctlOutput(ctx, "show", "-p", "EnvironmentFiles", "--value", a.unit(site.ID))
	if err != nil {
		return "", fmt.Errorf("EnvironmentFiles for %s: %w", site.ID, err)
	}
	return strings.TrimSpace(out), nil
}

// checkEnvFiles refuses a unit for which systemd reads an environment
// file: it reads it as root.
func (a *App) checkEnvFiles(ctx context.Context, site Site) error {
	files, err := a.unitEnvFiles(ctx, site)
	if err != nil || files == "" {
		return err
	}
	return fmt.Errorf("systemd reads an environment file as root when %s starts (%s); use %s site log %s, after which the application reads its .env itself",
		site.ID, files, filepath.Base(a.ctl()), site.ID)
}

// checkEnvMove holds a unit for which systemd still reads an environment
// file to the rule that resetting it changes nothing (see the top of this
// file), as systemd has the unit loaded. It prints line numbers, and names
// variables only of a file that passed whole; never a value.
func (a *App) checkEnvMove(ctx context.Context, site Site) error {
	files, err := a.unitEnvFiles(ctx, site)
	if err != nil || files == "" {
		return err
	}
	if a.EnvPrefix == "" {
		return errors.New("this controller has no prefix for a site's variables, so it cannot check .env")
	}
	own := filepath.Join(site.Dir, ".env")
	if files != own+" (ignore_errors=no)" && files != own+" (ignore_errors=yes)" {
		return fmt.Errorf("%s: systemd reads %s, and only its own %s moves to the application: put those settings there first", site.ID, files, own)
	}
	dir, err := a.systemctlOutput(ctx, "show", "-p", "WorkingDirectory", "--value", a.unit(site.ID))
	if err != nil {
		return fmt.Errorf("WorkingDirectory for %s: %w", site.ID, err)
	}
	if dir = strings.TrimSpace(dir); dir != site.Dir {
		return fmt.Errorf("%s: its unit runs in %q, so the application would not read %s", site.ID, dir, own)
	}
	if err := a.checkSystemdPassesNone(ctx, site); err != nil {
		return err
	}
	read, salt, err := a.readEnvDigests(ctx, site)
	if err != nil {
		return fmt.Errorf("%s: from its next start the application reads %s itself, as %s, and cannot read it alike: %w", site.ID, own, site.User, err)
	}
	var changes []string
	pid, err := a.mainPID(ctx, site)
	if err != nil {
		return err
	}
	if pid == 0 {
		a.logf("%s is not running: its .env is checked, not compared with what systemd passes it now", site.ID)
	} else {
		if err := a.checkServiceView(site, pid, own); err != nil {
			return err
		}
		running, err := a.processEnviron(pid)
		if err != nil {
			return err
		}
		names := slices.Sorted(maps.Keys(running))
		for _, name := range slices.Sorted(maps.Keys(read)) {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
		// systemd passes none of the prefix's variables itself, so every
		// one the process has came from the file.
		for _, name := range names {
			if !strings.HasPrefix(name, a.EnvPrefix) {
				continue
			}
			value, now := running[name]
			digest, next := read[name]
			switch {
			case now && !next:
				changes = append(changes, name+" (systemd passes it now; .env does not set it)")
			case next && !now:
				changes = append(changes, name+" (systemd does not pass it now)")
			case envDigest(salt, name, value) != digest:
				changes = append(changes, name+" (another value than systemd passes now)")
			}
		}
	}
	if len(changes) > 0 {
		return fmt.Errorf("%s: from its next start the application reads %s itself, which would change %s; correct those lines (or, if .env changed since the site started, restart it first) and run this again",
			site.ID, own, strings.Join(changes, ", "))
	}
	return nil
}

// checkServiceView refuses a running site that sees another file at own
// than this tool does: systemd read the host's file as root, the
// application reads its own view's, which a mount in the unit (BindPaths=,
// TemporaryFileSystem=, RootDirectory=, ...) can make another file. The
// site's process shows that view under its root in /proc. Only the two
// files' identities are compared; nothing is read there as root. A mount
// the unit gained since the process started shows at its next start only.
func (a *App) checkServiceView(site Site, pid int, own string) error {
	host, err := os.Lstat(own)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(a.procFile(pid, "root"))
	if err != nil {
		return fmt.Errorf("%s: the running site's view of its files: %w", site.ID, err)
	}
	defer func() { _ = root.Close() }()
	rel, err := filepath.Rel("/", own)
	if err != nil {
		return err
	}
	seen, err := root.Lstat(rel)
	if err != nil {
		return fmt.Errorf("%s: %s as the running site sees it: %w", site.ID, own, err)
	}
	if !os.SameFile(host, seen) {
		return fmt.Errorf("%s: the running site sees another file at %s than the server does (a mount in its unit), and the application would read that one: remove the mount from its unit and restart the site, first", site.ID, own)
	}
	return nil
}

// checkSystemdPassesNone refuses a unit for which systemd may pass one of
// the application's variables itself (from its manager's environment, the
// unit's Environment=, PassEnvironment=) or remove one (UnsetEnvironment=):
// the application keeps what is set, and could not see what was removed.
// The prefix anywhere in those, however systemctl prints them, refuses: it
// can only refuse too often, never let a variable through.
func (a *App) checkSystemdPassesNone(ctx context.Context, site Site) error {
	manager, err := a.systemctlOutput(ctx, "show-environment")
	if err != nil {
		return fmt.Errorf("the service manager's environment: %w", err)
	}
	if strings.Contains(manager, a.EnvPrefix) || (a.EnvFileEnv != "" && strings.Contains(manager, a.EnvFileEnv)) {
		return fmt.Errorf("%s: the service manager's environment names %s variables; the application would keep them: remove them first", site.ID, a.EnvPrefix)
	}
	for _, property := range []string{"Environment", "PassEnvironment", "UnsetEnvironment"} {
		out, err := a.systemctlOutput(ctx, "show", "-p", property, "--value", a.unit(site.ID))
		if err != nil {
			return fmt.Errorf("%s of %s: %w", property, site.ID, err)
		}
		out = strings.TrimSpace(out)
		if property == "Environment" && !strings.Contains(out, a.EnvPrefix) && (a.EnvFileEnv == "" || !strings.Contains(out, a.EnvFileEnv)) {
			continue
		}
		if out != "" {
			return fmt.Errorf("%s: its unit sets %s=, which the application cannot follow for its own variables once it reads .env itself: move those settings into .env, or out of the unit, first", site.ID, property)
		}
	}
	return nil
}

// readEnvDigests reads the site's .env as the site user does, as digests
// salted for this run, so no value leaves the site user's process.
func (a *App) readEnvDigests(ctx context.Context, site Site) (map[string]string, string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", err
	}
	salt := hex.EncodeToString(raw)
	var out bytes.Buffer
	if err := a.asSiteUser(ctx, site, "env", strings.NewReader(salt+"\n"), &out); err != nil {
		return nil, "", err
	}
	read, err := parseEnvDigests(out.String(), a.EnvPrefix)
	return read, salt, err
}

// parseEnvDigests reads the site user's lines of name and digest, refusing
// any other line without echoing it.
func parseEnvDigests(out, prefix string) (map[string]string, error) {
	nameRe := regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + `[A-Z0-9_]+$`)
	read := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || !nameRe.MatchString(fields[0]) || !envDigestRe.MatchString(fields[1]) {
			return nil, errors.New("unexpected output from the check of the site's .env")
		}
		read[fields[0]] = fields[1]
	}
	return read, nil
}

// processEnviron returns the environment a running process started with.
func (a *App) processEnviron(pid int) (map[string]string, error) {
	data, err := os.ReadFile(a.procFile(pid, "environ"))
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
	for entry := range strings.SplitSeq(string(data), "\x00") {
		if key, value, ok := strings.Cut(entry, "="); ok {
			env[key] = value
		}
	}
	return env, nil
}

// writeEnvDigests is the site operation readEnvDigests runs, as the site
// user: it checks the site's .env (data) line by line, then that the
// application's parse of it (values, as SiteOp read it) agrees, and prints
// each variable's name with a digest of its value salted with the line on
// stdin.
func (a *App) writeEnvDigests(data []byte, values map[string]string, stdin io.Reader, stdout io.Writer) error {
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil {
		return fmt.Errorf("reading the salt: %w", err)
	}
	salt := strings.TrimSpace(line)
	if !envSaltRe.MatchString(salt) {
		return errors.New("invalid salt")
	}
	lines, err := envLines(data, a.EnvPrefix, a.EnvFileEnv)
	if err != nil {
		return fmt.Errorf("site configuration: %w", err)
	}
	// By construction the application reads every accepted line alike; if
	// it ever did not, a name could be part of a value: none is printed.
	if !maps.Equal(lines, values) {
		return errors.New("site configuration: the application reads the file otherwise than its lines say")
	}
	for _, name := range slices.Sorted(maps.Keys(lines)) {
		if _, err := fmt.Fprintf(stdout, "%s %s\n", name, envDigest(salt, name, lines[name])); err != nil {
			return err
		}
	}
	return nil
}

func envDigest(salt, key, value string) string {
	sum := sha256.Sum256([]byte(salt + "\x00" + key + "\x00" + value))
	return hex.EncodeToString(sum[:])
}
