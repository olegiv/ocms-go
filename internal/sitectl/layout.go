// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A layout says which sites run the shared file bin/<Name>; every other site
// has its own track. Layout moves a migrated server to a chosen layout:
// "separate" gives every site its own track, "shared" puts every site on the
// shared file except those named with Pin. A site leaves the shared file
// without a restart. A site joins it without one when it runs the shared
// release's bytes; otherwise it restarts onto them first, and so do the
// sites on the shared file when a new release becomes the shared file.
// Restarts happen only with Restart, after a database snapshot and behind
// the health gate.

// LayoutOpts selects the layout and how to reach it.
type LayoutOpts struct {
	Target     string              // "separate" or "shared"
	Pin        []string            // with "shared": sites that keep or get their own track
	SharedFrom string              // site whose running executable becomes the shared release
	Required   map[string][]string // a site's required modules instead of the recorded ones
	Restart    bool                // allow the restarts the layout needs
	Plan       bool                // print the plan and change nothing
}

// layoutSite is one site as Layout sees it.
type layoutSite struct {
	site     Site
	managed  string   // "shared" or "own"
	digest   string   // SHA-256 of what it runs
	required []string // what it requires: its own policy, or the shared policy's entry
	modules  []string // the custom modules it runs
	file     string   // the file its launch resolves to now
	// unfinished: a share or pin stopped with the site on the shared file
	// and its own policy left behind; Layout finishes the share first.
	unfinished bool
	// unready: it would end on the shared file running its release's
	// bytes, without a restart, but fails its readiness check (an earlier
	// restart onto them failed it). It restarts, as a repair.
	unready bool
}

// layoutPlan is what Layout does, in order.
type layoutPlan struct {
	sites    []*layoutSite
	leave    []*layoutSite       // shared -> own track, no restart
	join     []*layoutSite       // own track -> shared file
	stay     []*layoutSite       // remain where they are
	target   []*layoutSite       // every site on the shared file afterwards
	required map[string][]string // final requirement of every site on the shared file
	orphans  map[string][]string // entries of sites the registry no longer lists: they stay
	source   string              // file that becomes the shared release; "" keeps the current one
	digest   string              // the shared release's digest afterwards
	sharedBy string              // the site whose executable it is, for messages
	restart  []*layoutSite       // sites on the shared file restarted onto the new release
	restarts []string            // every site that restarts
}

// Layout moves the server to the layout o names.
func (a *App) Layout(ctx context.Context, o LayoutOpts) error {
	if o.Plan {
		sites, err := a.surveyLayout(ctx)
		if err != nil {
			return err
		}
		current, err := a.currentShared()
		if err != nil {
			return err
		}
		p, err := a.planLayout(sites, o, current)
		if err != nil {
			return err
		}
		a.markUnready(ctx, p)
		a.printLayout(p, o, true)
		return a.checkLayoutUnits(ctx, p)
	}
	return a.WithDeployLock(func() error {
		if err := a.systemctl(ctx, "daemon-reload"); err != nil {
			return err
		}
		return a.layout(ctx, o)
	})
}

// layout is Layout inside the deployment lock.
func (a *App) layout(ctx context.Context, o LayoutOpts) error {
	sites, err := a.surveyLayout(ctx)
	if err != nil {
		return err
	}
	current, err := a.currentShared()
	if err != nil {
		return err
	}
	p, err := a.planLayout(sites, o, current)
	if err != nil {
		return err
	}
	a.markUnready(ctx, p)
	a.printLayout(p, o, false)
	if len(p.restarts) > 0 && !o.Restart {
		return fmt.Errorf("this layout restarts %s; run it again with --restart", strings.Join(p.restarts, ", "))
	}
	if err := a.checkLayoutUnits(ctx, p); err != nil {
		return err
	}
	return a.applyLayout(ctx, p)
}

