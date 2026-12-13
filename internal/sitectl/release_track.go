// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// DeployProtocol is the reply a client requires before sending uploads.
const DeployProtocol = "ocmsctl-release-v2"

var (
	ErrDeployBusy = errors.New("another deployment or service operation is running")
	// ErrModuleMissing is what VerifyModules wraps when a binary lacks a
	// required module: the one check failure a rollback passes over.
	ErrModuleMissing = errors.New("binary is missing required custom module")
	releaseIDRe      = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-(?:[0-9a-f]{8}|legacy)$`)
	moduleNameRe     = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
)

type releaseTrack struct {
	dir      string   // release directory
	link     string   // shared binary or scoped current executable link
	previous string   // the release current before the last switch
	site     *Site    // nil on the shared track
	required []string // root-owned module policy
}

func (a *App) sharedTrack() releaseTrack {
	return releaseTrack{dir: a.releasesDir(), link: a.binary(), previous: filepath.Join(a.releasesDir(), "previous")}
}

func (a *App) siteTrack(site Site) releaseTrack {
	base := filepath.Join(a.Root, "site-releases", site.ID)
	return releaseTrack{dir: filepath.Join(base, "releases"), link: filepath.Join(base, "current"),
		previous: filepath.Join(base, "previous"), site: &site}
}

func (t releaseTrack) policy() string { return filepath.Join(filepath.Dir(t.dir), "policy.json") }
func (t releaseTrack) binary(release, name string) string {
	return filepath.Join(t.dir, release, name)
}

func (a *App) track(site Site) (releaseTrack, error) {
	t := a.siteTrack(site)
	data, err := os.ReadFile(t.policy())
	if errors.Is(err, os.ErrNotExist) {
		return a.loadedSharedTrack()
	}
	if err != nil {
		return t, err
	}
	if err := json.Unmarshal(data, &t.required); err != nil {
		return t, fmt.Errorf("site %s release policy: %w", site.ID, err)
	}
	return t, validateModuleNames(t.required)
}

func validateModuleNames(names []string) error {
	for _, name := range names {
		if !moduleNameRe.MatchString(name) {
			return fmt.Errorf("invalid custom module %q", name)
		}
	}
	return nil
}

func (a *App) verifyRequired(track releaseTrack, binary string) error {
	if len(track.required) == 0 {
		return nil
	}
	if a.VerifyModules == nil {
		return errors.New("this controller cannot verify required custom modules")
	}
	return a.VerifyModules(binary, track.required)
}

// verifyReleaseArtifact checks an installed release before it becomes
// current again: a site track's against the checksum recorded at install,
// either track's against its module policy. It returns the digest of the
// bytes it read: a switch reads its release once, here, and decides
// everything else about those bytes (history, the rollback hint) from it.
func (a *App) verifyReleaseArtifact(track releaseTrack, binary string) (string, error) {
	if err := a.checkReleaseFile(binary); err != nil {
		return "", err
	}
	// Read before any link moves to it: bytes that cannot be read now
	// would fail the start.
	digest, err := fileSHA256(binary)
	if err != nil {
		return "", fmt.Errorf("release executable %s cannot be read: %w", binary, err)
	}
	if track.site != nil {
		expected, err := os.ReadFile(filepath.Join(filepath.Dir(binary), "sha256"))
		if err != nil {
			return "", err
		}
		if digest != strings.TrimSpace(string(expected)) {
			return "", fmt.Errorf("retained release checksum changed: %s", binary)
		}
	}
	if err := a.verifyRequired(track, binary); err != nil {
		return "", err
	}
	return digest, nil
}

// checkReleaseFile requires an executable any site user can start: a
// regular file executable by all, in directories all may traverse up to
// the application's root, as ocmsctl creates them and the shell scripts
// left them (root's, mode 0755). It does not predict systemd's
// credentials (a unit's Group=, ACLs): a release only some users could
// start is refused, though it might have run. A file restored without its
// mode, a directory or a FIFO would otherwise stop the sites before
// systemd found out.
func (a *App) checkReleaseFile(binary string) error {
	root, err := filepath.EvalSymlinks(a.Root)
	if err != nil {
		return err
	}
	// The directories that lead to the launch path (bin/ for bin/<Name>)
	// and those that hold the file it resolves to.
	linkDir, err := filepath.EvalSymlinks(filepath.Dir(binary))
	if err != nil {
		return err
	}
	path, err := filepath.EvalSymlinks(binary)
	if err != nil {
		return err
	}
	for _, dir := range []string{linkDir, filepath.Dir(path)} {
		if !within(dir, root) {
			return fmt.Errorf("release executable %s lies outside %s", binary, a.Root)
		}
		for d := dir; ; d = filepath.Dir(d) {
			info, err := os.Stat(d)
			if err != nil {
				return err
			}
			if info.Mode().Perm()&0o111 != 0o111 {
				return fmt.Errorf("release executable %s is in %s, which not every user may enter (mode %o)", binary, d, info.Mode().Perm())
			}
			if d == root {
				break
			}
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 != 0o111 {
		return fmt.Errorf("release executable %s is no regular file every user may execute (mode %o)", binary, info.Mode().Perm())
	}
	return nil
}

// makeReleaseDir creates a release directory open to the site users.
func (a *App) makeReleaseDir(dir string) error {
	return mkdirOpen(dir)
}

// mkdirOpen creates dir and its missing parents with mode 0755, whatever
// the umask. A directory that exists keeps its mode: it may be a store
// managed elsewhere, and checkReleaseFile refuses one the sites cannot
// enter.
func mkdirOpen(dir string) error {
	var missing []string
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(d); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		missing = append(missing, d)
		if filepath.Dir(d) == d {
			break
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, d := range missing {
		if err := os.Chmod(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// WithDeployLock serializes server-side changes to releases, themes and
// service state. Keep the lock through the launch and readiness checks.
func (a *App) WithDeployLock(fn func() error) error {
	if err := a.stateDir(); err != nil {
		return err
	}
	path := filepath.Join(a.StateDir, "deploy.lock")
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return ErrDeployBusy
		}
		return err
	}
	return fn()
}

func (a *App) execStart(ctx context.Context, site Site) (string, error) {
	out, err := a.systemctlOutput(ctx, "show", "--property=ExecStart", "--value", a.unit(site.ID))
	if err != nil {
		return "", err
	}
	path, rest, ok := strings.Cut(strings.TrimPrefix(out, "{ path="), " ; argv[]=")
	argv, _, complete := strings.Cut(rest, " ; ")
	if !ok || !complete || !strings.HasPrefix(out, "{ path=") || strings.Count(out, "{ path=") != 1 ||
		!filepath.IsAbs(path) || argv != path || checkArgs(path) != nil {
		return "", fmt.Errorf("%s has an unsupported ExecStart; expected one absolute executable without arguments", site.ID)
	}
	return path, nil
}

func (a *App) mainPID(ctx context.Context, site Site) (int, error) {
	out, err := a.systemctlOutput(ctx, "show", "--property=MainPID", "--value", a.unit(site.ID))
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(out)
	if err != nil || pid < 0 {
		return 0, fmt.Errorf("%s has invalid MainPID %q", site.ID, out)
	}
	return pid, nil
}

func (a *App) procExecutable(pid int) string {
	return a.procFile(pid, "exe")
}

// procFile is a file of a process in /proc (ProcDir).
func (a *App) procFile(pid int, name string) string {
	dir := a.ProcDir
	if dir == "" {
		dir = "/proc"
	}
	return filepath.Join(dir, strconv.Itoa(pid), name)
}

func (a *App) sameExecutable(pid int, expected string) error {
	if pid == 0 {
		return errors.New("unit has no running process")
	}
	proc := a.procExecutable(pid)
	target, err := os.Readlink(proc)
	if err != nil {
		return err
	}
	if strings.HasSuffix(target, " (deleted)") {
		return fmt.Errorf("running executable %s was deleted", target)
	}
	actual, err := os.Stat(proc)
	if err != nil {
		return err
	}
	want, err := os.Stat(expected)
	if err != nil {
		return err
	}
	if !os.SameFile(actual, want) {
		return fmt.Errorf("running executable %s is not %s", target, expected)
	}
	return nil
}

// CheckReleaseTargets is also used by the read-only SSH preflight. The
// installer repeats it under the deployment lock before changing anything.
func (a *App) CheckReleaseTargets(ctx context.Context, sites []Site, mode string) error {
	_, err := a.releaseTargets(ctx, sites, mode)
	return err
}

func (a *App) releaseTargets(ctx context.Context, sites []Site, mode string) (releaseTrack, error) {
	selected, err := a.loadedSharedTrack()
	if err != nil {
		return selected, err
	}
	var rejected []error
	for _, site := range sites {
		t, err := a.track(site)
		if err != nil {
			return selected, err
		}
		launch, err := a.execStart(ctx, site)
		switch {
		case err != nil:
			rejected = append(rejected, fmt.Errorf("%s: %w", site.ID, err))
		case launch != t.link:
			rejected = append(rejected, fmt.Errorf("%s uses unmanaged executable %s; run %s migrate, or %s site pin %s", site.ID, launch, filepath.Base(a.ctl()), filepath.Base(a.ctl()), site.ID))
		case t.site != nil && (len(sites) != 1 || mode == "shared"):
			rejected = append(rejected, fmt.Errorf("%s has a scoped release; deploy or roll it back by name", site.ID))
		case t.site == nil && mode == "scoped":
			rejected = append(rejected, fmt.Errorf("%s needs a managed pin; use %s site pin %s", site.ID, filepath.Base(a.ctl()), site.ID))
		default:
			// Every target restarts, and systemd then opens its log as root.
			if err := a.checkSiteLog(ctx, site); err != nil {
				rejected = append(rejected, err)
				continue
			}
			selected = t
		}
	}
	if selected.site == nil {
		if err := a.checkReleaseLink(); err != nil {
			rejected = append(rejected, err)
		}
	}
	return selected, errors.Join(rejected...)
}

// checkReleaseLink refuses a plain bin/<Name>, as the shell scripts left
// it: switching it to a release would change what the sites that still
// launch it start, and it is no release to roll back to.
func (a *App) checkReleaseLink() error {
	if info, err := os.Lstat(a.binary()); err == nil && info.Mode().IsRegular() {
		return fmt.Errorf("%s is a plain file from the shell scripts; run %s migrate first", a.binary(), filepath.Base(a.ctl()))
	}
	return nil
}

// checkRootFile requires a regular file that only root can change.
func checkRootFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || int(stat.Uid) != os.Geteuid() || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s", path)
	}
	return nil
}

func (a *App) PinSite(ctx context.Context, site Site, required []string) error {
	if err := validateModuleNames(required); err != nil {
		return err
	}
	return a.WithDeployLock(func() error {
		// What systemd launches next is what it has loaded: a share that
		// stopped before its reload left the two apart.
		if err := a.systemctl(ctx, "daemon-reload"); err != nil {
			return err
		}
		if err := a.checkEnvMove(ctx, site); err != nil {
			return err
		}
		if err := a.pinCarrying(ctx, site, required); err != nil {
			return err
		}
		// Also for a site pinned already: the managed launch and its
		// output move together, from the next start on.
		return a.moveSiteLog(ctx, site)
	})
}

// pinCarrying gives a site its own track. Without required, a site keeps
// what it requires: a site leaving the shared file takes what the shared
// policy records for it, which then forgets it, and a site on its own
// track keeps its policy.
func (a *App) pinCarrying(ctx context.Context, site Site, required []string) error {
	current, err := a.track(site)
	if err != nil {
		return err
	}
	switch {
	case len(required) > 0:
	case current.site != nil:
		required = current.required
	default:
		if required, err = a.sharedRequirement(site.ID); err != nil {
			return err
		}
	}
	if err := a.pinSite(ctx, site, normalModules(required)); err != nil {
		return err
	}
	return a.setSharedRequirement(site.ID, nil)
}

func (a *App) pinSite(ctx context.Context, site Site, required []string) error {
	configured, err := a.execStart(ctx, site)
	if err != nil {
		return err
	}
	pid, err := a.mainPID(ctx, site)
	if err != nil {
		return err
	}
	if err := a.runsBytesOf(pid, configured); err != nil {
		return fmt.Errorf("cannot adopt %s: %w", site.ID, err)
	}

	existing, err := a.track(site)
	if err != nil {
		return err
	}
	// leftover is the policy of a pin that stopped before its drop-in: it
	// stays until this pin's policy replaces it, and comes back if this
	// pin fails, so no stop loses what it requires.
	var leftover []byte
	if existing.site != nil {
		if configured == existing.link {
			return a.repin(existing, required)
		}
		if leftover, err = a.halfPin(existing); err != nil {
			return err
		}
	}
	// Only the application's root-owned deploy tree can seed a managed track.
	source, err := a.adoptableExecutable(configured)
	if err != nil {
		return err
	}

	t := a.siteTrack(site)
	t.required = required
	if err := a.verifyRequired(t, source); err != nil {
		return err
	}
	digest, err := fileSHA256(source)
	if err != nil {
		return err
	}
	release := a.releaseID(digest)
	adopted := t.binary(release, a.Name)
	// systemd starts the track's executable as the site user, who must
	// reach it: the track's directories are open, its backups/ is not.
	if err := a.makeReleaseDir(filepath.Dir(adopted)); err != nil {
		return err
	}
	if err := os.Link(source, adopted); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	// An earlier pin in the same second may have left this release: what
	// becomes current is that file.
	if err := a.checkReleaseFile(adopted); err != nil {
		return err
	}
	if err := a.runsBytesOf(pid, adopted); err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(filepath.Dir(adopted), "sha256"), []byte(digest+"\n"), 0o644); err != nil {
		return err
	}
	// A site back from the shared file starts a new history on its track:
	// the previous release it had there is older than all it ran since.
	if err := os.Remove(t.previous); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := setReleaseLink(t.link, adopted); err != nil {
		return err
	}

	if err := checkArgs(t.link); err != nil {
		return err
	}
	dir := filepath.Join(a.SystemdDir, a.unit(site.ID)+".service.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	dropIn := filepath.Join(dir, managedReleaseDropIn)
	if _, err := os.Lstat(dropIn); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot adopt %s while %s already exists or cannot be checked", site.ID, dropIn)
	}
	policy, err := json.Marshal(required)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(t.policy(), policy, 0o600); err != nil {
		return err
	}
	config := []byte("[Service]\nExecStart=\nExecStart=" + t.link + "\n")
	if err := writeFileAtomic(dropIn, config, 0o644); err != nil {
		return errors.Join(err, undoPolicy(t.policy(), leftover))
	}
	if err := a.confirmAdoption(ctx, site, t.link, pid); err != nil {
		// Keep the policy if removal or reload fails. It makes later binary
		// operations fail closed until the launch configuration is reconciled.
		removeErr := os.Remove(dropIn)
		reloadErr := a.systemctl(ctx, "daemon-reload")
		if removeErr == nil && reloadErr == nil {
			removeErr = undoPolicy(t.policy(), leftover)
		}
		return errors.Join(err, removeErr, reloadErr)
	}
	a.logf("Adopted %s at PID %d, release %s, SHA-256 %s", site.ID, pid, release, digest)
	return nil
}

// halfPin returns the policy a pin left when it stopped before its
// drop-in. A site whose managed drop-in exists, but that launches
// something else, is no such pin: systemd has another override.
func (a *App) halfPin(existing releaseTrack) ([]byte, error) {
	dropIn := filepath.Join(a.SystemdDir, a.unit(existing.site.ID)+".service.d", managedReleaseDropIn)
	if _, err := os.Lstat(dropIn); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.Join(err, fmt.Errorf("%s already has a managed pin with a different launch command", existing.site.ID))
	}
	return os.ReadFile(existing.policy())
}

// undoPolicy takes back the policy a failed pin wrote: it removes it, or
// puts back the one a pin that stopped halfway left.
func undoPolicy(path string, leftover []byte) error {
	if leftover == nil {
		return os.Remove(path)
	}
	return writeFileAtomic(path, leftover, 0o600)
}

// repin is pinSite for a site on its own track already: it may change the
// module policy, to one its current release carries.
func (a *App) repin(existing releaseTrack, required []string) error {
	next := existing
	next.required = required
	if err := a.verifyRequired(next, existing.link); err != nil {
		return err
	}
	if slices.Equal(existing.required, required) {
		return nil
	}
	policy, err := json.Marshal(required)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(existing.policy(), policy, 0o600); err != nil {
		return err
	}
	a.logf("%s now requires modules %v (was %v)", existing.site.ID, required, existing.required)
	return nil
}

func (a *App) confirmAdoption(ctx context.Context, site Site, expected string, pid int) error {
	if err := a.systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	launch, err := a.execStart(ctx, site)
	if err != nil {
		return err
	}
	now, err := a.mainPID(ctx, site)
	if err != nil {
		return err
	}
	if launch != expected || now != pid {
		return fmt.Errorf("%s changed process or a systemd override still controls ExecStart", site.ID)
	}
	return a.runsBytesOf(now, expected)
}

// runsBytesOf requires the process to run path's file, or a root-owned
// file with the same bytes: a site that joined the shared file without a
// restart still runs its own track's copy of the shared release.
func (a *App) runsBytesOf(pid int, path string) error {
	err := a.sameExecutable(pid, path)
	if err == nil || pid == 0 {
		return err
	}
	proc := a.procExecutable(pid)
	if checkRootFile(proc) != nil {
		return err
	}
	running, runErr := fileSHA256(proc)
	want, wantErr := fileSHA256(path)
	if runErr != nil || wantErr != nil || running != want {
		return err
	}
	return nil
}

func (a *App) LaunchStatus(ctx context.Context, site Site) error {
	t, err := a.track(site)
	if err != nil {
		return err
	}
	configured, err := a.execStart(ctx, site)
	if err != nil {
		return err
	}
	pid, err := a.mainPID(ctx, site)
	if err != nil {
		return err
	}
	running := "-"
	if pid != 0 {
		running, err = os.Readlink(a.procExecutable(pid))
		if err != nil {
			return err
		}
	}
	a.logf("%s: ExecStart %s; PID %d; running %s; managed launch %s; required modules %v", site.ID, configured, pid, running, t.link, t.required)
	return nil
}
