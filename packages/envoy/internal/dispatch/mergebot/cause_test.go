package mergebot_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// failedTargets writes a failed-target file (cievidence.FailedTargetsFile) whose targets each read
// the inputs given; complete says every target the job asked for ran to a result.
func failedTargets(t *testing.T, complete bool, targets map[string][]string) []byte {
	t.Helper()
	file := cievidence.FailedTargetsFile{
		Version:        cievidence.FailedTargetsVersion,
		Complete:       complete,
		GlobalNames:    []string{"MODULE.bazel", "go.mod", ".bazelrc"},
		GlobalSuffixes: []string{".bzl"},
		GlobalDirs:     []string{".github/workflows"},
		Packages:       []string{"", "a", "a/sub", "b"},
	}
	if !complete {
		file.Reason = "Bazel ended BUILD_FAILURE"
	}
	for label, inputs := range targets {
		file.Targets = append(file.Targets, cievidence.FailedTarget{Label: label, Status: "FAILED", Inputs: inputs})
	}
	slices.SortFunc(file.Targets, func(x, y cievidence.FailedTarget) int { return strings.Compare(x.Label, y.Label) })
	data, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func failureEntries(files ...[]byte) []mergebot.FailedJob {
	if files == nil {
		return nil
	}
	entries := make([]mergebot.FailedJob, len(files))
	for i, file := range files {
		entries[i].TargetsFile = file
	}
	return entries
}

// aTest is a failed test of package a that reads its BUILD file and one source.
var aTest = map[string][]string{"//a:a_test": {"a/BUILD.bazel", "a/a.go"}}

func change(number int, files ...string) mergebot.MemberChange {
	return mergebot.MemberChange{Number: number, Files: files}
}

func wantVerdict(t *testing.T, c mergebot.Cause, want mergebot.CauseVerdict, wantLeave []int) {
	t.Helper()
	got, leave := c.Verdict()
	if got != want || !slices.Equal(leave, wantLeave) {
		t.Fatalf("verdict %q leaving %v, want %q leaving %v (cause %+v)", got, leave, want, wantLeave, c)
	}
}

// reachers is the members the cause finds reaching label, failing the test where it names no
// such failed target.
func reachers(t *testing.T, c mergebot.Cause, label string) []int {
	t.Helper()
	for _, target := range c.Targets {
		if target.Label == label {
			return target.Members
		}
	}
	t.Fatalf("cause %+v names no failed target %s", c, label)
	return nil
}

// A failed test that no pull request of the group reaches is not the group's: the group lands.
// A bot that holds the group here fails.
func TestMergeBotRedGroupLandsWhenNoMemberReachesTheFailedTest(t *testing.T) {
	t.Parallel()
	c := mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), []mergebot.MemberChange{change(1, "b/b.go"), change(2, "a/README.md")})
	if c.Unknown != "" || len(c.Targets) != 1 || len(c.Targets[0].Members) != 0 {
		t.Fatalf("cause %+v, want //a:a_test reached by no member", c)
	}
	wantVerdict(t, c, mergebot.CauseLands, nil)
}

// A failed test that exactly one pull request reaches names it: it leaves and the group does not
// split. A bot that always splits fails here.
func TestMergeBotRedGroupOneMemberReachingTheFailedTestLeaves(t *testing.T) {
	t.Parallel()
	c := mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), []mergebot.MemberChange{change(1, "b/b.go"), change(2, "a/a.go")})
	if c.Unknown != "" || len(c.Targets) != 1 || !slices.Equal(c.Targets[0].Members, []int{2}) || c.Targets[0].Label != "//a:a_test" {
		t.Fatalf("cause %+v, want //a:a_test reached by #2 alone", c)
	}
	wantVerdict(t, c, mergebot.CauseLeaves, []int{2})
}

