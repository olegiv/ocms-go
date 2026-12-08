// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// workflowFile is the part of a GitHub Actions workflow these tests read.
type workflowFile struct {
	// Permissions is the workflow's own, which jobs without theirs inherit.
	Permissions any `yaml:"permissions"`
	Jobs        map[string]struct {
		// Permissions is a scope map or a shorthand such as "read-all".
		Permissions any `yaml:"permissions"`
		Needs       any `yaml:"needs"` // a job name or a list of them
		If          any `yaml:"if"`
		Steps       []struct {
			Name            string            `yaml:"name"`
			Uses            string            `yaml:"uses"`
			Run             string            `yaml:"run"`
			With            map[string]string `yaml:"with"`
			Env             map[string]string `yaml:"env"`
			If              any               `yaml:"if"`
			ContinueOnError any               `yaml:"continue-on-error"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func readWorkflow(t *testing.T, name string) workflowFile {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name)) // #nosec G304 -- fixed repository path
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	var wf workflowFile
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatalf("parsing %s: %v", name, err)
	}
	return wf
}

// TestReleaseVersionPolicy checks that preparation and CI use the same
// stable version check, including the command's optional leading v.
func TestReleaseVersionPolicy(t *testing.T) {
	const prepare = `scripts/release-version.sh "v${input#v}"`
	const validate = `version_no_v=$(scripts/release-version.sh "${GITHUB_REF_NAME}" 2>&1)`
	root := filepath.Join("..", "..")
	command := string(readWorkflowFile(t, filepath.Join(root, ".claude", "commands", "release-gh-prepare.md")))
	preflight, _, found := strings.Cut(command, "## Hard preconditions")
	if !found || !strings.Contains(preflight, "\n```bash\n"+prepare+"\n```\n") {
		t.Error("/release-gh-prepare must run the shared validator before the release preconditions")
	}
	wf := readWorkflow(t, "release.yml")
	validated := false
	for _, step := range wf.Jobs["validate"].Steps {
		if step.Name == "Validate release tag" {
			gate := strings.Index(step.Run, "\nif ! "+validate+"; then\n")
			changelog := strings.Index(step.Run, "CHANGELOG.md")
			validated = gate >= 0 && gate < changelog
		}
	}
	if !validated {
		t.Error("release.yml must validate the tag and use the normalized version before checking CHANGELOG.md")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	for _, tc := range []struct {
		input, prepared, tag string
	}{
		{"0.21.0", "0.21.0", ""},
		{"v10.21.30", "10.21.30", "10.21.30"},
		{"v0.21.0-rc.1", "", ""},
		{"0.21.0-rc.1", "", ""},
		{"v0.21.0+build.1", "", ""},
		{"v0.21", "", ""},
		{"vv0.21.0", "", ""},
		{" v0.21.0", "", ""},
		{"--delete", "", ""},
		{"", "", ""},
	} {
		t.Run("input="+tc.input, func(t *testing.T) {
			check := func(source, snippet, want string) {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), bash, "-ec", snippet, "release-version", tc.input) // #nosec G204 -- fixed snippets and fixture input
				cmd.Dir = root
				got, runErr := cmd.Output()
				if want == "" {
					if runErr == nil || len(got) != 0 {
						t.Errorf("%s accepted invalid input %q: stdout %q, error %v", source, tc.input, got, runErr)
					}
				} else if runErr != nil || string(got) != want+"\n" {
					t.Errorf("%s input %q: stdout %q, error %v, want %q", source, tc.input, got, runErr, want+"\n")
				}
			}
			check("prepare", "input=$1\n"+prepare, tc.prepared)
			check("tag validation", "GITHUB_REF_NAME=$1\n"+validate+"\nprintf '%s\\n' \"$version_no_v\"", tc.tag)
		})
	}
}

// canSign reports whether permissions (a scope map, or a shorthand such as
// "write-all") let a job request an OIDC token or write attestations.
func canSign(perms any) bool {
	switch p := perms.(type) {
	case string:
		return p == "write-all"
	case map[string]any:
		return p["id-token"] == "write" || p["attestations"] == "write"
	}
	return false
}

// TestReleaseArchivesAreAttested: only the attest job can sign, and nothing
// above it grants signing to every job. It needs build and runs only the
// artifact download, the check of the archives against checksums.txt
// (exactly the README's archives, listed and present) and unconditional
// attestations of the archives and checksums.txt. publish waits for it,
// checks the checksums again before uploading what was attested, never over
// assets a release already has, and publishes a draft.
func TestReleaseArchivesAreAttested(t *testing.T) {
	wf := readWorkflow(t, "release.yml")
	if canSign(wf.Permissions) {
		t.Errorf("the workflow's own permissions %v let every job sign", wf.Permissions)
	}
	for name, job := range wf.Jobs {
		if signs := canSign(job.Permissions); signs != (name == "attest") {
			t.Errorf("job %s can sign: %v; only the attest job may", name, signs)
		}
	}
	attest, ok := wf.Jobs["attest"]
	if !ok {
		t.Fatal("release.yml has no attest job")
	}
	if attest.If != nil || !slices.Equal(jobNeeds(attest.Needs), []string{"build"}) {
		t.Errorf("attest runs on condition %v after %v; want unconditionally after [build]", attest.If, jobNeeds(attest.Needs))
	}
	archives := readmeArchives(t)
	slices.Sort(archives)
	check := []string{
		"set -euo pipefail",
		"cd release",
		"sha256sum --check --strict checksums.txt",
		`want="` + strings.Join(archives, " ") + ` "`,
		`listed="$(awk '{print $2}' checksums.txt | LC_ALL=C sort | tr '\n' ' ')"`,
		`present="$(ls -1 -- *.tar.gz | LC_ALL=C sort | tr '\n' ' ')"`,
		`if [ "${listed}" != "${want}" ] || [ "${present}" != "${want}" ]; then`,
		`echo "::error::checksums.txt lists ${listed}and release/ holds ${present}; expected ${want}"`,
		"exit 1",
		"fi",
	}
	attested := map[string]bool{}
	checked := false
	for _, step := range attest.Steps {
		if step.If != nil || step.ContinueOnError != nil {
			t.Errorf("attest's step %q is conditional or may fail without failing the job", step.Name)
		}
		switch {
		case strings.HasPrefix(step.Uses, "actions/download-artifact@"):
			if step.With["name"] != "release-assets" || step.With["path"] != "release" {
				t.Errorf("attest downloads %v, want release-assets into release", step.With)
			}
		case step.Uses == "" && step.Name == "Check the archives against their checksums":
			if got := shellCommands(step.Run); !slices.Equal(got, check) {
				t.Errorf("attest's check runs %q, want %q", got, check)
			}
			checked = true
		case strings.HasPrefix(step.Uses, "actions/attest-build-provenance@"):
			if !checked {
				t.Error("attest signs before it checks the archives against checksums.txt")
			}
			attested[step.With["subject-path"]] = true
		default:
			t.Errorf("attest runs %q %q: only the download, the check and attestations", step.Uses, step.Run)
		}
	}
	for _, subject := range []string{"release/*.tar.gz", "release/checksums.txt"} {
		if !attested[subject] {
			t.Errorf("attest does not attest %s", subject)
		}
	}

	publish := wf.Jobs["publish"]
	if !slices.Contains(jobNeeds(publish.Needs), "attest") {
		t.Errorf("publish needs %v: it must wait for the attestations", jobNeeds(publish.Needs))
	}
	var commands []string
	for _, step := range publish.Steps {
		commands = append(commands, shellCommands(step.Run)...)
	}
	verify := slices.Index(commands, "(cd release && sha256sum --check --strict checksums.txt)")
	sends := slices.IndexFunc(commands, func(c string) bool {
		return strings.HasPrefix(c, "gh release upload ") || strings.HasPrefix(c, "gh release create ")
	})
	if verify < 0 || sends < verify {
		t.Error("publish uploads before it checks the archives against checksums.txt")
	}
	for _, c := range commands {
		if strings.Contains(c, "--clobber") {
			t.Error("publish replaces existing release assets (--clobber)")
		}
		if strings.HasPrefix(c, "gh release ") && strings.Contains(c, " release/*.tar.gz") && !strings.Contains(c, "release/*.tar.gz release/checksums.txt") {
			t.Errorf("publish uploads the archives without checksums.txt: %s", c)
		}
	}
	for _, want := range []string{
		`assets="$(gh release view "${GITHUB_REF_NAME}" --json assets --jq '.assets | length')"`,
		`gh release edit "${GITHUB_REF_NAME}" --title "$title" --notes-file release/notes.md --draft=false`,
	} {
		if !slices.Contains(commands, want) {
			t.Errorf("publish lost %s", want)
		}
	}
}

// TestReleaseArchivesShipOcmsctl: the build step's targets are the archives
// the README lists, read once into an array that also gives the expected
// archive set before anything is built. Each archive gets ocms and ocmsctl
// built for its platform, and each finished archive is checked before
// checksumming: exactly LICENSE, README.md, ocms and ocmsctl, each binary
// the right package, built from the tag (its module version) for the
// target. A release download then deploys without a checkout and its
// ocmsctl knows its version (docs/deploy-ubuntu-plesk.md, "From a release
// download"). Bug state: drop ocmsctl from the builds or the tar list (a
// comment does not count), build it for the runner, drop or skip a target,
// or weaken a check so it no longer fails the step, and this fails.
func TestReleaseArchivesShipOcmsctl(t *testing.T) {
	wf := readWorkflow(t, "release.yml")
	var run string
	for _, step := range wf.Jobs["build"].Steps {
		if step.Name == "Build release archives" {
			if step.If != nil || step.ContinueOnError != nil {
				t.Error("the archive step is conditional or may fail without failing the job")
			}
			run = step.Run
		}
	}
	if run == "" {
		t.Fatal(`the build job has no "Build release archives" step`)
	}
	commands := shellCommands(run)
	if len(commands) == 0 || commands[0] != "set -euo pipefail" {
		t.Error("the archive step does not start with set -euo pipefail")
	}

	start := slices.Index(commands, "mapfile -t targets <<'TARGETS'")
	end := -1
	if start >= 0 {
		end = slices.Index(commands[start:], "TARGETS")
	}
	if start < 0 || end < 0 {
		t.Fatal("the archive step does not read its targets into an array")
	}
	var targets []string
	for _, c := range commands[start+1 : start+end] {
		if f := strings.Fields(c); len(f) == 3 {
			targets = append(targets, f[2]+".tar.gz")
		}
	}
	listed := readmeArchives(t)
	slices.Sort(targets)
	slices.Sort(listed)
	if !slices.Equal(targets, listed) {
		t.Errorf("the release builds %v, the README lists %v", targets, listed)
	}
	expected := slices.Index(commands, `want="${want}${target##* }.tar.gz "`)
	builds := slices.Index(commands, `read -r goos goarch archive <<<"${target}"`)
	if expected < start || builds < 0 || builds < expected {
		t.Error("the expected archive set does not come from the target list before the builds")
	}

	for _, binary := range []string{"ocms", "ocmsctl"} {
		if !slices.ContainsFunc(commands, func(c string) bool { return isTargetBuild(c, binary) }) {
			t.Errorf("no go build of ./cmd/%s into ${workdir}/%s for each target's GOOS/GOARCH", binary, binary)
		}
	}
	packed := slices.ContainsFunc(commands, func(c string) bool {
		f := shellFields(c)
		i := slices.Index(f, "-czf")
		return len(f) > 0 && f[0] == "tar" && i >= 0 && i+1 < len(f) && f[i+1] == "release/${archive}.tar.gz" &&
			slices.Contains(f[i+2:], "ocms") && slices.Contains(f[i+2:], "ocmsctl")
	})
	if !packed {
		t.Error("no tar command packs ocms and ocmsctl into release/${archive}.tar.gz")
	}
	for _, want := range []string{
		`version="${GITHUB_REF_NAME}"`,
		`listed="$(tar -tzf "release/${archive}.tar.gz" | LC_ALL=C sort | tr '\n' ' ')"`,
		`meta="$(go version -m "build/check/${archive}/${bin}")"`,
		`for line in "$(printf '\tpath\tgithub.com/olegiv/ocms-go/cmd/%s' "${bin}")" "$(printf '\tmod\tgithub.com/olegiv/ocms-go\t%s\t' "${version}")" "$(printf '\tbuild\tGOOS=%s' "${goos}")" "$(printf '\tbuild\tGOARCH=%s' "${goarch}")"; do`,
	} {
		if !slices.Contains(commands, want) {
			t.Errorf("the archive step lost %s", want)
		}
	}
	// Each check fails the step: an ::error:: line, then exit 1.
	for _, check := range []string{
		`if [ "${listed}" != "LICENSE README.md ocms ocmsctl " ]; then`,
		`if ! grep -qxF -- "${line}" <<<"${meta}"; then`,
		`if [ "${found}" != "${want}" ]; then`,
	} {
		i := slices.Index(commands, check)
		if i < 0 || i+2 >= len(commands) || !strings.HasPrefix(commands[i+1], `echo "::error::`) || commands[i+2] != "exit 1" {
			t.Errorf("the archive step's check %s no longer fails the step", check)
		}
	}
	if last := commands[len(commands)-1]; last != "(cd release && sha256sum -- *.tar.gz > checksums.txt)" {
		t.Errorf("the checksums are not the step's last command, after the checks: %q", last)
	}
}

