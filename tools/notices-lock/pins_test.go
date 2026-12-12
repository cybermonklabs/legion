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
		edit func(f *pinFiles)
		says string
	}{
		{"an ARG given a value on no line", func(f *pinFiles) {
			f.dockerfile = strings.Replace(f.dockerfile, "ARG UV_VERSION=0.13.5\n", "", 1)
		}, "holds 0 lines ARG UV_VERSION=<value>"},
		{"an ARG given a value on two lines", func(f *pinFiles) {
			f.dockerfile += "ARG GO_VERSION=1.27.4\n"
		}, "holds 2 lines ARG GO_VERSION=<value>"},
		{"a version that climbs out of its part", func(f *pinFiles) {
			f.dockerfile = strings.Replace(f.dockerfile, "ARG BAZEL_VERSION=8.9.0\n", "ARG BAZEL_VERSION=../8.9.0\n", 1)
		}, `ARG BAZEL_VERSION is "../8.9.0"`},
		{"a github pin without its scheme", func(f *pinFiles) {
			f.dockerfile = strings.Replace(f.dockerfile, "ARG JJ_TOOL=github:", "ARG JJ_TOOL=", 1)
		}, `ARG JJ_TOOL is "sjawhar/jj@0.46.0-sami.20261209-063922"`},
		{"a gh pin without gh@", func(f *pinFiles) {
			f.dockerfile = strings.Replace(f.dockerfile, "ARG GH_TOOL=gh@", "ARG GH_TOOL=", 1)
		}, `ARG GH_TOOL is "2.98.0"`},
		{"no agent-browser version", func(f *pinFiles) {
			f.dockerfile = strings.Replace(f.dockerfile, "ARG AGENT_BROWSER_VERSION=0.45.0\n", "", 1)
		}, "holds 0 lines ARG AGENT_BROWSER_VERSION=<value>"},
		{"no .omp-pin", func(f *pinFiles) { f.ompPin = absent }, ompPinPath + ": no such file"},
		{"an .omp-pin of two lines", func(f *pinFiles) { f.ompPin += f.ompPin }, ompPinPath + " is"},
		{"a CodeGraph version range", func(f *pinFiles) {
			f.codegraphPackage = strings.Replace(f.codegraphPackage, `"1.6.4"`, `"^1.6.4"`, 1)
		}, `@colbymchenry/codegraph is "^1.6.4"`},
		{"no CodeGraph dependency", func(f *pinFiles) {
			f.codegraphPackage = strings.Replace(f.codegraphPackage, `"@colbymchenry/codegraph"`, `"@colbymchenry/other"`, 1)
		}, "pins no @colbymchenry/codegraph"},
		{"no CodeGraph Node.js version file", func(f *pinFiles) { f.nodeVersion = absent }, "codegraph-node-version: no such file"},
		{"an empty CodeGraph Node.js version file", func(f *pinFiles) { f.nodeVersion = "" }, `codegraph-node-version is ""`},
		{"a CodeGraph Node.js version file of two lines", func(f *pinFiles) { f.nodeVersion = "v1.2.3\nv1.2.4\n" }, `codegraph-node-version is "v1.2.3\nv1.2.4"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := capturePinFiles()
			tc.edit(&f)
			if _, err := readPins(f.write(t)); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("readPins = %v, want an error that says %q", err, tc.says)
			}
		})
	}
}

// The capture's worker.Dockerfile also pins ARG NODE_VERSION, the image's own Node.js, which is not
// the Node.js the CodeGraph bundle carries.
func TestTheNodeJSTagIsTheCodeGraphNodeVersionFilesLine(t *testing.T) {
	var tags []string
	for _, req := range requests(capturePins(t)) {
		if req.repo == "nodejs/node" && !slices.Contains(tags, req.tag) {
			tags = append(tags, req.tag)
		}
	}
	if want := strings.TrimSuffix(testNodeVersion, "\n"); len(tags) != 1 || tags[0] != want {
		t.Fatalf("the nodejs/node requests read the tags %q, want %s alone, the version file's line", tags, want)
	}
}

// The stage reads three files of the agent-browser release: the React DevTools hook it vendors, whose
// license head the notices keep, its CLI's Cargo.lock and its pnpm lockfile, each at the tag `v` and
// the version ARG AGENT_BROWSER_VERSION holds.
func TestTheAgentBrowserReadsAreItsHookAndLockfilesAtTheVTagOfItsARG(t *testing.T) {
	f := capturePinFiles()
	f.dockerfile = strings.Replace(f.dockerfile, "ARG AGENT_BROWSER_VERSION=0.45.0\n", "ARG AGENT_BROWSER_VERSION=9.8.7\n", 1)
	p, err := readPins(f.write(t))
	if err != nil {
		t.Fatal(err)
	}
	var got []request
	for _, req := range requests(p) {
		if req.repo == "vercel-labs/agent-browser" {
			got = append(got, req)
		}
	}
	release := source{"vercel-labs/agent-browser", "v9.8.7"}
	want := []request{{release, "cli/Cargo.lock"}, {release, "cli/src/native/react/installHook.js"}, {release, "pnpm-lock.yaml"}}
	if !slices.Equal(got, want) {
		t.Fatalf("the vercel-labs/agent-browser requests are %v, want %v", got, want)
	}
}

func TestTheCommandLineTakesThreePaths(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := execute(testContext(t), []string{"--help"}, &stdout, &stderr); code != 0 || stdout.String() != usage+"\n" || stderr.String() != "" {
		t.Errorf("--help = %d, %q, %q; want 0 and the usage on stdout", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := execute(testContext(t), []string{"checkout", "codegraph-node-version"}, &stdout, &stderr); code != 2 || stdout.String() != "" || stderr.String() != usage+"\n" {
		t.Errorf("two arguments = %d, %q, %q; want 2 and the usage on stderr", code, stdout.String(), stderr.String())
	}
}

// The CodeGraph Node.js version is an input the run must be given: without its file the run reads
// no other version, makes no read and writes no lock.
func TestARunWithoutTheCodeGraphNodeVersionFileWritesNoLock(t *testing.T) {
	f := capturePinFiles()
	f.nodeVersion = absent
	root, nodeVersion := f.write(t)
	lock := filepath.Join(t.TempDir(), "notices.lock")
	var stdout, stderr bytes.Buffer
	code := execute(testContext(t), []string{root, nodeVersion, lock}, &stdout, &stderr)
	if code != 1 || stderr.String() != "notices-lock: open "+nodeVersion+": no such file or directory\n" {
		t.Fatalf("the run = %d, %q; want 1 and the version file named alone", code, stderr.String())
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused run left %s: %v", lock, err)
	}
}
