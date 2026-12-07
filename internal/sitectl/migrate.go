// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// A server the shell scripts set up launches each site through drop-ins
// written by hand, keeps a plain binary at bin/<Name>, and runs the scripts
// from cron. Migrate gives every site a managed launch of the bytes it runs
// now: sites running the same executable share a release, any other site
// gets its own track. The adoption restarts nothing, and at every step a
// restart of any site starts what it runs at that moment; a layout named
// with it may restart sites afterwards, with consent (LayoutOpts.Restart).

// MigrateOpts selects how Migrate places the sites it adopts, and the
// layout it moves the server to afterwards, if any.
type MigrateOpts struct {
	Plan     bool                // print the plan and change nothing
	Pin      []string            // sites that get their own track, whatever they run
	Required map[string][]string // a site's required modules, instead of the derived ones

	Target     string // "separate" or "shared": then Layout, after the adoption
	SharedFrom string // as LayoutOpts.SharedFrom
	Restart    bool   // as LayoutOpts.Restart
}

func (o MigrateOpts) layout() LayoutOpts {
	return LayoutOpts{Target: o.Target, Pin: o.Pin, SharedFrom: o.SharedFrom, Required: o.Required, Restart: o.Restart}
}

const managedReleaseDropIn = "zzzzzzzzzz-managed-release.conf"

// migrant is one site as Migrate found it, and what it does with it.
type migrant struct {
	site     Site
	pid      int
	launch   string   // effective ExecStart
	digest   string   // SHA-256 of the running executable
	modules  []string // custom modules the running executable has
	managed  string   // "shared" or "own" when on a managed track already
	plan     string   // "share" or "pin" for a site it adopts
	restart  bool     // a pin that stopped before its drop-in: starts over
	leftover []string // the policy such a pin left behind, which it carries
	required []string // a pinned site's module policy
	legacy   []string // ExecStart drop-ins to archive
}

type migration struct {
	sites   []*migrant
	shared  string // digest of the shared release
	source  string // executable to adopt as the shared release; "" when there is one
	plain   bool   // bin/<Name> is a plain file: kept in preMigrationDir
	scripts []string
}

// preMigrationDir keeps what Migrate replaced: root's alone.
func (a *App) preMigrationDir() string { return filepath.Join(a.Root, "pre-migration") }

// Migrate moves a server the shell scripts set up onto managed release
// tracks, moves the units' output out of the sites' trees and replaces the
// scripts' cron jobs with this tool's. It runs again safely: what it did
// already, it finds done.
func (a *App) Migrate(ctx context.Context, o MigrateOpts) error {
	if o.Plan {
		m, err := a.surveyMigration(ctx, o)
		if err != nil {
			return err
		}
		a.printMigration(m, true, o.Target == "")
		if o.Target == "" {
			return nil
		}
		sites, current, err := a.predictLayout(m)
		if err != nil {
			return err
		}
		p, err := a.planLayout(sites, o.layout(), current)
		if err != nil {
			return err
		}
		a.markUnready(ctx, p)
		a.logf("Then layout %s:", o.Target)
		a.printLayout(p, o.layout(), false)
		return nil
	}
	return a.WithDeployLock(func() error {
		// What systemd launches next is what it has loaded: a run that
		// stopped before its reload left both behind the files.
		if err := a.systemctl(ctx, "daemon-reload"); err != nil {
			return err
		}
		m, err := a.surveyMigration(ctx, o)
		if err != nil {
			return err
		}
		a.printMigration(m, false, o.Target == "")
		if err := a.migrate(ctx, m); err != nil {
			return err
		}
		if o.Target == "" {
			return nil
		}
		a.logf("Layout %s:", o.Target)
		return a.layout(ctx, o.layout())
	})
}

// predictLayout is the server as Layout would find it after the migration
// m, for its plan.
func (a *App) predictLayout(m *migration) ([]*layoutSite, sharedRelease, error) {
	var current sharedRelease
	if m.shared != "" {
		file := m.source
		if file == "" {
			var err error
			if file, err = filepath.EvalSymlinks(a.binary()); err != nil {
				return nil, current, err
			}
		}
		current = sharedRelease{digest: m.shared, file: file}
	}
	entries, err := a.readSharedPolicy()
	if err != nil {
		return nil, current, err
	}
	var sites []*layoutSite
	for _, g := range m.sites {
		s := &layoutSite{site: g.site, digest: g.digest, managed: "shared", file: current.file}
		switch {
		case g.plan == "pin":
			s.managed, s.required = "own", g.required
		case g.managed == "own":
			track, err := a.track(g.site)
			if err != nil {
				return nil, current, err
			}
			s.managed, s.required = "own", track.required
		default:
			// What apply records: the named or carried requirement, or for
			// a share that stopped halfway, the policy it left.
			required := g.required
			if g.managed == "shared" && g.restart {
				required = g.leftover
			}
			s.required = unionModules(entries[g.site.ID], required)
		}
		if s.managed == "own" {
			if s.file, err = filepath.EvalSymlinks(g.launch); err != nil {
				return nil, current, err
			}
		}
		s.modules = g.modules
		sites = append(sites, s)
	}
	return sites, current, nil
}

