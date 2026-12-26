package main

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// captures holds what testdata/bazel/capture.sh wrote: Bazel's own words on targets of this
// repository. A rule written by hand could not show that this repository's macros declare
// libraries as the reader expects.
const captures = "testdata/bazel"

// The files of each package that a real target links are found, and nothing about its build or its
// command leaves its tests with no key.
func TestTheBuildOfThisRepositorysOwnTargetsIsRead(t *testing.T) {
	for _, c := range []struct {
		target string
		race   bool
		// own are packages the target links, with a file of each.
		own map[string]string
	}{
		{"//packages/envoy/clock:clock_test", false, map[string]string{
			ownPackage:                                   "packages/envoy/clock/clock_test.go",
			"github.com/sjawhar/envoy/clock":             "packages/envoy/clock/clock.go",
			"github.com/sjawhar/envoy/internal/testwait": "",
		}},
	} {
		_, name, _ := strings.Cut(c.target, ":")
		t.Run(name, func(t *testing.T) {
			run, err := readBEP(filepath.Join(captures, name+".bep.json"), c.target)
			if err != nil {
				t.Fatal(err)
			}
			if run.unknown != "" {
				t.Errorf("no test of the target has a key, because %s", run.unknown)
			}
			if len(run.attempts) == 0 {
				t.Error("the captured events hold no result of the target")
			}
			view, err := readBazelCquery(filepath.Join(captures, name+".cquery.json"), c.target)
			if err != nil {
				t.Fatal(err)
			}
			if view.race != c.race {
				t.Errorf("the race detector is read as %t, want %t", view.race, c.race)
			}
			for pkg, reason := range view.builds {
				if !strings.Contains(strings.SplitN(pkg, "/", 2)[0], ".") || strings.HasPrefix(pkg, "github.com/sjawhar/") {
					t.Errorf("no test that links %s has a key, because %s", pkg, reason)
				}
			}
			for pkg, files := range view.files {
				for file := range files {
					if path.Ext(file) == "" {
						t.Errorf("%s is read to be compiled from %s, which is a group of files and not one", pkg, file)
					}
				}
			}
			for pkg, file := range c.own {
				if files, linked := view.files[pkg]; !linked || file != "" && !files[file] {
					t.Errorf("%s is read to be compiled from %v (linked: %t), want %s among them", pkg, files, linked, file)
				}
			}
		})
	}
}

// Every build of this repository takes the Starlark flags its .bazelrc sets for all commands, for CI
// and for its platform. One that the reader does not list would leave every test of every target with
// no key, so it fails here, in the change that adds it.
func TestEveryFlagOfThisRepositorysBazelrcIsKnown(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".bazelrc"))
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, line := range strings.Split(string(data), "\n") {
		words := strings.Fields(line)
		if len(words) < 2 || strings.HasPrefix(words[0], "#") {
			continue
		}
		command, config, _ := strings.Cut(words[0], ":")
		if !slices.Contains([]string{"common", "build", "test"}, command) || !slices.Contains([]string{"", "ci", "linux"}, config) {
			continue
		}
		for _, flag := range words[1:] {
			if !strings.HasPrefix(flag, "--@") && !strings.HasPrefix(flag, "--//") {
				continue
			}
			found++
			if !harmlessFlags.MatchString(flag) && !linkFlags.MatchString(flag) {
				t.Errorf(".bazelrc sets %s for every build, and testkeys does not know what it makes Bazel compile, so no test has a key", flag)
			}
		}
	}
	if found == 0 {
		t.Fatal("no Starlark flag was found in .bazelrc, so nothing was checked")
	}
}
