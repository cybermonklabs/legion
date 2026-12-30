package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// test_groups.bzl says which of these tests run together in one target. A test in no group would run nowhere, and nobody would see it.
func TestEachTestStandsInOneGroup(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile("test_groups.bzl")
	if err != nil {
		t.Fatal(err)
	}
	groups := map[string]int{}
	for _, found := range regexp.MustCompile(`(?m)^        "(\w+)",$`).FindAllStringSubmatch(string(text), -1) {
		groups[found[1]]++
	}
	cmd := exec.Command(os.Args[0], "-test.list=.")
	cmd.Env = append(os.Environ(), "GOTESTS_WARM=")
	listed, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	tests := strings.Fields(string(listed))
	if len(tests) == 0 || len(groups) == 0 {
		t.Fatalf("UNKNOWN: this program lists %d tests, and the groups %d", len(tests), len(groups))
	}
	for _, name := range tests {
		if groups[name] != 1 {
			t.Errorf("%s stands in %d groups of test_groups.bzl, want 1", name, groups[name])
		}
		delete(groups, name)
	}
	for name := range groups {
		t.Errorf("test_groups.bzl names %s, and there is no such test", name)
	}
}