func (a *App) migrate(ctx context.Context, m *migration) error {
	// Own tracks first: a site that runs the plain bin/<Name> must not
	// follow it when it becomes the shared release.
	for _, g := range m.sites {
		if g.plan == "pin" {
			if g.restart {
				a.logf("%s: an earlier pin stopped before its drop-in; starting it over", g.site.ID)
			}
			// It requires what the policy it left does, which stays
			// until the new one replaces it.
			if err := a.pinSite(ctx, g.site, g.required); err != nil {
				return err
			}
		}
	}
	// What a sharing site requires guards the shared release from the
	// switch on: the policy has it first, checked against the executable
	// that becomes the shared release, so a run that stops at the switch,
	// or one run again without --require-module, keeps it.
	next := m.source
	if next == "" {
		next = a.binary()
	}
	for _, g := range m.sites {
		if g.managed == "shared" && g.restart {
			// A share or pin that stopped with the site following
			// bin/<Name>: its policy moves to the shared one.
			if err := a.addSharedRequirement(g.site.ID, g.leftover); err != nil {
				return err
			}
			if err := os.Remove(a.siteTrack(g.site).policy()); err != nil {
				return err
			}
			a.logf("%s: finished a share that stopped halfway", g.site.ID)
			continue
		}
		if g.plan != "share" {
			continue
		}
		if len(g.required) > 0 {
			if err := a.addSharedRequirementOn(g.site.ID, g.required, next); err != nil {
				return err
			}
		}
		// A pin left halfway: its policy goes once the shared one has it.
		if g.restart {
			if err := os.Remove(a.siteTrack(g.site).policy()); err != nil {
				return err
			}
			a.logf("%s: an earlier pin stopped before its drop-in; it shares instead", g.site.ID)
		}
	}
	switch {
	case m.source != "":
		if err := a.adoptShared(m); err != nil {
			return err
		}
	case m.plain:
		// No site shares: every one has its own track now, and the plain
		// file is nothing's launch. It goes once its copy is kept. Layout
		// shared --shared-from, or a deploy to a site added later, makes
		// bin/<Name> a release link.
		if err := a.keepPlainBinary(); err != nil {
			return err
		}
		if err := os.Remove(a.binary()); err != nil {
			return err
		}
	}
	for _, g := range m.sites {
		if err := a.archiveLaunch(ctx, g, nil); err != nil {
			return err
		}
		if err := a.moveSiteLog(ctx, g.site); err != nil {
			return err
		}
	}
	// The replacement schedule before the retirement: stopped between the
	// two, the server runs both schedules until migrate runs again, never
	// neither. (surveyMigration has checked a cron file that is there.)
	if err := a.writeCron(); err != nil {
		return err
	}
	if err := a.retireLegacyCron(ctx); err != nil {
		return err
	}
	if err := a.Init(ctx); err != nil {
		return fmt.Errorf("%w\nfix the cause, then run %s init to finish setting up this server (%s already runs its backup and check)", err, filepath.Base(a.ctl()), a.CronFile)
	}
	var errs []error
	for _, g := range m.sites {
		if err := a.CheckReleaseTargets(ctx, []Site{g.site}, ""); err != nil {
			errs = append(errs, err)
		}
		if pid, err := a.mainPID(ctx, g.site); err != nil || pid != g.pid {
			errs = append(errs, errors.Join(err, fmt.Errorf("%s restarted during the migration (PID %d, now %d)", g.site.ID, g.pid, pid)))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	a.logf("Migrated %d sites; none restarted.", len(m.sites))
	return nil
}

func (a *App) surveyMigration(ctx context.Context, o MigrateOpts) (*migration, error) {
	sites, err := a.Sites()
	if err != nil {
		return nil, err
	}
	// Without a site, nothing shows what the plain binary, the scripts'
	// cron jobs and the stopped units are for: a migration would retire
	// them all and report success.
	if len(sites) == 0 {
		return nil, fmt.Errorf("no sites in %s: restore it, or register this server's sites, before migrating", a.registry())
	}
	if err := a.checkUnregisteredUnits(ctx, sites); err != nil {
		return nil, err
	}
	// Migrate keeps a cron file that is there, and retires the scripts'
	// backup and check: it must run this tool's. While scripts are left to
	// retire, only the file this tool writes will do (a rerun finds the one
	// an earlier run wrote); after that, Init's own check.
	checkCron := a.checkCron
	if len(a.activeLegacyScripts()) > 0 {
		checkCron = a.checkOwnCron
	}
	if err := checkCron(); err != nil {
		return nil, err
	}
	known := func(id string) bool { return slices.ContainsFunc(sites, func(s Site) bool { return s.ID == id }) }
	switch o.Target {
	case "", "shared":
	case "separate":
		if len(o.Pin) > 0 || o.SharedFrom != "" {
			return nil, errors.New("layout separate takes no --pin and no --shared-from: every site gets its own track")
		}
	default:
		return nil, fmt.Errorf("unknown layout %q: want separate or shared", o.Target)
	}
	if o.Target == "" && (o.SharedFrom != "" || o.Restart) {
		return nil, errors.New("--shared-from and --restart belong to --layout")
	}
	for _, id := range append(slices.Clone(o.Pin), o.SharedFrom) {
		if id != "" && !known(id) {
			return nil, fmt.Errorf("%s: no such site", id)
		}
	}
	for id, names := range o.Required {
		if !known(id) {
			return nil, fmt.Errorf("--require-module %s: no such site", id)
		}
		if err := validateModuleNames(names); err != nil {
			return nil, err
		}
	}

	m := &migration{}
	info, err := os.Lstat(a.binary())
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	case info.Mode().IsRegular():
		m.plain = true
	case info.Mode()&os.ModeSymlink != 0:
		if m.shared, err = fileSHA256(a.binary()); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%s is neither a file nor a release link", a.binary())
	}
	var errs []error
	for _, site := range sites {
		g, err := a.surveySite(ctx, site)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		m.sites = append(m.sites, g)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if err := a.planMigration(m, o); err != nil {
		return nil, err
	}
	// Every site's unit gets the managed drop-in, which hands its .env to
	// the application: refused here, before anything changes.
	for _, g := range m.sites {
		errs = append(errs, a.checkEnvMove(ctx, g.site))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	m.scripts = a.activeLegacyScripts()
	return m, nil
}

// surveySite reads what a site runs and how systemd launches it.
func (a *App) surveySite(ctx context.Context, site Site) (*migrant, error) {
	g := &migrant{site: site}
	var err error
	if g.pid, err = a.mainPID(ctx, site); err != nil {
		return nil, err
	}
	if g.pid == 0 {
		return nil, fmt.Errorf("%s is not running: start it, or remove it from the registry, first", site.ID)
	}
	if g.launch, err = a.execStart(ctx, site); err != nil {
		return nil, err
	}
	track, err := a.track(site)
	if err != nil {
		return nil, err
	}
	if track.site != nil && g.launch != track.link {
		_, err := os.Lstat(filepath.Join(a.SystemdDir, a.unit(site.ID)+".service.d", managedReleaseDropIn))
		if !errors.Is(err, os.ErrNotExist) {
			return nil, errors.Join(err, fmt.Errorf("%s has a managed pin but launches %s", site.ID, g.launch))
		}
		g.restart, g.leftover = true, track.required
	}
	link, err := os.Lstat(a.binary())
	switch {
	case track.site != nil && !g.restart:
		g.managed = "own"
	case g.launch == a.binary() && err == nil && link.Mode()&os.ModeSymlink != 0:
		g.managed = "shared"
	default:
		if err := a.sameExecutable(g.pid, g.launch); err != nil {
			return nil, fmt.Errorf("%s: its next start would not run what runs now (%w); restart it first", site.ID, err)
		}
	}
	// The process's own executable, also when its path has gone: a site
	// that ran a plain bin/<Name> before the migration still runs it.
	// Root reads it only when it is root's own.
	proc := a.procExecutable(g.pid)
	if err := checkRootFile(proc); err != nil {
		return nil, fmt.Errorf("%s runs an executable that is not root's alone: %w", site.ID, err)
	}
	if g.digest, err = fileSHA256(proc); err != nil {
		return nil, err
	}
	if a.ListModules != nil {
		if g.modules, err = a.ListModules(proc); err != nil {
			return nil, fmt.Errorf("%s: %w", site.ID, err)
		}
	}
	return g, nil
}

// checkUnregisteredUnits refuses a running unit the registry does not know:
// what it launches could change under it.
func (a *App) checkUnregisteredUnits(ctx context.Context, sites []Site) error {
	out, err := a.systemctlOutput(ctx, "list-units", "--all", "--plain", "--no-legend", "--type=service", a.Name+"@*")
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[2] == "inactive" {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(fields[0], a.Name+"@"), ".service")
		if !slices.ContainsFunc(sites, func(s Site) bool { return s.ID == id }) {
			return fmt.Errorf("%s is %s but not in %s: register it or stop it first", fields[0], fields[2], a.registry())
		}
	}
	return nil
}

// planMigration places every site that is not on a managed track. Sites
// that run the shared release's bytes share it. Without one, the most
// sites running one executable share it; a tie is for --pin to settle.
func (a *App) planMigration(m *migration, o MigrateOpts) error {
	var adopt []*migrant
	pinned := func(g *migrant) bool { return o.Target == "separate" || slices.Contains(o.Pin, g.site.ID) }
	for _, g := range m.sites {
		switch {
		case g.managed != "" && slices.Contains(o.Pin, g.site.ID) && o.Target == "":
			return fmt.Errorf("--pin %s: it is on a managed track already; use site pin or site share", g.site.ID)
		case g.managed != "":
		case pinned(g):
			g.plan = "pin"
		default:
			adopt = append(adopt, g)
		}
	}
	if m.shared == "" && len(adopt) > 0 {
		count := map[string]int{}
		for _, g := range adopt {
			count[g.digest]++
		}
		digests := make([]string, 0, len(count))
		for digest := range count {
			digests = append(digests, digest)
		}
		sort.Slice(digests, func(i, j int) bool { return count[digests[i]] > count[digests[j]] })
		if len(digests) > 1 && count[digests[0]] == count[digests[1]] {
			return fmt.Errorf("no executable runs more sites than the others (%s); name the sites to give their own track with --pin", runners(adopt))
		}
		m.shared = digests[0]
		var refused error
		for _, g := range adopt {
			if g.digest == m.shared {
				source, err := a.adoptableExecutable(g.launch)
				if source != "" {
					m.source = source
					break
				}
				refused = err
			}
		}
		if m.source == "" {
			return fmt.Errorf("the shared sites' executable (%s) cannot be adopted: %w", m.shared[:8], refused)
		}
	}
	var sharedModules []string
	found := false
	for _, g := range m.sites {
		if g.digest == m.shared {
			sharedModules, found = g.modules, true
		}
	}
	if !found && m.shared != "" && a.ListModules != nil {
		var err error
		if sharedModules, err = a.ListModules(a.binary()); err != nil {
			return err
		}
	}
	for _, g := range adopt {
		if g.digest == m.shared {
			g.plan = "share"
		} else {
			g.plan = "pin"
		}
	}
	var errs []error
	for _, g := range m.sites {
		archive, mixed, err := a.launchDropIns(g.site)
		if err != nil {
			return err
		}
		g.legacy = archive
		switch g.plan {
		case "share":
			// The unit's own ExecStart, bin/<Name>, must apply once
			// these drop-ins go.
			for _, name := range mixed {
				errs = append(errs, fmt.Errorf("%s: %s sets ExecStart along with other settings; move ExecStart into a drop-in of its own", g.site.ID, name))
			}
			// A pin that stopped halfway left a policy: it stays
			// required unless the operator names what the site requires.
			if names, ok := o.Required[g.site.ID]; ok {
				g.required = normalModules(names)
			} else {
				g.required = normalModules(g.leftover)
			}
			t := releaseTrack{required: g.required}
			if err := a.verifyRequired(t, a.procExecutable(g.pid)); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", g.site.ID, err))
			}
		case "pin":
			// Without a shared release to compare with, a site requires
			// what it has beyond what every site has.
			base := sharedModules
			if m.shared == "" {
				base = commonModules(m.sites)
			}
			if names, ok := o.Required[g.site.ID]; ok {
				g.required = normalModules(names)
			} else {
				for _, name := range g.modules {
					if !slices.Contains(base, name) {
						g.required = append(g.required, name)
					}
				}
				g.required = unionModules(g.required, g.leftover)
			}
			if _, err := a.adoptableExecutable(g.launch); err != nil {
				errs = append(errs, fmt.Errorf("cannot adopt %s: %w", g.site.ID, err))
			}
			t := a.siteTrack(g.site)
			t.required = g.required
			if err := a.verifyRequired(t, a.procExecutable(g.pid)); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", g.site.ID, err))
			}
		}
	}
	// The executable that becomes the shared release must carry what the
	// shared policy records already (a site out of the registry keeps its
	// entry) and what the sharing sites will require.
	if m.source != "" {
		entries, err := a.readSharedPolicy()
		if err != nil {
			return err
		}
		lists := mapValues(entries)
		for _, g := range m.sites {
			if g.plan == "share" {
				lists = append(lists, g.required)
			}
		}
		if err := a.verifyRequired(releaseTrack{required: unionModules(lists...)}, m.source); err != nil {
			errs = append(errs, fmt.Errorf("the shared release %s would lack what the shared policy records: %w", m.shared[:8], err))
		}
	}
	// Every sharing site starts the shared release at its next start: the
	// file it will be must be one they can start (an installed release
	// with these bytes, or the source linked in as one).
	if m.shared != "" {
		// A release link stays as it is; an adopted executable becomes an
		// installed release with its bytes, or is linked in as one.
		next := a.binary()
		if m.source != "" {
			next = m.source
			if installed, err := a.findRelease(m.shared); err != nil {
				return err
			} else if installed != "" {
				next = a.sharedTrack().binary(installed, a.Name)
			}
		}
		if err := a.checkReleaseFile(next); err != nil {
			errs = append(errs, fmt.Errorf("the shared release: %w", err))
		}
	}
	return errors.Join(errs...)
}