// isTargetBuild reports whether c builds ./cmd/<binary> into
// ${workdir}/<binary> with CGO off for the loop's GOOS and GOARCH.
func isTargetBuild(c, binary string) bool {
	f := shellFields(c)
	env := map[string]string{}
	i := 0
	for ; i < len(f) && strings.Contains(f[i], "="); i++ {
		k, v, _ := strings.Cut(f[i], "=")
		env[k] = v
	}
	if i+1 >= len(f) || f[i] != "go" || f[i+1] != "build" || f[len(f)-1] != "./cmd/"+binary {
		return false
	}
	out := slices.Index(f, "-o")
	return out >= 0 && out+1 < len(f) && f[out+1] == "${workdir}/"+binary &&
		env["CGO_ENABLED"] == "0" && env["GOOS"] == "${goos}" && env["GOARCH"] == "${goarch}"
}

// shellCommands splits a run script into commands: continued lines joined,
// whitespace collapsed, blank lines and comment lines dropped.
func shellCommands(script string) []string {
	var commands []string
	for line := range strings.SplitSeq(strings.ReplaceAll(script, "\\\n", " "), "\n") {
		if line = strings.Join(strings.Fields(line), " "); line != "" && !strings.HasPrefix(line, "#") {
			commands = append(commands, line)
		}
	}
	return commands
}

