package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// fakeBazel records each command's arguments, working directory and declared registry inputs under
// $FAKE_BAZEL_STATE (args.<n>, pwd.<n>, base.<n>, registry.<n>, head.<n>, from 0), writes build events
// that name one test result whose test.log is a symbolic link into a testlogs directory, and exits
// with the status in exit.<n>, 0 where there is none.
const fakeBazel = `#!/usr/bin/env bash
set -eu
state=$FAKE_BAZEL_STATE
n=$(cat "$state/n" 2>/dev/null || echo 0)
echo $((n + 1)) > "$state/n"
printf '%s\n' "$@" > "$state/args.$n"
pwd > "$state/pwd.$n"
echo "$CI_BASE_SHA" > "$state/base.$n"
echo "$REGISTRY_MODE" > "$state/registry.$n"
echo "$REGISTRY_HEAD_SHA" > "$state/head.$n"
bep=
for arg; do case $arg in --build_event_json_file=*) bep=${arg#*=} ;; esac; done
logs="$state/output-base/testlogs/a/a_test"
mkdir -p "$logs/test.outputs"
echo "the log of command $n" > "$state/real.log.$n"
ln -sf "$state/real.log.$n" "$logs/test.log"
echo xml > "$logs/test.xml"
echo output > "$logs/test.outputs/o.txt"
printf '{"id":{"started":{}},"started":{"uuid":"u"}}\n' > "$bep"
printf '{"id":{"testResult":{"label":"//a:a_test"}},"testResult":{"testActionOutput":[{"name":"test.log","uri":"file://%s/test.log"},{"name":"test.xml","uri":"file://%s/test.xml"}]}}\n' "$logs" "$logs" >> "$bep"
exit "$(cat "$state/exit.$n" 2>/dev/null || echo 0)"
`

// runFixture is a checkout, a plan of one x86-64 shard entry with a test group (startup flags,
// flags and a run_under) and a build group, and the fake Bazel.
type runFixture struct {
	root, plan, keep, bazel, state string
	p                              *shardPlan
}

