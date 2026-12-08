package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// fakeBazel records each command's arguments, working directory and declared base/registry inputs,
// then publishes a captured native invocation as Bazel would. A configured exit still leaves the
// invocation files, so the producer must collect a failure.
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
bep= log=
for arg; do
  case $arg in
    --build_event_json_file=*) bep=${arg#*=} ;;
    --execution_log_compact_file=*) log=${arg#*=} ;;
  esac
done
cp "$state/native/bep.json" "$bep"
cp "$state/native/execution-log.binpb.zst" "$log"
if [ -f "$state/block-result.$n" ]; then mkdir -p "$(dirname "$bep")/result.json"; fi
exit "$(cat "$state/exit.$n" 2>/dev/null || echo 0)"
`

// runFixture is a checkout, a plan of one x86-64 shard entry with a test group (startup flags,
// flags and a run_under) and a build group, and the fake Bazel.
type runFixture struct {
	root, plan, keep, results, cache, disk, bazel, state string
	p                                                    *shardPlan
}

// copyRunFixture materializes Bazel's runfiles symlinks as private writable files,
// including the native logs, reports and disk-cache objects.
func copyRunFixture(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func newRunFixture(t *testing.T, previous *previousBuild, shapeNames ...string) runFixture {
	t.Helper()
	f := runFixture{root: t.TempDir(), keep: filepath.Join(t.TempDir(), "kept"), state: t.TempDir()}
	f.results, f.cache = f.keep+"-results", f.keep+"-cache"
	shapeName := "cold"
	if len(shapeNames) > 0 {
		shapeName = shapeNames[0]
	}
	shape := filepath.Join("..", "..", "testdata", "bazel", shapeName)
	native := filepath.Join(f.state, "native")
	copyRunFixture(t, shape, native)
	if _, err := os.Stat(filepath.Join(native, "testlogs")); os.IsNotExist(err) {
		copyRunFixture(t, filepath.Join("..", "..", "testdata", "bazel", "cold", "testlogs"), filepath.Join(native, "testlogs"))
	}
	stream, err := bep.ReadFile(filepath.Join(native, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(native, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range stream.TestResults {
		for _, out := range r.Outputs {
			if before, _, ok := strings.Cut(out.URI, "/testlogs/"); ok {
				data = bytes.ReplaceAll(data, []byte(before+"/testlogs/"), []byte("file://"+native+"/testlogs/"))
			}
		}
	}
	if err := os.WriteFile(filepath.Join(native, "bep.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	f.disk = filepath.Join(native, "disk-cache")
	if _, err := os.Stat(f.disk); os.IsNotExist(err) {
		f.disk = ""
	}
	t.Setenv("GITHUB_REPOSITORY", "example/legion")
	t.Setenv("GITHUB_EVENT_NAME", "pull_request")
	t.Setenv("GITHUB_REF", "refs/pull/7/merge")
	t.Setenv("GITHUB_RUN_ID", "7")
	t.Setenv("GITHUB_RUN_ATTEMPT", "2")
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
		"--results", f.results, "--cache", f.cache, "--disk-cache", f.disk,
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
		"--nobuild_event_json_file_path_conversion",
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
		"--nobuild_event_json_file_path_conversion",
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
	// Every invocation is a validated single-invocation bundle inside the job's pair.
	for _, token := range []string{"x86-64-race-900-0000", "x86-64-build-0000"} {
		a, err := bep.ReadArtifact(filepath.Join(f.results, token))
		if err != nil {
			t.Fatal(err)
		}
		o := a.Manifest.Origin
		if o.Job != "shard-x86-64-1" || o.Invocation != token || o.Attempt != 2 || o.RunID != 7 || o.HeadSHA != f.p.Head {
			t.Errorf("wrong bundle origin: %+v", o)
		}
		uuid, err := os.ReadFile(filepath.Join(f.cache, token, "invocation-id.txt"))
		if err != nil || string(uuid) != o.BazelUUID+"\n" {
			t.Errorf("cache/results UUID mismatch: %q (%v)", uuid, err)
		}
		if len(a.Manifest.Results) == 0 || len(a.Manifest.Directories) == 0 {
			t.Fatal("captured invocation lost its report associations")
		}
		if entries, err := os.ReadDir(filepath.Join(f.cache, token, "bazel-new", "ac")); err != nil || len(entries) == 0 {
			t.Fatalf("cache payload missing: %v", err)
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
	if _, err := bep.ReadArtifact(filepath.Join(f.results, "x86-64-race-900-0000")); err != nil {
		t.Errorf("the failed invocation's results do not validate: %v", err)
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
		"--results", f.results, "--cache", f.cache,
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

func TestRunPreservesServedReports(t *testing.T) {
	f := newRunFixture(t, nil, "remote-hit")
	if status, stdout, stderr := f.run(); status != 0 {
		t.Fatalf("exit %d: %s%s", status, stdout, stderr)
	}
	a, err := bep.ReadArtifact(filepath.Join(f.results, "x86-64-race-900-0000"))
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Manifest.Results) == 0 || len(a.Manifest.Directories) == 0 {
		t.Fatal("served invocation lost its reports")
	}
}

func TestRunCollectionFailureStillRunsLaterGroups(t *testing.T) {
	f := newRunFixture(t, nil)
	if err := os.WriteFile(filepath.Join(f.state, "native", "execution-log.binpb.zst"), []byte("torn"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, _, stderr := f.run()
	if status != 1 || !strings.Contains(stderr, "collection failed") {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	if _, err := os.Stat(filepath.Join(f.state, "args.1")); err != nil {
		t.Fatal("collection failure skipped the later group")
	}
	if _, err := os.Stat(filepath.Join(f.results, "x86-64-race-900-0000", "manifest.json")); !os.IsNotExist(err) {
		t.Fatal("incomplete invocation received a valid-looking manifest")
	}
}

// cacheEntries are the names of the action-cache entries under dir/ac, sorted.
func cacheEntries(t *testing.T, dir string) []string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(filepath.Join(dir, "ac"), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			names = append(names, d.Name())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	return names
}

// Each group's cache directory takes the scope bep.CacheScopeOf gives the job's GITHUB_EVENT_NAME
// and GITHUB_REF: a pull request's run and a push of a tag named main take the entries of the test
// actions the invocation executed alone, and a merge group's run the disk cache whole, the
// Genrule's entry among them. A failed command's invocation is collected in its scope too.
func TestRunTakesTheCacheScopeOfItsRun(t *testing.T) {
	for _, c := range []struct {
		name, event, ref string
		every            bool
	}{
		{"a pull request's run", "pull_request", "refs/pull/7/merge", false},
		{"a push of a tag named main", "push", "refs/tags/main", false},
		{"a merge group's run", "merge_group", "refs/heads/gh-readonly-queue/main/pr-7-0123456789abcdef0123456789abcdef01234567", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRunFixture(t, nil)
			t.Setenv("GITHUB_EVENT_NAME", c.event)
			t.Setenv("GITHUB_REF", c.ref)
			if err := os.WriteFile(filepath.Join(f.state, "exit.0"), []byte("3\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if status, stdout, stderr := f.run(); status != 1 {
				t.Fatalf("exit %d, want 1 for the failed group: %s%s", status, stdout, stderr)
			}
			log, err := execlog.ReadFile(filepath.Join(f.state, "native", "execution-log.binpb.zst"))
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			for i := range log.Spawns {
				if s := &log.Spawns[i]; !s.CacheHit && s.Mnemonic == execlog.TestRunnerMnemonic && s.Digest != nil {
					want = append(want, s.Digest.Hash)
				}
			}
			slices.Sort(want)
			want = slices.Compact(want)
			if every := cacheEntries(t, f.disk); c.every {
				want = every
			} else if len(every) <= len(want) {
				t.Fatalf("the disk cache holds the entries %v, and the case needs a build action's beside the tests' %v", every, want)
			}
			for _, token := range []string{"x86-64-race-900-0000", "x86-64-build-0000"} {
				if got := cacheEntries(t, filepath.Join(f.cache, token, "bazel-new")); !slices.Equal(got, want) {
					t.Errorf("%s's cache directory holds the entries\n%v\nwant\n%v", token, got, want)
				}
			}
		})
	}
}

func TestRunKeepsTheBazelExitAndCollectionResult(t *testing.T) {
	for _, tc := range []struct {
		name     string
		exit     int
		torn     bool
		bundleOK bool
	}{
		{"passed", 0, false, true},
		{"failed test", 3, false, true},
		{"collection failed", 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRunFixture(t, nil)
			if err := os.WriteFile(filepath.Join(f.state, "exit.0"), []byte(strconv.Itoa(tc.exit)), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.torn {
				if err := os.WriteFile(filepath.Join(f.state, "native", "execution-log.binpb.zst"), []byte("torn"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			f.run()
			data, err := os.ReadFile(filepath.Join(f.keep, "x86-64-race-900-0000", "result.json"))
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				ExitCode int  `json:"exit_code"`
				BundleOK bool `json:"bundle_ok"`
			}
			if err := json.Unmarshal(data, &result); err != nil {
				t.Fatal(err)
			}
			if result.ExitCode != tc.exit || result.BundleOK != tc.bundleOK {
				t.Errorf("result %s, want exit %d and bundle_ok %t", data, tc.exit, tc.bundleOK)
			}
		})
	}
}

func TestRunResultWriteFailureDoesNotFailPassingTests(t *testing.T) {
	f := newRunFixture(t, nil)
	if err := os.WriteFile(filepath.Join(f.state, "block-result.0"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	status, stdout, stderr := f.run()
	if status != 0 || !strings.Contains(stderr, "::warning::") || !strings.Contains(stderr, "result") {
		t.Fatalf("exit %d: %s%s; want passing groups and a warning about the result record", status, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(f.state, "args.1")); err != nil {
		t.Fatal("a result-record warning skipped the next group")
	}
}
