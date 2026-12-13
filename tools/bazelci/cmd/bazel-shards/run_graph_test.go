package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/configurations"
)

func graphRunnerFixture(t *testing.T, mode string) (string, string, string, []string) {
	t.Helper()
	root := t.TempDir()
	for _, directory := range []string{"bazel", ".github/scripts"} {
		if err := os.MkdirAll(filepath.Join(root, directory), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"graph-records.sh", "graph_records.bzl", "bazel_patterns.py"} {
		body, err := os.ReadFile(filepath.Join("../../../../bazel", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "bazel", name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checker := `#!/usr/bin/env bash
set -euo pipefail
[ -z "${GRAPH_AUDIT_RECORDS+x}" ] && [ -z "${GRAPH_AUDIT_HEAD+x}" ]
[ "$GRAPH_FIXTURE_MODE" != prepare-timeout ] || sleep 30
python3 bazel/bazel_patterns.py query -- '//...'
[ "$GRAPH_FIXTURE_MODE" != budget ] || sleep 2
`
	if err := os.WriteFile(filepath.Join(root, ".github/scripts/check-image-trigger-paths.sh"), []byte(checker), 0o755); err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	git, err = filepath.Abs(git)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	wrapper := `#!/usr/bin/env python3
import os,sys,time
from pathlib import Path
assert 'GRAPH_AUDIT_RECORDS' not in os.environ and 'GRAPH_AUDIT_HEAD' not in os.environ
if Path(os.environ['GRAPH_FIXTURE_READY']).exists():
    if os.environ['GRAPH_FIXTURE_MODE'] in ('verify-timeout', 'budget'):
        time.sleep(30)
    if os.environ['GRAPH_FIXTURE_MODE'] == 'verify-failure':
        sys.exit(1)
os.execv(os.environ['GRAPH_FIXTURE_GIT'], [os.environ['GRAPH_FIXTURE_GIT'], *sys.argv[1:]])
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	fixture := "cold"
	if strings.HasPrefix(mode, "fail-") {
		fixture, mode = "failure", strings.TrimPrefix(mode, "fail-")
	}
	bep, err := filepath.Abs(filepath.Join("../../testdata/bazel", fixture, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	producer := filepath.Join(bin, "bazel")
	body := `#!/usr/bin/env python3
import json,os,sys,time
from pathlib import Path
args = sys.argv[1:]
if args[0] == 'query':
    assert 'GRAPH_AUDIT_RECORDS' not in os.environ and 'GRAPH_AUDIT_HEAD' not in os.environ
    print('//:pass_test')
    sys.exit(0)
assert args[:2] == ['test', '--config=ci'], args
records = Path(os.environ['GRAPH_AUDIT_RECORDS'])
assert [p.name for p in records.iterdir()] == ['check_image_trigger_paths']
assert len(list((records / 'check_image_trigger_paths').iterdir())) == 2
assert os.environ['GRAPH_AUDIT_HEAD'] == os.environ['GRAPH_FIXTURE_HEAD']
assert not any('GRAPH_AUDIT_' in a or str(records) in a for a in args)
def argument(name):
    return next(a.split('=', 1)[1] for a in args if a.startswith(name + '='))
bep = Path(argument('--build_event_json_file'))
original = bep.stat()
assert original.st_size == 0
bep.write_bytes(Path(os.environ['GRAPH_FIXTURE_BEP']).read_bytes())
assert bep.stat().st_ino == original.st_ino
Path(argument('--execution_log_compact_file')).write_bytes(b'compact')
for arg in args:
    if arg.startswith('--profile='):
        Path(arg.split('=', 1)[1]).write_bytes(b'profile')
Path(os.environ['GRAPH_FIXTURE_READY']).write_text(json.dumps({'pid': os.getpid(), 'env': dict(os.environ), 'argv': args}))
if os.environ['GRAPH_FIXTURE_MODE'] == 'budget':
    time.sleep(2)
if os.environ['GRAPH_FIXTURE_MODE'] == 'native-timeout':
    time.sleep(30)
if os.environ['GRAPH_FIXTURE_MODE'] == 'evidence-failure':
    (bep.parent / 'native.exit').mkdir()
if os.environ['GRAPH_FIXTURE_MODE'] == 'gate-evidence-failure':
    (bep.parent / 'verify.log').mkdir()
if os.environ['GRAPH_FIXTURE_MODE'] == 'edit':
    Path('.github/scripts/check-image-trigger-paths.sh').write_text('changed')
`
	if err := os.WriteFile(producer, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	environment := []string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(), "PYTHONDONTWRITEBYTECODE=1",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid",
		"GRAPH_FIXTURE_GIT=" + git, "GRAPH_FIXTURE_MODE=" + mode, "GRAPH_FIXTURE_BEP=" + bep,
		"GRAPH_FIXTURE_READY=" + filepath.Join(bin, "native-ready"),
	}
	for _, args := range [][]string{{"init", "--quiet"}, {"add", "."}, {"commit", "--quiet", "-m", "fixture"}} {
		command := exec.Command(git, args...)
		command.Dir, command.Env = root, environment
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git fixture: %v: %s", err, output)
		}
	}
	command := exec.Command(git, "rev-parse", "HEAD")
	command.Dir, command.Env = root, environment
	head, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	identity := strings.TrimSpace(string(head))
	return root, identity, producer, append(environment, "GRAPH_FIXTURE_HEAD="+identity,
		"GRAPH_AUDIT_RECORDS=caller-must-not-bind", "GRAPH_AUDIT_HEAD=caller-must-not-bind")
}

func TestRunGraphPreparationBindsOnlyItsNativeProducer(t *testing.T) {
	root, head, producer, environment := graphRunnerFixture(t, "pass")
	dir := t.TempDir()
	g := group{Command: "test", Labels: []string{"//:pass_test"}, GraphAudit: &configurations.GraphAudit{Checker: "check_image_trigger_paths", TimeoutSeconds: 10}}
	state, err := executeGroup(t.Context(), &shardPlan{Head: head}, entry{}, g, "digest", root, dir, dir, producer, followReader(t), environment, true, true, io.Discard, io.Discard)
	if state != 0 || err != nil {
		t.Fatalf("graph invocation: state=%d err=%v", state, err)
	}
	for _, phase := range []string{"prepare", "native", "verify"} {
		body, err := os.ReadFile(filepath.Join(dir, phase+".exit"))
		if err != nil || string(body) != "0\n" {
			t.Fatalf("%s phase exit=%q error=%v", phase, body, err)
		}
	}
	before, err := os.ReadFile(filepath.Join(dir, "invocation.json"))
	if err != nil {
		t.Fatal(err)
	}
	var identity invocationIdentity
	if err := json.Unmarshal(before, &identity); err != nil || identity.PlanSHA256 != "digest" || identity.Head != head {
		t.Fatalf("graph provenance=%s error=%v", before, err)
	}
	if state, err := executeGroup(t.Context(), &shardPlan{Head: head}, entry{}, g, "digest", root, dir, dir, producer, followReader(t), environment, true, true, io.Discard, io.Discard); state != statusIncomplete || err == nil {
		t.Fatalf("used graph publication was overwritten: state=%d error=%v", state, err)
	}
	after, err := os.ReadFile(filepath.Join(dir, "invocation.json"))
	if err != nil || !slices.Equal(before, after) {
		t.Fatal("refused reuse changed the original invocation evidence")
	}
}

func TestRunGraphFailureOutranksGateEvidenceAndDeadline(t *testing.T) {
	for _, mode := range []string{"pass", "edit", "verify-failure", "evidence-failure", "gate-evidence-failure", "prepare-timeout", "native-timeout", "verify-timeout", "budget"} {
		for _, failed := range []bool{false, true} {
			t.Run(mode+"/"+map[bool]string{false: "pass", true: "fail"}[failed], func(t *testing.T) {
				fixtureMode := mode
				if failed {
					fixtureMode = "fail-" + mode
				}
				root, head, producer, environment := graphRunnerFixture(t, fixtureMode)
				dir := t.TempDir()
				label := "//:pass_test"
				if failed {
					label = "//:fail_test"
				}
				seconds := 10
				if strings.HasSuffix(mode, "timeout") {
					seconds = 3
				} else if mode == "budget" {
					seconds = 6
				}
				g := group{Command: "test", Labels: []string{label}, GraphAudit: &configurations.GraphAudit{Checker: "check_image_trigger_paths", TimeoutSeconds: seconds}}
				started := time.Now()
				state, err := executeGroup(t.Context(), &shardPlan{Head: head}, entry{}, g, "digest", root, dir, dir, producer, followReader(t), environment, true, true, io.Discard, io.Discard)
				want := statusIncomplete
				if failed && mode != "prepare-timeout" {
					want = 1
				} else if mode == "pass" {
					want = 0
				}
				if state != want {
					t.Fatalf("state=%d want=%d error=%v", state, want, err)
				}
				if strings.HasSuffix(mode, "timeout") || mode == "budget" {
					if elapsed := time.Since(started); elapsed > 8*time.Second {
						t.Fatalf("combined deadline restarted between phases: %s", elapsed)
					}
				}
				if mode == "prepare-timeout" {
					if _, err := os.Stat(filepath.Join(dir, "bep.json")); !os.IsNotExist(err) {
						t.Fatal("native producer started after incomplete preparation")
					}
				} else if _, err := os.Stat(filepath.Join(dir, "verify.exit")); err != nil {
					t.Fatalf("final gate left no phase evidence: %v", err)
				}
			})
		}
	}
}

func TestRunGraphOuterCancellationCanEndTheCombinedBoundSooner(t *testing.T) {
	root, head, producer, environment := graphRunnerFixture(t, "prepare-timeout")
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	g := group{Command: "test", Labels: []string{"//:pass_test"}, GraphAudit: &configurations.GraphAudit{Checker: "check_image_trigger_paths", TimeoutSeconds: 600}}
	state, err := executeGroup(ctx, &shardPlan{Head: head}, entry{}, g, "digest", root, dir, dir, producer, followReader(t), environment, false, true, io.Discard, io.Discard)
	if state != statusIncomplete || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("outer cancellation was replaced by graph clock: state=%d error=%v", state, err)
	}
}

func TestRunLocalRefusesMismatchedGraphProjection(t *testing.T) {
	g := group{GraphAudit: &configurations.GraphAudit{Checker: "test_inventory", TimeoutSeconds: 120}}
	call := localInvocation{Env: map[string]string{"PATH": os.Getenv("PATH")}, GraphAudit: &configurations.GraphAudit{Checker: "test_inventory", TimeoutSeconds: 600}}
	if _, err := call.environment(g, t.TempDir()); err == nil {
		t.Fatal("local invocation silently replaced the shared combined bound")
	}
}

func TestRunGraphInvalidHeadCannotReachNativeProducer(t *testing.T) {
	root, _, producer, environment := graphRunnerFixture(t, "pass")
	dir := t.TempDir()
	g := group{Command: "test", Labels: []string{"//:pass_test"}, GraphAudit: &configurations.GraphAudit{Checker: "check_image_trigger_paths"}}
	state, err := executeGroup(t.Context(), &shardPlan{Head: testHead}, entry{}, g, "digest", root, dir, dir, producer, followReader(t), environment, false, true, io.Discard, io.Discard)
	if state != statusIncomplete || err == nil {
		t.Fatalf("wrong source HEAD became a native verdict: state=%d error=%v", state, err)
	}
	exit, err := os.ReadFile(filepath.Join(dir, "prepare.exit"))
	if err != nil || string(exit) != "4\n" {
		t.Fatalf("preparation refusal exit=%q error=%v", exit, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "bep.json")); !os.IsNotExist(err) {
		t.Fatal("incomplete preparation started native Bazel")
	}
}

func TestRunGraphUnrecordableNativeFailureSurvivesFinalGateTimeout(t *testing.T) {
	root, head, producer, environment := graphRunnerFixture(t, "fail-verify-timeout")
	actual := followReader(t)
	t.Setenv("GRAPH_FIXTURE_NATIVE_READER", actual)
	reader := filepath.Join(t.TempDir(), "reader")
	body := `#!/usr/bin/env bash
args=()
while [ "$#" -gt 0 ]; do
  if [ "$1" = --failure-marker ]; then
    args+=("$1" /dev/full)
    shift 2
  else
    args+=("$1")
    shift
  fi
done
exec "$GRAPH_FIXTURE_NATIVE_READER" "${args[@]}"
`
	if err := os.WriteFile(reader, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	g := group{Command: "test", Labels: []string{"//:fail_test"}, GraphAudit: &configurations.GraphAudit{Checker: "check_image_trigger_paths", TimeoutSeconds: 3}}
	state, err := executeGroup(t.Context(), &shardPlan{Head: head}, entry{}, g, "digest", root, dir, dir, producer, reader, environment, false, true, io.Discard, io.Discard)
	if state != 1 || err == nil || !strings.Contains(err.Error(), "exit 3") || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unrecordable native failure lost to final timeout: state=%d error=%v", state, err)
	}
	exit, err := os.ReadFile(filepath.Join(dir, "native.exit"))
	if err != nil || string(exit) != "0\n" {
		t.Fatalf("native producer status was replaced by a phase or follower status: %q %v", exit, err)
	}
}