// commonModules returns the modules every site's executable has.
func commonModules(sites []*migrant) []string {
	if len(sites) == 0 {
		return nil
	}
	common := slices.Clone(sites[0].modules)
	for _, g := range sites[1:] {
		common = slices.DeleteFunc(common, func(name string) bool { return !slices.Contains(g.modules, name) })
	}
	return common
}

func runners(sites []*migrant) string {
	var parts []string
	for _, g := range sites {
		parts = append(parts, g.site.ID+" runs "+g.digest[:8])
	}
	return strings.Join(parts, ", ")
}

// adoptableExecutable returns the file path resolves to when it may seed a
// managed release: root's own, in the application's deploy tree.
func (a *App) adoptableExecutable(path string) (string, error) {
	source, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(a.Root)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(source, root+string(os.PathSeparator)) || filepath.Base(source) != a.Name {
		return "", fmt.Errorf("cannot adopt executable outside the application deploy tree: %s", source)
	}
	if err := checkRootFile(source); err != nil {
		return "", fmt.Errorf("cannot adopt executable with unsafe ownership or mode: %w", err)
	}
	// Refused, not changed: the adopted release is the same file.
	if err := a.checkReleaseFile(source); err != nil {
		return "", fmt.Errorf("cannot adopt: %w", err)
	}
	return source, nil
}