func TestFailedTargetsWithEmptyGlobalDirsCanNameALeavingMember(t *testing.T) {
	t.Parallel()
	const file = `{"version":1,"complete":true,"global_names":["MODULE.bazel"],"global_suffixes":[".bzl"],"global_dirs":[],"packages":["","a","b"],"targets":[{"label":"//a:a_test","status":"FAILED","inputs":["a/BUILD.bazel","a/a.go"]}]}`
	cause := mergebot.FindCause(failureEntries([]byte(file)), []mergebot.MemberChange{
		change(1, "b/b.go"), change(2, "a/a.go"),
	})
	wantVerdict(t, cause, mergebot.CauseLeaves, []int{2})
	for _, tc := range []struct {
		name, value string
	}{
		{"missing packages", strings.Replace(file, `"packages":["","a","b"]`, `"packages":[]`, 1)},
		{"missing global names", strings.Replace(file, `"global_names":["MODULE.bazel"]`, `"global_names":[]`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cause := mergebot.FindCause(failureEntries([]byte(tc.value)), []mergebot.MemberChange{change(2, "a/a.go")})
			if cause.Unknown == "" {
				t.Fatalf("cause %+v, want unknown", cause)
			}
			wantVerdict(t, cause, mergebot.CauseSplits, nil)
		})
	}
}

// A failed test that several pull requests reach names none alone: the group splits in halves. A
// bot that never splits fails here.
func TestMergeBotRedGroupTwoMembersReachingTheFailedTestSplit(t *testing.T) {
	t.Parallel()
	c := mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), []mergebot.MemberChange{change(1, "a/BUILD.bazel"), change(2, "a/a.go"), change(3, "b/b.go")})
	if c.Unknown != "" || !slices.Equal(reachers(t, c, "//a:a_test"), []int{1, 2}) {
		t.Fatalf("cause %+v, want //a:a_test reached by #1 and #2", c)
	}
	wantVerdict(t, c, mergebot.CauseSplits, nil)
}

// With no artifact there is no build graph to name a cause: the cause is unknown, and the group
// splits. So does an artifact the reader cannot read, and a failed job that wrote none.
func TestMergeBotRedGroupSplitsWhenTheCauseIsUnknown(t *testing.T) {
	t.Parallel()
	members := []mergebot.MemberChange{change(1, "a/a.go"), change(2, "b/b.go")}
	wrongVersion := strings.Replace(string(failedTargets(t, true, aTest)), `"version":1`, `"version":2`, 1)
	if wrongVersion == string(failedTargets(t, true, aTest)) {
		t.Fatal("the fixture holds no version 1 to replace")
	}
	for name, artifacts := range map[string][][]byte{
		"no artifact":                         nil,
		"a failed job that wrote none":        {failedTargets(t, true, aTest), nil},
		"bytes that are no JSON":              {[]byte("not json")},
		"a version this reader does not know": {[]byte(wrongVersion)},
		"no failed target in any file":        {failedTargets(t, true, nil)},
	} {
		c := mergebot.FindCause(failureEntries(artifacts...), members)
		if c.Unknown == "" {
			t.Errorf("%s: cause %+v, want unknown", name, c)
			continue
		}
		if got, leave := c.Verdict(); got != mergebot.CauseSplits || leave != nil {
			t.Errorf("%s: verdict %q leaving %v, want %q", name, got, leave, mergebot.CauseSplits)
		}
	}
}

// A job whose Bazel commands stopped before every target they asked for ran (a build failure stops
// one) cannot show that the group's change breaks nothing: a failed test no member reaches does
// not land the group, which splits. A member that a failed target names alone still leaves.
func TestMergeBotRedGroupAnIncompleteFileDoesNotLand(t *testing.T) {
	t.Parallel()
	c := mergebot.FindCause(failureEntries(failedTargets(t, false, aTest)), []mergebot.MemberChange{change(1, "b/b.go")})
	if c.Complete {
		t.Fatalf("cause %+v reads an incomplete file as complete", c)
	}
	wantVerdict(t, c, mergebot.CauseSplits, nil)
	c = mergebot.FindCause(failureEntries(failedTargets(t, false, aTest)), []mergebot.MemberChange{change(1, "b/b.go"), change(2, "a/a.go")})
	wantVerdict(t, c, mergebot.CauseLeaves, []int{2})
}

