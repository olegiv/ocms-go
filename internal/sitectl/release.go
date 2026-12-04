// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

const (
	maxBinaryBytes = 256 << 20
	keepReleases   = 3
	releaseStamp   = "20060102T150405Z"
)

var sha256Re = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// Releases lists the installed releases, oldest first. A release is a
// directory <Root>/releases/<UTC time>-<sha256 prefix>/ holding the binary;
// the name sorts by install time.
func (a *App) Releases() ([]string, error) {
	return listReleases(a.releasesDir())
}

func listReleases(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() && releaseIDRe.MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// Current returns the release <Root>/bin/<Name> points to, or "" when it is
// not a release symlink.
func (a *App) Current() string {
	return linkedRelease(a.binary())
}

func linkedRelease(link string) string {
	target, err := os.Readlink(link)
	if err != nil {
		return ""
	}
	return filepath.Base(filepath.Dir(target))
}

// switchTo points <Root>/bin/<Name> at a release. The symlink is created
// beside the old one and renamed over it, so the path never goes missing and
// running processes keep the binary they started from.
func (a *App) switchTo(release string) error {
	return setReleaseLink(a.binary(), a.sharedTrack().binary(release, a.Name))
}

func setReleaseLink(link, binary string) error {
	if _, err := os.Stat(binary); err != nil {
		return fmt.Errorf("cannot link release executable %s: %w", binary, err)
	}
	dir := filepath.Dir(link)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	target, err := filepath.Rel(dir, binary)
	if err != nil {
		return err
	}
	staging, err := os.MkdirTemp(dir, ".switch-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	tmp := filepath.Join(staging, "link")
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		return err
	}
	return syncDir(dir)
}

// release checks that name is an installed release.
func (a *App) release(track releaseTrack, name string) error {
	releases, err := listReleases(track.dir)
	if err != nil {
		return err
	}
	if !slices.Contains(releases, name) {
		return fmt.Errorf("no release %q in %s", name, track.dir)
	}
	return nil
}

// Install reads a new binary from r, verifies it against the SHA-256 computed
// where it was built, makes it the current release and restarts the sites on
// it. Nothing is stopped until the binary is verified and in place.
func (a *App) Install(ctx context.Context, r io.Reader, wantSHA string, sites []Site) error {
	track, err := a.switchTargets(ctx, sites, "")
	if err != nil {
		return err
	}
	tmp, sum, err := a.receive(r, wantSHA)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	if err := a.verifyRequired(track, tmp); err != nil {
		return err
	}
	return a.installVerified(ctx, track, tmp, sum, sites)
}

// Stage reads and verifies a binary as Install does, and keeps it as
// <Root>/releases/.staged-<sha256> instead of making it a release. deploy
// --themes stages first, so a binary that does not arrive intact leaves the
// themes alone too. A staged binary is no release: rollback and pruning
// never see one that a failed deploy left behind. Each digest has its
// own file so a different upload cannot replace an in-flight stage.
func (a *App) Stage(r io.Reader, wantSHA string) error {
	tmp, sum, err := a.receive(r, wantSHA)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	if err := os.Rename(tmp, a.stagedPath(sum)); err != nil {
		return err
	}
	if err := syncDir(a.releasesDir()); err != nil {
		return err
	}
	a.logf("Received binary %s, kept until it is installed", sum[:8])
	return nil
}

// PlaceStaged makes the binary Stage kept with the SHA-256 wantSHA a release
// and returns its name.
func (a *App) PlaceStaged(wantSHA string) (string, error) {
	path, sum, err := a.verifiedStage(wantSHA)
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(path) }()
	return a.newRelease(a.sharedTrack(), path, sum)
}

// InstallStaged applies the same target and module policy as a direct upload.
func (a *App) InstallStaged(ctx context.Context, wantSHA string, sites []Site, themes io.Reader) error {
	track, err := a.switchTargets(ctx, sites, "")
	if err != nil {
		return err
	}
	if themes != nil && track.site == nil && len(sites) > 1 {
		return themesForGroupError(len(sites))
	}
	path, sum, err := a.verifiedStage(wantSHA)
	if err != nil {
		return err
	}
	if err := a.verifyRequired(track, path); err != nil {
		return err
	}
	if themes != nil {
		if err := a.replaceDeploymentThemes(ctx, sites, themes); err != nil {
			return err
		}
	}
	defer func() { _ = os.Remove(path) }()
	return a.installVerified(ctx, track, path, sum, sites)
}