// checkLayoutUnits holds every site of a layout, before anything changes,
// to what its apply needs. A site it restarts meets a deploy's rule: systemd
// opens a unit's output, and an environment file, as root at its start, so
// the output goes to the root-owned log directory and there is no
// environment file. A site the apply gives the managed drop-in (leaving,
// joining, or finishing a share), which hands its .env to the application,
// moves only if that changes nothing. Every other site already passes the
// deploy checks the apply ends with on every site.
func (a *App) checkLayoutUnits(ctx context.Context, p *layoutPlan) error {
	converted := map[string]bool{}
	for _, s := range slices.Concat(p.leave, p.join) {
		converted[s.site.ID] = true
	}
	var errs []error
	for _, s := range p.sites {
		switch {
		case slices.Contains(p.restarts, s.site.ID):
			errs = append(errs, a.checkSiteLog(ctx, s.site))
		case converted[s.site.ID] || s.unfinished:
			errs = append(errs, a.checkEnvMove(ctx, s.site))
		default:
			// What the apply's last step checks for every site.
			errs = append(errs, a.CheckReleaseTargets(ctx, []Site{s.site}, ""))
		}
	}
	return errors.Join(errs...)
}

// markUnready holds the sites a layout leaves on the shared file without a
// restart to what a restart would check: their readiness check. A site an
// earlier run restarted onto the shared release, and that failed the
// check, runs its bytes already, so no restart would check it again: it
// restarts now, as a repair, with consent like any restart. The plan
// names it, so a layout cannot report success for a site that is not
// ready, and one such site does not keep the others from being repaired.
func (a *App) markUnready(ctx context.Context, p *layoutPlan) {
	for _, s := range p.target {
		if slices.Contains(p.restarts, s.site.ID) || a.Probe(ctx, s.site, a.ReadyPath) == nil {
			continue
		}
		s.unready = true
		p.restarts = append(p.restarts, s.site.ID)
		if s.managed == "shared" {
			p.restart = append(p.restart, s)
		}
	}
}

// checkSiteReady requires a site to answer its readiness check before it
// goes onto, or stays on, the shared file.
func (a *App) checkSiteReady(ctx context.Context, site Site) error {
	if err := a.Probe(ctx, site, a.ReadyPath); err != nil {
		return fmt.Errorf("%s does not answer %s (%v): it goes onto the shared file once it is ready; see %s logs %s",
			site.ID, a.ReadyPath, err, filepath.Base(a.ctl()), site.ID)
	}
	return nil
}

// surveyLayout reads every site of a migrated server.
func (a *App) surveyLayout(ctx context.Context) ([]*layoutSite, error) {
	registered, err := a.Sites()
	if err != nil {
		return nil, err
	}
	shared, err := a.readSharedPolicy()
	if err != nil {
		return nil, err
	}
	var sites []*layoutSite
	var errs []error
	for _, site := range registered {
		g, err := a.surveySite(ctx, site)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		switch {
		case g.restart && g.managed != "shared":
			errs = append(errs, fmt.Errorf("%s: an earlier pin stopped halfway; run %s migrate to finish it", site.ID, filepath.Base(a.ctl())))
			continue
		case g.managed == "":
			errs = append(errs, fmt.Errorf("%s has no managed launch; run %s migrate first", site.ID, filepath.Base(a.ctl())))
			continue
		}
		s := &layoutSite{site: site, managed: g.managed, digest: g.digest, modules: g.modules, unfinished: g.restart}
		if g.managed == "own" || g.restart {
			track, err := a.track(site)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			s.required = track.required
		}
		if g.managed == "shared" {
			s.required = unionModules(s.required, shared[site.ID])
		}
		if s.file, err = filepath.EvalSymlinks(g.launch); err != nil {
			errs = append(errs, err)
			continue
		}
		sites = append(sites, s)
	}
	return sites, errors.Join(errs...)
}

// sharedRelease is the shared release a layout starts from: its digest and
// file, or none.
type sharedRelease struct{ digest, file string }