// launchDropIns returns the site's drop-ins, beside this tool's, that set
// ExecStart: those that set nothing else, which Migrate archives, and those
// that set more.
func (a *App) launchDropIns(site Site) (archive, mixed []string, err error) {
	dir := filepath.Join(a.SystemdDir, a.unit(site.ID)+".service.d")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasSuffix(name, ".conf") || strings.HasPrefix(name, "zzzzzzzzzz-managed-") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, nil, err
		}
		launch, other := false, false
		section := ""
		for line := range strings.SplitSeq(string(data), "\n") {
			line = strings.TrimSpace(line)
			switch {
			case line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";"):
			case strings.HasPrefix(line, "["):
				section = line
				other = other || section != "[Service]"
			default:
				key, _, _ := strings.Cut(line, "=")
				if section == "[Service]" && strings.TrimSpace(key) == "ExecStart" {
					launch = true
				} else {
					other = true
				}
			}
		}
		switch {
		case launch && other:
			mixed = append(mixed, name)
		case launch:
			archive = append(archive, filepath.Join(dir, name))
		}
	}
	return archive, mixed, nil
}

// adoptShared makes the shared sites' running executable the shared
// release, so bin/<Name> starts what they run. A plain bin/<Name> stays in
// preMigrationDir: it is no release, and no rollback goes back to it.
func (a *App) adoptShared(m *migration) error {
	if m.plain {
		if err := a.keepPlainBinary(); err != nil {
			return err
		}
	}
	release, err := a.sharedReleaseOf(m.shared, m.source)
	if err != nil {
		return err
	}
	// No managed release came before it: no older link names one.
	if err := a.recordPrevious(a.sharedTrack(), a.Current()); err != nil {
		return err
	}
	if err := a.switchTo(release); err != nil {
		return err
	}
	a.logf("%s is now release %s, what the shared sites run", a.binary(), release)
	return nil
}