func (a *App) verifiedStage(wantSHA string) (string, string, error) {
	if !sha256Re.MatchString(wantSHA) {
		return "", "", errors.New("--sha256 must be 64 hex digits")
	}
	want := strings.ToLower(wantSHA)
	path := a.stagedPath(want)
	sum, err := fileSHA256(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", "", fmt.Errorf("no binary with SHA-256 %s was staged", want)
	case err != nil:
		return "", "", fmt.Errorf("staged binary: %w", err)
	case sum != want:
		return "", "", fmt.Errorf("the staged binary %s has SHA-256 %s: damaged, nothing installed", path, sum)
	}
	return path, sum, nil
}

func (a *App) stagedPath(sum string) string {
	return filepath.Join(a.releasesDir(), ".staged-"+sum)
}

// receive reads a binary from r into a private file in releases/ and checks
// it against wantSHA and that it is a Linux executable. The file is on disk
// (synced, mode 0755) when it returns; the caller removes or renames it.
func (a *App) receive(r io.Reader, wantSHA string) (path, sum string, err error) {
	if !sha256Re.MatchString(wantSHA) {
		return "", "", errors.New("--sha256 must be 64 hex digits")
	}
	if err := os.MkdirAll(a.releasesDir(), 0o755); err != nil {
		return "", "", err
	}
	// Inside releases/: the rename into place must not cross filesystems.
	tmp, err := os.CreateTemp(a.releasesDir(), ".upload-*")
	if err != nil {
		return "", "", err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(tmp, hash), io.LimitReader(r, maxBinaryBytes+1))
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return "", "", fmt.Errorf("receiving the binary: %w", err)
	}
	if size > maxBinaryBytes {
		return "", "", fmt.Errorf("binary is larger than %d MiB", maxBinaryBytes>>20)
	}
	sum = hex.EncodeToString(hash.Sum(nil))
	if sum != strings.ToLower(wantSHA) {
		return "", "", fmt.Errorf("received %d bytes with SHA-256 %s, expected %s: nothing installed", size, sum, wantSHA)
	}
	if head, headErr := readHead(tmp.Name(), 4); headErr != nil || !bytes.Equal(head, []byte("\x7fELF")) {
		return "", "", errors.New("upload is not a Linux executable: nothing installed")
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return "", "", err
	}
	return tmp.Name(), sum, nil
}

// newRelease moves the verified binary at path into a new release directory
// and returns the release's name.
func (a *App) releaseID(sum string) string {
	return a.Now().UTC().Format(releaseStamp) + "-" + sum[:8]
}

