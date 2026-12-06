package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

// The command line of bep.Bundle writes a pair the uploader reads: a results directory that
// validates and a cache directory with the results' Bazel UUID and the disk cache's entries. The
// collector's own behaviour is bep's tests'.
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
	if entries, err := os.ReadDir(filepath.Join(cache, "bazel-new", "ac")); err != nil || len(entries) == 0 {
		t.Errorf("the cache directory holds no bazel-new/ac/ (%v)", err)
	}
	if !strings.Contains(out.String(), "bundled invocation "+a.Manifest.Origin.BazelUUID) {
		t.Errorf("the output names no invocation:\n%s", out.String())
	}
}

// A bundle that names no flag it needs is a usage error, and exits 2 as the program's other usage
// errors do; it writes nothing.
func TestBundleRefusesAMissingFlagAsAUsageError(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	status := execute(context.Background(), []string{"bundle", "--bep", filepath.Join(dir, "bep.json"), "--results", filepath.Join(dir, "results")}, &out, &out)
	if status != 2 || !strings.Contains(out.String(), `required flag(s) "architecture", "cache", "command", "exec-log", "invocation", "job" not set`) {
		t.Errorf("bazel-cache bundle exited %d, want 2 naming each missing flag:\n%s", status, out.String())
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("the bundle wrote %v (%v)", entries, err)
	}
}