// sharedReleaseOf returns the shared release holding an executable with
// this digest, linking source in as a new one when there is none.
func (a *App) sharedReleaseOf(digest, source string) (string, error) {
	release, err := a.findRelease(digest)
	if err != nil {
		return "", err
	}
	if release != "" {
		// A release found by its bytes becomes the shared file without a
		// deploy's checks: it must be one the sites can start.
		return release, a.checkReleaseFile(a.sharedTrack().binary(release, a.Name))
	}
	if source == "" {
		return "", fmt.Errorf("no shared release holds %s", digest[:8])
	}
	release = a.releaseID(digest)
	binary := a.sharedTrack().binary(release, a.Name)
	if err := a.makeReleaseDir(filepath.Dir(binary)); err != nil {
		return "", err
	}
	if err := linkOnce(source, binary); err != nil {
		return "", err
	}
	return release, syncDir(a.releasesDir())
}

// keepPlainBinary links the plain bin/<Name> into preMigrationDir.
func (a *App) keepPlainBinary() error {
	keep := filepath.Join(a.preMigrationDir(), "bin", a.Name)
	if err := os.MkdirAll(filepath.Dir(keep), 0o700); err != nil {
		return err
	}
	if err := os.Chmod(a.preMigrationDir(), 0o700); err != nil {
		return err
	}
	return linkOnce(a.binary(), keep)
}