// shellFields splits a command into words without double quotes, up to a
// comment.
func shellFields(c string) []string {
	var fields []string
	for _, f := range strings.Fields(c) {
		if strings.HasPrefix(f, "#") {
			break
		}
		fields = append(fields, strings.ReplaceAll(f, `"`, ""))
	}
	return fields
}

// readmeArchives returns the archives the README's install section lists.
func readmeArchives(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, list, ok := strings.Cut(string(data), "Available release archives:\n")
	if !ok {
		t.Fatal(`README.md has no "Available release archives:" list`)
	}
	var archives []string
	for line := range strings.SplitSeq(strings.TrimLeft(list, "\n"), "\n") {
		name, ok := strings.CutPrefix(line, "- `")
		if !ok {
			break
		}
		archives = append(archives, strings.TrimSuffix(name, "`"))
	}
	return archives
}

// jobNeeds returns a job's needs, given as a name or a list.
func jobNeeds(needs any) []string {
	switch v := needs.(type) {
	case string:
		return []string{v}
	case []any:
		var names []string
		for _, n := range v {
			if s, ok := n.(string); ok {
				names = append(names, s)
			}
		}
		return names
	}
	return nil
}

// TestReleaseNotesAreUnwrapped fails when the release workflow publishes
// CHANGELOG.md's wrapped lines as they are, or when scripts/release-notes.sh
// stops joining them. GitHub renders every newline of a release description
// as a line break, so the v0.30.0 notes showed 83 sentences broken mid-line.
// The script must join each paragraph and list item onto one line, keep
// headings, nested list items, table rows and fenced code as they are, stop
// at the next version, and change nothing but line breaks in the newest
// CHANGELOG.md section.
//
// Bug state: put the plain awk extraction back into the "Prepare release
// notes" step, or let the script print continuation lines as they are, and
// this fails.
func TestReleaseNotesAreUnwrapped(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	wf := readWorkflow(t, "release.yml")
	prepared := false
	for _, step := range wf.Jobs["build"].Steps {
		if step.Name == "Prepare release notes" {
			prepared = strings.Contains(step.Run, `scripts/release-notes.sh "$version_no_v"`) && strings.Contains(step.Run, "> release/notes.md")
		}
	}
	if !prepared {
		t.Error(`the build job's "Prepare release notes" step does not write release/notes.md with scripts/release-notes.sh`)
	}

	notes := func(t *testing.T, version, changelog string) string {
		t.Helper()
		out, err := exec.Command(bash, filepath.Join(root, "scripts", "release-notes.sh"), version, changelog).CombinedOutput() // #nosec G204 -- fixed repository script, test arguments
		if err != nil {
			t.Fatalf("release-notes.sh %s: %v\n%s", version, err, out)
		}
		return string(out)
	}

	t.Run("fixture", func(t *testing.T) {
		changelog := filepath.Join(t.TempDir(), "CHANGELOG.md")
		fixture := "## [Unreleased]\n\n## [1.2.30] - 2026-01-02\n\n- not this one\n\n" +
			"## [1.2.3] - 2026-01-01\n\nA paragraph that is\nwrapped twice\nhere.\n\n### Fixed\n" +
			"- **An item** wrapped\n  over two lines.\n  - A nested item,\n    wrapped too.\n- A short item.\n\n" +
			"| a | b |\n|---|---|\n\n```sh\nkeep this\n  as it is\n```\n\n## [1.2.2] - 2025-12-31\n\n- older\n"
		if err := os.WriteFile(changelog, []byte(fixture), 0o600); err != nil {
			t.Fatal(err)
		}
		want := "\nA paragraph that is wrapped twice here.\n\n### Fixed\n" +
			"- **An item** wrapped over two lines.\n  - A nested item, wrapped too.\n- A short item.\n\n" +
			"| a | b |\n|---|---|\n\n```sh\nkeep this\n  as it is\n```\n\n"
		if got := notes(t, "1.2.3", changelog); got != want {
			t.Errorf("release notes for 1.2.3 =\n%q\nwant\n%q", got, want)
		}
	})

	t.Run("newest CHANGELOG section", func(t *testing.T) {
		changelog, err := os.ReadFile(filepath.Join(root, "CHANGELOG.md")) // #nosec G304 -- fixed repository path
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`(?m)^## \[(\d+\.\d+\.\d+)\]`).FindSubmatch(changelog)
		if m == nil {
			t.Fatal("CHANGELOG.md has no released version")
		}
		version := string(m[1])
		got := notes(t, version, filepath.Join(root, "CHANGELOG.md"))
		section := regexp.MustCompile(`(?s)## \[` + regexp.QuoteMeta(version) + `\][^\n]*\n(.*?)(\n## \[|$)`).FindSubmatch(changelog)
		if section == nil {
			t.Fatalf("CHANGELOG.md has no %s section", version)
		}
		if strings.Join(strings.Fields(got), " ") != strings.Join(strings.Fields(string(section[1])), " ") {
			t.Errorf("the %s notes do not have the same words as the CHANGELOG.md section", version)
		}
		for i, line := range strings.Split(got, "\n") {
			if strings.HasPrefix(line, "  ") && !regexp.MustCompile(`^\s+([-*+]|\d+\.)\s`).MatchString(line) {
				t.Errorf("line %d of the %s notes is a wrapped continuation: %q", i+1, version, line)
			}
		}
	})
}

