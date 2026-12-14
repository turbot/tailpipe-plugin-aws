package main

// These tests guard what makes the release binary static and built with the Go version this repo pins
// (issue #334): go.mod pins the toolchain, .goreleaser.yml builds with cgo off and follows that pin, and the publish
// workflow does not ask the shared workflow for a cgo build. The `release build` job in
// .github/workflows/test-pr.yml checks the binaries themselves. scripts/check-go-latest-patch.sh runs only at release,
// against go.dev, so TestCheckGoLatestPatchScript tries it here against a fixed release list.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var (
	goLineRe      = regexp.MustCompile(`(?m)^go (\d+)\.(\d+)(?:\.(\d+))?\s*$`)
	toolchainRe   = regexp.MustCompile(`(?m)^toolchain (\S+)\s*$`)
	toolchainVers = regexp.MustCompile(`^go(\d+)\.(\d+)\.(\d+)$`)
)

// checkGoMod fails unless go.mod pins an exact Go release on a `toolchain` line, so a build never
// takes the version of the machine it runs on.
func checkGoMod(src string) error {
	goLine := goLineRe.FindStringSubmatch(src)
	if goLine == nil {
		return fmt.Errorf("go.mod has no go line")
	}
	tc := toolchainRe.FindStringSubmatch(src)
	if tc == nil {
		return fmt.Errorf("go.mod has no toolchain line: set `toolchain goX.Y.Z` to the Go version the release is built with")
	}
	v := toolchainVers.FindStringSubmatch(tc[1])
	if v == nil {
		return fmt.Errorf("toolchain %q is not an exact release such as go1.26.12", tc[1])
	}
	if goLine[1] != v[1] || goLine[2] != v[2] {
		return fmt.Errorf("toolchain %s is not on the Go line of `go %s.%s`", tc[1], goLine[1], goLine[2])
	}
	goPatch, tcPatch := 0, 0
	if goLine[3] != "" {
		goPatch, _ = strconv.Atoi(goLine[3])
	}
	tcPatch, _ = strconv.Atoi(v[3])
	if tcPatch < goPatch {
		return fmt.Errorf("toolchain %s is older than the go line %s", tc[1], goLine[0])
	}
	return nil
}

type goreleaserBuild struct {
	ID      string   `yaml:"id"`
	Goos    []string `yaml:"goos"`
	Goarch  []string `yaml:"goarch"`
	Env     []string `yaml:"env"`
	Ldflags []string `yaml:"ldflags"`
	Ignore  []struct {
		Goos   string `yaml:"goos"`
		Goarch string `yaml:"goarch"`
	} `yaml:"ignore"`
}

type goreleaserConfig struct {
	Version int               `yaml:"version"`
	Builds  []goreleaserBuild `yaml:"builds"`
}

// checkGoreleaser fails unless every build is made with cgo off, nothing asks for an external
// linker, GOTOOLCHAIN follows go.mod's toolchain line, and linux/amd64 and linux/arm64 are both built.
func checkGoreleaser(src string) error {
	var cfg goreleaserConfig
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		return fmt.Errorf("cannot read .goreleaser.yml: %w", err)
	}
	if cfg.Version != 2 {
		return fmt.Errorf("`version: 2` is missing: the release runs GoReleaser v2")
	}
	if len(cfg.Builds) == 0 {
		return fmt.Errorf("no builds")
	}
	built := map[string]bool{}
	for _, b := range cfg.Builds {
		cgoOff, toolchainAuto := false, false
		for _, e := range b.Env {
			switch {
			case e == "GOTOOLCHAIN=auto":
				toolchainAuto = true
			case strings.HasPrefix(e, "GOTOOLCHAIN="):
				return fmt.Errorf("build %q sets %s: only auto follows go.mod's toolchain line", b.ID, e)
			case e == "CGO_ENABLED=0":
				cgoOff = true
			case strings.HasPrefix(e, "CGO_ENABLED="):
				return fmt.Errorf("build %q sets %s: the release is built with cgo off", b.ID, e)
			case strings.HasPrefix(e, "CC=") || strings.HasPrefix(e, "CXX="):
				return fmt.Errorf("build %q sets %s: a C compiler has no place in a pure-Go build", b.ID, e)
			}
		}
		if !cgoOff {
			return fmt.Errorf("build %q does not set CGO_ENABLED=0 in env: GoReleaser would take cgo from the machine", b.ID)
		}
		if !toolchainAuto {
			return fmt.Errorf("build %q does not set GOTOOLCHAIN=auto in env: actions/setup-go sets GOTOOLCHAIN=local, so the build would ignore go.mod's toolchain line", b.ID)
		}
		for _, f := range b.Ldflags {
			if strings.Contains(f, "-linkmode") || strings.Contains(f, "-extld") {
				return fmt.Errorf("build %q asks for an external linker (%s)", b.ID, f)
			}
		}
		for _, goos := range b.Goos {
			for _, arch := range b.Goarch {
				built[goos+"/"+arch] = true
			}
		}
		for _, ig := range b.Ignore {
			delete(built, ig.Goos+"/"+ig.Goarch)
		}
	}
	for _, want := range []string{"linux/amd64", "linux/arm64"} {
		if !built[want] {
			return fmt.Errorf("no build for %s", want)
		}
	}
	return nil
}

