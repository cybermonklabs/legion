package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The execroot the captured shapes of tools/bazelci/testdata/bazel name in their test log URIs.
const capturedExecroot = "/legion/scratch/tmp/infra-7803/bazel-root/24ae75e2f8df1fcca995afb2f0da922f/execroot/_main"

// evidenceFixture writes a captured shape's build events into a group directory, with its test log
// URIs moved under execroot, and a Bazel stub that records its arguments to args.txt and, as Bazel
// does, writes its own test log over the first invocation's and its build events to the file its
// --build_event_json_file names.
func evidenceFixture(t *testing.T, shape string) (dir, execroot, bazel string) {
	t.Helper()
	root := t.TempDir()
	dir, execroot = filepath.Join(root, "group"), filepath.Join(root, "execroot")
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "bazel", shape, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	events := bytes.ReplaceAll(raw, []byte(capturedExecroot), []byte(execroot))
	if err := os.WriteFile(filepath.Join(dir, "bep.json"), events, 0o644); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(root, "second-bep.json")
	if err := os.WriteFile(second, events, 0o644); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(execroot, "bazel-out", "k8-fastbuild", "testlogs", "fail_test", "test.log")
	if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte("the first invocation's failure\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bazel = filepath.Join(root, "bazel")
	stub := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + filepath.Join(root, "args.txt") + "\nprintf 'the evidence attempt\\n' > " + log +
		"\nfor a in \"$@\"; do case \"$a\" in --build_event_json_file=*) cp " + second + " \"${a#--build_event_json_file=}\";; esac; done\nexit 3\n"
	if err := os.WriteFile(bazel, []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, execroot, bazel
}

func TestTheEvidenceAttemptRerunsTheFailedTestsUncachedAndKeepsTheirFirstLogs(t *testing.T) {
	dir, _, bazel := evidenceFixture(t, "failure")
	g := group{Configuration: "example", Command: "test", Flags: []string{"--test_timeout=60"}, Evidence: []string{"--nocache_test_results", "--noremote_upload_local_results"}}
	identity := []byte(`{"head":"h","run_id":"42"}`)
	var out, errBuf bytes.Buffer
	if err := evidenceAttempt(g, filepath.Dir(dir), dir, bazel, identity, os.Environ(), time.Now().Add(time.Hour), &out, &errBuf); err != nil {
		t.Fatalf("%v: %s", err, errBuf.String())
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(dir), "args.txt"))
	if err != nil {
		t.Fatalf("%v; output %q", err, out.String())
	}
	args := strings.Split(strings.TrimSpace(string(raw)), "\n")
	evidence := filepath.Join(dir, "evidence")
	for _, want := range [][]string{
		{"test", "--config=ci", "--test_timeout=60", "--nocache_test_results", "--noremote_upload_local_results"},
		{"--build_event_json_file=" + filepath.Join(evidence, "bep.json")},
		{"--execution_log_compact_file=" + filepath.Join(evidence, "execution-log.binpb.zst")},
		{"--target_pattern_file=" + filepath.Join(evidence, "targets.txt")},
	} {
		if i := slices.Index(args, want[0]); i < 0 || !slices.Equal(args[i:min(i+len(want), len(args))], want) {
			t.Errorf("arguments %q: want %q in order", args, want)
		}
	}
	for name, want := range map[string]string{
		filepath.Join(evidence, "targets.txt"):                 "//:fail_test\n",
		filepath.Join(evidence, "invocation.json"):             string(identity),
		filepath.Join(dir, "testlogs/fail_test/test.log"):      "the first invocation's failure\n",
		filepath.Join(evidence, "testlogs/fail_test/test.log"): "the evidence attempt\n",
	} {
		if got, err := os.ReadFile(name); err != nil || string(got) != want {
			t.Errorf("%s: %q, %v; want %q", name, got, err, want)
		}
	}
	if !strings.Contains(out.String(), "the group's verdict stands") {
		t.Errorf("output %q: want the attempt's own failure reported as no error", out.String())
	}
}

func TestNoEvidenceAttemptStartsThatTheStepHasNoTimeFor(t *testing.T) {
	dir, _, bazel := evidenceFixture(t, "failure")
	g := group{Configuration: "example", Command: "test", Evidence: []string{"--nocache_test_results", "--noremote_upload_local_results"}}
	var out, errBuf bytes.Buffer
	// The failed test took longer than the second the step has left.
	if err := evidenceAttempt(g, filepath.Dir(dir), dir, bazel, nil, os.Environ(), time.Now().Add(time.Millisecond), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "args.txt")); !os.IsNotExist(err) || !strings.Contains(out.String(), "no evidence attempt") {
		t.Errorf("Bazel ran (%v), output %q; want no second invocation and the reason", err, out.String())
	}
}

func TestNoEvidenceAttemptFollowsAGroupWithNoFailedTest(t *testing.T) {
	dir, _, bazel := evidenceFixture(t, "cold")
	var out, errBuf bytes.Buffer
	if err := evidenceAttempt(group{Command: "test", Evidence: []string{"--nocache_test_results"}}, filepath.Dir(dir), dir, bazel, nil, nil, time.Now().Add(time.Hour), &out, &errBuf); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "args.txt")); !os.IsNotExist(err) {
		t.Errorf("Bazel ran (%v), want no second invocation", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "evidence")); !os.IsNotExist(err) {
		t.Errorf("evidence directory exists (%v), want none", err)
	}
}
