package main

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gh "github.com/sjawhar/legion/tools/bazelci/github"
	"github.com/sjawhar/legion/tools/bazelci/results"
)

// The keys of execlog's TestInputKeyGolden.
const (
	goldenPass  = "4c61ed773506cf981b7a22d2be97be76dafed1bd13c0e6fc747cc80df79f31ba"
	goldenFail  = "869d302189cca94bcc86fdff996cda67892c41be43472481f93599d1946f008c"
	goldenFlaky = "6b1078504f71446c82182b64936a87aa4194d1c685dcd528c4d0858c97d35d19"
	reportHead  = "4444444444444444444444444444444444444444"
)

// copyTree copies the directory src into dst, which it makes.
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func shape(name string) string { return filepath.Join("..", "..", "testdata", "bazel", name) }

func artifact(id int64, name string) gh.Artifact {
	a := gh.Artifact{ID: id, Name: name, SizeInBytes: 10, CreatedAt: time.Date(2026, 12, 17, 22, 0, int(id%60), 0, time.UTC), Digest: "sha256:" + strings.Repeat("a", 63) + "1"}
	a.WorkflowRun.ID, a.WorkflowRun.HeadSHA = 77, reportHead
	return a
}

// legsFixture lays out a run's downloaded leg artifacts as actions/download-artifact leaves them,
// from captured shapes: two arm64 legs, one with a run from nothing, an x86_64 leg, and an x86_64
// leg whose run left no compact log. The run's API metadata names one more leg, which is not there.
func legsFixture(t *testing.T) (string, reportMetadata) {
	t.Helper()
	legs := t.TempDir()
	copyTree(t, shape("flaky"), filepath.Join(legs, "bazel-bep-test-arm64-1", "ordinary"))
	copyTree(t, shape("cold"), filepath.Join(legs, "bazel-bep-test-arm64-2", "ordinary"))
	copyTree(t, shape("sharded"), filepath.Join(legs, "bazel-bep-test-arm64-2", "fresh"))
	copyTree(t, shape("failure"), filepath.Join(legs, "bazel-bep-test-x86_64-1", "ordinary"))
	noLog := filepath.Join(legs, "bazel-bep-test-x86_64-2", "ordinary")
	copyTree(t, shape("flaky"), noLog)
	if err := os.Remove(filepath.Join(noLog, results.CompactFile)); err != nil {
		t.Fatal(err)
	}
	meta := reportMetadata{
		Run: runIdentity{ID: 77, Attempt: 1, Repository: "cybermonklabs/legion", HeadRepository: "cybermonklabs/legion", HeadSHA: reportHead,
			HeadBranch: "gh-readonly-queue/main/pr-1", Event: "merge_group", Workflow: ".github/workflows/ci.yaml"},
		Artifacts: []gh.Artifact{artifact(101, "bazel-bep-test-arm64-1"), artifact(102, "bazel-bep-test-arm64-2"), artifact(103, "bazel-bep-test-x86_64-1"),
			artifact(104, "bazel-bep-test-x86_64-2"), artifact(105, "bazel-bep-test-browser-1"), artifact(106, "ci-targets")},
		Jobs: []gh.Job{{ID: 9001, Name: "test-arm64 (1)", RunnerName: "runner-a", Labels: []string{"ubuntu-24.04-arm"}},
			{ID: 9002, Name: "test-arm64 (2)", RunnerName: "runner-b", Labels: []string{"ubuntu-24.04-arm"}},
			{ID: 9003, Name: "test-x86_64 (1)", RunnerName: "runner-c", Labels: []string{"ubuntu-24.04"}}},
	}
	return legs, meta
}

func findRow(t *testing.T, rows []sourceRow, token, run, label string, shard, attempt int32) sourceRow {
	t.Helper()
	for _, r := range rows {
		if r.Job.Token == token && r.Invocation.Run == run && r.Result.Label == label && r.Result.Shard == shard && r.Result.Attempt == attempt {
			return r
		}
	}
	t.Fatalf("no row of %s %s %s shard %d attempt %d", token, run, label, shard, attempt)
	return sourceRow{}
}