// TestReleaseTitleComesFromChangelog fails when the release workflow titles
// a GitHub release with the bare tag name, or when scripts/release-title.sh
// stops reading the title from the version's CHANGELOG.md heading
// ("## [X.Y.Z] - YYYY-MM-DD - <title>") or accepts a heading without one.
// Releases up to v0.30.0 were titled "vX.Y.Z" alone.
//
// Bug state: put `--title "${GITHUB_REF_NAME}"` back into the publish step,
// or drop the title check from the validate job, and this fails.
func TestReleaseTitleComesFromChangelog(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	wf := readWorkflow(t, "release.yml")
	const titleCmd = `scripts/release-title.sh "$version_no_v" CHANGELOG.md`
	validated := false
	for _, step := range wf.Jobs["validate"].Steps {
		if strings.Contains(step.Run, "if ! "+titleCmd+"; then") {
			validated = true
		}
	}
	if !validated {
		t.Error("the validate job does not reject a CHANGELOG heading without a release title")
	}
	written := false
	for _, step := range wf.Jobs["build"].Steps {
		if step.Name == "Prepare release notes" && strings.Contains(step.Run, titleCmd+" > release/title.txt") {
			written = true
		}
	}
	if !written {
		t.Error(`the build job's "Prepare release notes" step does not write release/title.txt with scripts/release-title.sh`)
	}
	for _, step := range wf.Jobs["publish"].Steps {
		if !strings.Contains(step.Run, "gh release") {
			continue
		}
		if !strings.Contains(step.Run, `title="$(cat release/title.txt)"`) {
			t.Error("the publish step does not read release/title.txt")
		}
		if strings.Contains(step.Run, `--title "${GITHUB_REF_NAME}"`) {
			t.Error("the publish step titles the release with the bare tag name")
		}
		for _, cmd := range []string{"gh release create", "gh release edit"} {
			if !regexp.MustCompile(regexp.QuoteMeta(cmd) + `[^\n]*(\\\n[^\n]*)*--title "\$title"`).MatchString(step.Run) {
				t.Errorf(`%s does not pass --title "$title"`, cmd)
			}
		}
	}

	changelog := filepath.Join(t.TempDir(), "CHANGELOG.md")
	fixture := "## [Unreleased]\n\n## [1.2.30] - 2026-01-02 - Not this one\n\n- a\n\n" +
		"## [1.2.3] - 2026-01-01 - Editor formatting and search\n\n- b\n\n" +
		"## [1.2.2] - 2025-12-31\n\n- c\n"
	if err = os.WriteFile(changelog, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "release-title.sh")
	out, err := exec.Command(bash, script, "1.2.3", changelog).Output() // #nosec G204 -- fixed repository script, test arguments
	if err != nil {
		t.Fatalf("release-title.sh 1.2.3: %v", err)
	}
	if got, want := string(out), "v1.2.3 - Editor formatting and search\n"; got != want {
		t.Errorf("release title for 1.2.3 = %q, want %q", got, want)
	}
	for _, version := range []string{"1.2.2", "1.2.4", "1.2"} {
		if got, runErr := exec.Command(bash, script, version, changelog).Output(); runErr == nil { // #nosec G204 -- fixed repository script, test arguments
			t.Errorf("release-title.sh %s printed %q, want an error: the heading has no title", version, got)
		}
	}
}