func newRunFixture(t *testing.T, previous *previousBuild) runFixture {
	t.Helper()
	f := runFixture{root: t.TempDir(), keep: filepath.Join(t.TempDir(), "kept"), state: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(f.root, "packages/envoy/scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.p = &shardPlan{
		Head:              strings.Repeat("a", 40),
		CIBaseSHA:         strings.Repeat("b", 40),
		RegistryMode:      "merged-range",
		TwoBuildsPrevious: previous,
		Shard: []entry{{Entry: "x86-64-1", Architecture: "x86-64", RunsOn: "ubuntu-24.04", Groups: []group{
			{Configuration: "x86-64-race-900", Command: "test", StartupFlags: []string{"--host_jvm_args=-Xmx1g"},
				Flags: []string{"--config=race", "--test_timeout=900"}, RunUnder: ".github/scripts/race_memory.py",
				Labels: []string{"//a:a_test", "//b:b_test"}},
			{Configuration: "x86-64-build", Command: "build", Flags: []string{}, Labels: []string{"//c:c"}},
		}}},
		Browser: []entry{},
		Lint:    []entry{},
	}
	f.plan = filepath.Join(t.TempDir(), "shard-plan.json")
	if err := writePlan(f.plan, f.p); err != nil {
		t.Fatal(err)
	}
	f.bazel = filepath.Join(t.TempDir(), "bazel")
	if err := os.WriteFile(f.bazel, []byte(fakeBazel), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_BAZEL_STATE", f.state)
	return f
}

func (f runFixture) run(extra ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	args := append([]string{"run", "--plan", f.plan, "--job", "shard", "--entry", "x86-64-1", "--keep", f.keep,
		"--root", f.root, "--bazel", f.bazel}, extra...)
	status := runWith(args, &stdout, &stderr, deps{})
	return status, stdout.String(), stderr.String()
}

func (f runFixture) read(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.state, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// args is the arguments command n got, one an element.
func (f runFixture) args(t *testing.T, n int) []string {
	t.Helper()
	return strings.Split(strings.TrimSpace(f.read(t, "args."+strconv.Itoa(n))), "\n")
}

func TestRunRunsEachGroupOfItsEntry(t *testing.T) {
	f := newRunFixture(t, nil)
	status, stdout, stderr := f.run()
	if status != 0 {
		t.Fatalf("exit %d: %s%s", status, stdout, stderr)
	}
	labelsDir := filepath.Join(filepath.Dir(f.plan), "shard-plan-labels", "x86-64-1")
	test := filepath.Join(f.keep, "x86-64-race-900-0000")
	want := []string{
		"--host_jvm_args=-Xmx1g", "test", "--config=ci", "--config=race", "--test_timeout=900",
		"--run_under=//bazel/tools:with_tools " + filepath.Join(f.root, ".github/scripts/race_memory.py"),
		"--nozip_undeclared_test_outputs",
		"--build_event_json_file=" + filepath.Join(test, "bep.json"),
		"--execution_log_compact_file=" + filepath.Join(test, "execution-log.binpb.zst"),
		"--target_pattern_file=" + filepath.Join(labelsDir, "x86-64-race-900.txt"),
	}
	if got := f.args(t, 0); !reflect.DeepEqual(got, want) {
		t.Errorf("the test group's command is\n%q\nwant\n%q", got, want)
	}
	build := filepath.Join(f.keep, "x86-64-build-0000")
	want = []string{
		"build", "--config=ci",
		"--build_event_json_file=" + filepath.Join(build, "bep.json"),
		"--execution_log_compact_file=" + filepath.Join(build, "execution-log.binpb.zst"),
		"--target_pattern_file=" + filepath.Join(labelsDir, "x86-64-build.txt"),
	}
	if got := f.args(t, 1); !reflect.DeepEqual(got, want) {
		t.Errorf("the build group's command is\n%q\nwant\n%q", got, want)
	}
	if _, err := os.Stat(filepath.Join(f.state, "args.2")); err == nil {
		t.Errorf("run ran a third command for an entry of two groups")
	}
	for n := range 2 {
		if got := strings.TrimSpace(f.read(t, "base."+strconv.Itoa(n))); got != f.p.CIBaseSHA {
			t.Errorf("command %d ran with CI_BASE_SHA=%q, want the plan's %s", n, got, f.p.CIBaseSHA)
		}
		if got := strings.TrimSpace(f.read(t, "registry."+strconv.Itoa(n))); got != f.p.RegistryMode {
			t.Errorf("command %d ran with REGISTRY_MODE=%q, want the plan's %s", n, got, f.p.RegistryMode)
		}
		if got := strings.TrimSpace(f.read(t, "head."+strconv.Itoa(n))); got != f.p.Head {
			t.Errorf("command %d ran with REGISTRY_HEAD_SHA=%q, want the plan's %s", n, got, f.p.Head)
		}
		if got := strings.TrimSpace(f.read(t, "pwd."+strconv.Itoa(n))); got != f.root {
			t.Errorf("command %d ran in %s, want the checkout %s", n, got, f.root)
		}
	}
	// The label files the commands name hold the group's labels.
	if raw, err := os.ReadFile(filepath.Join(labelsDir, "x86-64-race-900.txt")); err != nil || string(raw) != "//a:a_test\n//b:b_test\n" {
		t.Errorf("the test group's label file holds %q (%v)", raw, err)
	}
	// Each invocation kept the testlogs directory its build events name, its symbolic link read
	// through, at its path below testlogs.
	for n, dir := range []string{test, build} {
		kept := filepath.Join(dir, "testlogs", "a", "a_test")
		got, err := os.ReadFile(filepath.Join(kept, "test.log"))
		if err != nil || string(got) != "the log of command "+strconv.Itoa(n)+"\n" {
			t.Errorf("invocation %d kept test.log %q (%v)", n, got, err)
		}
		if info, err := os.Lstat(filepath.Join(kept, "test.log")); err != nil || !info.Mode().IsRegular() {
			t.Errorf("invocation %d kept test.log as no regular file (%v)", n, err)
		}
		for _, name := range []string{"test.xml", "test.outputs/o.txt"} {
			if _, err := os.Stat(filepath.Join(kept, name)); err != nil {
				t.Errorf("invocation %d did not keep %s: %v", n, name, err)
			}
		}
	}
	if !strings.Contains(stdout, "shard x86-64-1: each of its 2 configuration groups passed") {
		t.Errorf("stdout does not say both groups passed:\n%s", stdout)
	}
	if _, err := os.Stat(filepath.Join(f.root, previousBuildPin)); err == nil {
		t.Errorf("a plan with no two_builds_previous wrote %s", previousBuildPin)
	}
}

func TestRunGoesOnPastAFailedGroup(t *testing.T) {
	f := newRunFixture(t, nil)
	if err := os.WriteFile(filepath.Join(f.state, "exit.0"), []byte("3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, stdout, stderr := f.run()
	if status != 1 {
		t.Fatalf("exit %d, want 1: %s%s", status, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(f.state, "args.1")); err != nil {
		t.Errorf("the build group did not run after the test group failed: %v", err)
	}
	if !strings.Contains(stderr, "the Bazel command of 1 of its 2 configuration groups failed: x86-64-race-900 (exit 3)") {
		t.Errorf("stderr does not name the failed group:\n%s", stderr)
	}
	if _, err := os.Stat(filepath.Join(f.keep, "x86-64-race-900-0000", "testlogs", "a", "a_test", "test.log")); err != nil {
		t.Errorf("the failed group's test logs were not kept: %v", err)
	}
}

func TestRunAuditPutsTheAuditConfigAfterCI(t *testing.T) {
	f := newRunFixture(t, nil)
	if status, stdout, stderr := f.run("--audit"); status != 0 {
		t.Fatalf("exit %d: %s%s", status, stdout, stderr)
	}
	for n, wantPrefix := range [][]string{
		{"--host_jvm_args=-Xmx1g", "test", "--config=ci", "--config=audit", "--config=race"},
		{"build", "--config=ci", "--config=audit", "--build_event_json_file=" + filepath.Join(f.keep, "x86-64-build-0000", "bep.json")},
	} {
		got := f.args(t, n)
		if len(got) < len(wantPrefix) || !reflect.DeepEqual(got[:len(wantPrefix)], wantPrefix) {
			t.Errorf("command %d starts %q, want %q", n, got, wantPrefix)
		}
	}
}

func TestRunWritesThePreviousBuildPin(t *testing.T) {
	previous := &previousBuild{Named: "legion-envoy-v30.12.0", Commit: strings.Repeat("c", 40), SHA256: strings.Repeat("d", 64)}
	f := newRunFixture(t, previous)
	if status, stdout, stderr := f.run(); status != 0 {
		t.Fatalf("exit %d: %s%s", status, stdout, stderr)
	}
	got, err := os.ReadFile(filepath.Join(f.root, previousBuildPin))
	if want := previous.Commit + "\n" + previous.SHA256 + "\n"; err != nil || string(got) != want {
		t.Errorf("%s holds %q (%v), want %q", previousBuildPin, got, err, want)
	}
}

func TestRunRefusesAnEntryThePlanLacks(t *testing.T) {
	f := newRunFixture(t, nil)
	var stdout, stderr bytes.Buffer
	status := runWith([]string{"run", "--plan", f.plan, "--job", "browser", "--entry", "x86-64-1", "--keep", f.keep,
		"--root", f.root, "--bazel", f.bazel}, &stdout, &stderr, deps{})
	if status != 1 || !strings.Contains(stderr.String(), "the plan holds no browser entry x86-64-1") {
		t.Errorf("exit %d, stderr %q: want 1 naming the browser entry the plan lacks", status, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(f.state, "args.0")); err == nil {
		t.Errorf("Bazel ran for an entry the plan lacks")
	}
	for _, args := range [][]string{
		{"run", "--plan", f.plan, "--job", "docs", "--entry", "x86-64-1", "--keep", f.keep},
		{"run", "--plan", f.plan, "--job", "shard", "--keep", f.keep},
		{"run", "--plan", f.plan, "--job", "shard", "--entry", "x86-64-1", "--keep", f.keep, "extra"},
	} {
		stderr.Reset()
		if status := runWith(args, &stdout, &stderr, deps{}); status != 2 {
			t.Errorf("%q: exit %d, want 2 for a usage error", args, status)
		}
	}
}
