// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package snippets

import (
	"testing"
	"time"
)

func TestSnippetDenialLogWindowAndBound(t *testing.T) {
	var log DenialLog
	now := time.Now()
	key := denialKey{userID: 7, pageID: 1, reason: EditUnavailable}
	if !log.allow(key, now) || log.allow(key, now) || !log.allow(denialKey{key.userID, key.pageID, SaveForbidden}, now) {
		t.Fatal("duplicate denial or distinct reason was handled incorrectly")
	}
	for id := int64(2); id <= maxDenials*2; id++ {
		if got := log.allow(denialKey{key.userID, id, key.reason}, now); got != (id < maxDenials) {
			t.Fatalf("denial for page %d: got admitted=%t", id, got)
		}
	}
	if !log.allow(key, now.Add(denialWindow)) || len(log.seen) != 1 {
		t.Fatalf("denials did not expire: %d entries", len(log.seen))
	}
}