// pinnedAction matches an action reference pinned to a full commit SHA.
var pinnedAction = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_./-]+@[0-9a-f]{40}$`)

// TestWorkflowActionsArePinned fails when a workflow step uses an action by
// tag or branch instead of a full commit SHA. A tag can be moved to other
// code after review; a SHA cannot.
//
// Bug state: change the attest step to actions/attest-build-provenance@v4
// and this names it.
func TestWorkflowActionsArePinned(t *testing.T) {
	var names []string
	for _, pattern := range []string{"*.yml", "*.yaml"} {
		matches, err := filepath.Glob(filepath.Join("..", "..", ".github", "workflows", pattern))
		if err != nil {
			t.Fatalf("listing workflows: %v", err)
		}
		names = append(names, matches...)
	}
	if len(names) == 0 {
		t.Fatal("no workflows found")
	}
	checked := 0
	for _, path := range names {
		wf := readWorkflow(t, filepath.Base(path))
		for jobName, job := range wf.Jobs {
			for _, step := range job.Steps {
				if step.Uses == "" || strings.HasPrefix(step.Uses, "./") || strings.HasPrefix(step.Uses, "docker://") {
					continue
				}
				checked++
				if !pinnedAction.MatchString(step.Uses) {
					t.Errorf("%s job %s: %q is not pinned to a commit SHA", filepath.Base(path), jobName, step.Uses)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no action references found; the workflow layout changed and this test is vacuous")
	}
}

var ciTestGateCommand = regexp.MustCompile(`(?m)^[ \t]*\./scripts/test-gate\.sh[ \t]*$`)

// TestCIChecksOutSharedTooling requires shared files for the templ pin and
// shared tooling drift tests in both the Go and release workflows.
func TestCIChecksOutSharedTooling(t *testing.T) {
	checkoutCommand := regexp.MustCompile(`(?m)^\s*git submodule update --init\b.*\.claude/shared\s*$`)
	for _, tc := range []struct {
		workflow string
		job      string
	}{
		{workflow: "go.yml", job: "verify"},
		{workflow: "release.yml", job: "build"},
	} {
		t.Run(tc.workflow, func(t *testing.T) {
			job, ok := readWorkflow(t, tc.workflow).Jobs[tc.job]
			if !ok {
				t.Fatalf("workflow has no %q job", tc.job)
			}
			checkout, tests := -1, -1
			for i, step := range job.Steps {
				if checkout < 0 && checkoutCommand.MatchString(step.Run) {
					checkout = i
					if step.If != nil || step.ContinueOnError != nil {
						t.Errorf("checkout step %q is conditional or allowed to fail", step.Name)
					}
				}
				if tests < 0 && (ciTestGateCommand.MatchString(step.Run) || strings.HasPrefix(strings.TrimSpace(step.Run), "go test ")) {
					tests = i
					if step.Env["OCMS_REQUIRE_SHARED_TOOLING"] != "1" {
						t.Error("Test step does not set OCMS_REQUIRE_SHARED_TOOLING=1")
					}
				}
			}
			switch {
			case tests < 0:
				t.Fatal("workflow does not run the Go tests")
			case checkout < 0:
				t.Error("workflow does not check out the .claude/shared submodule")
			case checkout > tests:
				t.Error("workflow checks out the .claude/shared submodule after running the tests")
			}
		})
	}
}

// TestCIRunsChromeRegressions catches workflow changes that let the browser
// tests skip or let their failures pass CI.
func TestCIRunsChromeRegressions(t *testing.T) {
	wf := readWorkflow(t, "go.yml")
	for _, step := range wf.Jobs["verify"].Steps {
		if !ciTestGateCommand.MatchString(step.Run) {
			continue
		}
		if step.Env["OCMS_TEST_BROWSER"] != "1" || step.If != nil || step.ContinueOnError != nil {
			t.Fatal("go.yml must run the test gate with OCMS_TEST_BROWSER=1 and require it to pass")
		}
		return
	}
	t.Fatal("go.yml does not run the test gate for the Chrome regressions")
}

func TestAssetBuildUsesLockedToolsWithoutLifecycleScripts(t *testing.T) {
	root := filepath.Join("..", "..")
	for path, commands := range map[string][]string{
		"scripts/build-assets.sh": {"npm ci --ignore-scripts", "npm install --ignore-scripts", "./node_modules/.bin/sass", "./node_modules/.bin/tailwindcss"},
		"Dockerfile":              {"npm ci --ignore-scripts", "./node_modules/.bin/sass", "./node_modules/.bin/tailwindcss"},
	} {
		body, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		for _, command := range commands {
			if !strings.Contains(string(body), command) {
				t.Errorf("%s must run %s", path, command)
			}
		}
		if strings.Contains(string(body), "npm install -g sass") {
			t.Errorf("%s installs Sass outside the lockfile", path)
		}
	}
	for _, name := range []string{"go.yml", "release.yml"} {
		for _, job := range readWorkflow(t, name).Jobs {
			for _, step := range job.Steps {
				if strings.Contains(step.Run, "npm install -g sass") {
					t.Errorf("%s installs Sass outside the lockfile", name)
				}
			}
		}
	}
	lock, err := os.ReadFile(filepath.Join(root, "package-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Packages map[string]struct{ Version, Integrity string }
	}
	if err = json.Unmarshal(lock, &manifest); err != nil {
		t.Fatal(err)
	}
	stable := regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	for _, tool := range []string{"sass", "playwright"} {
		entry := manifest.Packages["node_modules/"+tool]
		if !stable.MatchString(entry.Version) || entry.Integrity == "" {
			t.Errorf("%s must be locked to a stable release with an integrity hash", tool)
		}
	}
	coreFound := false
	for path, entry := range manifest.Packages {
		if strings.HasSuffix(path, "/playwright-core") {
			coreFound = true
			if entry.Version != manifest.Packages["node_modules/playwright"].Version || entry.Integrity == "" {
				t.Errorf("%s must match the stable Playwright release with an integrity hash", path)
			}
		}
	}
	if !coreFound {
		t.Error("the Playwright runtime is missing from the lockfile")
	}
	if _, found := manifest.Packages["node_modules/@playwright/cli"]; found {
		t.Error("use the CLI bundled with stable Playwright")
	}
}

// TestCIRacesConcurrentCode fails when the Go workflow stops running the
// race detector over the packages with concurrent code: the server stop
// (cmd/ocms), the request timeout and its panic recovery
// (internal/middleware) and the Event Log writer (internal/logging), which
// run work in goroutines of their own, and the settings retry gate
// (internal/module), which concurrent requests call. CI ran it only over
// the module settings tests (review of the 2026-10-17 audit fixes).
//
// Bug state: drop ./internal/logging/ from the race step in go.yml and this
// names it.
func TestCIRacesConcurrentCode(t *testing.T) {
	wf := readWorkflow(t, "go.yml")
	build, ok := wf.Jobs["verify"]
	if !ok {
		t.Fatal("go.yml has no verify job")
	}
	raced := map[string]bool{}
	for _, step := range build.Steps {
		run := strings.TrimSpace(step.Run)
		if !strings.HasPrefix(run, "go test ") || !strings.Contains(run, " -race") || step.If != nil || step.ContinueOnError != nil {
			continue
		}
		if strings.Contains(run, " -run ") {
			continue // a filtered run does not cover a package's other tests
		}
		for _, field := range strings.Fields(run) {
			raced[field] = true
		}
	}
	for _, pkg := range []string{"./cmd/ocms/", "./internal/middleware/", "./internal/logging/", "./internal/module/"} {
		if !raced[pkg] {
			t.Errorf("go.yml runs no unfiltered go test -race step over %s", pkg)
		}
	}
}
