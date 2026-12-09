package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// bundleCold runs bazel-cache bundle over the cold run's build events, each report reference
// pointed at a copy of its testlogs in a directory of the test's own, its compact log and its disk
// cache, with the flags extra after the others, and answers the results and cache directories.
func bundleCold(t *testing.T, extra ...string) (results, cache string) {
	t.Helper()
	shape := testdata("bazel", "cold")
	dir := t.TempDir()
	copyDir(t, filepath.Join(shape, "testlogs"), filepath.Join(dir, "testlogs"))
	copyDir(t, filepath.Join(shape, "disk-cache"), filepath.Join(dir, "disk-cache"))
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
	results, cache = filepath.Join(dir, "out", "results"), filepath.Join(dir, "out", "cache")
	var out bytes.Buffer
	status := execute(context.Background(), append([]string{
		"bundle", "--bep", filepath.Join(dir, "bep.json"), "--exec-log", filepath.Join(shape, "execution-log.binpb.zst"),
		"--disk-cache", filepath.Join(dir, "disk-cache"), "--results", results, "--cache", cache,
		"--repository", testRepo, "--head-sha", strings.Repeat("a", 40), "--run-id", "7", "--attempt", "1",
		"--job", "shard-x64-0", "--invocation", "ci-0000", "--architecture", "x64", "--command", "test",
	}, extra...), &out, &out)
	if status != 0 {
		t.Fatalf("bazel-cache bundle exited %d:\n%s", status, out.String())
	}
	return results, cache
}