// A file of Bazel's own configuration that no graph edge reaches (the artifact's global names
// and suffixes), and any file under a global directory (the workflows, which set every job's
// flags and services and are no input of any target), reaches every failed target.
func TestMergeBotRedGroupAGlobalFileReachesEveryFailedTest(t *testing.T) {
	t.Parallel()
	for _, global := range []string{"MODULE.bazel", "packages/x/go.mod", "bazel/go/defs.bzl", ".github/workflows/ci-job-x.yaml"} {
		c := mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), []mergebot.MemberChange{change(1, "b/b.go"), change(2, global)})
		if got := reachers(t, c, "//a:a_test"); !slices.Equal(got, []int{2}) {
			t.Errorf("a change to %s: cause %+v, want //a:a_test reached by #2", global, c)
		}
	}
	// A removed global file reaches every failed target too.
	c := mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), []mergebot.MemberChange{{Number: 3, Removed: []string{"bazel/old.bzl"}}})
	if got := reachers(t, c, "//a:a_test"); !slices.Equal(got, []int{3}) {
		t.Errorf("a removed .bzl: cause %+v, want //a:a_test reached by #3", c)
	}
	// A path that only begins with a global directory's name is no file under it.
	c = mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), []mergebot.MemberChange{change(4, ".github/workflows-notes.md")})
	if got := reachers(t, c, "//a:a_test"); len(got) != 0 {
		t.Errorf("a file beside the workflows directory: cause %+v, want //a:a_test reached by none", c)
	}
}

// A removed file is in no target's inputs at the group's commit, but a glob of its package could
// have read it: it reaches each failed target that reads the BUILD file of the nearest package
// that holds it, and no target that reads only an outer package's BUILD file.
func TestMergeBotRedGroupARemovedFileReachesTheTargetsOfItsPackage(t *testing.T) {
	t.Parallel()
	targets := map[string][]string{
		"//a:a_test": {"a/BUILD.bazel", "a/a.go"},
		"//b:b_test": {"b/BUILD.bazel", "b/b.go"},
	}
	members := []mergebot.MemberChange{
		{Number: 1, Removed: []string{"a/testdata/case7.json"}},
		{Number: 2, Removed: []string{"a/sub/data.txt"}},
		{Number: 3, Files: []string{"c/new.go"}, Removed: []string{"c/old.go"}},
	}
	c := mergebot.FindCause(failureEntries(failedTargets(t, true, targets)), members)
	if len(c.Targets) != 2 {
		t.Fatalf("cause %+v, want two failed targets", c)
	}
	if got := c.Targets[0]; got.Label != "//a:a_test" || !slices.Equal(got.Members, []int{1}) {
		t.Errorf("//a:a_test reached by %v, want #1 alone: a/sub is its own package, and c holds no package but the root's, which no target reads", got.Members)
	}
	if got := c.Targets[1]; got.Label != "//b:b_test" || len(got.Members) != 0 {
		t.Errorf("//b:b_test reached by %v, want none", got.Members)
	}
	wantVerdict(t, c, mergebot.CauseLeaves, []int{1})
}

// A BUILD file added in a directory makes a package of it, which takes the directory's files out
// of the globs of the package above: the change reaches each failed target that reads the BUILD
// file of that package above, and no target that reads only another package's. A BUILD file
// changed in place moves no file between packages.
func TestMergeBotRedGroupAnAddedBuildFileReachesTheTargetsOfThePackageAbove(t *testing.T) {
	t.Parallel()
	targets := map[string][]string{
		"//a:a_test": {"a/BUILD.bazel", "a/a.go"},
		"//b:b_test": {"b/BUILD.bazel", "b/b.go"},
	}
	added := func(number int, path string) mergebot.MemberChange {
		return mergebot.MemberChange{Number: number, Files: []string{path}, Added: []string{path}}
	}
	members := []mergebot.MemberChange{
		added(1, "a/testdata/BUILD.bazel"),
		added(2, "a/sub/deeper/BUILD"),
		change(3, "a/sub/BUILD.bazel"),
	}
	c := mergebot.FindCause(failureEntries(failedTargets(t, true, targets)), members)
	if got := reachers(t, c, "//a:a_test"); !slices.Equal(got, []int{1}) {
		t.Errorf("//a:a_test reached by %v, want #1 alone: a/testdata's files left package a's globs, a/sub/deeper's left a/sub's, and a/sub/BUILD.bazel changed in place", got)
	}
	if got := reachers(t, c, "//b:b_test"); len(got) != 0 {
		t.Errorf("//b:b_test reached by %v, want none", got)
	}
	wantVerdict(t, c, mergebot.CauseLeaves, []int{1})
}

