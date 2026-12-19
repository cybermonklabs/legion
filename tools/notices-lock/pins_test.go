package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReadPinsNamesEachPinItCannotRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		edit []string
		says string
	}{
		{"a row the manifest does not hold", ciToolsPath, []string{"  - name: mise\n", "  - name: mise-elsewhere\n"}, ciToolsPath + " holds no row mise"},
		{"a row version that climbs out of its part", ciToolsPath, []string{"version: 4.55.1", "version: ../4.55.1"}, `the yq row's version in .github/ci-tools.yaml is "../4.55.1"`},
		{"a fork row whose primary is no release asset", ciToolsPath, []string{"https://github.com/sjawhar/jj/releases/download/", "https://example.com/jj/"}, "the jj row's primary in .github/ci-tools.yaml is"},
		{"an empty .bazelversion", bazelPinPath, []string{"8.9.0\n", ""}, `.bazelversion is ""`},
		{"a go.work with no go line", goWorkPath, []string{"go 1.27.3\n", ""}, "go.work holds 0 lines go <version>"},
		{"a gopls requirement with no v", goplsModulePath, []string{"gopls v0.23.0", "gopls 0.23.0"}, "requires golang.org/x/tools/gopls 0.23.0, which is no v<version>"},
		{"no kubectl row", imageModulePath, []string{`"kubectl_linux_amd64"`, `"kubectl_elsewhere"`}, "holds no kubectl_linux_amd64 row"},
		{"a kubectl path of another file", imageModulePath, []string{`"1.35.9/kubectl"`, `"1.35.9/kubectl.exe"`}, "downloaded_file_path is no <version>/kubectl"},
		{"an AWS CLI address with no version", imageModulePath, []string{"awscli-exe-linux-x86_64-2.38.4.zip", "awscli-exe-linux-x86_64.zip"}, "where its one address names awscli-exe-linux-x86_64-<version>.zip"},
		{"an .omp-pin of two lines", ompPinPath, []string{"034156\n", "034156\nline\n"}, ompPinPath + " is"},
		{"a CodeGraph version range", codegraphPackagePath, []string{`"1.6.4"`, `"^1.6.4"`}, `@colbymchenry/codegraph is "^1.6.4"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			homes := captureHomes().edit(t, tc.path, tc.edit...)
			if _, err := readPins(homes.write(t)); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("readPins = %v, want an error that says %q", err, tc.says)
			}
		})
	}
	t.Run("a home that is missing", func(t *testing.T) {
		homes := captureHomes()
		homes[bunPinPath] = absent
		if _, err := readPins(homes.write(t)); err == nil || !strings.Contains(err.Error(), bunPinPath+": no such file") {
			t.Fatalf("readPins = %v, want an error that names %s", err, bunPinPath)
		}
	})
}

// Each tool's tag comes from its one home: a version moved there moves the tag of every file of
// that tool's release, and of no other tool's.
func TestEachTagIsReadFromItsToolsHome(t *testing.T) {
	for _, tc := range []struct {
		path, from, to, repo, tag string
	}{
		{ciToolsPath, "version: 2.107.0", "version: 2.108.0", "cli/cli", "v2.108.0"},
		{ciToolsPath, "version: 2026.8.12", "version: 2026.9.1", "jdx/mise", "v2026.9.1"},
		{ciToolsPath, "version: 0.3.0", "version: 0.4.0", "github/gh-stack", "v0.4.0"},
		{bazelPinPath, "8.9.0", "8.10.0", "bazelbuild/bazel", "8.10.0"},
		{bunPinPath, "1.4.4", "1.4.5", "oven-sh/bun", "bun-v1.4.5"},
		{goWorkPath, "go 1.27.3", "go 1.27.4", "golang/go", "go1.27.4"},
		{goplsModulePath, "gopls v0.23.0", "gopls v0.24.0", "golang/tools", "gopls/v0.24.0"},
		{imageModulePath, `"1.35.9/kubectl"`, `"1.35.10/kubectl"`, "kubernetes/kubernetes", "v1.35.10"},
		{imageModulePath, "x86_64-2.38.4.zip", "x86_64-2.39.0.zip", "aws/aws-cli", "2.39.0"},
		{ompPinPath, "@18.18.6-sami.20261216-034156", "@18.18.7-sami.20261218-000000", "cybermonklabs/oh-my-pi", "v18.18.7-sami.20261218-000000"},
		{codegraphPackagePath, `"1.6.4"`, `"1.6.5"`, "colbymchenry/codegraph", "v1.6.5"},
	} {
		t.Run(tc.repo, func(t *testing.T) {
			p, err := readPins(captureHomes().edit(t, tc.path, tc.from, tc.to).write(t))
			if err != nil {
				t.Fatal(err)
			}
			moved := requests(p)
			before := requests(capturePins(t))
			for i, req := range moved {
				want := before[i].tag
				if req.repo == tc.repo {
					want = tc.tag
				}
				if req.tag != want {
					t.Errorf("%s %s is read at %s, want %s", req.repo, req.path, req.tag, want)
				}
			}
		})
	}
}

// The notices name jq's licence from the release its row pins, since jq is that row's binary and
// no Debian package's, and no file of Node.js: the image's Node is the node row's, whose LICENSE
// comes with its tree, so a nodejs/node read would be a second copy of it.
func TestTheReadsAreThirtyTwoWithJqsCopyingAndNoNodeJS(t *testing.T) {
	reqs := requests(capturePins(t))
	if len(reqs) != 32 {
		t.Errorf("there are %d requests, want 32", len(reqs))
	}
	if !slices.Contains(reqs, request{source{"jqlang/jq", "jq-1.7.1", rowPin("jq")}, "COPYING"}) {
		t.Errorf("no request reads jqlang/jq's COPYING at jq-1.7.1, the jq row's version: %v", reqs)
	}
	for _, req := range reqs {
		if req.repo == "nodejs/node" {
			t.Errorf("a request reads %s of nodejs/node", req.path)
		}
	}
}

// The notices read three files of the agent-browser release: the React DevTools hook it vendors,
// whose licence head the notices keep, its CLI's Cargo.lock and its pnpm lockfile, each at the tag
// `v` and the version its row holds.
func TestTheAgentBrowserReadsAreItsHookAndLockfilesAtTheVTagOfItsRow(t *testing.T) {
	p, err := readPins(captureHomes().edit(t, ciToolsPath, "version: 0.45.0", "version: 9.8.7").write(t))
	if err != nil {
		t.Fatal(err)
	}
	var got []request
	for _, req := range requests(p) {
		if req.repo == "vercel-labs/agent-browser" {
			got = append(got, req)
		}
	}
	release := source{"vercel-labs/agent-browser", "v9.8.7", rowPin("agent-browser")}
	want := []request{{release, "cli/Cargo.lock"}, {release, "cli/src/native/react/installHook.js"}, {release, "pnpm-lock.yaml"}}
	if !slices.Equal(got, want) {
		t.Fatalf("the vercel-labs/agent-browser requests are %v, want %v", got, want)
	}
}

func TestTheCommandLineTakesTwoPathsAndAnOptionalCheck(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := execute(testContext(t), []string{"--help"}, &stdout, &stderr); code != 0 || stdout.String() != usage+"\n" || stderr.String() != "" {
		t.Errorf("--help = %d, %q, %q; want 0 and the usage on stdout", code, stdout.String(), stderr.String())
	}
	for _, args := range [][]string{{"checkout"}, {"--check", "checkout"}, {"checkout", "rows", "lock"}} {
		stdout.Reset()
		stderr.Reset()
		if code := execute(testContext(t), args, &stdout, &stderr); code != 2 || stdout.String() != "" || stderr.String() != usage+"\n" {
			t.Errorf("%q = %d, %q, %q; want 2 and the usage on stderr", args, code, stdout.String(), stderr.String())
		}
	}
}

// A home the run cannot read stops it before any read: it makes no read and writes no rows.
func TestARunWithAMissingHomeWritesNoRows(t *testing.T) {
	homes := captureHomes()
	homes[goplsModulePath] = absent
	root := homes.write(t)
	rows := filepath.Join(t.TempDir(), "notices.MODULE.bazel")
	var stdout, stderr bytes.Buffer
	code := execute(testContext(t), []string{root, rows}, &stdout, &stderr)
	if code != 1 || stderr.String() != "notices-lock: open "+filepath.Join(root, goplsModulePath)+": no such file or directory\n" {
		t.Fatalf("the run = %d, %q; want 1 and the missing home named alone", code, stderr.String())
	}
	if _, err := os.Stat(rows); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused run left %s: %v", rows, err)
	}
}
