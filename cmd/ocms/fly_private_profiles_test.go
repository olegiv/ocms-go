// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestFlyPrivateProfiles(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, ignore := range []string{".gitignore", ".dockerignore"} {
		rules := "\n" + string(readWorkflowFile(t, filepath.Join(root, ignore))) + "\n"
		for _, name := range []string{"fly.toml", "fly.*.toml"} {
			if ignore == ".dockerignore" {
				name = "**/" + name + "*"
			}
			if !strings.Contains(rules, "\n"+name+"\n") {
				t.Errorf("%s must exclude %s", ignore, name)
			}
		}
	}
	examples, err := filepath.Glob(filepath.Join(root, "fly*.toml.example"))
	if err != nil || len(examples) != 1 || filepath.Base(examples[0]) != "fly.toml.example" {
		t.Fatalf("expected only the public demo example, found %v (%v)", examples, err)
	}
	text := string(readWorkflowFile(t, examples[0]))
	if !strings.Contains(text, "app = 'example-ocms-demo'") || strings.Contains(text, "OCMS_SESSION_SECRET =") {
		t.Error("expected a sample demo app without credentials")
	}
}