// currentShared returns the release bin/<Name> links to, if any.
func (a *App) currentShared() (sharedRelease, error) {
	info, err := os.Lstat(a.binary())
	if errors.Is(err, os.ErrNotExist) || err == nil && info.Mode()&os.ModeSymlink == 0 {
		return sharedRelease{}, nil
	}
	if err != nil {
		return sharedRelease{}, err
	}
	file, err := filepath.EvalSymlinks(a.binary())
	if err != nil {
		return sharedRelease{}, err
	}
	digest, err := fileSHA256(file)
	return sharedRelease{digest: digest, file: file}, err
}

// planLayout decides what moves where; it changes nothing.
func (a *App) planLayout(sites []*layoutSite, o LayoutOpts, current sharedRelease) (*layoutPlan, error) {
	known := func(id string) *layoutSite {
		for _, s := range sites {
			if s.site.ID == id {
				return s
			}
		}
		return nil
	}
	switch o.Target {
	case "separate":
		if len(o.Pin) > 0 || o.SharedFrom != "" {
			return nil, errors.New("layout separate takes no --pin and no --shared-from: every site gets its own track")
		}
	case "shared":
	default:
		return nil, fmt.Errorf("unknown layout %q: want separate or shared", o.Target)
	}
	for _, id := range o.Pin {
		if known(id) == nil {
			return nil, fmt.Errorf("--pin %s: no such site", id)
		}
	}
	if o.SharedFrom != "" && known(o.SharedFrom) == nil {
		return nil, fmt.Errorf("--shared-from %s: no such site", o.SharedFrom)
	}
	own := func(s *layoutSite) bool { return o.Target == "separate" || slices.Contains(o.Pin, s.site.ID) }
	for id, names := range o.Required {
		s := known(id)
		if s == nil {
			return nil, fmt.Errorf("--require-module %s: no such site", id)
		}
		if err := validateModuleNames(names); err != nil {
			return nil, err
		}
		if s.managed == "own" && !slices.Equal(normalModules(names), s.required) {
			return nil, fmt.Errorf("--require-module %s: it has its own track requiring %v; change that with %s site pin %s --require-module NAME", id, s.required, filepath.Base(a.ctl()), id)
		}
	}
	requirement := func(s *layoutSite) []string {
		if names, ok := o.Required[s.site.ID]; ok {
			return normalModules(names)
		}
		return s.required
	}

	p := &layoutPlan{sites: sites, required: map[string][]string{}, orphans: map[string][]string{}}
	// A site taken out of the registry keeps its entry, and starts the
	// shared file again once it is back.
	entries, err := a.readSharedPolicy()
	if err != nil {
		return nil, err
	}
	for id, names := range entries {
		if known(id) == nil {
			p.orphans[id] = names
		}
	}
	for _, s := range sites {
		switch {
		case own(s) && s.managed == "shared":
			s.required = requirement(s)
			p.leave = append(p.leave, s)
		case own(s):
			p.stay = append(p.stay, s)
		default:
			p.target = append(p.target, s)
			if s.managed == "own" {
				p.join = append(p.join, s)
			} else {
				p.stay = append(p.stay, s)
			}
			p.required[s.site.ID] = requirement(s)
		}
	}
	// A leaving site keeps running what it runs, adopted from bin/<Name>:
	// that must be the shared release's bytes.
	var errs []error
	for _, s := range p.leave {
		if s.digest != current.digest {
			errs = append(errs, fmt.Errorf("%s runs %s, not the shared release: restart it before it leaves the shared file", s.site.ID, s.digest[:8]))
		} else if err := a.verifyRequired(releaseTrack{required: s.required}, current.file); err != nil {
			errs = append(errs, fmt.Errorf("%s: the release it keeps lacks what it would require: %w", s.site.ID, err))
		} else if _, err := a.adoptableExecutable(current.file); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.site.ID, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if len(p.target) == 0 {
		return p, nil
	}

	file := ""
	switch {
	case o.SharedFrom != "":
		from := known(o.SharedFrom)
		sum, err := fileSHA256(from.file)
		if err != nil {
			return nil, err
		}
		if sum != from.digest {
			return nil, fmt.Errorf("--shared-from %s: it does not run what it launches (%s, runs %s); restart it first", from.site.ID, sum[:8], from.digest[:8])
		}
		file, p.digest, p.sharedBy = from.file, from.digest, from.site.ID
	case current.digest != "":
		file, p.digest = current.file, current.digest
	default:
		return nil, errors.New("there is no shared release yet: name the site whose executable becomes it with --shared-from")
	}
	if p.digest != current.digest {
		p.source = file
		// A failed switch leaves the new release current and the old
		// policy recorded: the release must carry it, so a site on the
		// shared file may require more now, not less.
		for _, s := range p.stay {
			names, ok := o.Required[s.site.ID]
			if !ok {
				continue
			}
			kept := normalModules(names)
			if dropped := slices.DeleteFunc(slices.Clone(s.required), func(name string) bool { return slices.Contains(kept, name) }); len(dropped) > 0 {
				errs = append(errs, fmt.Errorf("--require-module %s drops %v while %s becomes another release: drop modules in a layout that keeps the shared release", s.site.ID, dropped, a.binary()))
			}
		}
		if err := errors.Join(errs...); err != nil {
			return nil, err
		}
	}
	check := releaseTrack{required: p.sharedRequired()}
	if err := a.verifyRequired(check, file); err != nil {
		return nil, fmt.Errorf("the shared release would lack what its sites require: %w", err)
	}
	// The file the sites will start: an installed release with these
	// bytes when there is one, else the source linked in as one.
	// Equal bytes keep the shared file as it is; other bytes become an
	// installed release with them, or the source linked in as one.
	target := current.file
	if p.source != "" {
		target = file
		if installed, err := a.findRelease(p.digest); err != nil {
			return nil, err
		} else if installed != "" {
			target = a.sharedTrack().binary(installed, a.Name)
		}
	}
	if err := a.checkReleaseFile(target); err != nil {
		return nil, fmt.Errorf("the shared release: %w", err)
	}
	for _, s := range p.join {
		if _, mixed, err := a.launchDropIns(s.site); err != nil {
			errs = append(errs, err)
		} else if len(mixed) > 0 {
			errs = append(errs, fmt.Errorf("%s: %s set ExecStart along with other settings; move ExecStart into a drop-in of its own", s.site.ID, strings.Join(mixed, ", ")))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	// A site on the shared file that runs other bytes would start the
	// shared release unchecked at its next start: it restarts now.
	for _, s := range p.target {
		if s.digest != p.digest {
			if s.managed == "shared" {
				p.restart = append(p.restart, s)
			}
			p.restarts = append(p.restarts, s.site.ID)
		}
	}
	return p, nil
}

// applyLayout carries out a plan inside the deployment lock.
func (a *App) applyLayout(ctx context.Context, p *layoutPlan) error {
	for _, s := range p.sites {
		if s.unfinished {
			if err := a.shareSite(ctx, s.site); err != nil {
				return err
			}
		}
		// An entry of a site on its own track holds the shared file back
		// for nothing: a pin stopped before it cleared it.
		if s.managed == "own" {
			if err := a.setSharedRequirement(s.site.ID, nil); err != nil {
				return err
			}
		}
	}
	for _, s := range p.leave {
		if err := a.pinCarrying(ctx, s.site, s.required); err != nil {
			return err
		}
		if err := a.moveSiteLog(ctx, s.site); err != nil {
			return err
		}
	}
	// The switch checks the release against what the sites will require.
	// Their policy records it once the switch is done: until then, the
	// release they run and the one a failed switch prints to go back to
	// need carry only what they required before.
	if p.source != "" || len(p.restart) > 0 {
		if err := a.placeSharedRelease(ctx, p); err != nil {
			return err
		}
	}
	stays := map[string][]string{}
	for _, s := range p.stay {
		if names, ok := p.required[s.site.ID]; ok {
			stays[s.site.ID] = names
		}
	}
	if err := a.setSharedRequirements(stays); err != nil {
		return err
	}
	for _, s := range p.join {
		if s.digest != p.digest || s.unready {
			if err := a.restartOntoShared(ctx, s, p); err != nil {
				return err
			}
		}
		if err := a.shareSite(ctx, s.site); err != nil {
			return err
		}
	}
	var errs []error
	for _, s := range p.sites {
		errs = append(errs, a.CheckReleaseTargets(ctx, []Site{s.site}, ""))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	group, err := a.SharedGroup(ctx)
	if err != nil {
		return err
	}
	var ids []string
	for _, site := range group {
		ids = append(ids, site.ID)
	}
	switch {
	case len(ids) == 0:
		a.logf("Layout separate: every site has its own track.")
	default:
		a.logf("Layout shared: %s run %s, release %s.", strings.Join(ids, ", "), a.binary(), a.Current())
	}
	return nil
}

// placeSharedRelease makes the plan's executable the shared release. The
// sites on the shared file that run other bytes restart onto it; the rest
// already run it.
func (a *App) placeSharedRelease(ctx context.Context, p *layoutPlan) error {
	// Without a new source the shared release stays the one bin/<Name>
	// names, though an older release may hold the same bytes.
	release := a.Current()
	if p.source != "" {
		var err error
		if release, err = a.sharedReleaseOf(p.digest, p.source); err != nil {
			return err
		}
	}
	if len(p.restart) == 0 {
		// No restart checks this switch: it keeps its own history.
		if release != a.Current() {
			if err := a.recordPrevious(a.sharedTrack(), a.Current()); err != nil {
				return err
			}
		}
		if err := a.switchTo(release); err != nil {
			return err
		}
		a.logf("%s is now release %s, what %s runs", a.binary(), release, p.sharedBy)
		return nil
	}
	track, err := a.loadedSharedTrack()
	if err != nil {
		return err
	}
	track.required = p.sharedRequired()
	var sites []Site
	for _, s := range p.restart {
		sites = append(sites, s.site)
	}
	return a.activateTrack(ctx, track, release, sites)
}

// restartOntoShared restarts a site on its own track onto the shared
// release's bytes, so it can then join the shared file without a restart.
// A failed start is left as any failed deploy on its track: rollback goes
// back.
func (a *App) restartOntoShared(ctx context.Context, s *layoutSite, p *layoutPlan) error {
	source, err := filepath.EvalSymlinks(a.binary())
	if err != nil {
		return err
	}
	if sum, err := fileSHA256(source); err != nil || sum != p.digest {
		return errors.Join(err, fmt.Errorf("%s is not the planned release %s", a.binary(), p.digest[:8]))
	}
	track, err := a.track(s.site)
	if err != nil {
		return err
	}
	release := a.releaseID(p.digest)
	binary := track.binary(release, a.Name)
	if err := a.makeReleaseDir(filepath.Dir(binary)); err != nil {
		return err
	}
	if err := linkOnce(source, binary); err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(filepath.Dir(binary), "sha256"), []byte(p.digest+"\n"), 0o644); err != nil {
		return err
	}
	if err := errors.Join(syncDir(filepath.Dir(binary)), syncDir(track.dir)); err != nil {
		return err
	}
	return a.activateTrack(ctx, track, release, []Site{s.site})
}

func (a *App) printLayout(p *layoutPlan, o LayoutOpts, plan bool) {
	if plan {
		a.logf("Layout plan (nothing changes until you run it without --plan):")
	}
	restarting := func(s *layoutSite) bool { return slices.Contains(p.restarts, s.site.ID) }
	for _, s := range p.sites {
		var what string
		switch {
		case s.unready && slices.Contains(p.join, s):
			what = fmt.Sprintf("fails %s: restarts onto %s on its own track, then joins the shared file", a.ReadyPath, p.digest[:8])
		case s.unready:
			what = fmt.Sprintf("fails %s: restarts onto the shared release %s again", a.ReadyPath, p.digest[:8])
		case slices.Contains(p.leave, s):
			what = fmt.Sprintf("leaves the shared file for its own track, requiring modules %v", s.required)
		case slices.Contains(p.join, s) && restarting(s):
			what = fmt.Sprintf("restarts onto %s on its own track, then joins the shared file", p.digest[:8])
		case slices.Contains(p.join, s):
			what = "joins the shared file"
		case s.managed == "shared" && restarting(s):
			what = fmt.Sprintf("restarts onto the new shared release %s", p.digest[:8])
		case s.managed == "shared":
			what = "stays on the shared file"
		default:
			what = fmt.Sprintf("keeps its own track, requiring modules %v", s.required)
		}
		if names := p.required[s.site.ID]; len(names) > 0 && s.managed == "shared" {
			what += fmt.Sprintf(", requiring modules %v", names)
		}
		if s.unfinished {
			what += "; finishes a share that stopped halfway"
		}
		a.logf("  %-20s runs %s: %s", s.site.ID, s.digest[:8], what)
	}
	if p.source != "" {
		a.logf("  %s becomes %s, what %s runs", a.binary(), p.digest[:8], p.sharedBy)
	}
	var unprotected []string
	for _, s := range p.sites {
		required := s.required
		if names, ok := p.required[s.site.ID]; ok {
			required = names
		}
		unprotected = a.appendUnprotected(unprotected, s.site.ID, s.modules, required)
	}
	a.logUnprotected(unprotected)
	var other []string // sites that restart onto other bytes than they run
	for _, s := range p.sites {
		if slices.Contains(p.restarts, s.site.ID) && s.digest != p.digest {
			other = append(other, s.site.ID)
		}
	}
	if o.SharedFrom == "" && len(other) > 0 {
		verb := "restarts onto it from what it runs"
		if len(other) > 1 {
			verb = "restart onto it from what they run"
		}
		a.logf("  Without --shared-from the shared release stays %s: %s %s. If that is newer, it may have changed the database: to share it instead, name its site with --shared-from.",
			p.digest[:8], strings.Join(other, ", "), verb)
	}
	switch {
	case len(p.restarts) == 0:
		a.logf("  No site restarts.")
	case o.Restart:
		a.logf("  Restarts %s, each after a database snapshot and behind the health check.", strings.Join(p.restarts, ", "))
	default:
		a.logf("  Restarts %s, each after a database snapshot and behind the health check: needs --restart.", strings.Join(p.restarts, ", "))
	}
}

// appendUnprotected adds "<id> [modules]" for the custom modules a site
// runs that its requirement leaves out, the application's own aside.
func (a *App) appendUnprotected(list []string, id string, modules, required []string) []string {
	free := slices.DeleteFunc(slices.Clone(modules), func(name string) bool {
		return slices.Contains(required, name) || slices.Contains(a.BuiltinModules, name)
	})
	if len(free) == 0 {
		return list
	}
	return append(list, fmt.Sprintf("%s %v", id, free))
}

// logUnprotected names the custom modules no policy requires: nothing
// keeps a later deploy from dropping them. Only the operator knows which a
// site uses.
func (a *App) logUnprotected(list []string) {
	if len(list) > 0 {
		a.logf("  Custom modules no policy requires: %s. A later deploy may drop them: protect those a site uses with --require-module SITE:NAME.", strings.Join(list, ", "))
	}
}

// sharedRequired is what the shared release must carry after the layout:
// what its sites will require, and what the entries the registry no
// longer lists record.
func (p *layoutPlan) sharedRequired() []string {
	return unionModules(append(mapValues(p.required), mapValues(p.orphans)...)...)
}

func mapValues(m map[string][]string) [][]string {
	var values [][]string
	for _, key := range slices.Sorted(maps.Keys(m)) {
		values = append(values, m[key])
	}
	return values
}