// findRelease returns the shared release holding an executable with
// this digest, if any.
func (a *App) findRelease(digest string) (string, error) {
	releases, err := listReleases(a.releasesDir())
	if err != nil {
		return "", err
	}
	for _, release := range releases {
		sum, err := fileSHA256(a.sharedTrack().binary(release, a.Name))
		if err == nil && sum == digest {
			return release, nil
		}
	}
	return "", nil
}

// linkOnce hard-links src as dst; a dst that exists must hold the same bytes.
func linkOnce(src, dst string) error {
	err := os.Link(src, dst)
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	want, err := fileSHA256(src)
	if err != nil {
		return err
	}
	have, err := fileSHA256(dst)
	if err != nil {
		return err
	}
	if have != want {
		return fmt.Errorf("%s exists and differs from %s", dst, src)
	}
	return nil
}

// archiveLaunch moves the site's launch drop-ins, and extra, into
// preMigrationDir, then checks that systemd now launches the site's managed
// executable and that it has not restarted. On a mismatch it puts them
// back.
func (a *App) archiveLaunch(ctx context.Context, g *migrant, extra []string) error {
	files := append(slices.Clone(g.legacy), extra...)
	if len(files) == 0 {
		return nil
	}
	dest := filepath.Join(a.preMigrationDir(), "systemd", a.unit(g.site.ID)+".service.d")
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(a.preMigrationDir(), 0o700); err != nil {
		return err
	}
	var moved [][]byte
	restore := func() error {
		var errs []error
		for i, data := range moved {
			errs = append(errs, writeFileAtomic(files[i], data, 0o644))
		}
		return errors.Join(append(errs, a.systemctl(ctx, "daemon-reload"))...)
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			return errors.Join(err, restore())
		}
		kept := filepath.Join(dest, filepath.Base(path))
		if old, err := os.ReadFile(kept); err == nil && !bytes.Equal(old, data) {
			return errors.Join(fmt.Errorf("%s exists and differs from %s", kept, path), restore())
		}
		if err := writeFileAtomic(kept, data, 0o600); err != nil {
			return errors.Join(err, restore())
		}
		if err := os.Remove(path); err != nil {
			return errors.Join(err, restore())
		}
		moved = append(moved, data)
	}
	if err := a.systemctl(ctx, "daemon-reload"); err != nil {
		return errors.Join(err, restore())
	}
	want := a.binary()
	if g.plan == "pin" || g.managed == "own" {
		want = a.siteTrack(g.site).link
	}
	err := a.confirmLaunch(ctx, g, want)
	if err != nil {
		return errors.Join(fmt.Errorf("%s: %w; its drop-ins are back", g.site.ID, err), restore())
	}
	if len(g.legacy) > 0 {
		a.logf("%s: kept %d launch drop-ins in %s", g.site.ID, len(g.legacy), dest)
	}
	return nil
}

// confirmLaunch checks that systemd launches want for the site, that the
// site did not restart, and, for a site Migrate adopts, that want holds the
// bytes it runs.
func (a *App) confirmLaunch(ctx context.Context, g *migrant, want string) error {
	launch, err := a.execStart(ctx, g.site)
	if err != nil {
		return err
	}
	pid, err := a.mainPID(ctx, g.site)
	if err != nil {
		return err
	}
	if launch != want || pid != g.pid {
		return fmt.Errorf("systemd launches %s at PID %d, not %s at PID %d", launch, pid, want, g.pid)
	}
	if g.managed != "" {
		return nil
	}
	sum, err := fileSHA256(want)
	if err != nil {
		return err
	}
	if sum != g.digest {
		return fmt.Errorf("%s is not the executable it runs", want)
	}
	return nil
}

// ShareSite puts a site on the shared release. It must run that release's
// bytes already, so its next start runs what runs now.
func (a *App) ShareSite(ctx context.Context, site Site) error {
	return a.WithDeployLock(func() error {
		// What systemd launches next is what it has loaded.
		if err := a.systemctl(ctx, "daemon-reload"); err != nil {
			return err
		}
		return a.shareSite(ctx, site)
	})
}