// checkPublishWorkflow fails when the publish workflow asks the shared workflow for its cgo build,
// which links against the build image's glibc.
func checkPublishWorkflow(src string) error {
	var wf struct {
		Jobs map[string]struct {
			With map[string]any `yaml:"with"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(src), &wf); err != nil {
		return fmt.Errorf("cannot read registry-publish.yml: %w", err)
	}
	if len(wf.Jobs) == 0 {
		return fmt.Errorf("registry-publish.yml has no jobs")
	}
	for name, job := range wf.Jobs {
		if v, ok := job.With["useCgo"]; ok {
			if s := strings.ToLower(fmt.Sprint(v)); s != "false" {
				return fmt.Errorf("job %s sets useCgo: %v: the release must be built with cgo off", name, v)
			}
		}
	}
	return nil
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func TestReleaseConfigOfThisRepo(t *testing.T) {
	if err := checkGoMod(readFile(t, "go.mod")); err != nil {
		t.Errorf("go.mod: %v", err)
	}
	if err := checkGoreleaser(readFile(t, ".goreleaser.yml")); err != nil {
		t.Errorf(".goreleaser.yml: %v", err)
	}
	if err := checkPublishWorkflow(readFile(t, ".github/workflows/registry-publish.yml")); err != nil {
		t.Errorf("registry-publish.yml: %v", err)
	}
}

func TestCheckGoMod(t *testing.T) {
	tests := []struct {
		name, src, wantErr string
	}{
		{"pinned toolchain", "module x\n\ngo 1.26.0\n\ntoolchain go1.26.12\n", ""},
		{"go line without patch", "module x\n\ngo 1.26\n\ntoolchain go1.26.3\n", ""},
		{"no toolchain line", "module x\n\ngo 1.26.0\n", "no toolchain line"},
		{"toolchain default", "module x\n\ngo 1.26.0\n\ntoolchain default\n", "not an exact release"},
		{"toolchain release candidate", "module x\n\ngo 1.26.0\n\ntoolchain go1.26rc1\n", "not an exact release"},
		{"toolchain on another line", "module x\n\ngo 1.26.0\n\ntoolchain go1.25.9\n", "not on the Go line"},
		{"toolchain older than go line", "module x\n\ngo 1.26.5\n\ntoolchain go1.26.2\n", "older than the go line"},
		{"no go line", "module x\n\ntoolchain go1.26.12\n", "no go line"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expectErr(t, checkGoMod(tt.src), tt.wantErr)
		})
	}
}

const validGoreleaser = `version: 2
builds:
  - id: plugin
    goos:
      - darwin
      - linux
    goarch:
      - amd64
      - arm64
    env:
      - CGO_ENABLED=0
      - GOTOOLCHAIN=auto
    flags:
      - -tags=netgo
    ldflags:
      - -s -w
`

func TestCheckGoreleaser(t *testing.T) {
	tests := []struct {
		name, from, to, wantErr string
	}{
		{"cgo off for every target", "", "", ""},
		{"cgo turned on", "CGO_ENABLED=0", "CGO_ENABLED=1", "sets CGO_ENABLED=1"},
		{"cgo left to the machine", "      - CGO_ENABLED=0\n", "", "does not set CGO_ENABLED=0"},
		{"toolchain line ignored", "      - GOTOOLCHAIN=auto\n", "", "does not set GOTOOLCHAIN=auto"},
		{"toolchain forced to the runner's Go", "GOTOOLCHAIN=auto", "GOTOOLCHAIN=local", "only auto follows"},
		{"a C compiler set", "      - CGO_ENABLED=0\n", "      - CGO_ENABLED=0\n      - CC=aarch64-linux-gnu-gcc\n", "a C compiler"},
		{"external linker", "-s -w", "-linkmode=external -s -w", "external linker"},
		{"no linux arm64", "      - amd64\n      - arm64\n", "      - amd64\n", "no build for linux/arm64"},
		{"no linux", "      - darwin\n      - linux\n", "      - darwin\n", "no build for linux/amd64"},
		{"not goreleaser v2", "version: 2\n", "", "`version: 2` is missing"},
		{"no builds", validGoreleaser, "version: 2\n", "no builds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := validGoreleaser
			if tt.from != "" {
				if !strings.Contains(src, tt.from) {
					t.Fatalf("test setup: %q not in the valid config", tt.from)
				}
				src = strings.Replace(src, tt.from, tt.to, 1)
			}
			expectErr(t, checkGoreleaser(src), tt.wantErr)
		})
	}
}

func TestCheckPublishWorkflow(t *testing.T) {
	const wf = `name: publish
on:
  push:
    tags: ["v*"]
jobs:
  publish:
    uses: example/workflows/.github/workflows/publish.yml@abc
    with:
      pipeling: tailpipe
      useCgo: %s
`
	tests := []struct {
		name, src, wantErr string
	}{
		{"cgo off", fmt.Sprintf(wf, "false"), ""},
		{"cgo on", fmt.Sprintf(wf, "true"), "useCgo: true"},
		{"cgo on as a string", fmt.Sprintf(wf, `"true"`), "useCgo: true"},
		{"no jobs", "name: publish\n", "no jobs"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expectErr(t, checkPublishWorkflow(tt.src), tt.wantErr)
		})
	}
}

// goReleases is the shape of go.dev/dl/?mode=json: newest first, with release candidates, the first release of a line
// (go1.26, no patch) and other lines mixed in. go1.26.10 sorts below go1.26.9 as text and above it as a number.
const goReleases = `[
  {"version": "go1.27rc1", "stable": false},
  {"version": "go1.26.12", "stable": true},
  {"version": "go1.26.11", "stable": true},
  {"version": "go1.26.10", "stable": true},
  {"version": "go1.26.9", "stable": true},
  {"version": "go1.26rc2", "stable": false},
  {"version": "go1.26", "stable": true},
  {"version": "go1.25.14", "stable": true}
]`

func TestCheckGoLatestPatchScript(t *testing.T) {
	for _, tool := range []string{"bash", "curl", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	script, err := filepath.Abs("scripts/check-go-latest-patch.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	list := filepath.Join(dir, "releases.json")
	if err := os.WriteFile(list, []byte(goReleases), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing.json")

	tests := []struct {
		name, gomod, listURL, wantErr string
	}{
		{"pin is the newest patch", "module x\n\ngo 1.26.0\n\ntoolchain go1.26.12\n", "file://" + list, ""},
		{"pin is one patch behind", "module x\n\ngo 1.26.0\n\ntoolchain go1.26.11\n", "file://" + list, "newest go1.26 patch is go1.26.12"},
		{"pin is far behind", "module x\n\ngo 1.26.0\n\ntoolchain go1.26.9\n", "file://" + list, "newest go1.26 patch is go1.26.12"},
		{"pin is on a line the list lacks", "module x\n\ngo 1.24.0\n\ntoolchain go1.24.5\n", "file://" + list, "lists no go1.24 release"},
		{"pin is newer than the list", "module x\n\ngo 1.26.0\n\ntoolchain go1.26.13\n", "file://" + list, "newest go1.26 patch is go1.26.12"},
		{"no toolchain line", "module x\n\ngo 1.26.0\n", "file://" + list, "no 'toolchain goX.Y.Z' line"},
		{"release list cannot be read", "module x\n\ngo 1.26.0\n\ntoolchain go1.26.12\n", "file://" + missing, "could not read the Go release list"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			work := t.TempDir()
			if err := os.WriteFile(filepath.Join(work, "go.mod"), []byte(tt.gomod), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", script)
			cmd.Dir = work
			cmd.Env = append(os.Environ(), "GO_RELEASES_URL="+tt.listURL, "GO_RELEASES_RETRIES=0")
			out, err := cmd.CombinedOutput()
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("expected the check to pass, got %v: %s", err, out)
				}
				return
			}
			if err == nil {
				t.Errorf("expected the check to fail with %q, it passed: %s", tt.wantErr, out)
			} else if !strings.Contains(string(out), tt.wantErr) {
				t.Errorf("expected the failure to contain %q, got: %s", tt.wantErr, out)
			}
		})
	}
}

func expectErr(t *testing.T, err error, want string) {
	t.Helper()
	switch {
	case want == "" && err != nil:
		t.Errorf("unexpected error: %v", err)
	case want != "" && err == nil:
		t.Errorf("expected an error containing %q, got none", want)
	case want != "" && !strings.Contains(err.Error(), want):
		t.Errorf("expected an error containing %q, got: %v", want, err)
	}
}
