package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

// The command line of bep.Bundle writes a pair the uploader reads: a results directory that
// validates, with the origin its flags give, and a cache directory whose invocation-id.txt holds
// the results' Bazel UUID. The collector's own behaviour, the cache entries it copies among it, is
// bep's tests'.
func TestBundleWritesThePairedArtifacts(t *testing.T) {
	shape := testdata("bazel", "cold")
	dir := t.TempDir()
	copyDir(t, filepath.Join(shape, "testlogs"), filepath.Join(dir, "testlogs"))
	stream, err := bep.ReadFile(filepath.Join(shape, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	root := ""
	for _, r := range stream.TestResults {
		for _, o := range r.Outputs {
			if before, _, ok := strings.Cut(o.URI, "/testlogs/"); ok && root == "" {
				root = before + "/testlogs/"
			}
		}
	}
	data, err := os.ReadFile(filepath.Join(shape, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte(root), []byte("file://"+filepath.Join(dir, "testlogs")+"/"))
	if err := os.WriteFile(filepath.Join(dir, "bep.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	results, cache := filepath.Join(dir, "out", "results"), filepath.Join(dir, "out", "cache")
	var out bytes.Buffer
	status := execute(context.Background(), []string{
		"bundle", "--bep", filepath.Join(dir, "bep.json"), "--exec-log", filepath.Join(shape, "execution-log.binpb.zst"),
		"--disk-cache", filepath.Join(shape, "disk-cache"), "--results", results, "--cache", cache,
		"--repository", testRepo, "--head-sha", strings.Repeat("a", 40), "--event", "pull_request", "--run-id", "7", "--attempt", "1",
		"--job", "shard-x64-0", "--invocation", "ci-0000", "--architecture", "x64", "--command", "test",
	}, &out, &out)
	if status != 0 {
		t.Fatalf("bazel-cache bundle exited %d:\n%s", status, out.String())
	}
	a, err := bep.ReadArtifact(results)
	if err != nil {
		t.Fatalf("the results directory does not validate: %v", err)
	}
	if a.Manifest.Origin.RunID != 7 || a.Manifest.Origin.Job != "shard-x64-0" || a.Manifest.Origin.Invocation != "ci-0000" {
		t.Errorf("the manifest's origin is %+v", a.Manifest.Origin)
	}
	id, err := os.ReadFile(filepath.Join(cache, "invocation-id.txt"))
	if err != nil || string(id) != a.Manifest.Origin.BazelUUID+"\n" {
		t.Errorf("invocation-id.txt holds %q (%v), want the results' UUID %s and a newline", id, err, a.Manifest.Origin.BazelUUID)
	}
}

// A bundle that names no flag it needs is a usage error, and exits 2 as the program's other usage
// errors do; it writes nothing.
func TestBundleRefusesAMissingFlagAsAUsageError(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	status := execute(context.Background(), []string{"bundle", "--bep", filepath.Join(dir, "bep.json"), "--results", filepath.Join(dir, "results")}, &out, &out)
	if status != 2 {
		t.Errorf("bazel-cache bundle exited %d, want 2:\n%s", status, out.String())
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("the bundle wrote %v (%v)", entries, err)
	}
}

// TestCollectorCommandProcess runs the real command implementation for the shell collector.
// Every child selects only this test with -test.run, so a missing TestMain cannot recurse.
func TestCollectorCommandProcess(t *testing.T) {
	if os.Getenv("LEGION_COLLECTOR_COMMAND_PROCESS") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Exit(execute(context.Background(), os.Args[i+1:], os.Stdout, os.Stderr))
		}
	}
	t.Fatal("collector command child has no argument separator")
}

// collectorNative makes the native pair and the reports a captured invocation names available
// where collect.sh reads them. Only the file:// source paths move; the UUID and the compact log
// remain the captured invocation's, including its failure verdict.
func collectorNative(t *testing.T, set, name, into string) {
	t.Helper()
	a := fixture(t, set, name)
	data, err := os.ReadFile(filepath.Join(a.Dir, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range a.Manifest.Directories {
		if d.Source == "" {
			continue
		}
		dst := filepath.Join(into, d.Path)
		copyDir(t, filepath.Join(a.Dir, d.Path), dst)
		data = bytes.ReplaceAll(data, []byte("file://"+d.Source+"/"), []byte("file://"+dst+"/"))
	}
	if err := os.MkdirAll(into, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(into, "bep.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(filepath.Join(a.Dir, "execution-log.binpb.zst"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(into, "execution-log.binpb.zst"), log, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCollectInvocationKeepsEachPairAndFailure(t *testing.T) {
	tmp := t.TempDir()
	native := filepath.Join(tmp, "native")
	t.Setenv("RUNNER_TEMP", tmp)
	t.Setenv("RUNNER_ARCH", "X64")
	t.Setenv("LEGION_BAZEL_RUNNER", "daemon-go-legs-1234")
	t.Setenv("LEGION_BAZEL_DISK_CACHE", "")
	t.Setenv("GITHUB_REPOSITORY", testRepo)
	t.Setenv("GITHUB_SHA", strings.Repeat("a", 40))
	t.Setenv("GITHUB_EVENT_NAME", "pull_request")
	// A run ID past 2^32, as GitHub's are now: the manifest must hold it exactly.
	t.Setenv("GITHUB_RUN_ID", "47573041552")
	t.Setenv("GITHUB_RUN_ATTEMPT", "2")
	output := filepath.Join(tmp, "outputs")
	t.Setenv("GITHUB_OUTPUT", output)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	collector := filepath.Join(tmp, "bazel-ci-bin", "bazel-cache")
	if err := os.MkdirAll(filepath.Dir(collector), 0o755); err != nil {
		t.Fatal(err)
	}
	// This wrapper runs the real bundle command through the package's already-built test binary.
	body := fmt.Sprintf("#!/usr/bin/env bash\nexec %q -test.run=^TestCollectorCommandProcess$ -- \"$@\"\n", binary)
	if err := os.WriteFile(collector, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".github", "actions", "bazel-test", "invocation", "collect.sh"))
	if err != nil {
		t.Fatal(err)
	}
	collect := func(wantSuccess bool) map[string]string {
		t.Helper()
		if err := os.WriteFile(output, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", script, native, "test")
		cmd.Env = append(os.Environ(), "LEGION_COLLECTOR_COMMAND_PROCESS=1")
		log, err := cmd.CombinedOutput()
		if (err == nil) != wantSuccess {
			t.Fatalf("collect.sh: %v\n%s", err, log)
		}
		data, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]string{}
		for _, line := range strings.Split(string(data), "\n") {
			if key, value, ok := strings.Cut(line, "="); ok {
				values[key] = value
			}
		}
		return values
	}
	if got := collect(true); len(got) != 0 {
		t.Fatalf("a skipped invocation published %v", got)
	}
	collectorNative(t, artifacts, "executed", native)
	first := collect(true)
	if first["token"] != "daemon-go-legs-1234-0000" {
		t.Fatalf("first pair identity: %v", first)
	}
	firstDir := filepath.Join(first["results"], "ci-0000")
	firstArtifact, err := bep.ReadArtifact(firstDir)
	if err != nil {
		t.Fatal(err)
	}
	firstUUID := firstArtifact.Manifest.Origin.BazelUUID
	// The next invocation replaces the original native files and fails. The earlier pair must
	// still validate unchanged, and the new pair must retain the failed invocation's own UUID.
	collectorNative(t, uploads, "flip-fail", native)
	second := collect(true)
	if second["token"] != "daemon-go-legs-1234-0001" {
		t.Fatalf("second pair identity: %v", second)
	}
	secondArtifact, err := bep.ReadArtifact(filepath.Join(second["results"], "ci-0001"))
	if err != nil {
		t.Fatal(err)
	}
	origin := secondArtifact.Manifest.Origin
	if origin.Job != second["token"] || origin.RunID != 47573041552 || origin.Attempt != 2 || origin.Repository != testRepo || origin.BazelUUID == firstUUID {
		t.Fatalf("second invocation origin: %+v", origin)
	}
	failed := false
	for _, test := range analyze(secondArtifact).tests {
		failed = failed || test.failed
	}
	if !failed {
		t.Fatal("the failed capture's bundle lost its failure")
	}
	for _, pair := range []map[string]string{first, second} {
		entries, err := os.ReadDir(pair["results"])
		if err != nil || len(entries) != 1 {
			t.Fatalf("results entries: %v (%v)", entries, err)
		}
		a, err := bep.ReadArtifact(filepath.Join(pair["results"], entries[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		id, err := os.ReadFile(filepath.Join(pair["cache"], entries[0].Name(), "invocation-id.txt"))
		if err != nil || string(id) != a.Manifest.Origin.BazelUUID+"\n" {
			t.Fatalf("unmatched invocation pair: %q (%v)", id, err)
		}
	}
	// A native pair from different invocations produces no upload outputs, rather than lending
	// one invocation's compact log or cache identity to another.
	log, err := os.ReadFile(filepath.Join(firstDir, "execution-log.binpb.zst"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(native, "execution-log.binpb.zst"), log, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := collect(false); len(got) != 0 {
		t.Fatalf("a mismatched pair published %v", got)
	}
}