// shareSite is ShareSite inside the deployment lock. The site's module
// policy moves to the shared one before systemd follows bin/<Name>.
func (a *App) shareSite(ctx context.Context, site Site) error {
	info, err := os.Lstat(a.binary())
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return errors.Join(err, fmt.Errorf("%s is no release link; run %s migrate", a.binary(), filepath.Base(a.ctl())))
	}
	g, err := a.surveySite(ctx, site)
	if err != nil {
		return err
	}
	if err := a.checkEnvMove(ctx, site); err != nil {
		return err
	}
	own, unfinished := g.managed == "own", g.restart
	var required []string
	if own || unfinished {
		policy, err := a.track(site)
		if err != nil {
			return err
		}
		required = policy.required
	}
	if g.managed == "shared" {
		if unfinished {
			// A share or pin stopped with its policy left behind: the
			// site follows bin/<Name>, so the shared policy covers it.
			if err := a.addSharedRequirement(site.ID, required); err != nil {
				return err
			}
			if err := os.Remove(a.siteTrack(site).policy()); err != nil {
				return err
			}
		}
		a.logf("%s is on the shared release already", site.ID)
		return a.moveSiteLog(ctx, site)
	}
	shared, err := fileSHA256(a.binary())
	if err != nil {
		return err
	}
	if err := a.checkReleaseFile(a.binary()); err != nil {
		return err
	}
	if g.digest != shared {
		return fmt.Errorf("%s runs %s and the shared release is %s: deploy that release to %s first", site.ID, g.digest[:8], shared[:8], site.ID)
	}
	// A deploy of those bytes that failed its readiness check left them
	// running: the site joins once it is ready.
	if err := a.checkSiteReady(ctx, site); err != nil {
		return err
	}
	archive, mixed, err := a.launchDropIns(site)
	if err != nil {
		return err
	}
	if len(mixed) > 0 {
		return fmt.Errorf("%s: %s set ExecStart along with other settings; move ExecStart into a drop-in of its own", site.ID, strings.Join(mixed, ", "))
	}
	before, err := a.sharedRequirement(site.ID)
	if err != nil {
		return err
	}
	if err := a.addSharedRequirement(site.ID, required); err != nil {
		return err
	}
	g.legacy, g.managed, g.plan = archive, "", "share"
	var extra []string
	if own {
		extra = []string{filepath.Join(a.SystemdDir, a.unit(site.ID)+".service.d", managedReleaseDropIn)}
	}
	if err := a.archiveLaunch(ctx, g, extra); err != nil {
		return errors.Join(err, a.setSharedRequirement(site.ID, before))
	}
	// Its own track's releases stay, for a later site pin.
	if own || unfinished {
		if err := os.Remove(a.siteTrack(site).policy()); err != nil {
			return err
		}
	}
	if own {
		if err := os.Remove(filepath.Join(a.preMigrationDir(), "systemd", a.unit(site.ID)+".service.d", managedReleaseDropIn)); err != nil {
			return err
		}
	}
	a.logf("%s is on the shared release", site.ID)
	return a.moveSiteLog(ctx, site)
}

// addSharedRequirement adds what a site requires to the shared policy once
// the shared release is known to carry it, with what the other sites there
// require.
func (a *App) addSharedRequirement(id string, required []string) error {
	return a.addSharedRequirementOn(id, required, a.binary())
}

// addSharedRequirementOn is addSharedRequirement for the shared release
// binary is, or is about to become.
func (a *App) addSharedRequirementOn(id string, required []string, binary string) error {
	if len(required) == 0 {
		return nil
	}
	current, err := a.sharedRequirement(id)
	if err != nil {
		return err
	}
	t, err := a.loadedSharedTrack()
	if err != nil {
		return err
	}
	t.required = unionModules(t.required, required)
	if err := a.verifyRequired(t, binary); err != nil {
		return fmt.Errorf("%s: the shared release lacks what it requires: %w", id, err)
	}
	return a.setSharedRequirement(id, unionModules(current, required))
}

// legacyScriptMark is in each script Migrate retired.
func (a *App) legacyScriptMark() string {
	return "Retired by " + filepath.Base(a.ctl()) + " migrate"
}

// activeLegacyScripts returns the scripts of the previous implementation
// still in place.
func (a *App) activeLegacyScripts() []string {
	var active []string
	for _, name := range a.LegacyScripts {
		path := filepath.Join(a.Root, name)
		data, err := os.ReadFile(path)
		if err == nil && !bytes.Contains(data, []byte(a.legacyScriptMark())) {
			active = append(active, path)
		}
	}
	return active
}