// The command line of bep.Bundle writes a pair the uploader reads: a results directory that
// validates and a cache directory with the results' Bazel UUID. The collector's own behaviour is
// bep's tests'.
func TestBundleWritesThePairedArtifacts(t *testing.T) {
	results, cache := bundleCold(t, "--event", "pull_request", "--ref", "refs/pull/7/merge")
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

// entriesIn are the names of the action-cache entries under the directory dir/ac, sorted; none
// where it has no ac/.
func entriesIn(t *testing.T, dir string) []string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(filepath.Join(dir, "ac"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			names = append(names, d.Name())
		}
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	slices.Sort(names)
	return names
}

// The cache directory takes the scope bep.CacheScopeOf gives the run's --event and --ref, which
// default to the job's GITHUB_EVENT_NAME and GITHUB_REF, since setup-bazel's bundle steps pass
// neither: a pull request's run, and a push of a tag named main, take the entries of the test
// actions the invocation executed alone, and a merge group's run and a push to main the disk
// cache whole, the Genrule's entry among them.
func TestBundleTakesTheCacheScopeOfItsRun(t *testing.T) {
	shape := testdata("bazel", "cold")
	log, err := execlog.ReadFile(filepath.Join(shape, "execution-log.binpb.zst"))
	if err != nil {
		t.Fatal(err)
	}
	var tests []string
	for i := range log.Spawns {
		if s := &log.Spawns[i]; !s.CacheHit && s.Mnemonic == execlog.TestRunnerMnemonic && s.Digest != nil {
			tests = append(tests, s.Digest.Hash)
		}
	}
	slices.Sort(tests)
	tests = slices.Compact(tests)
	every := entriesIn(t, filepath.Join(shape, "disk-cache"))
	if len(every) <= len(tests) {
		t.Fatalf("the cold disk cache holds the entries %v, and the case needs a build action's beside the tests' %v", every, tests)
	}
	for _, c := range []struct {
		name       string
		event, ref string
		flags      []string
		want       []string
	}{
		{"a pull request's run", "", "", []string{"--event", "pull_request", "--ref", "refs/pull/7/merge"}, tests},
		{"a merge group's run", "", "", []string{"--event", "merge_group", "--ref", "refs/heads/gh-readonly-queue/main/pr-7-0123456789abcdef0123456789abcdef01234567"}, every},
		{"a push to main, from the job's variables", "push", "refs/heads/main", nil, every},
		{"a push of a tag named main, from the job's variables", "push", "refs/tags/main", nil, tests},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("GITHUB_EVENT_NAME", c.event)
			t.Setenv("GITHUB_REF", c.ref)
			_, cache := bundleCold(t, c.flags...)
			if got := entriesIn(t, filepath.Join(cache, "bazel-new")); !slices.Equal(got, c.want) {
				t.Errorf("the cache directory holds the entries\n%v\nwant\n%v", got, c.want)
			}
		})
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

// The run id and the attempt default to the job's GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT, each 0
// where its variable holds no whole number of its type: empty, another text, or a number past the
// type's range, which ParseInt answers with the range's bound.
func TestBundleTakesNoRunOrAttemptAVariableDoesNotHold(t *testing.T) {
	for _, c := range []struct{ runID, attempt, wantRunID, wantAttempt string }{
		{"47573041552", "3", "47573041552", "3"},
		{"99999999999999999999", "99999999999999999999", "0", "0"},
		{"-99999999999999999999", "x", "0", "0"},
		{"", "", "0", "0"},
	} {
		t.Setenv("GITHUB_RUN_ID", c.runID)
		t.Setenv("GITHUB_RUN_ATTEMPT", c.attempt)
		f := newBundle(io.Discard).Flags()
		if got := f.Lookup("run-id").DefValue; got != c.wantRunID {
			t.Errorf("GITHUB_RUN_ID %q gives --run-id %s by default, want %s", c.runID, got, c.wantRunID)
		}
		if got := f.Lookup("attempt").DefValue; got != c.wantAttempt {
			t.Errorf("GITHUB_RUN_ATTEMPT %q gives --attempt %s by default, want %s", c.attempt, got, c.wantAttempt)
		}
	}
}

func TestBundleCLIUsesTheDiskCachesCollectionRecord(t *testing.T) {
	first := stageDeltaInvocation(t, artifacts, "executed", 7, "shard-example", "helpers-0000")
	second := stageDeltaInvocation(t, artifacts, "served", 7, "shard-example", "driver-0000")
	snapshot := deltaFiles(t, first.DiskCache)
	for i, in := range []bep.BundleInput{first, second} {
		out := t.TempDir()
		var diagnostics bytes.Buffer
		status := execute(context.Background(), []string{
			"bundle", "--bep", in.BEP, "--exec-log", in.ExecLog, "--disk-cache", first.DiskCache,
			"--results", filepath.Join(out, "results"), "--cache", filepath.Join(out, "cache"),
			"--repository", testRepo, "--head-sha", strings.Repeat("a", 40), "--run-id", "7", "--attempt", "1",
			"--event", "merge_group", "--ref", "refs/heads/gh-readonly-queue/main/example",
			"--job", "shard-example", "--invocation", in.Origin.Invocation, "--architecture", "x64", "--command", "test",
		}, &diagnostics, &diagnostics)
		if status != 0 {
			t.Fatalf("CLI collection %d exited %d:\n%s", i+1, status, diagnostics.String())
		}
		in.Results = filepath.Join(out, "results")
		requireBundledReportsMatchSource(t, in)
		if _, err := os.Stat(first.DiskCache + ".collected.json"); err != nil {
			t.Fatal(err)
		}
		files := deltaFiles(t, filepath.Join(out, "cache", "bazel-new"))
		want := snapshot
		if i == 1 {
			want = map[string]string{}
		}
		if !maps.Equal(files, want) {
			t.Errorf("CLI collection %d payload differs from its complete expected path/byte population:\ngot %v\nwant %v", i+1, files, want)
		}
	}
}

func requireBundledReportsMatchSource(t *testing.T, in bep.BundleInput) {
	t.Helper()
	want, err := bep.ReadFile(in.BEP)
	if err != nil {
		t.Fatal(err)
	}
	a, err := bep.ReadArtifact(in.Results)
	if err != nil {
		t.Fatal(err)
	}
	if a.Manifest.Origin.BazelUUID != want.Started.UUID || !reflect.DeepEqual(a.Stream.TestResults, want.TestResults) {
		t.Errorf("retained native results:\n%+v\nwant source invocation %s:\n%+v", a.Stream.TestResults, want.Started.UUID, want.TestResults)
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
				t.Errorf("retained %s result %+v report %d differs from source %s: %v", r.ID.Label, r.ID, output, source, err)
			}
		}
	}
}
