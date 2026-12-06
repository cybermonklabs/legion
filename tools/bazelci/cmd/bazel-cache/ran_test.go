package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runRan(t *testing.T, args ...string) result {
	t.Helper()
	var out bytes.Buffer
	status := execute(context.Background(), append([]string{"ran"}, args...), &out, &out)
	t.Logf("bazel-cache ran %s\n%s", strings.Join(args, " "), out.String())
	return result{status: status, out: out.String()}
}

// lines is the output's lines that name a target, as a set.
func lines(out string) map[string]bool {
	set := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		set[line] = true
	}
	return set
}

// The reader prints, for each target an invocation requested, ran, served or local: a test target
// served by a remote cache (cachedRemotely) is served, one Bazel's persistent action cache served
// (cachedLocally) is local, and any other ran; a build-only target (//:gen) ran where a spawn of it
// executed.
func TestRanReadsServedAndRan(t *testing.T) {
	targets := []string{"//:gen", "//:pass_test", "//:reports_test", "@@ext+//:ext_test"}
	cold := runRan(t, testdata("bazel", "cold"))
	cold.require(t, 0)
	hit := runRan(t, testdata("bazel", "remote-hit"))
	hit.require(t, 0)
	for _, target := range targets {
		if !lines(cold.out)[target+" ran"] {
			t.Errorf("the cold run's output holds no %q", target+" ran")
		}
		if !lines(hit.out)[target+" served"] {
			t.Errorf("the remote hit's output holds no %q", target+" served")
		}
	}
	// A target that ran in one invocation of the run ran.
	both := runRan(t, testdata("bazel", "remote-hit"), testdata("uploads", "build", "results"))
	both.require(t, 0)
	for _, want := range []string{"//:gen ran", "//:pass_test ran", "//:reports_test served", "@@ext+//:ext_test served"} {
		if !lines(both.out)[want] {
			t.Errorf("the two invocations' output holds no %q", want)
		}
	}
	// After bazel shutdown, Bazel's persistent action cache serves each test: local, its own word,
	// since a job's caches start empty and such a result is no result of the remote cache.
	local := runRan(t, testdata("bazel", "action-cache-hit"))
	local.require(t, 0)
	for _, target := range targets[1:] {
		if !lines(local.out)[target+" local"] {
			t.Errorf("the action-cache hit's output holds no %q", target+" local")
		}
	}
	runRan(t, t.TempDir()).require(t, 1, "bep.json")
}

// The comparison with a drill's list names each listed target that was served (or not requested)
// as missing and each target that ran off the list as unexpected, and fails on either.
func TestRanCompareNamesMissingAndUnexpected(t *testing.T) {
	dir := t.TempDir()
	list := filepath.Join(dir, "list.txt")
	run := []string{testdata("artifacts", "served", "results"), testdata("uploads", "build", "results")}
	if err := os.WriteFile(list, []byte("# the source-file row\n//:pass_test\n//:reports_test\n//:not_requested\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := runRan(t, append([]string{"--compare", list}, run...)...)
	r.require(t, 1, "missing //:reports_test", "missing //:not_requested", "unexpected //:gen")
	if strings.Contains(r.out, "missing //:pass_test") || strings.Contains(r.out, "unexpected //:pass_test") {
		t.Errorf("the comparison names //:pass_test, which ran and is listed")
	}
	if err := os.WriteFile(list, []byte("//:pass_test\n//:gen\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r = runRan(t, append([]string{"--compare", list}, run...)...)
	r.require(t, 0, "the targets that ran are the list's 2")
	if strings.Contains(r.out, "missing") || strings.Contains(r.out, "unexpected") {
		t.Errorf("an equal list printed a difference")
	}
	// A local result is no served one: listed, it is not missing, and off the list it is
	// unexpected.
	if err := os.WriteFile(list, []byte("//:pass_test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r = runRan(t, "--compare", list, testdata("bazel", "action-cache-hit"))
	r.require(t, 1, "unexpected //:reports_test", "unexpected @@ext+//:ext_test")
	if strings.Contains(r.out, "missing //:pass_test") {
		t.Errorf("the comparison names //:pass_test, a local result, as missing")
	}
}
