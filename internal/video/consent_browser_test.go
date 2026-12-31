// Copyright (c) 2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package video

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestYouTubeConsentBrowser(t *testing.T) {
	if os.Getenv("OCMS_TEST_BROWSER") != "1" {
		t.Skip("set OCMS_TEST_BROWSER=1 to run the offline Chrome regression")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	html := (&YouTubeProvider{}).EmbedHTML("Ab_12345-89")
	cmd := exec.CommandContext(ctx, "node", "testdata/consent.mjs", string(html))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("YouTube consent regression: %v\n%s", err, output)
	}
}
