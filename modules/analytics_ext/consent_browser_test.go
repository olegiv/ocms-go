// Copyright (c) 2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package analytics_ext

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestGA4ConsentBrowser(t *testing.T) {
	if os.Getenv("OCMS_TEST_BROWSER") != "1" {
		t.Skip("set OCMS_TEST_BROWSER=1 to run the offline Chrome regression")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	if output, err := exec.CommandContext(ctx, "node", "testdata/consent.mjs").CombinedOutput(); err != nil {
		t.Fatalf("GA4 consent regression: %v\n%s", err, output)
	}
}
