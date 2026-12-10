package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// fakeBazel records each command's arguments, working directory and declared base, no-base and
// registry inputs (<unset> for a base variable the command's environment lacks), then publishes a
// captured native invocation as Bazel would: command n's build events are bep.<n>.json where the
// case wrote one, else the native ones. A configured exit still leaves the invocation files, so
// the producer must collect a failure.
const fakeBazel = `#!/usr/bin/env bash
set -eu
state=$FAKE_BAZEL_STATE
if [ -n "${FAKE_BAZEL_LIVE_LOG:-}" ] && ! grep -q 'runner resources.*memory_available_kib=.*disk_available_kib=' "$FAKE_BAZEL_LIVE_LOG"; then
  echo 'required command started without a live resource sample' >&2
  exit 81
fi
n=$(cat "$state/n" 2>/dev/null || echo 0)
echo $((n + 1)) > "$state/n"
printf '%s\n' "$@" > "$state/args.$n"
pwd > "$state/pwd.$n"
echo "${CI_BASE_SHA-<unset>}" > "$state/base.$n"
echo "${CI_COMPARISON_KIND-<unset>}" > "$state/comparison.$n"
echo "$REGISTRY_MODE" > "$state/registry.$n"
echo "$REGISTRY_HEAD_SHA" > "$state/head.$n"
bep= log=
for arg; do
  case $arg in
    clean) exit "$(cat "$state/clean-exit" 2>/dev/null || echo 0)" ;;
    --build_event_json_file=*) bep=${arg#*=} ;;
    --execution_log_compact_file=*) log=${arg#*=} ;;
  esac
done
events=$state/native/bep.json
[ ! -f "$state/bep.$n.json" ] || events=$state/bep.$n.json
cp "$events" "$bep"
cp "$state/native/execution-log.binpb.zst" "$log"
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
	// The job's own base variables reach no command: the plan's base does, and no no-base fact.
	t.Setenv("CI_BASE_SHA", strings.Repeat("e", 40))
	t.Setenv("CI_COMPARISON_KIND", "none")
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
		if got := strings.TrimSpace(f.read(t, "comparison."+strconv.Itoa(n))); got != "<unset>" {
			t.Errorf("command %d of a plan with a base ran with CI_COMPARISON_KIND=%q", n, got)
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

// TestRunHandsAPlanWithNoBaseNoBase: each command of a plan with no base runs with
// CI_COMPARISON_KIND=none and no CI_BASE_SHA, whatever the job's environment holds, and the
// marked group's command passes the fact as its configuration's flag and not the base.
func TestRunHandsAPlanWithNoBaseNoBase(t *testing.T) {
	f := newRunFixture(t, nil)
	f.p.CIBaseSHA = ""
	f.p.Comparison = noComparison()
	f.p.NoBaseConfigurations = []string{"x86-64-race-900"}
	marked := &f.p.Shard[0].Groups[0]
	marked.Flags = append(marked.Flags, noBaseFlag)
	marked.Comparison = noComparison()
	f.plan = filepath.Join(t.TempDir(), "shard-plan.json")
	if err := writePlan(f.plan, f.p); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CI_BASE_SHA", strings.Repeat("e", 40))
	t.Setenv("CI_COMPARISON_KIND", "commit")
	if status, stdout, stderr := f.run(); status != 0 {
		t.Fatalf("exit %d: %s%s", status, stdout, stderr)
	}
	for n := range 2 {
		if got := strings.TrimSpace(f.read(t, "base."+strconv.Itoa(n))); got != "<unset>" {
			t.Errorf("command %d of a plan with no base ran with CI_BASE_SHA=%q", n, got)
		}
		if got := strings.TrimSpace(f.read(t, "comparison."+strconv.Itoa(n))); got != "none" {
			t.Errorf("command %d of a plan with no base ran with CI_COMPARISON_KIND=%q, want none", n, got)
		}
		if got := strings.TrimSpace(f.read(t, "registry."+strconv.Itoa(n))); got != f.p.RegistryMode {
			t.Errorf("command %d ran with REGISTRY_MODE=%q, want the plan's %s", n, got, f.p.RegistryMode)
		}
	}
	if args := f.args(t, 0); !slices.Contains(args, noBaseFlag) || slices.Contains(args, baseFlag) {
		t.Errorf("the marked group's command is %q, which does not pass %s alone", args, noBaseFlag)
	}
	if args := f.args(t, 1); slices.Contains(args, noBaseFlag) {
		t.Errorf("the unmarked group's command passes %s: %q", noBaseFlag, args)
	}
}

// TestRunRefusesAPlanWhoseComparisonDisagrees: run refuses a plan whose comparison disagrees with
// itself, here the no-base fact beside a ci_base_sha, before it writes the previous build's pin or
// runs any command.
func TestRunRefusesAPlanWhoseComparisonDisagrees(t *testing.T) {
	f := newRunFixture(t, &previousBuild{Named: "legion-envoy-v30.12.0", Commit: strings.Repeat("c", 40), SHA256: strings.Repeat("d", 64)})
	raw, err := os.ReadFile(f.plan)
	if err != nil {
		t.Fatal(err)
	}
	var plan map[string]any
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	plan["comparison"] = map[string]any{"kind": "none", "commit": nil}
	writeJSON(t, f.plan, plan)
	if status, _, _ := f.run(); status != 1 {
		t.Fatalf("exit %d, want 1", status)
	}
	if _, err := os.Stat(filepath.Join(f.state, "args.0")); !os.IsNotExist(err) {
		t.Errorf("Bazel ran for a plan whose comparison disagrees with itself: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.root, previousBuildPin)); !os.IsNotExist(err) {
		t.Errorf("run wrote %s for a plan it refuses: %v", previousBuildPin, err)
	}
}

// rewritePlan writes the fixture's plan, as the case changed it, to a path of its own.
func (f *runFixture) rewritePlan(t *testing.T) {
	t.Helper()
	f.plan = filepath.Join(t.TempDir(), "shard-plan.json")
	if err := writePlan(f.plan, f.p); err != nil {
		t.Fatal(err)
	}
}

// TestRunFailsTheCollectionOfACIRunThatLacksAGitHubFact: no missing GitHub variable makes a run
// local. A run with no --local whose GITHUB_REPOSITORY, GITHUB_EVENT_NAME, GITHUB_RUN_ID or
// GITHUB_RUN_ATTEMPT is empty still runs both groups and fails both collections, naming the fact
// its origin lacks and writing no manifest, and so does one of a local plan with all four empty.
func TestRunFailsTheCollectionOfACIRunThatLacksAGitHubFact(t *testing.T) {
	all := []string{"GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT"}
	for _, c := range []struct {
		name      string
		empty     []string
		localPlan bool
		want      string
	}{
		{"no GITHUB_REPOSITORY", all[:1], false, "the origin has no repository"},
		{"no GITHUB_EVENT_NAME", all[1:2], false, "the origin has no event"},
		{"no GITHUB_RUN_ID", all[2:3], false, "the origin's run_id 0 and attempt 2"},
		{"no GITHUB_RUN_ATTEMPT", all[3:], false, "the origin's run_id 7 and attempt 0"},
		{"a local plan with none of the four", all, true, "the origin has no event, repository"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRunFixture(t, nil)
			if c.localPlan {
				f.p.Local = true
				f.rewritePlan(t)
			}
			for _, name := range c.empty {
				t.Setenv(name, "")
			}
			status, stdout, stderr := f.run()
			if status != 1 || !strings.Contains(stderr, c.want) ||
				!strings.Contains(stderr, "x86-64-race-900 (collection failed), x86-64-build (collection failed)") {
				t.Fatalf("exit %d, want 1 with both collections failed for %q:\n%s%s", status, c.want, stdout, stderr)
			}
			for _, token := range []string{"x86-64-race-900-0000", "x86-64-build-0000"} {
				if _, err := os.Stat(filepath.Join(f.results, token, "manifest.json")); !os.IsNotExist(err) {
					t.Errorf("%s holds a manifest, though its origin lacks a fact of its run: %v", token, err)
				}
			}
		})
	}
}

// TestRunLocalRecordsTheFactsOfALocalRun: run --local of a local plan records in each
// invocation's origin the plan's head, its base or the no-base fact, and the invocation's job,
// token, architecture, command and Bazel UUID, and no GitHub value, though the environment holds a
// CI run's: no repository, event, run or attempt. Its results are whole, the native files byte for
// byte as Bazel wrote them and the reports of every result, and its cache directory holds
// invocation-id.txt, the invocation's UUID, alone: no payload the uploader would refuse.
func TestRunLocalRecordsTheFactsOfALocalRun(t *testing.T) {
	for _, c := range []struct {
		name   string
		noBase bool
	}{{"a local plan with a base", false}, {"a local plan with no base", true}} {
		t.Run(c.name, func(t *testing.T) {
			f := newRunFixture(t, nil)
			f.disk = ""
			f.p.Local = true
			base := f.p.CIBaseSHA
			comparison := bep.Comparison{Kind: "commit", Commit: &base}
			if c.noBase {
				f.p.CIBaseSHA, f.p.Comparison = "", noComparison()
				comparison = bep.Comparison{Kind: "none"}
			}
			f.rewritePlan(t)
			status, stdout, stderr := f.run("--local")
			if status != 0 || !strings.Contains(stdout, "shard x86-64-1: each of its 2 configuration groups passed") {
				t.Fatalf("exit %d: %s%s", status, stdout, stderr)
			}
			native, err := bep.ReadFile(filepath.Join(f.state, "native", "bep.json"))
			if err != nil {
				t.Fatal(err)
			}
			for token, command := range map[string]string{"x86-64-race-900-0000": "test", "x86-64-build-0000": "build"} {
				a, err := bep.ReadArtifact(filepath.Join(f.results, token))
				if err != nil {
					t.Fatalf("%s: the local run's results do not validate: %v", token, err)
				}
				got, err := json.Marshal(a.Manifest.Origin)
				if err != nil {
					t.Fatal(err)
				}
				want, err := json.Marshal(bep.Origin{HeadSHA: f.p.Head, Job: "shard-x86-64-1", Invocation: token, Architecture: "x64",
					Command: command, BazelUUID: native.Started.UUID, Local: &bep.LocalOrigin{Comparison: comparison}})
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s's origin is\n%s\nwant\n%s", token, got, want)
				}
				if len(a.Manifest.Results) != len(native.TestResults) || len(a.Manifest.Directories) == 0 {
					t.Errorf("%s: %d results with reports in %d directories, want the %d of the build events", token, len(a.Manifest.Results), len(a.Manifest.Directories), len(native.TestResults))
				}
				for _, name := range []string{"bep.json", "execution-log.binpb.zst"} {
					kept, err := os.ReadFile(filepath.Join(f.keep, token, name))
					if err != nil {
						t.Fatal(err)
					}
					if collected, err := os.ReadFile(filepath.Join(f.results, token, name)); err != nil || !bytes.Equal(collected, kept) {
						t.Errorf("%s: the collected %s is not the one Bazel wrote (%v)", token, name, err)
					}
				}
				entries, err := os.ReadDir(filepath.Join(f.cache, token))
				if err != nil {
					t.Fatal(err)
				}
				id, err := os.ReadFile(filepath.Join(f.cache, token, "invocation-id.txt"))
				if len(entries) != 1 || err != nil || string(id) != native.Started.UUID+"\n" {
					t.Errorf("%s's cache directory holds %v and invocation-id.txt %q (%v), want the UUID %s alone", token, entries, id, err, native.Started.UUID)
				}
			}
		})
	}
}

// TestRunLocalTakesALocalPlanAndNoDiskCache: run --local refuses a plan of CI, one planned for an
// event, and as a usage error a --disk-cache, whose payload the uploader would refuse, each before
// it writes the previous build's pin or runs any command.
func TestRunLocalTakesALocalPlanAndNoDiskCache(t *testing.T) {
	for _, c := range []struct {
		name      string
		localPlan bool
		status    int
		want      string
	}{
		{"a plan of CI", false, 1, "--local takes a local plan"},
		{"a disk cache to collect", true, 2, "--local takes no --disk-cache"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRunFixture(t, &previousBuild{Named: "legion-envoy-v30.12.0", Commit: strings.Repeat("c", 40), SHA256: strings.Repeat("d", 64)})
			if c.localPlan {
				if f.disk == "" {
					t.Fatal("the case needs the fixture's disk cache")
				}
				f.p.Local = true
				f.rewritePlan(t)
			} else {
				f.disk = ""
			}
			if status, _, stderr := f.run("--local"); status != c.status || !strings.Contains(stderr, c.want) {
				t.Fatalf("exit %d, want %d with %q: %s", status, c.status, c.want, stderr)
			}
			if _, err := os.Stat(filepath.Join(f.state, "args.0")); !os.IsNotExist(err) {
				t.Errorf("Bazel ran for a run --local refuses: %v", err)
			}
			if _, err := os.Stat(filepath.Join(f.root, previousBuildPin)); !os.IsNotExist(err) {
				t.Errorf("run wrote %s for a run it refuses: %v", previousBuildPin, err)
			}
		})
	}
}

// TestRunLocalReadsIncompleteMarkers: a local run reads a target's incomplete marker from its
// collected results as a CI run does: it names the target and exits statusIncomplete, and the
// marked invocation's results, with their local origin, validate.
func TestRunLocalReadsIncompleteMarkers(t *testing.T) {
	const label, reason = "//:pass_test", "ShellCheck read no file: this run has no base (CI_COMPARISON_KIND=none)"
	f := newRunFixture(t, nil)
	f.disk = ""
	f.p.Local = true
	f.rewritePlan(t)
	if err := os.WriteFile(f.annotate(t, 0, label), []byte(incompleteMarker+" "+reason+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, stdout, stderr := f.run("--local")
	if status != statusIncomplete || !strings.Contains(stdout, "x86-64-race-900: "+label+" is incomplete: "+reason) {
		t.Fatalf("exit %d, want %d naming %s's marker: %s%s", status, statusIncomplete, label, stdout, stderr)
	}
	if a, err := bep.ReadArtifact(filepath.Join(f.results, "x86-64-race-900-0000")); err != nil || a.Manifest.Origin.Local == nil {
		t.Errorf("the marked invocation's results do not validate with a local origin: %v", err)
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

func TestRunAuditCleansEachGroupBeforeRequiredWork(t *testing.T) {
	f := newRunFixture(t, nil)
	if status, stdout, stderr := f.run("--audit"); status != 0 {
		t.Fatalf("exit %d: %s%s", status, stdout, stderr)
	}
	for n, want := range map[int][]string{
		0: {"--host_jvm_args=-Xmx1g", "clean"},
		2: {"clean"},
	} {
		if got := f.args(t, n); !slices.Equal(got, want) {
			t.Errorf("audit clean %d got %q, want %q", n, got, want)
		}
	}
	for _, n := range []int{1, 3} {
		args := f.args(t, n)
		if slices.Index(args, "--config=audit") <= slices.Index(args, "--config=ci") || !slices.Contains(args, "--disk_cache=") {
			t.Errorf("required-work command %d lacks final audit overrides: %q", n, args)
		}
	}
	for _, token := range []string{"x86-64-race-900-0000", "x86-64-build-0000"} {
		if _, err := bep.ReadArtifact(filepath.Join(f.results, token)); err != nil {
			t.Errorf("audit lost %s's reports before the next clean: %v", token, err)
		}
	}
}

func TestRunAuditRefusesWorkAfterCleanFailure(t *testing.T) {
	f := newRunFixture(t, nil)
	if err := os.WriteFile(filepath.Join(f.state, "clean-exit"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, _, stderr := f.run("--audit"); status != 1 || !strings.Contains(stderr, "audit clean failed") {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	for n := range 2 {
		if !slices.Contains(f.args(t, n), "clean") {
			t.Fatal("required work ran after an unsuccessful clean")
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

// annotate gives command n build events in which the TestResult of label names its annotations,
// as Bazel 8.9.0 names them (annotationsOutput): test.outputs_manifest/ANNOTATIONS in the test's
// testlogs directory, the one its test.log is in. It makes that file's directory and answers its
// path, which the case writes. The native build events, which every other command publishes, name
// no annotations.
func (f runFixture) annotate(t *testing.T, n int, label string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.state, "native", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	var events []byte
	path := ""
	for _, line := range bytes.SplitAfter(raw, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			events = append(events, line...)
			continue
		}
		var event map[string]any
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.UseNumber()
		if err := dec.Decode(&event); err != nil {
			t.Fatal(err)
		}
		id, _ := event["id"].(map[string]any)
		result, _ := id["testResult"].(map[string]any)
		payload, _ := event["testResult"].(map[string]any)
		if result == nil || result["label"] != label || payload == nil {
			events = append(events, line...)
			continue
		}
		outputs, _ := payload["testActionOutput"].([]any)
		for _, output := range outputs {
			if ref, _ := output.(map[string]any); ref["name"] == "test.log" {
				uri, _ := ref["uri"].(string)
				path = filepath.Join(filepath.Dir(strings.TrimPrefix(uri, "file://")), "test.outputs_manifest", "ANNOTATIONS")
			}
		}
		payload["testActionOutput"] = append(outputs, map[string]any{"name": annotationsOutput, "uri": "file://" + path})
		data, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		events = append(append(events, data...), '\n')
	}
	if path == "" {
		t.Fatalf("the native build events hold no TestResult of %s with a test.log", label)
	}
	if err := os.WriteFile(filepath.Join(f.state, "bep."+strconv.Itoa(n)+".json"), events, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestRunRanksAFailureAboveAnIncompleteTargetAboveAPass: run reads the incomplete marker a target
// writes in its test annotations, from no list of targets and whatever its group's status, prints
// each incomplete target with its configuration and reason, and exits 1 where a group failed,
// else statusIncomplete where a target is incomplete, else 0. Another test's annotation beside
// the marker is no marker, and annotations the build events do not name are none: the testlogs
// directory holds the same file in every case.
func TestRunRanksAFailureAboveAnIncompleteTargetAboveAPass(t *testing.T) {
	const label, reason = "//:pass_test", "ShellCheck read no file: this run has no base (CI_COMPARISON_KIND=none)"
	for _, c := range []struct {
		name string
		// named says command 0's build events name label's annotations; failing is the command
		// whose Bazel exits 3, or -1.
		named   bool
		failing int
		want    int
	}{
		{"every group passes", false, -1, 0},
		{"an incomplete target beside passing groups", true, -1, statusIncomplete},
		{"a failed group beside an incomplete target", true, 1, 1},
		{"an incomplete target of the failed group", true, 0, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRunFixture(t, nil)
			path := f.annotate(t, 0, label)
			if !c.named {
				if err := os.Remove(filepath.Join(f.state, "bep.0.json")); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(path, []byte("another test's annotation\n"+incompleteMarker+" "+reason+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if c.failing >= 0 {
				if err := os.WriteFile(filepath.Join(f.state, "exit."+strconv.Itoa(c.failing)), []byte("3\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			status, stdout, stderr := f.run()
			if status != c.want {
				t.Fatalf("exit %d, want %d: %s%s", status, c.want, stdout, stderr)
			}
			var lines []string
			for line := range strings.Lines(stdout) {
				if strings.Contains(line, reason) {
					lines = append(lines, line)
				}
			}
			switch {
			case !c.named && len(lines) > 0:
				t.Errorf("run printed an incomplete target that no build event names:\n%s", strings.Join(lines, ""))
			case c.named && (len(lines) != 1 || !strings.Contains(lines[0], "x86-64-race-900") || !strings.Contains(lines[0], label)):
				t.Errorf("run printed %q, want one line naming x86-64-race-900, %s and its reason:\n%s", lines, label, stdout)
			}
			if _, err := os.Stat(filepath.Join(f.state, "args.1")); err != nil {
				t.Errorf("the build group did not run: %v", err)
			}
		})
	}
}

// TestRunCountsAnUnreadableMarkerAsACollectionFailure: annotations the build events name whose
// copy is no file, here a directory, are a collection failure, though Bundle collected the
// invocation whole: run exits 1, takes no incomplete target from them, and runs the later group.
func TestRunCountsAnUnreadableMarkerAsACollectionFailure(t *testing.T) {
	const reason = "a marker inside a directory"
	f := newRunFixture(t, nil)
	path := f.annotate(t, 0, "//:pass_test")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "incomplete.part"), []byte(incompleteMarker+" "+reason+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, stdout, stderr := f.run()
	if status != 1 || !strings.Contains(stderr, "x86-64-race-900 (collection failed)") {
		t.Fatalf("exit %d, want 1 for the race group's collection: %s%s", status, stdout, stderr)
	}
	if strings.Contains(stdout, reason) {
		t.Errorf("run took an incomplete target from annotations it could not read:\n%s", stdout)
	}
	if _, err := bep.ReadArtifact(filepath.Join(f.results, "x86-64-race-900-0000")); err != nil {
		t.Errorf("the race group's results do not validate, so the failure is not the marker's alone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.state, "args.1")); err != nil {
		t.Errorf("the build group did not run after the collection failure: %v", err)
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

func TestRunAuditDisablesEveryCacheAfterConfigurationFlags(t *testing.T) {
	g := group{Command: "test", Flags: []string{"--disk_cache=/warm", "--remote_accept_cached", "--cache_test_results=yes"}}
	args := groupCommand(g, true, "/root", "/labels", "/kept")
	for _, pair := range [][2]string{
		{"--disk_cache=/warm", "--disk_cache="},
		{"--remote_accept_cached", "--noremote_accept_cached"},
		{"--cache_test_results=yes", "--nocache_test_results"},
	} {
		if slices.Index(args, pair[1]) <= slices.Index(args, pair[0]) {
			t.Errorf("audit did not override %s after configuration flags: %q", pair[0], args)
		}
	}
}

func TestRunAuditRealCacheBypass(t *testing.T) {
	// bep.ReadArtifact refuses a non-regular file, and Bazel's runfiles are symlinks.
	base := filepath.Join(t.TempDir(), "repair-one")
	copyRunFixture(t, filepath.Join("..", "..", "testdata", "bazel", "repair-one"), base)
	read := func(parts ...string) *bep.Artifact {
		t.Helper()
		a, err := bep.ReadArtifact(filepath.Join(append([]string{base}, parts...)...))
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	gen := func(a *bep.Artifact) *execlog.Spawn {
		t.Helper()
		for i := range a.Log.Spawns {
			s := &a.Log.Spawns[i]
			if s.TargetLabel == "//:switch_gen" && s.Mnemonic == "Genrule" {
				return s
			}
		}
		return nil
	}
	warm := read("audit-warm", "results")
	local := read("audit-old-local", "results")
	disk := read("audit-old-disk", "results")
	warmGen := gen(warm)
	if warmGen == nil || warmGen.CacheHit || gen(local) != nil {
		t.Fatal("the old local control did not retain a previously executed build without a new spawn")
	}
	diskGen := gen(disk)
	if diskGen == nil || !diskGen.CacheHit || diskGen.Runner != "disk cache hit" {
		t.Fatal("the old disk control did not serve the stale build")
	}
	for _, a := range []*bep.Artifact{warm, local, disk} {
		if len(a.Stream.TestResults) != 1 || a.Stream.TestResults[0].Status != "PASSED" {
			t.Fatal("the old controls must falsely pass against the generated a output")
		}
	}
	key, err := warm.Log.InputKey(warmGen)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"build", "test"} {
		a := read("audit-fixed", "results", kind+"-0000")
		s := gen(a)
		if s == nil || s.CacheHit || s.ExitCode != 0 || !slices.Equal(s.Outputs, warmGen.Outputs) {
			t.Fatalf("fixed %s did not execute the same configured genrule output", kind)
		}
		if got, err := a.Log.InputKey(s); err != nil || got != key {
			t.Fatalf("fixed %s changed the genrule's input key: %s (%v), want %s", kind, got, err, key)
		}
		for _, spawn := range a.Log.Spawns {
			if spawn.CacheHit {
				t.Errorf("fixed %s read %s's cached result", kind, spawn.TargetLabel)
			}
		}
		if kind == "test" {
			if len(a.Stream.TestResults) != 1 || a.Stream.TestResults[0].Status != "FAILED" || a.Stream.TestResults[0].CachedLocally || a.Stream.TestResults[0].ExecutionInfo.CachedRemotely {
				t.Fatal("fixed audit did not execute and detect the undeclared change")
			}
			data, err := a.ReadReport(a.Stream.TestResults[0], 0)
			if err != nil || !bytes.Contains(data, []byte("\nb\n")) {
				t.Fatalf("the consuming test did not observe generated b: %q (%v)", data, err)
			}
		}
	}
}

func TestRunAuditRunnerResourcesAreLiveAndSeparate(t *testing.T) {
	f := newRunFixture(t, nil)
	log := filepath.Join(t.TempDir(), "live.log")
	diagnostics, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	defer diagnostics.Close()
	t.Setenv("FAKE_BAZEL_LIVE_LOG", log)
	var stdout bytes.Buffer
	status := runWith([]string{"run", "--plan", f.plan, "--job", "shard", "--entry", "x86-64-1",
		"--keep", f.keep, "--results", f.results, "--cache", f.cache, "--disk-cache", f.disk,
		"--root", f.root, "--bazel", f.bazel, "--audit"}, &stdout, diagnostics, deps{})
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if status != 0 {
		t.Fatalf("exit %d: %s", status, data)
	}
	if !bytes.Contains(data, []byte("runner resources")) || strings.Contains(stdout.String(), "runner resources") {
		t.Fatalf("resources must reach live stderr before groups, not stdout: stderr=%s stdout=%s", data, stdout.String())
	}
}

func TestRunAuditRunnerSamplesLifecycle(t *testing.T) {
	if runnerSampleInterval <= 0 || runnerSampleInterval > 30*time.Second {
		t.Fatalf("live sample interval %s is outside (0,30s]", runnerSampleInterval)
	}
	stop, ready := make(chan struct{}), make(chan struct{})
	ticks := make(chan time.Time)
	calls := make(chan int, 3)
	done := make(chan error, 1)
	wantErr := errors.New("a resource read failed")
	count := 0
	go func() {
		done <- runnerSamples(stop, ticks, func() error {
			count++
			calls <- count
			if count == 1 {
				return wantErr
			}
			return nil
		}, ready)
	}()
	<-ready
	if n := <-calls; n != 1 {
		t.Fatalf("first live sample was %d", n)
	}
	ticks <- time.Now()
	if n := <-calls; n != 2 {
		t.Fatalf("sampling did not continue after the read failure: %d", n)
	}
	close(stop)
	if err := <-done; !errors.Is(err, wantErr) {
		t.Fatalf("sampling hid its failure at shutdown: %v", err)
	}
	if count != 2 {
		t.Fatalf("sampler did not join before completion: %d reads", count)
	}
}

func TestRunAuditRunnerSampleReadAndWriteFailures(t *testing.T) {
	if kib, err := availableMemoryKiB([]byte("MemFree: 1 kB\nMemAvailable: 2048 kB\n")); err != nil || kib != 2048 {
		t.Fatalf("available memory %d (%v), want 2048 KiB, not MemFree", kib, err)
	}
	for _, data := range []string{"MemFree: 1 kB\n", "MemAvailable: invalid kB\n", "MemAvailable: 1024 MB\n"} {
		if _, err := availableMemoryKiB([]byte(data)); err == nil {
			t.Errorf("invalid or absent memory reading accepted: %q", data)
		}
	}
	var log bytes.Buffer
	if err := sampleRunnerResources(filepath.Join(t.TempDir(), "absent"), &log); err == nil || !strings.Contains(log.String(), "disk_available_kib=unknown") {
		t.Fatalf("a failed disk reading was hidden or recorded as zero: %v, %s", err, log.String())
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "closed.log"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := sampleRunnerResources(t.TempDir(), f); err == nil {
		t.Fatal("a failed live-log write was hidden")
	}
}

func TestRunCacheCollectionFailureKeepsResultsAndRunsLaterGroups(t *testing.T) {
	f := newRunFixture(t, nil)
	t.Setenv("GITHUB_EVENT_NAME", "merge_group")
	if err := os.WriteFile(f.cache, []byte("occupied\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	want, err := bep.ReadFile(filepath.Join(f.state, "native", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	status, stdout, stderr := f.run()
	if status != 1 || !strings.Contains(stderr, "cache collection") || strings.Count(stderr, "(collection failed)") < 2 {
		t.Fatalf("exit %d, want both cache collection failures:\n%s%s", status, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(f.state, "args.1")); err != nil {
		t.Fatal("cache failure skipped the later group")
	}
	for _, token := range []string{"x86-64-race-900-0000", "x86-64-build-0000"} {
		a, err := bep.ReadArtifact(filepath.Join(f.results, token))
		if err != nil {
			t.Fatalf("cache failure lost %s's validated results: %v", token, err)
		}
		if a.Manifest.Origin.BazelUUID != want.Started.UUID || !reflect.DeepEqual(a.Stream.TestResults, want.TestResults) {
			t.Errorf("%s retained native results:\n%+v\nwant source invocation %s:\n%+v", token, a.Stream.TestResults, want.Started.UUID, want.TestResults)
		}
		for _, r := range want.TestResults {
			for output, ref := range r.Outputs {
				if ref.Kind != bep.FileURI {
					t.Fatalf("source %s report %d is not the fixture's file URI: %+v", r.ID.Label, output, ref)
				}
				source := strings.TrimPrefix(ref.URI, "file://")
				expected, err := os.ReadFile(source)
				if err != nil {
					t.Fatal(err)
				}
				got, err := a.ReadReport(r, output)
				if err != nil || !bytes.Equal(got, expected) {
					t.Errorf("%s retained %s result %+v report %d differs from source %s: %v", token, r.ID.Label, r.ID, output, source, err)
				}
			}
		}
	}
	if _, err := os.Stat(f.disk + ".collected.json"); !os.IsNotExist(err) {
		t.Errorf("failed cache output advanced the record: %v", err)
	}
}