// A truncated partial list leaves the cause unknown even when its known paths touch no input
// of the failed target. The missing remainder cannot prove that no member reaches it.
func TestMergeBotRedGroupATruncatedFileListLeavesTheCauseUnknown(t *testing.T) {
	t.Parallel()
	c := mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), []mergebot.MemberChange{change(1, "b/b.go"), {Number: 2, Files: []string{"b/c.go"}, Truncated: true}})
	if c.Unknown == "" {
		t.Fatal("truncated changes were treated as a known cause")
	}
	wantVerdict(t, c, mergebot.CauseSplits, nil)
}

// Each failed target of every failed job counts: the members each names alone leave, and the
// rest is built again with no split, since a target several members reach may be the work of one
// that leaves. A target several members reach and none names alone splits the group.
func TestMergeBotRedGroupTheFailedTargetsOfEveryJobCount(t *testing.T) {
	t.Parallel()
	legA := failedTargets(t, true, map[string][]string{"//a:a_test": {"a/BUILD.bazel", "a/a.go"}})
	legB := failedTargets(t, true, map[string][]string{"//b:b_test": {"b/BUILD.bazel", "b/b.go", "b/c.go"}})
	c := mergebot.FindCause(failureEntries(legA, legB), []mergebot.MemberChange{change(4, "a/a.go"), change(2, "b/b.go"), change(3, "b/c.go")})
	wantVerdict(t, c, mergebot.CauseLeaves, []int{4})
	c = mergebot.FindCause(failureEntries(legA, legB), []mergebot.MemberChange{change(4, "a/a.go"), change(2, "b/b.go")})
	wantVerdict(t, c, mergebot.CauseLeaves, []int{2, 4})
	c = mergebot.FindCause(failureEntries(legA, legB), []mergebot.MemberChange{change(2, "b/b.go"), change(3, "b/c.go")})
	wantVerdict(t, c, mergebot.CauseSplits, nil)
}

// The fixture follows FailedTargetsFile: a complete entry with one failed target,
// //:fail_test, and stand-in inputs for its runner. It models the file a producer
// must emit, not evidence that CI has a producer. A change to fail_test.sh is the
// cause, and one to pass_test.sh is not. A change to a runner file or a workflow
// reaches the failed target too.
func TestMergeBotRedGroupReadsTheFileTheStepWrites(t *testing.T) {
	t.Parallel()
	written, err := os.ReadFile("testdata/cause-failed-targets.json")
	if err != nil {
		t.Fatal(err)
	}
	c := mergebot.FindCause(failureEntries(written), []mergebot.MemberChange{change(1, "pass_test.sh"), change(2, "fail_test.sh")})
	if c.Unknown != "" || !c.Complete || len(c.Targets) != 1 || c.Targets[0].Label != "//:fail_test" || c.Targets[0].Status != "FAILED" {
		t.Fatalf("cause %+v, want the one failed target //:fail_test of a complete file", c)
	}
	wantVerdict(t, c, mergebot.CauseLeaves, []int{2})
	for _, path := range []string{"tools/bazelci/cmd/bazel-shards/main.go", "bazel/tools/with-tools.sh", ".github/ci/jobs/setup.sh", ".github/ci/configurations.json", ".github/workflows/ci.yaml"} {
		c = mergebot.FindCause(failureEntries(written), []mergebot.MemberChange{change(1, "pass_test.sh"), change(3, path)})
		if got, leave := c.Verdict(); got != mergebot.CauseLeaves || !slices.Equal(leave, []int{3}) {
			t.Errorf("a change to %s: verdict %q leaving %v, want #3 to leave (cause %+v)", path, got, leave, c)
		}
	}
}