// retireLegacyCron comments out root's crontab lines that run the previous
// implementation's scripts, and replaces each script with one that runs no
// job and fails: a panel that writes the crontab back cannot run a second
// backup. The originals stay in preMigrationDir.
func (a *App) retireLegacyCron(ctx context.Context) error {
	if len(a.LegacyScripts) == 0 {
		return nil
	}
	if err := os.MkdirAll(a.preMigrationDir(), 0o700); err != nil {
		return err
	}
	if err := os.Chmod(a.preMigrationDir(), 0o700); err != nil {
		return err
	}
	var out, stderr bytes.Buffer
	err := a.Exec(ctx, Cmd{Name: "crontab", Args: []string{"-u", "root", "-l"}, Stdout: &out, Stderr: &stderr})
	switch {
	case err != nil && strings.Contains(stderr.String(), "no crontab"):
	case err != nil:
		return fmt.Errorf("crontab -u root -l: %w: %s", err, strings.TrimSpace(stderr.String()))
	default:
		lines := strings.Split(out.String(), "\n")
		retired := 0
		for i, line := range lines {
			text := strings.TrimSpace(line)
			if text == "" || strings.HasPrefix(text, "#") {
				continue
			}
			for _, name := range a.LegacyScripts {
				if strings.Contains(text, filepath.Join(a.Root, name)) {
					lines[i] = "# " + a.legacyScriptMark() + ": " + line
					retired++
					break
				}
			}
		}
		if retired > 0 {
			if err := createFile(filepath.Join(a.preMigrationDir(), "crontab.root"), out.Bytes(), 0o600); err != nil {
				return err
			}
			c := Cmd{Name: "crontab", Args: []string{"-u", "root", "-"}, Stdin: strings.NewReader(strings.Join(lines, "\n")), Stdout: a.Stdout, Stderr: a.Stderr}
			if err := a.Exec(ctx, c); err != nil {
				return fmt.Errorf("%s: %w", c, err)
			}
			a.logf("Commented out %d lines of root's crontab", retired)
		}
	}
	for _, path := range a.activeLegacyScripts() {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		keep := filepath.Join(a.preMigrationDir(), "scripts", filepath.Base(path))
		if err := os.MkdirAll(filepath.Dir(keep), 0o700); err != nil {
			return err
		}
		if old, err := os.ReadFile(keep); err == nil && !bytes.Equal(old, data) {
			return fmt.Errorf("%s exists and differs from %s", keep, path)
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := writeFileAtomic(keep, data, 0o600); err != nil {
			return err
		}
		// It fails, saying where the job went: a crontab line a panel
		// writes back, or a run by hand, must not pass for a backup or a
		// check. Quoted here-document: the shell expands nothing in it.
		stub := fmt.Sprintf("#!/bin/sh\n# %[1]s.\ncat >&2 <<'RETIRED'\n%[2]s: %[1]s.\n%[3]s backup and check run from %[4]s.\nThe original is %[5]s.\nRETIRED\nexit 1\n",
			a.legacyScriptMark(), path, a.ctl(), a.CronFile, keep)
		if err := writeFileAtomic(path, []byte(stub), 0o755); err != nil {
			return err
		}
		a.logf("Retired %s", path)
	}
	return nil
}

// printMigration prints what Migrate does; warn adds the custom modules no
// policy will require, when no layout follows to print them.
func (a *App) printMigration(m *migration, plan, warn bool) {
	if plan {
		a.logf("Migration plan (nothing changes until you run it without --plan):")
	}
	var unprotected []string
	for _, g := range m.sites {
		if g.plan != "" {
			unprotected = a.appendUnprotected(unprotected, g.site.ID, g.modules, g.required)
		}
	}
	for _, g := range m.sites {
		what := ""
		switch {
		case g.managed == "shared" && g.restart:
			what = "on the shared release already; finishes a share that stopped halfway"
		case g.managed == "shared":
			what = "on the shared release already"
		case g.managed == "own":
			what = "on its own track already"
		case g.plan == "share" && g.restart:
			what = "joins the shared release; an earlier pin stopped halfway"
		case g.plan == "share":
			what = "joins the shared release"
		default:
			what = fmt.Sprintf("gets its own track, requiring modules %v", g.required)
		}
		if len(g.legacy) > 0 {
			what += fmt.Sprintf("; %d launch drop-ins go to %s", len(g.legacy), a.preMigrationDir())
		}
		a.logf("  %-20s runs %s: %s", g.site.ID, g.digest[:8], what)
	}
	switch {
	case m.source != "" && m.plain:
		a.logf("  %s, a plain file, goes to %s; it becomes the shared release, %s", a.binary(), a.preMigrationDir(), m.shared[:8])
	case m.source != "":
		a.logf("  %s becomes the shared release, %s", a.binary(), m.shared[:8])
	case m.plain:
		a.logf("  %s, a plain file no site launches then, goes to %s", a.binary(), a.preMigrationDir())
	}
	for _, path := range m.scripts {
		a.logf("  %s: retired from root's crontab and replaced by a script that says where its jobs run now and exits 1", path)
	}
	if warn {
		a.logUnprotected(unprotected)
	}
	a.logf("  Every unit's output goes to %s/<site>/, and the application reads its .env itself, from its next start; %s and %s take over cron.", a.LogDir, a.CronFile, a.LogrotateFile)
	a.logf("  No site restarts: each one's next start runs what it runs now.")
}
