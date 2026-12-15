// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package snippets

import (
	"crypto/sha256"
	"sync"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const maxCachedFragments = 256

type fragmentKey struct {
	placement atom.Atom
	digest    [sha256.Size]byte
}

// fragmentInspection owns its slices. Rendering only reads them and copies
// a token's attributes before adding a nonce.
type fragmentInspection struct {
	origins []string
	tags    []fragmentTag
}

type fragmentTag struct {
	start, end int
	tag        html.Token
	script, hx bool
}

type cachedFragment struct {
	result fragmentInspection
	err    error
}

type fragmentCache struct {
	mu      sync.Mutex
	entries map[fragmentKey]cachedFragment
	inspect func(string, atom.Atom) (fragmentInspection, error)
}

var storedFragments = fragmentCache{inspect: inspectFragment}

func (c *fragmentCache) lookup(key fragmentKey, raw string) (fragmentInspection, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.entries[key]; ok {
		return entry.result, entry.err
	}
	result, err := c.inspect(raw, key.placement)
	if c.entries == nil {
		c.entries = make(map[fragmentKey]cachedFragment)
	}
	if len(c.entries) == maxCachedFragments {
		clear(c.entries)
	}
	c.entries[key] = cachedFragment{result, err}
	return result, err
}
