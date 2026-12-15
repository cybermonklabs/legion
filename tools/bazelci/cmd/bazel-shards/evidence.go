package main

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

// evidenceMargin is the time the bazel-test step keeps after the evidence attempt, for keeping the
// test logs and uploading the leg's artifact.
const evidenceMargin = 2 * time.Minute

// evidenceAttempt is the flaky-test record's evidence attempt (docs/testing/the-flaky-test-record.md).
// After a group's invocation whose tests failed, it runs those test targets once more in a second
// invocation, into dir/evidence, with the group's own flags and the plan's evidence flags
// (--nocache_test_results --noremote_upload_local_results): their spawns have the first
// invocation's input keys, and no result of them is read from or written to a cache. A pass there
// at a failure's key is evidence that the test is flaky at that key; it never changes the group's
// verdict, which the first invocation decided, and no later run is served it.
//
// It runs only where the failed targets' own measured time fits before deadline: the bazel-test
// step's limit, counted from the start of `bazel-shards run` rather than from the step's or the
// job's own start, less evidenceMargin. The time the job spent before `bazel-shards run` started is
// not subtracted, so the bound is an estimate; the targets' measured time and the margin absorb
// most of the difference.
//
// Bazel writes the second invocation's test logs over the first's, so it first keeps every test
// log directory of the targets it reruns in dir/testlogs, where the bazel-test action keeps each
// other target's, and afterwards keeps the second invocation's own in dir/evidence/testlogs.
func evidenceAttempt(g group, root, dir, bazel string, identity []byte, env []string, deadline time.Time, stdout, stderr io.Writer) error {
	stream, err := bep.ReadFile(filepath.Join(dir, "bep.json"))
	if err != nil {
		return err
	}
	var labels []string
	var need time.Duration
	for _, r := range stream.TestResults {
		if r.Status == "FAILED" || r.Status == "TIMEOUT" {
			labels = append(labels, r.ID.Label)
			need += r.Duration
		}
	}
	slices.Sort(labels)
	labels = slices.Compact(labels)
	if len(labels) == 0 {
		return nil
	}
	if left := time.Until(deadline); need > left {
		fmt.Fprintf(stdout, "bazel-shards: %s: no evidence attempt: its %d failed test targets took %s, and the step has %s left for it\n",
			g.Configuration, len(labels), need.Round(time.Second), max(left, 0).Round(time.Second))
		return nil
	}
	if err := keepTestLogs(stream, labels, filepath.Join(dir, "testlogs")); err != nil {
		return err
	}
	evidence := filepath.Join(dir, "evidence")
	if err := os.MkdirAll(evidence, 0o755); err != nil {
		return err
	}
	targets := filepath.Join(evidence, "targets.txt")
	if err := os.WriteFile(targets, []byte(strings.Join(labels, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(evidence, "invocation.json"), identity, 0o644); err != nil {
		return err
	}
	attempt := g
	attempt.Flags = append(slices.Clone(g.Flags), g.Evidence...)
	command := groupCommand(attempt, root, targets, evidence)
	fmt.Fprintf(stdout, "bazel-shards: %s: the evidence attempt over %d failed test targets: %s %s\n", g.Configuration, len(labels), bazel, strings.Join(command, " "))
	cmd := exec.Command(bazel, command...)
	cmd.Dir = root
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// A test that fails again exits non-zero, as evidence, not as an error of the attempt.
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(stdout, "bazel-shards: %s: the evidence attempt ended with %v; the group's verdict stands\n", g.Configuration, err)
	}
	second, err := bep.ReadFile(filepath.Join(evidence, "bep.json"))
	if err != nil {
		fmt.Fprintf(stdout, "bazel-shards: %s: the evidence attempt's build events cannot be read, so its test logs are not kept: %v\n", g.Configuration, err)
		return nil
	}
	return keepTestLogs(second, labels, filepath.Join(evidence, "testlogs"))
}

// keepTestLogs copies the test log directory of each result of stream whose label is among labels,
// a sorted list, into the same path under into.
func keepTestLogs(stream *bep.Stream, labels []string, into string) error {
	for _, r := range stream.TestResults {
		if _, rerun := slices.BinarySearch(labels, r.ID.Label); !rerun {
			continue
		}
		for _, output := range r.Outputs {
			if output.Name != "test.log" {
				continue
			}
			uri, err := url.Parse(output.URI)
			if output.Kind != bep.FileURI || err != nil || uri.Scheme != "file" {
				return fmt.Errorf("evidence attempt: the test log of %s is no file URI", r.ID.Label)
			}
			source := filepath.Dir(uri.Path)
			_, relative, ok := strings.Cut(source, "/testlogs/")
			if !ok {
				return fmt.Errorf("evidence attempt: the test log %s of %s is under no testlogs directory", uri.Path, r.ID.Label)
			}
			kept := filepath.Join(into, relative)
			if err := os.MkdirAll(kept, 0o755); err != nil {
				return err
			}
			if out, err := exec.Command("cp", "-RL", "--", source+"/.", kept+"/").CombinedOutput(); err != nil {
				return fmt.Errorf("evidence attempt: keeping %s: %w: %s", source, err, out)
			}
		}
	}
	return nil
}