// testdata/writer-drill-failed-targets.json is a file CI's writer (tools/bazelci/cmd/failed-targets)
// wrote and uploaded on a real merge-bot staging run of ci.yaml (run 49935708133, leg test-arm64 (6),
// artifact bazel-failed-153911468091), on a throwaway commit whose one added test,
// //tools/bazelci/cmd/failed-targets/testdata/drill:drill_test, fails on purpose. Its BUILD file
// loads bazel/sh/defs.bzl. The member whose change reaches that test leaves, and with none reaching
// it the group lands; a macro file no package of the test loads reaches nothing.
func TestMergeBotRedGroupReadsAFileCIsWriterWrote(t *testing.T) {
	t.Parallel()
	written, err := os.ReadFile("testdata/writer-drill-failed-targets.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		path  string
		want  mergebot.CauseVerdict
		leave []int
	}{
		{"a change to the failed test's script", "tools/bazelci/cmd/failed-targets/testdata/drill/drill_test.sh", mergebot.CauseLeaves, []int{2}},
		{"a change to a macro file the test's package loads", "bazel/sh/defs.bzl", mergebot.CauseLeaves, []int{2}},
		{"a change to a macro file no package of the test loads", "packages/envoy/cmd/listener/test_groups.bzl", mergebot.CauseLands, nil},
		{"a change the failure does not read", "docs/notes.md", mergebot.CauseLands, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := mergebot.FindCause(failureEntries(written), []mergebot.MemberChange{change(1, "packages/daemon/x.go"), change(2, tc.path)})
			if c.Unknown != "" || !c.Complete || len(c.Targets) != 1 || c.Targets[0].Label != "//tools/bazelci/cmd/failed-targets/testdata/drill:drill_test" {
				t.Fatalf("cause %+v, want the drill test, the one failed target of a complete file", c)
			}
			wantVerdict(t, c, tc.want, tc.leave)
		})
	}
}

// testdata/native-failed-targets.json is the file CI's writer writes for a native envoy-go leg
// whose package example.com/mod/a failed (tools/bazelci/cmd/failed-targets's
// TestNativeFailedTargetsNameWhatTheFailedPackageReads holds the writer to this file): it reads
// what go builds of mod/a and of mod/lib, which it imports, and every file under mod/a. A member
// that changes a compiled input or the test's testdata is the one the failure names, and leaves.
// The file is never complete, since the leg's packages share one Postgres and one NATS, so with no
// member reaching the failure the group splits and never lands.
func TestMergeBotRedGroupReadsANativeLegsFile(t *testing.T) {
	t.Parallel()
	written, err := os.ReadFile("testdata/native-failed-targets.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		path  string
		want  mergebot.CauseVerdict
		leave []int
	}{
		{"a change to the failed test's testdata", "mod/a/testdata/golden.txt", mergebot.CauseLeaves, []int{2}},
		{"a change to a package the failed one imports", "mod/lib/lib.go", mergebot.CauseLeaves, []int{2}},
		{"a change to a package whose tests passed", "mod/b/b_test.go", mergebot.CauseSplits, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := mergebot.FindCause(failureEntries(written), []mergebot.MemberChange{change(1, "mod/z/z.go"), change(2, tc.path)})
			if c.Unknown != "" || c.Complete || len(c.Targets) != 1 || c.Targets[0].Label != "example.com/mod/a" {
				t.Fatalf("cause %+v, want example.com/mod/a, the one failed target of an incomplete file", c)
			}
			wantVerdict(t, c, tc.want, tc.leave)
		})
	}
}
