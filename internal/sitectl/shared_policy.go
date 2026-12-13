// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package sitectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
)

// The shared release carries a module policy too: <Root>/policy.json maps
// each site on the shared file to the custom modules it requires, and every
// release that becomes the shared file must carry their union. A site's
// requirement moves with it between its own track and the shared file, so
// a recorded module one site needs cannot drop out when the sites around it
// deploy. Only what is recorded counts: sites that share a build derive no
// requirement from it, and the plans name the modules no policy requires.

// readSharedPolicy returns the shared release's policy; none is empty.
func (a *App) readSharedPolicy() (map[string][]string, error) {
	data, err := os.ReadFile(a.sharedTrack().policy())
	if errors.Is(err, os.ErrNotExist) {
		return map[string][]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	var policy map[string][]string
	if err := json.Unmarshal(data, &policy); err != nil {
		return nil, fmt.Errorf("shared release policy: %w", err)
	}
	if policy == nil { // the file holds null
		policy = map[string][]string{}
	}
	for id, names := range policy {
		if err := validateModuleNames(names); err != nil {
			return nil, fmt.Errorf("shared release policy for %s: %w", id, err)
		}
	}
	return policy, nil
}

// writeSharedPolicy replaces the shared release's policy, without the sites
// that require nothing; with none left, the file goes.
func (a *App) writeSharedPolicy(policy map[string][]string) error {
	kept := map[string][]string{}
	for id, names := range policy {
		if names = normalModules(names); len(names) > 0 {
			kept[id] = names
		}
	}
	path := a.sharedTrack().policy()
	if len(kept) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, data, 0o600)
}

// setSharedRequirement records what one site on the shared file requires;
// nil removes the site from the policy.
func (a *App) setSharedRequirement(id string, names []string) error {
	return a.setSharedRequirements(map[string][]string{id: names})
}

// setSharedRequirements records what several sites require, in one write.
func (a *App) setSharedRequirements(changes map[string][]string) error {
	policy, err := a.readSharedPolicy()
	if err != nil {
		return err
	}
	changed := false
	for id, names := range changes {
		if !slices.Equal(normalModules(policy[id]), normalModules(names)) {
			policy[id], changed = names, true
		}
	}
	if !changed {
		return nil
	}
	return a.writeSharedPolicy(policy)
}

// sharedRequirement returns what the shared release's policy records for
// one site.
func (a *App) sharedRequirement(id string) ([]string, error) {
	policy, err := a.readSharedPolicy()
	if err != nil {
		return nil, err
	}
	return normalModules(policy[id]), nil
}

// loadedSharedTrack is the shared track with its policy: the union of what
// its sites require.
func (a *App) loadedSharedTrack() (releaseTrack, error) {
	t := a.sharedTrack()
	policy, err := a.readSharedPolicy()
	if err != nil {
		return t, err
	}
	t.required = unionModules(slices.Collect(maps.Values(policy))...)
	return t, nil
}

// SharedGroup returns the sites systemd launches through bin/<Name>: what
// the shared file changes for at once.
func (a *App) SharedGroup(ctx context.Context) ([]Site, error) {
	sites, err := a.Sites()
	if err != nil {
		return nil, err
	}
	var group []Site
	for _, site := range sites {
		launch, err := a.execStart(ctx, site)
		if err != nil {
			return nil, err
		}
		if launch == a.binary() {
			group = append(group, site)
		}
	}
	return group, nil
}

// checkSharedGroup refuses to switch the shared file for some of its sites:
// the others would start the new release at their next start, without a
// database snapshot or a health check.
func (a *App) checkSharedGroup(ctx context.Context, track releaseTrack, sites []Site) error {
	if track.site != nil {
		return nil
	}
	group, err := a.SharedGroup(ctx)
	if err != nil {
		return err
	}
	var missing []string
	for _, member := range group {
		if !slices.ContainsFunc(sites, func(s Site) bool { return s.ID == member.ID }) {
			missing = append(missing, member.ID)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s also runs %s: name every site on the shared file, or use --shared-sites", a.binary(), strings.Join(missing, ", "))
	}
	return nil
}

// CheckDeployTargets is the deploy preflight: the release checks, the
// shared group, and for a deploy with themes, one site, whose checkout's
// themes they are.
func (a *App) CheckDeployTargets(ctx context.Context, sites []Site, mode string) error {
	check := mode
	if mode == "binary-themes" {
		check = "shared"
	}
	track, err := a.releaseTargets(ctx, sites, check)
	if err != nil {
		return err
	}
	if mode == "binary-themes" && len(sites) > 1 {
		return themesForGroupError(len(sites))
	}
	return a.checkSharedGroup(ctx, track, sites)
}

func themesForGroupError(n int) error {
	return fmt.Errorf("one checkout's themes would replace those of all %d sites on the shared file: deploy the binary, then each site's themes with --themes-only", n)
}

// normalModules sorts names and drops repeats, so equal policies compare
// equal however they were written.
func normalModules(names []string) []string {
	names = slices.Clone(names)
	slices.Sort(names)
	return slices.Compact(names)
}

func unionModules(lists ...[]string) []string {
	var all []string
	for _, names := range lists {
		all = append(all, names...)
	}
	if len(all) == 0 {
		return nil
	}
	return normalModules(all)
}