func (a *App) newRelease(track releaseTrack, path, sum string) (string, error) {
	release := a.releaseID(sum)
	binary := track.binary(release, a.Name)
	dir := filepath.Dir(binary)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if existing, err := fileSHA256(binary); err == nil {
		if existing != sum {
			return "", fmt.Errorf("release %s already has a different executable", release)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	} else if err := os.Rename(path, binary); err != nil {
		return "", err
	}
	if track.site != nil {
		if err := writeFileAtomic(filepath.Join(dir, "sha256"), []byte(sum+"\n"), 0o644); err != nil {
			return "", err
		}
	}
	if err := errors.Join(syncDir(dir), syncDir(track.dir)); err != nil {
		return "", err
	}
	return release, nil
}

// switchTargets checks the sites a release switch restarts: the release
// checks, and on the shared track, every site that runs the shared file.
func (a *App) switchTargets(ctx context.Context, sites []Site, mode string) (releaseTrack, error) {
	track, err := a.releaseTargets(ctx, sites, mode)
	if err != nil {
		return track, err
	}
	return track, a.checkSharedGroup(ctx, track, sites)
}

func (a *App) installVerified(ctx context.Context, track releaseTrack, path, sum string, sites []Site) error {
	release, err := a.newRelease(track, path, sum)
	if err != nil {
		return err
	}
	return a.activateTrack(ctx, track, release, sites)
}

// Activate makes an installed release current and restarts the sites on it.
func (a *App) Activate(ctx context.Context, release string, sites []Site) error {
	track, err := a.switchTargets(ctx, sites, "shared")
	if err != nil {
		return err
	}
	return a.activateTrack(ctx, track, release, sites)
}

func (a *App) activateTrack(ctx context.Context, track releaseTrack, release string, sites []Site) error {
	if err := a.release(track, release); err != nil {
		return err
	}
	candidate := track.binary(release, a.Name)
	if err := a.verifyReleaseArtifact(track, candidate); err != nil {
		return err
	}
	if track.site == nil {
		if err := a.checkReleaseLink(); err != nil {
			return err
		}
	}
	snapshots, err := a.snapshotTargets(ctx, sites, release)
	if err != nil {
		return err
	}
	previous := linkedRelease(track.link)
	if track.site != nil {
		if previous == release {
			previous = linkedRelease(track.previous)
		} else if err := setReleaseLink(track.previous, track.binary(previous, a.Name)); err != nil {
			return err
		}
	}
	if err := setReleaseLink(track.link, candidate); err != nil {
		return err
	}
	a.logf("Installed release %s", release)

	err = a.restart(ctx, sites, candidate)
	// Only a health-checked deployment may expire recovery releases. An
	// install without sites has not demonstrated that the binary works.
	if err == nil && len(sites) > 0 {
		if pruneErr := errors.Join(a.prune(ctx, track), a.expireSnapshots(sites)); pruneErr != nil {
			a.logf("warning: could not remove old releases: %v", pruneErr)
		}
	}
	if err != nil && previous != "" {
		// No automatic rollback: the new binary may already have migrated a
		// database, and the old one is not guaranteed to run on it.
		target := "<site>..."
		if track.site != nil {
			target = track.site.ID
		}
		if snapshots > 0 {
			a.logf("Review migrations before using the database snapshots above or rolling back.")
		}
		a.logf("Release %s is still installed. To go back: %s rollback %s --to %s", release, filepath.Base(a.ctl()), target, previous)
	}
	return err
}

// snapshotTargets keeps the database of every site a switch to release
// restarts, whatever its track: a newer binary may migrate it, and an older
// one may not run on the result. It returns how many it kept.
func (a *App) snapshotTargets(ctx context.Context, sites []Site, release string) (int, error) {
	kept := 0
	for _, site := range sites {
		backup, err := a.releaseSnapshot(ctx, site, release)
		if err != nil {
			return kept, fmt.Errorf("%s: database snapshot: %w", site.ID, err)
		}
		if backup == "" {
			a.logf("%s has no database yet: no snapshot", site.ID)
			continue
		}
		a.logf("Database snapshot for %s: %s", site.ID, backup)
		kept++
	}
	return kept, nil
}

// snapshotDir holds a site's database snapshots from before each release,
// whichever track the site is on.
func (a *App) snapshotDir(site Site) string {
	return filepath.Join(filepath.Dir(a.siteTrack(site).dir), "backups")
}

// releaseSnapshot keeps a copy of the site's database from before release,
// and returns "" when the site has no database yet.
func (a *App) releaseSnapshot(ctx context.Context, site Site, release string) (string, error) {
	dir := a.snapshotDir(site)
	// The site's directory stays open: a track there runs as the site user.
	if err := errors.Join(os.MkdirAll(filepath.Dir(dir), 0o755), os.MkdirAll(dir, 0o700)); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(dir, release+"-*.db.gz")
	if err != nil {
		return "", err
	}
	path := file.Name()
	if err := errors.Join(a.asSiteUser(ctx, site, "release-snapshot", nil, file), file.Sync(), file.Close()); err != nil {
		return "", errors.Join(err, os.Remove(path))
	}
	snapshot, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = snapshot.Close() }()
	if info, err := snapshot.Stat(); err != nil || info.Size() == 0 {
		return "", errors.Join(err, os.Remove(path))
	}
	reader, err := gzip.NewReader(snapshot)
	if err != nil {
		return "", errors.Join(fmt.Errorf("validate SQLite snapshot: %w", err), os.Remove(path))
	}
	size, copyErr := io.Copy(io.Discard, reader)
	if err := errors.Join(copyErr, reader.Close()); err != nil || size == 0 {
		return "", errors.Join(errors.New("incomplete SQLite snapshot"), err, os.Remove(path))
	}
	return path, syncDir(dir)
}