func TestAReportHoldsEachLegsRowsWithTheirRunJobAndArtifact(t *testing.T) {
	t.Parallel()
	legs, meta := legsFixture(t)
	report, rows, err := buildReport(legs, meta)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 8 {
		t.Fatalf("%d rows, want 8: flaky_test's two attempts, cold's three tests, two shards from nothing and fail_test", len(rows))
	}
	failed := findRow(t, rows, "test-arm64-1", "ordinary", "//:flaky_test", 1, 1)
	if failed.Run.ID != 77 || failed.Run.Attempt != 1 || failed.Run.Event != "merge_group" || failed.Run.HeadSHA != reportHead ||
		failed.Artifact.ID != 101 || failed.Artifact.Digest != meta.Artifacts[0].Digest || failed.Job.ID != 9001 || failed.Job.RunnerName != "runner-a" ||
		failed.Target != "//:flaky_test" || failed.Key != goldenFlaky || !failed.Failed() || failed.Invocation.UUID == "" || failed.Invocation.Executed != 2 {
		t.Errorf("flaky_test attempt 1: %+v, want run 77, artifact 101, job 9001 and the flaky key", failed)
	}
	if r := findRow(t, rows, "test-arm64-2", "fresh", "//:sharded_test", 2, 1); r.Artifact.ID != 102 || r.Job.ID != 9002 || !r.Executed() {
		t.Errorf("the run from nothing: %+v, want artifact 102 and job 9002", r)
	}
	if r := findRow(t, rows, "test-x86_64-1", "ordinary", "//:fail_test", 1, 1); r.Key != goldenFail || r.Job.Labels[0] != "ubuntu-24.04" {
		t.Errorf("fail_test: %+v, want its key and its x86_64 job", r)
	}
	if r := findRow(t, rows, "test-arm64-2", "ordinary", "//:pass_test", 1, 1); r.Key != goldenPass || len(r.Cases) != 1 {
		t.Errorf("pass_test: %+v, want its key and its case", r)
	}
	unread := map[string]string{}
	for _, u := range report.Unread {
		unread[u.Artifact.Name+"/"+u.Invocation] = u.Reason
	}
	if len(unread) != 2 || !strings.Contains(unread["bazel-bep-test-x86_64-2/ordinary"], results.CompactFile) || !strings.Contains(unread["bazel-bep-test-browser-1/"], "not downloaded") {
		t.Errorf("unread %v, want the leg with no compact log and the leg not downloaded", unread)
	}
	if len(report.Sources) != 3 {
		t.Errorf("sources %+v, want the three legs read", report.Sources)
	}
}

func TestAReportOfTheSameSourcesIsTheSameBytes(t *testing.T) {
	t.Parallel()
	legs, meta := legsFixture(t)
	first, second := t.TempDir(), t.TempDir()
	for _, out := range []string{first, second} {
		if err := writeLegsReport(legs, meta, out); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{reportFile, rowsFile} {
		a, errA := os.ReadFile(filepath.Join(first, name))
		b, errB := os.ReadFile(filepath.Join(second, name))
		if errA != nil || errB != nil || !bytes.Equal(a, b) || len(a) == 0 {
			t.Errorf("%s: two writes differ or are missing (%v, %v)", name, errA, errB)
		}
	}
	rows, err := readRows(first)
	if err != nil || len(rows) != 8 {
		t.Errorf("reading the written rows: %d rows, %v", len(rows), err)
	}
}

func TestKeysFailsForAnExecutedRowWithNoKeyAndAKeyOnALocalHit(t *testing.T) {
	t.Parallel()
	legs, meta := legsFixture(t)
	_, rows, err := buildReport(legs, meta)
	if err != nil {
		t.Fatal(err)
	}
	if faults := keyFaults(rows); len(faults) != 0 {
		t.Errorf("the fixture's rows: faults %v, want none", faults)
	}
	unknown := slices.Clone(rows)
	unknown[0].Key, unknown[0].KeyReason = results.KeyUnknown, "planted"
	local := slices.Clone(rows)
	local[1].Source, local[1].Key = results.SourceLocalCache, goldenFlaky
	served := slices.Clone(rows)
	served[2].Source, served[2].Key = results.SourceRemoteCache, ""
	for name, planted := range map[string][]sourceRow{"executed and unknown": unknown, "a local hit with a key": local, "a served row with no key": served} {
		if faults := keyFaults(planted); len(faults) != 1 {
			t.Errorf("%s: faults %v, want one", name, faults)
		}
	}
}