var snapshotNameRe = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-(?:[0-9a-f]{8}|legacy)-[0-9]+\.db\.gz$`)

// expireSnapshots keeps each site's newest keepReleases snapshots, as many
// as there are releases to go back to. Newest by time written: a rollback's
// snapshot carries the name of the older release it returns to.
func (a *App) expireSnapshots(sites []Site) error {
	var errs []error
	for _, site := range sites {
		entries, err := os.ReadDir(a.snapshotDir(site))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var snapshots []os.FileInfo
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !snapshotNameRe.MatchString(entry.Name()) {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				errs = append(errs, err)
				continue
			}
			snapshots = append(snapshots, info)
		}
		sort.Slice(snapshots, func(i, j int) bool {
			if !snapshots[i].ModTime().Equal(snapshots[j].ModTime()) {
				return snapshots[i].ModTime().Before(snapshots[j].ModTime())
			}
			return snapshots[i].Name() < snapshots[j].Name()
		})
		for _, old := range snapshots[:max(0, len(snapshots)-keepReleases)] {
			errs = append(errs, os.Remove(filepath.Join(a.snapshotDir(site), old.Name())))
		}
	}
	return errors.Join(errs...)
}

func readHead(path string, n int) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- the upload this process just wrote
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, n)
	_, err = io.ReadFull(f, head)
	return head, err
}

// Rollback makes an earlier release current and restarts the sites on it.
// With no release named, it is the one installed before the current one.
func (a *App) Rollback(ctx context.Context, release string, sites []Site) error {
	track, err := a.switchTargets(ctx, sites, "")
	if err != nil {
		return err
	}
	releases, err := listReleases(track.dir)
	if err != nil {
		return err
	}
	current := linkedRelease(track.link)
	if release == "" && track.site != nil {
		release = linkedRelease(track.previous)
		if release == "" {
			return fmt.Errorf("%s has no previous release", track.site.ID)
		}
	}
	if release == "" {
		if release, err = a.previousRelease(track, releases, current); err != nil {
			return err
		}
	}
	if err := a.release(track, release); err != nil {
		return err
	}
	candidate := track.binary(release, a.Name)
	if err := a.verifyReleaseArtifact(track, candidate); err != nil {
		return err
	}
	if _, err := a.snapshotTargets(ctx, sites, release); err != nil {
		return err
	}
	if track.site != nil && current != release {
		if err := setReleaseLink(track.previous, track.binary(current, a.Name)); err != nil {
			return err
		}
	}
	if err := setReleaseLink(track.link, candidate); err != nil {
		return err
	}
	a.logf("Current release is now %s (was %s)", release, current)
	if err := a.restart(ctx, sites, candidate); err != nil {
		return err
	}
	if err := a.expireSnapshots(sites); err != nil {
		a.logf("warning: could not remove old snapshots: %v", err)
	}
	return nil
}

// previousRelease is the newest release older than current that carries
// the track's required modules; it names those it passes over.
func (a *App) previousRelease(track releaseTrack, releases []string, current string) (string, error) {
	older := 0
	for _, name := range slices.Backward(releases) {
		if name >= current {
			continue
		}
		older++
		if err := a.verifyRequired(track, track.binary(name, a.Name)); err != nil {
			a.logf("Passing over release %s: %v", name, err)
			continue
		}
		return name, nil
	}
	if older > 0 {
		return "", fmt.Errorf("no release older than the current one (%s) carries the required modules %v", current, track.required)
	}
	return "", fmt.Errorf("no release older than the current one (%s)", current)
}

// prune removes all but the newest releases; the current one always stays.
func (a *App) prune(ctx context.Context, track releaseTrack) error {
	releases, err := listReleases(track.dir)
	if err != nil {
		return err
	}
	protected, err := a.protectedReleases(ctx, track)
	if err != nil {
		return err
	}
	var errs []error
	for i, name := range releases {
		if i < len(releases)-keepReleases && !protected[name] {
			if err := os.RemoveAll(filepath.Join(track.dir, name)); err != nil {
				errs = append(errs, err)
				continue
			}
			a.logf("Removed release %s (%d are kept)", name, keepReleases)
		}
	}
	return errors.Join(errs...)
}

func (a *App) protectedReleases(ctx context.Context, track releaseTrack) (map[string]bool, error) {
	protected := map[string]bool{linkedRelease(track.link): true}
	if track.site != nil {
		protected[linkedRelease(track.previous)] = true
	}
	sites, err := a.Sites()
	if err != nil {
		return nil, err
	}
	protect := func(path string) {
		dir := filepath.Dir(path)
		if filepath.Dir(dir) == track.dir {
			protected[filepath.Base(dir)] = true
		}
	}
	for _, site := range sites {
		configured, err := a.execStart(ctx, site)
		if err != nil {
			return nil, err
		}
		protect(configured)
		path, err := filepath.EvalSymlinks(configured)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		protect(path)
		pid, err := a.mainPID(ctx, site)
		if err != nil {
			return nil, err
		}
		if pid != 0 {
			path, err := os.Readlink(a.procExecutable(pid))
			if err != nil {
				return nil, err
			}
			protect(strings.TrimSuffix(path, " (deleted)"))
		}
	}
	return protected, nil
}

// PrintReleases lists the releases and marks the current one.
func (a *App) PrintReleases() error {
	return a.printTrack(a.sharedTrack())
}

func (a *App) PrintSiteReleases(site Site) error {
	track, err := a.track(site)
	if err != nil {
		return err
	}
	return a.printTrack(track)
}

func (a *App) printTrack(track releaseTrack) error {
	releases, err := listReleases(track.dir)
	if err != nil {
		return err
	}
	current := linkedRelease(track.link)
	for _, name := range releases {
		mark := " "
		if name == current {
			mark = "*"
		}
		a.logf("%s %s", mark, name)
	}
	return nil
}
