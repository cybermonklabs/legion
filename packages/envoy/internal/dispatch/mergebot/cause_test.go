package mergebot_test

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// failedTargets writes a failed-target file (mergebot.FailedTargetsFile) whose targets each read
// the inputs given; complete says every target the job asked for ran to a result.
func failedTargets(t *testing.T, complete bool, targets map[string][]string) []byte {
	t.Helper()
	file := mergebot.FailedTargetsFile{
		Version:        mergebot.FailedTargetsVersion,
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
		file.Targets = append(file.Targets, mergebot.FailedTarget{Label: label, Status: "FAILED", Inputs: inputs})
	}
	slices.SortFunc(file.Targets, func(x, y mergebot.FailedTarget) int { return strings.Compare(x.Label, y.Label) })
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
		entries[i].Evidence = mergebot.DecodeFailedTargets(file)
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
	const file = `{"version":2,"complete":true,"global_names":["MODULE.bazel"],"global_suffixes":[".bzl"],"global_dirs":[],"packages":["","a","b"],"targets":[{"label":"//a:a_test","status":"FAILED","inputs":["a/BUILD.bazel","a/a.go"]}]}`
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
	current := fmt.Sprintf(`"version":%d`, mergebot.FailedTargetsVersion)
	wrongVersion := strings.Replace(string(failedTargets(t, true, aTest)), current, `"version":99`, 1)
	if wrongVersion == string(failedTargets(t, true, aTest)) {
		t.Fatalf("the fixture holds no %s to replace", current)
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
		if own := name != "bytes that are no JSON"; c.UnknownNamesOnlyMembers != own {
			t.Errorf("%s: cause %+v says that it names only members: %t, want %t", name, c, c.UnknownNamesOnlyMembers, own)
		}
		if got, leave := c.Verdict(); got != mergebot.CauseSplits || leave != nil {
			t.Errorf("%s: verdict %q leaving %v, want %q", name, got, leave, mergebot.CauseSplits)
		}
	}
}

// A job whose Bazel commands stopped before every target they asked for ran (a run cut or crashed
// before them) cannot show that the group's change breaks nothing: a failed test no member reaches does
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

// A version-1 file said complete without asking whether each failed test ran in Bazel's sandbox
// with no server the job's tests share, so the reader reads it as incomplete: a member that a
// failed target names alone still leaves, and a failure no member reaches splits the group.
func TestMergeBotRedGroupReadsAVersionOneFileAsIncomplete(t *testing.T) {
	t.Parallel()
	current := fmt.Sprintf(`"version":%d`, mergebot.FailedTargetsVersion)
	one := []byte(strings.Replace(string(failedTargets(t, true, aTest)), current, `"version":1`, 1))
	if mergebot.FailedTargetsVersion == 1 || !strings.Contains(string(one), `"version":1,`) {
		t.Fatalf("the format is still version %d, so no version-1 file differs from a current one", mergebot.FailedTargetsVersion)
	}
	c := mergebot.FindCause(failureEntries(one), []mergebot.MemberChange{change(1, "b/b.go")})
	if c.Unknown != "" || c.Complete {
		t.Fatalf("cause %+v, want a known cause read as incomplete", c)
	}
	wantVerdict(t, c, mergebot.CauseSplits, nil)
	c = mergebot.FindCause(failureEntries(one), []mergebot.MemberChange{change(1, "b/b.go"), change(2, "a/a.go")})
	wantVerdict(t, c, mergebot.CauseLeaves, []int{2})
}

// A target whose status says it did not fail (a test that never ran has none) is no failed target:
// a member its inputs reach caused nothing the file shows, so it names no member, and the file
// reads as incomplete. A file whose targets all did not fail names no cause. //a:a_test failed to
// build on a compile error, with its class and log line, so it names the member that reaches it.
func TestMergeBotRedGroupATargetThatDidNotFailNamesNoMember(t *testing.T) {
	t.Parallel()
	file := func(status string) []byte {
		return []byte(`{"version":2,"complete":true,"global_names":["MODULE.bazel"],"global_suffixes":[".bzl"],"global_dirs":[],"packages":["","a","b"],"targets":[` +
			`{"label":"//a:a_test","status":"FAILED_TO_BUILD","inputs":["a/BUILD.bazel","a/a.go"],"class":"spawn.NON_ZERO_EXIT","log":"a/a.go:1:1: syntax error"},` +
			`{"label":"//b:b_test","status":"` + status + `","inputs":["b/BUILD.bazel","b/b.go"]}]}`)
	}
	members := []mergebot.MemberChange{change(1, "a/a.go"), change(2, "b/b.go")}
	for _, status := range []string{"", "PASSED", "NO_STATUS"} {
		c := mergebot.FindCause(failureEntries(file(status)), members)
		if c.Complete {
			t.Errorf("status %q: cause %+v reads as complete", status, c)
		}
		if got, leave := c.Verdict(); got != mergebot.CauseLeaves || !slices.Equal(leave, []int{1}) {
			t.Errorf("status %q: verdict %s leaving %v; want #1 alone, as //b:b_test did not fail", status, got, leave)
		}
	}
	wantVerdict(t, mergebot.FindCause(failureEntries(file("FLAKY")), members), mergebot.CauseLeaves, []int{1, 2})
	only := []byte(`{"version":2,"complete":true,"global_names":["MODULE.bazel"],"global_suffixes":[".bzl"],"global_dirs":[],"packages":["","b"],"targets":[{"label":"//b:b_test","status":"","inputs":["b/BUILD.bazel","b/b.go"]}]}`)
	if c := mergebot.FindCause(failureEntries(only), members); c.Unknown == "" {
		t.Fatalf("a file of a target that did not fail named a cause: %+v", c)
	}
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
	if c.Unknown == "" || !c.UnknownNamesOnlyMembers {
		t.Fatalf("cause %+v of truncated changes, want an unknown one that names only members", c)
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

// buildFailure is a complete failed-target file whose one target, //a:a_test, failed to build with
// the failure class, the infrastructure mark and the log line given, as failed-targets writes them.
func buildFailure(t *testing.T, class string, infrastructure bool, log string) []byte {
	t.Helper()
	var file mergebot.FailedTargetsFile
	if err := json.Unmarshal(failedTargets(t, true, aTest), &file); err != nil {
		t.Fatal(err)
	}
	file.Targets[0].Status, file.Targets[0].Class, file.Targets[0].Infrastructure, file.Targets[0].Log = "FAILED_TO_BUILD", class, infrastructure, log
	data, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func marked(t *testing.T, data []byte, mark string, exit int32) []byte {
	t.Helper()
	var file mergebot.FailedTargetsFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	file.Infrastructure, file.InfrastructureExit = mark, exit
	if exit != 0 {
		file.LegDefects = &[]string{fmt.Sprintf("the verdict is FAIL, complete false: BuildFinished exit %d", exit)}
		file.ExecutedFiles = &[]string{}
	}
	data, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func withExecutedFiles(t *testing.T, data []byte, files []string) []byte {
	t.Helper()
	var file mergebot.FailedTargetsFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	file.ExecutedFiles = nil
	if files != nil {
		file.ExecutedFiles = &files
	}
	data, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A target that failed to build for a fault of the build service, a remote cache's eviction or an
// input the cache lost, names no member where no member's change reaches it, and it is not an
// unknown cause: a group with no other failure merges, and a member that another failed target
// names alone leaves. The file the writer marks for that target reads the same. Where a member's
// change reaches a cache's eviction, through an input, the rule's BUILD file (whose parameter file
// Bazel can fail to write with the same class) or a global file, or where its inputs did not read,
// it is an unknown cause, and the group splits. Where a member's change reaches an input the cache
// lost (execution.ACTION_INPUT_LOST, or actionRewinding.LOST_INPUT_TOO_MANY_TIMES when it is lost
// again), or its inputs did not read, its job has no result and the target names no member: the
// run goes again, also beside exit 34 or 39, after a member that another failed target names alone
// leaves, and a group whose run loses such an input three times ends as cancelled three times. A
// target that failed to build for any other class an action's own work can cause, such as a
// timeout, a lack of memory, a persistent worker that gave
// no response or could not be borrowed (an undeclared flagfile), an I/O error of the spawn or a
// class this reader does not know, or with no log line or failure class to show the failure is its
// action's own, is an unknown cause, also where no member reaches it, and the group splits. So is a
// mark that the file's targets do not explain: a kill by the out-of-memory killer, a target the
// file left out, a Bazel exit that is not one of the build service's own (2, a bad option, 48, a
// broken module file, 33, Bazel out of memory, 37, Bazel's crash, and the others a member's change
// can cause), an exit the mark names with no exit field, or the exact mark of the build service on
// a file that holds targets alone. A file that the writer marks for Bazel exit 8, an interrupted
// run, has no result, also beside a target that failed for a class an action's own work can cause.
// A file marked for another exit of the build service (32, 34, 36, 38 or 39) has no result only
// where it names the build graph, keeps every failed target (no leg defect says the writer left
// one out for files that did not read whole, and the leg defects were not dropped, as they are
// before failed targets are cut to the reader's size), no member's change reaches one of its failed
// targets, and no member changes a global file, such as MODULE.bazel or .bazelrc, which can make
// Bazel exit so before any target fails; else the exit is an unknown cause that copies the mark, or
// the class of a reached target of the build service, which is an unknown cause itself.
// The targets of a file with no result name no member, and the run goes again, after any member
// another file names alone leaves, but a failure two members reach still splits the group, and a
// target that failed for a class an action's own work can cause makes such an exit an unknown cause.
// On a staging, the build service's failure that no member reaches ends with the group's merge,
// also where the target's rule can read a state no input shows, since its failure is no result of
// that rule, and one that a member reaches splits the group; a member's failed test beside it
// leaves that member, a failed test that can read such a state beside it keeps the file
// incomplete, a timeout splits the group, and the compile error's departure keeps its log line for
// R8's comment. PostgreSQL's text holds no NUL, so the departure keeps a NUL of that line as
// U+FFFD, and the verdict is written. A one-member staging whose run exited 36 runs again with no
// departure where its member reaches no failed test, and ends with an unknown cause where it does,
// and a group whose run has no result three times ends as cancelled three times, whichever jobs
// gave no result.
func TestMergeBotRedGroupNamesNoMemberForAnInfrastructureBuildFailure(t *testing.T) {
	t.Parallel()
	const line = "a/a.go:3:2: undefined: b"
	members := []mergebot.MemberChange{change(1, "b/b.go"), change(2, "a/a.go")}
	unreached := []mergebot.MemberChange{change(1, "b/b.go"), change(2, "a/README.md")}
	reaching := []struct {
		how    string
		member mergebot.MemberChange
	}{
		{"an input", change(2, "a/a.go")},
		{"the rule's BUILD file", change(2, "a/BUILD.bazel")},
		{"a global file", change(2, "MODULE.bazel")},
	}
	beside := failedTargets(t, true, map[string][]string{"//b:b_test": {"b/BUILD.bazel", "b/b.go"}})
	for _, tc := range []struct {
		name, class string
		infra       bool
		log, reason string
		mark        string
		service     bool
		lost        bool
	}{
		{"a remote cache's eviction", "spawn.REMOTE_CACHE_EVICTED", true, line, "spawn.REMOTE_CACHE_EVICTED",
			"//a:a_test failed to build for a cause of infrastructure (spawn.REMOTE_CACHE_EVICTED)", true, false},
		{"an input the cache lost", "execution.ACTION_INPUT_LOST", true, line, "execution.ACTION_INPUT_LOST",
			"//a:a_test failed to build for a cause of infrastructure (execution.ACTION_INPUT_LOST)", true, true},
		{"an input lost too many times", "actionRewinding.LOST_INPUT_TOO_MANY_TIMES", true, line, "actionRewinding.LOST_INPUT_TOO_MANY_TIMES",
			"//a:a_test failed to build for a cause of infrastructure (actionRewinding.LOST_INPUT_TOO_MANY_TIMES)", true, true},
		{"a worker that gave no response", "worker.NO_RESPONSE", true, line, "worker.NO_RESPONSE",
			"//a:a_test failed to build for a cause of infrastructure (worker.NO_RESPONSE)", false, false},
		{"a worker that could not be borrowed", "worker.BORROW_FAILURE", true, line, "worker.BORROW_FAILURE",
			"//a:a_test failed to build for a cause of infrastructure (worker.BORROW_FAILURE)", false, false},
		{"an I/O error of the spawn", "spawn.EXEC_IO_EXCEPTION", true, line, "spawn.EXEC_IO_EXCEPTION",
			"//a:a_test failed to build for a cause of infrastructure (spawn.EXEC_IO_EXCEPTION)", false, false},
		{"an action's timeout", "spawn.TIMEOUT", true, line, "spawn.TIMEOUT",
			"//a:a_test failed to build for a cause of infrastructure (spawn.TIMEOUT)", false, false},
		{"an action out of memory", "spawn.OUT_OF_MEMORY", true, line, "spawn.OUT_OF_MEMORY",
			"//a:a_test failed to build for a cause of infrastructure (spawn.OUT_OF_MEMORY)", false, false},
		{"a class this reader does not know", "spawn.A_CODE_BAZEL_ADDS_LATER", true, line, "spawn.A_CODE_BAZEL_ADDS_LATER",
			"//a:a_test failed to build for a cause of infrastructure (spawn.A_CODE_BAZEL_ADDS_LATER)", false, false},
		{"no log line", "spawn.NON_ZERO_EXIT", false, "", "no log", "//a:a_test failed to build with no log (spawn.NON_ZERO_EXIT)", false, false},
		{"no failure class", "", false, line, "no failure class", "//a:a_test failed to build with no failure class", false, false},
	} {
		for _, mark := range []string{"", tc.mark} {
			name := tc.name + ", unmarked"
			if mark != "" {
				name = tc.name + ", marked"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				failure := marked(t, buildFailure(t, tc.class, tc.infra, tc.log), mark, 0)
				if tc.service {
					c := mergebot.FindCause(failureEntries(failure), unreached)
					if c.Unknown != "" || len(c.NoResult) != 0 || len(c.Targets) != 1 || len(c.Targets[0].Members) != 0 || !c.Targets[0].BuildService ||
						!strings.Contains(c.Targets[0].Unknown, tc.reason) {
						t.Fatalf("cause %+v, want //a:a_test kept as the build service's fault with no member and its class %q, and no unknown cause", c, tc.reason)
					}
					wantVerdict(t, c, mergebot.CauseLands, nil)
					wantVerdict(t, mergebot.FindCause(failureEntries(beside, failure), unreached), mergebot.CauseLeaves, []int{1})
					for _, r := range reaching {
						group := []mergebot.MemberChange{change(1, "b/b.go"), r.member}
						reached := mergebot.FindCause(failureEntries(failure), group)
						if tc.lost {
							if reached.Unknown != "" || len(reached.NoResult) != 1 || len(reached.Targets) != 1 || !reached.Targets[0].NoResult || len(reached.Targets[0].Members) != 0 {
								t.Fatalf("a member that changes %s: cause %+v, want no result for the job and //a:a_test kept with no member, and no unknown cause", r.how, reached)
							}
							wantVerdict(t, reached, mergebot.CauseRunsAgain, nil)
							besideVerdict, besideLeave := mergebot.CauseLeaves, []int{1}
							if r.how == "a global file" {
								besideVerdict, besideLeave = mergebot.CauseSplits, nil
							}
							wantVerdict(t, mergebot.FindCause(failureEntries(beside, failure), group), besideVerdict, besideLeave)
							continue
						}
						if !strings.Contains(reached.Unknown, tc.reason) || reached.UnknownNamesOnlyMembers || len(reached.NoResult) != 0 {
							t.Fatalf("a member that changes %s: cause %+v, want an unknown cause that copies %q", r.how, reached, tc.reason)
						}
						wantVerdict(t, reached, mergebot.CauseSplits, nil)
						wantVerdict(t, mergebot.FindCause(failureEntries(beside, failure), group), mergebot.CauseSplits, nil)
					}
					return
				}
				for _, group := range [][]mergebot.MemberChange{members, unreached} {
					c := mergebot.FindCause(failureEntries(failure), group)
					if !strings.Contains(c.Unknown, tc.reason) || c.UnknownNamesOnlyMembers {
						t.Fatalf("members %+v: cause %+v, want an unknown cause that copies %q", group, c, tc.reason)
					}
					wantVerdict(t, c, mergebot.CauseSplits, nil)
					wantVerdict(t, mergebot.FindCause(failureEntries(beside, failure), group), mergebot.CauseSplits, nil)
				}
			})
		}
	}
	t.Run("a member's compile error", func(t *testing.T) {
		t.Parallel()
		c := mergebot.FindCause(failureEntries(buildFailure(t, "spawn.NON_ZERO_EXIT", false, line)), members)
		if c.Unknown != "" || len(c.Targets) != 1 || !slices.Equal(c.Targets[0].Members, []int{2}) || c.Targets[0].Log != line {
			t.Fatalf("cause %+v, want //a:a_test reached by #2 alone with its log line", c)
		}
		wantVerdict(t, c, mergebot.CauseLeaves, []int{2})
	})
	t.Run("a failed test with no log line", func(t *testing.T) {
		t.Parallel()
		wantVerdict(t, mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), members), mergebot.CauseLeaves, []int{2})
	})
	t.Run("a fault of the build service on a target whose inputs did not read", func(t *testing.T) {
		t.Parallel()
		jobs := failureEntries(buildFailure(t, "spawn.REMOTE_CACHE_EVICTED", true, line))
		jobs[0].Evidence.File.Targets[0].Inputs = nil
		c := mergebot.FindCause(jobs, unreached)
		if !strings.Contains(c.Unknown, "spawn.REMOTE_CACHE_EVICTED") || len(c.NoResult) != 0 {
			t.Fatalf("cause %+v, want an unknown cause that copies the class", c)
		}
		wantVerdict(t, c, mergebot.CauseSplits, nil)
	})
	t.Run("an input the cache lost on a target whose inputs did not read", func(t *testing.T) {
		t.Parallel()
		for _, class := range []string{"execution.ACTION_INPUT_LOST", "actionRewinding.LOST_INPUT_TOO_MANY_TIMES"} {
			jobs := failureEntries(buildFailure(t, class, true, line))
			jobs[0].Evidence.File.Targets[0].Inputs = nil
			c := mergebot.FindCause(jobs, unreached)
			if c.Unknown != "" || len(c.NoResult) != 1 || len(c.Targets) != 1 || !c.Targets[0].NoResult {
				t.Fatalf("%s: cause %+v, want no result for the job and no unknown cause", class, c)
			}
			wantVerdict(t, c, mergebot.CauseRunsAgain, nil)
		}
	})
	t.Run("a build service's fault beside an out-of-memory kill", func(t *testing.T) {
		t.Parallel()
		var file mergebot.FailedTargetsFile
		if err := json.Unmarshal(buildFailure(t, "spawn.REMOTE_CACHE_EVICTED", true, line), &file); err != nil {
			t.Fatal(err)
		}
		one, zero := 1, 0
		file.OOMKills = &mergebot.OOMKills{Machine: &one, Cgroup: &zero}
		file.Infrastructure = "the kernel's out-of-memory killer ended 1 process while the run lasted (/proc/vmstat oom_kill 3 to 4)"
		data, err := json.Marshal(file)
		if err != nil {
			t.Fatal(err)
		}
		c := mergebot.FindCause(failureEntries(data), unreached)
		if !strings.Contains(c.Unknown, "out-of-memory killer") || len(c.NoResult) != 0 {
			t.Fatalf("cause %+v, want an unknown cause that copies the kill", c)
		}
		wantVerdict(t, c, mergebot.CauseSplits, nil)
	})
	t.Run("a mark for a target the file left out", func(t *testing.T) {
		t.Parallel()
		c := mergebot.FindCause(failureEntries(marked(t, beside, "//a:a_test failed to build for a cause of infrastructure (spawn.REMOTE_CACHE_EVICTED)", 0)), members)
		if !strings.Contains(c.Unknown, "//a:a_test") {
			t.Fatalf("cause %+v, want an unknown cause that copies the mark", c)
		}
		wantVerdict(t, c, mergebot.CauseSplits, nil)
	})
	exited := func(t *testing.T, targets map[string][]string, exit int32) []mergebot.FailedJob {
		t.Helper()
		jobs := failureEntries(marked(t, failedTargets(t, false, targets), fmt.Sprintf("Bazel exited %d, none of 0, 1 and 3", exit), exit))
		jobs[0].Name = "bazel"
		return jobs
	}
	t.Run("a file marked for a Bazel exit of the build service", func(t *testing.T) {
		t.Parallel()
		c := mergebot.FindCause(exited(t, aTest, 36), unreached)
		if c.Unknown != "" || !slices.Equal(c.NoResult, []string{"bazel"}) || len(c.Targets) != 1 || len(c.Targets[0].Members) != 0 {
			t.Fatalf("cause %+v, want no result for job bazel and its failed test kept with no member", c)
		}
		wantVerdict(t, c, mergebot.CauseRunsAgain, nil)
		withBeside := mergebot.FindCause(append(failureEntries(beside), exited(t, aTest, 36)...), unreached)
		wantVerdict(t, withBeside, mergebot.CauseLeaves, []int{1})
		empty := mergebot.FindCause(exited(t, nil, 36), unreached)
		if empty.Unknown != "" || !slices.Equal(empty.NoResult, []string{"bazel"}) {
			t.Fatalf("cause %+v of a run Bazel ended before any target failed, want no result for job bazel", empty)
		}
		wantVerdict(t, empty, mergebot.CauseRunsAgain, nil)
	})
	t.Run("a job with no result beside a failure two members reach", func(t *testing.T) {
		t.Parallel()
		shared := failedTargets(t, true, map[string][]string{"//b:shared_test": {"b/BUILD.bazel", "b/b.go", "a/a.go"}})
		c := mergebot.FindCause(append(failureEntries(shared), exited(t, zTest, 36)...), members)
		if c.Unknown != "" || !slices.Equal(c.NoResult, []string{"bazel"}) {
			t.Fatalf("cause %+v, want no result for job bazel and no unknown cause", c)
		}
		wantVerdict(t, c, mergebot.CauseSplits, nil)
	})
	for _, exit := range []int32{8, 32, 34, 36, 38, 39} {
		t.Run(fmt.Sprintf("a file marked for Bazel exit %d of the build service", exit), func(t *testing.T) {
			t.Parallel()
			c := mergebot.FindCause(exited(t, aTest, exit), unreached)
			if c.Unknown != "" || !slices.Equal(c.NoResult, []string{"bazel"}) {
				t.Fatalf("cause %+v, want no result for job bazel", c)
			}
			wantVerdict(t, c, mergebot.CauseRunsAgain, nil)
			graphless := exited(t, aTest, exit)
			graphless[0].Evidence.File.Packages, graphless[0].Evidence.File.GlobalNames = nil, nil
			leftOut := exited(t, aTest, exit)
			*leftOut[0].Evidence.File.LegDefects = append(*leftOut[0].Evidence.File.LegDefects,
				"no query names the inputs of //b:b_test", "//b:b_test is left out, as the files it reads did not read whole")
			cut := exited(t, aTest, exit)
			cut[0].Evidence.File.LegDefects = nil
			for _, tc := range []struct {
				name    string
				jobs    []mergebot.FailedJob
				members []mergebot.MemberChange
			}{
				{"its failed test reached by a member", exited(t, aTest, exit), members},
				{"its failed test's BUILD file changed", exited(t, aTest, exit), []mergebot.MemberChange{change(1, "b/b.go"), change(2, "a/BUILD.bazel")}},
				{"no failed target, and MODULE.bazel changed", exited(t, nil, exit), []mergebot.MemberChange{change(1, "b/b.go"), change(2, "MODULE.bazel")}},
				{"no failed target, and .bazelrc changed", exited(t, nil, exit), []mergebot.MemberChange{change(1, "b/b.go"), change(2, ".bazelrc")}},
				{"no build graph", graphless, unreached},
				{"a failed test left out, as the files it reads did not read whole", leftOut, unreached},
				{"its leg defects dropped, as when failed targets are cut to the reader's size", cut, unreached},
			} {
				c := mergebot.FindCause(tc.jobs, tc.members)
				if exit == 8 {
					if c.Unknown != "" || !slices.Equal(c.NoResult, []string{"bazel"}) {
						t.Fatalf("%s: cause %+v, want no result for job bazel, interrupted", tc.name, c)
					}
					wantVerdict(t, c, mergebot.CauseRunsAgain, nil)
					continue
				}
				if !strings.Contains(c.Unknown, fmt.Sprintf("Bazel exited %d", exit)) || len(c.NoResult) != 0 || c.UnknownNamesOnlyMembers {
					t.Fatalf("%s: cause %+v, want an unknown cause that copies the exit", tc.name, c)
				}
				wantVerdict(t, c, mergebot.CauseSplits, nil)
			}
		})
	}
	for _, exit := range []int32{2, 4, 6, 7, 9, 33, 37, 45, 48} {
		t.Run(fmt.Sprintf("a file marked for Bazel exit %d", exit), func(t *testing.T) {
			t.Parallel()
			for _, group := range [][]mergebot.MemberChange{members, unreached} {
				c := mergebot.FindCause(exited(t, aTest, exit), group)
				if !strings.Contains(c.Unknown, fmt.Sprintf("Bazel exited %d", exit)) || len(c.NoResult) != 0 || c.UnknownNamesOnlyMembers {
					t.Fatalf("members %+v: cause %+v, want an unknown cause that copies the exit", group, c)
				}
				wantVerdict(t, c, mergebot.CauseSplits, nil)
			}
		})
	}
	t.Run("a file marked for Bazel exit 36 beside a target that failed to build", func(t *testing.T) {
		t.Parallel()
		exit36 := func(t *testing.T, class string, infra bool) []mergebot.FailedJob {
			t.Helper()
			return failureEntries(marked(t, buildFailure(t, class, infra, line), "Bazel exited 36, none of 0, 1 and 3", 36))
		}
		c := mergebot.FindCause(exit36(t, "spawn.EXEC_IO_EXCEPTION", true), unreached)
		if c.Unknown == "" || len(c.NoResult) != 0 {
			t.Fatalf("an I/O error of the spawn: cause %+v, want an unknown cause and no job with no result", c)
		}
		wantVerdict(t, c, mergebot.CauseSplits, nil)
		compiled := mergebot.FindCause(exit36(t, "spawn.NON_ZERO_EXIT", false), members)
		if !strings.Contains(compiled.Unknown, "Bazel exited 36") || len(compiled.NoResult) != 0 {
			t.Fatalf("a compile error #2 reaches: cause %+v, want an unknown cause that copies the exit", compiled)
		}
		wantVerdict(t, compiled, mergebot.CauseSplits, nil)
		if c := mergebot.FindCause(exit36(t, "spawn.NON_ZERO_EXIT", false), unreached); c.Unknown != "" || len(c.NoResult) != 1 {
			t.Fatalf("a compile error no member reaches: cause %+v, want no result", c)
		}
		evicted := failureEntries(marked(t, buildFailure(t, "spawn.REMOTE_CACHE_EVICTED", true, line), "Bazel exited 39, none of 0, 1 and 3", 39))
		if c := mergebot.FindCause(evicted, unreached); c.Unknown != "" || len(c.NoResult) != 1 {
			t.Fatalf("cause %+v, want no result for the cache's eviction with exit 39 that no member reaches", c)
		}
		reached := mergebot.FindCause(evicted, members)
		if !strings.Contains(reached.Unknown, "spawn.REMOTE_CACHE_EVICTED") || len(reached.NoResult) != 0 || reached.UnknownNamesOnlyMembers {
			t.Fatalf("cause %+v, want an unknown cause that copies the class of the cache's eviction that #2 reaches beside exit 39, and no job with no result", reached)
		}
		wantVerdict(t, reached, mergebot.CauseSplits, nil)
		for _, exit := range []int32{34, 39} {
			for _, class := range []string{"execution.ACTION_INPUT_LOST", "actionRewinding.LOST_INPUT_TOO_MANY_TIMES"} {
				lost := failureEntries(marked(t, buildFailure(t, class, true, line), fmt.Sprintf("Bazel exited %d, none of 0, 1 and 3", exit), exit))
				c := mergebot.FindCause(lost, members)
				if c.Unknown != "" || len(c.NoResult) != 1 || len(c.Targets) != 1 || !c.Targets[0].NoResult || len(c.Targets[0].Members) != 0 {
					t.Fatalf("%s that #2 reaches beside exit %d: cause %+v, want no result for the job and its target kept with no member", class, exit, c)
				}
				wantVerdict(t, c, mergebot.CauseRunsAgain, nil)
			}
		}
	})
	t.Run("a file marked for Bazel exit 8 beside a target that failed to build for a class an action can cause", func(t *testing.T) {
		t.Parallel()
		for _, class := range []string{"worker.NO_RESPONSE", "spawn.EXEC_IO_EXCEPTION"} {
			interrupted := failureEntries(marked(t, buildFailure(t, class, true, line), "Bazel exited 8, none of 0, 1 and 3", 8))
			c := mergebot.FindCause(interrupted, members)
			if c.Unknown != "" || len(c.NoResult) != 1 || len(c.Targets) != 1 || !c.Targets[0].NoResult || len(c.Targets[0].Members) != 0 {
				t.Fatalf("%s beside an interrupted run: cause %+v, want no result for the job and its target kept with no member", class, c)
			}
			wantVerdict(t, c, mergebot.CauseRunsAgain, nil)
		}
	})
	t.Run("a file marked for an exit with no exit field", func(t *testing.T) {
		t.Parallel()
		c := mergebot.FindCause(failureEntries(marked(t, failedTargets(t, false, aTest), "Bazel exited 36, none of 0, 1 and 3", 0)), members)
		if !strings.Contains(c.Unknown, "Bazel exited 36") || len(c.NoResult) != 0 {
			t.Fatalf("cause %+v, want an unknown cause that copies the exit", c)
		}
		wantVerdict(t, c, mergebot.CauseSplits, nil)
	})
	const generic = "runner failure mentioning #42"
	for _, row := range []struct {
		name, mark string
		targets    []mergebot.FailedTarget
	}{
		{"unread memory counters", generic, []mergebot.FailedTarget{{Label: "//a:a_test", Status: "FAILED"}}},
		{"copied build failure", generic, []mergebot.FailedTarget{{Label: "//a:a_test", Status: "FAILED_TO_BUILD", Class: "worker.NO_RESPONSE"}}},
		{"no failed target", generic, nil},
		{"the exact mark of the build service", "//a:a_test failed to build for a cause of infrastructure (spawn.REMOTE_CACHE_EVICTED)",
			[]mergebot.FailedTarget{{Label: "//a:a_test", Status: "FAILED_TO_BUILD", Class: "spawn.REMOTE_CACHE_EVICTED", Infrastructure: true, Log: line}}},
	} {
		t.Run("targets-only infrastructure with "+row.name, func(t *testing.T) {
			t.Parallel()
			file := mergebot.FailedTargetsFile{
				Version: mergebot.FailedTargetsVersion, TargetsOnly: true,
				Infrastructure: row.mark, Targets: row.targets,
			}
			c := mergebot.FindCause([]mergebot.FailedJob{{Evidence: mergebot.FailedTargetEvidence{File: &file}}}, members)
			if !strings.Contains(c.Unknown, file.Infrastructure) || c.UnknownNamesOnlyMembers {
				t.Fatalf("cause %+v, want the original infrastructure reason with unknown names", c)
			}
			wantVerdict(t, c, mergebot.CauseSplits, nil)
		})
	}
	xInputs, wInputs := xTest["//pkg:x_test"], []string{"pkg/BUILD.bazel", "pkg/w.go"}
	staging := func(t *testing.T, class string, infra bool, log, mark string, inputs []string, extra ...mergebot.FailedTarget) (*stagingRig, []mergebot.StagingLeft) {
		t.Helper()
		var file mergebot.FailedTargetsFile
		if err := json.Unmarshal(stagingFile(t, "staging-failed-targets.json"), &file); err != nil {
			t.Fatal(err)
		}
		file.Targets[0].Status, file.Targets[0].Class, file.Targets[0].Infrastructure, file.Targets[0].Log = "FAILED_TO_BUILD", class, infra, log
		file.Targets[0].Inputs, file.Targets[0].FailedInputKeys = inputs, nil
		file.Targets = append(file.Targets, extra...)
		file.Infrastructure = mark
		data, err := json.Marshal(file)
		if err != nil {
			t.Fatal(err)
		}
		r, d := pushStagingRig(t)
		d.ended = map[int64]string{100: "failure"}
		r.g.jobs[100] = pushRedJobs()
		r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(data)}
		r.step(t)
		rows, err := r.p.Query(t.Context(), `select number,reason,test,log from merge_bot_staging_left order by number`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var left []mergebot.StagingLeft
		for rows.Next() {
			var l mergebot.StagingLeft
			if err := rows.Scan(&l.Number, &l.Reason, &l.Test, &l.Log); err != nil {
				t.Fatal(err)
			}
			left = append(left, l)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return r, left
	}
	t.Run("a staging's build service failure that no member reaches", func(t *testing.T) {
		t.Parallel()
		r, left := staging(t, "spawn.REMOTE_CACHE_EVICTED", true, "pkg/x.go:7:1: syntax error", "//pkg:x_test failed to build for a cause of infrastructure (spawn.REMOTE_CACHE_EVICTED)", wInputs)
		if s := r.first(t); s.Verdict != mergebot.StagingLands || len(left) != 0 {
			t.Fatalf("verdict %s, departures %+v; want the group to merge and no departure; %s", s.Verdict, left, r.logs.String())
		}
	})
	t.Run("a staging's build service failure that a member reaches", func(t *testing.T) {
		t.Parallel()
		r, left := staging(t, "spawn.REMOTE_CACHE_EVICTED", true, "pkg/x.go:7:1: syntax error", "//pkg:x_test failed to build for a cause of infrastructure (spawn.REMOTE_CACHE_EVICTED)", xInputs)
		if s := r.first(t); s.Verdict != mergebot.StagingSplits || len(left) != 0 {
			t.Fatalf("verdict %s, departures %+v; want a split and no departure; %s", s.Verdict, left, r.logs.String())
		}
	})
	t.Run("a staging's failed test beside a build service failure", func(t *testing.T) {
		t.Parallel()
		r, left := staging(t, "spawn.REMOTE_CACHE_EVICTED", true, "pkg/x.go:7:1: syntax error", "//pkg:x_test failed to build for a cause of infrastructure (spawn.REMOTE_CACHE_EVICTED)", wInputs,
			mergebot.FailedTarget{Label: "//pkg:y_test", Status: "FAILED", Inputs: []string{"pkg/BUILD.bazel", "pkg/x.go"}})
		if s := r.first(t); s.Verdict != mergebot.StagingLeaves || len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftOwnFailure || left[0].Test != "//pkg:y_test" {
			t.Fatalf("verdict %s, departures %+v; want #2 to leave for //pkg:y_test; %s", s.Verdict, left, r.logs.String())
		}
	})
	t.Run("a staging's action timeout", func(t *testing.T) {
		t.Parallel()
		r, left := staging(t, "spawn.TIMEOUT", true, "pkg/x.go:7:1: syntax error", "//pkg:x_test failed to build for a cause of infrastructure (spawn.TIMEOUT)", xInputs)
		if s := r.first(t); s.Verdict != mergebot.StagingSplits || len(left) != 0 {
			t.Fatalf("verdict %s, departures %+v; want a split and no departure; %s", s.Verdict, left, r.logs.String())
		}
	})
	t.Run("a staging's compile error", func(t *testing.T) {
		t.Parallel()
		r, left := staging(t, "spawn.NON_ZERO_EXIT", false, "pkg/x.go:7:1: syntax error", "", xInputs)
		if s := r.first(t); s.Verdict != mergebot.StagingLeaves || len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftOwnFailure ||
			left[0].Test != "//pkg:x_test" || left[0].Log != "pkg/x.go:7:1: syntax error" {
			t.Fatalf("verdict %s, departures %+v; want #2 to leave with its log line; %s", s.Verdict, left, r.logs.String())
		}
	})
	t.Run("a staging's compile error whose log line holds a NUL", func(t *testing.T) {
		t.Parallel()
		r, left := staging(t, "spawn.NON_ZERO_EXIT", false, "pkg/x.go:7:1: syntax error\x00 at a NUL", "", xInputs)
		if s := r.first(t); s.Verdict != mergebot.StagingLeaves || len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftOwnFailure ||
			left[0].Log != "pkg/x.go:7:1: syntax error\uFFFD at a NUL" {
			t.Fatalf("verdict %s, departures %+v; want #2 to leave with its log line, U+FFFD for the NUL; %s", s.Verdict, left, r.logs.String())
		}
	})
	networked := func(t *testing.T, extra ...mergebot.FailedTarget) []byte {
		t.Helper()
		var file mergebot.FailedTargetsFile
		if err := json.Unmarshal(stagingFile(t, "staging-failed-targets.json"), &file); err != nil {
			t.Fatal(err)
		}
		target := &file.Targets[0]
		target.Status, target.Class, target.Infrastructure, target.Log = "FAILED_TO_BUILD", "spawn.REMOTE_CACHE_EVICTED", true, "pkg/x.go: blob not found"
		target.Inputs, target.FailedInputKeys, target.Defects = wInputs, nil, []string{"requires-network"}
		file.Targets = append(file.Targets, extra...)
		file.Complete, file.LegDefects, file.Infrastructure = false, &[]string{}, target.BuildFailureMark()
		file.Reason = "//pkg:x_test can read a state no input shows (requires-network)"
		data, err := json.Marshal(file)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	t.Run("a one-member staging's build service failure on a target that can read the network", func(t *testing.T) {
		t.Parallel()
		data := networked(t)
		c := mergebot.FindCause(failureEntries(data), []mergebot.MemberChange{change(2, "pkg/x.go")})
		if c.Unknown != "" || !c.Complete || len(c.Targets) != 1 || len(c.Targets[0].Members) != 0 {
			t.Fatalf("cause %+v, want a complete file whose one target names no member", c)
		}
		wantVerdict(t, c, mergebot.CauseLands, nil)
		r := redGroupRig(t, []mergebot.Member{{Number: 2, Head: "head-2"}}, false, xTest)
		r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(data)}
		r.step(t)
		if s := r.first(t); s.Verdict != mergebot.StagingLands || len(recoveryLeft(t, r)) != 0 {
			t.Fatalf("verdict %s, departures %+v; want the group to merge and no departure; %s", s.Verdict, recoveryLeft(t, r), r.logs.String())
		}
	})
	t.Run("a one-member staging's build service failure beside a failed test that can read the network", func(t *testing.T) {
		t.Parallel()
		data := networked(t, mergebot.FailedTarget{Label: "//z:z_test", Status: "FAILED", Inputs: []string{"z/BUILD.bazel", "z/z.go"}, Defects: []string{"requires-network"}})
		c := mergebot.FindCause(failureEntries(data), []mergebot.MemberChange{change(2, "pkg/x.go")})
		if c.Unknown != "" || c.Complete {
			t.Fatalf("cause %+v, want an incomplete file and no unknown cause", c)
		}
		wantVerdict(t, c, mergebot.CauseSplits, nil)
		r := redGroupRig(t, []mergebot.Member{{Number: 2, Head: "head-2"}}, false, xTest)
		r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(data)}
		r.step(t)
		left := recoveryLeft(t, r)
		if s := r.first(t); s.Verdict != mergebot.StagingLeaves || len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftFailedAlone {
			t.Fatalf("verdict %s, departures %+v; want #2 to leave as failed alone; %s", s.Verdict, left, r.logs.String())
		}
	})
	for _, tc := range []struct {
		name    string
		targets map[string][]string
		member  mergebot.Member
		reached bool
	}{
		{"a one-member staging that exited 36, its failed test reached by no member", zTest, mergebot.Member{Number: 1, Head: "head-1"}, false},
		{"a one-member staging that exited 36, its failed test reached by its member alone", xTest, mergebot.Member{Number: 2, Head: "head-2"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := redGroupRig(t, []mergebot.Member{tc.member}, false, tc.targets)
			r.g.failures[100] = mergebot.RunFailures{Jobs: exited(t, tc.targets, 36)}
			r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
			r.step(t)
			r.step(t)
			s := r.first(t)
			if tc.reached {
				if s.Verdict != mergebot.StagingUnknown || len(s.Pushes) != 1 || len(s.Cancels) != 0 || len(recoveryLeft(t, r)) != 0 {
					t.Fatalf("staging %+v, departures %+v; want an unknown cause with no run again and no departure; %s", s, recoveryLeft(t, r), r.logs.String())
				}
				return
			}
			if s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushRunsAgain || s.Cancels["bazel"] != 1 || len(recoveryLeft(t, r)) != 0 {
				t.Fatalf("staging %+v, departures %+v; want the run again with no departure; %s", s, recoveryLeft(t, r), r.logs.String())
			}
		})
	}
	t.Run("a group whose run exits 36 three times", func(t *testing.T) {
		t.Parallel()
		r, d := pushStagingRig(t)
		d.ended = map[int64]string{100: "failure"}
		r.g.jobs[100] = pushRedJobs()
		r.g.failures[100] = mergebot.RunFailures{Jobs: exited(t, zTest, 36)}
		r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
		r.step(t)
		r.step(t)
		s := r.first(t)
		if len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushRunsAgain || s.Verdict != "" || s.Cancels["bazel"] != 1 || len(recoveryLeft(t, r)) != 0 {
			t.Fatalf("the run with no result did not run the group again: staging=%+v; %s", s, r.logs.String())
		}
		for _, run := range []int64{200, 300} {
			d.ended[run], r.g.jobs[run], r.g.failures[run] = "failure", r.g.jobs[100], r.g.failures[100]
		}
		r.step(t)
		if s = r.first(t); s.Verdict != mergebot.StagingCancelledThrice || len(s.Pushes) != 3 || s.Cancels["bazel"] != 3 {
			t.Fatalf("the third run with no result did not stop the staging: %+v; %s", s, r.logs.String())
		}
		requireDeparturesName(t, r, map[int][]int{1: nil, 2: nil, 3: nil, 4: nil})
	})
	t.Run("a group whose runs have no result from jobs A, B and then A", func(t *testing.T) {
		t.Parallel()
		named := func(name string) mergebot.RunFailures {
			jobs := exited(t, zTest, 36)
			jobs[0].Name = name
			return mergebot.RunFailures{Jobs: jobs}
		}
		r, d := pushStagingRig(t)
		d.ended = map[int64]string{100: "failure"}
		r.g.jobs[100] = pushRedJobs()
		r.g.failures[100] = named("bazel A")
		r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
		r.step(t)
		r.step(t)
		if s := r.first(t); len(s.Pushes) != 2 || s.Verdict != "" || s.Cancels["bazel A"] != 1 {
			t.Fatalf("the run with no result did not run the group again: staging=%+v; %s", s, r.logs.String())
		}
		d.ended[200], r.g.jobs[200], r.g.failures[200] = "failure", r.g.jobs[100], named("bazel B")
		d.ended[300], r.g.jobs[300], r.g.failures[300] = "failure", r.g.jobs[100], named("bazel A")
		r.step(t)
		s := r.first(t)
		if s.Verdict != mergebot.StagingCancelledThrice || len(s.Pushes) != 3 || s.Cancels["bazel A"] != 2 || s.Cancels["bazel B"] != 1 {
			t.Fatalf("the third run with no result did not stop the staging: %+v; %s", s, r.logs.String())
		}
		left := recoveryLeft(t, r)
		if len(left) != 4 {
			t.Fatalf("departures %+v, want all four members to leave as cancelled three times", left)
		}
		for _, l := range left {
			if l.Reason != mergebot.LeftCancelledThrice || l.Test != "bazel A" {
				t.Fatalf("departure %+v, want cancelled three times naming the third run's job bazel A", l)
			}
		}
	})
	t.Run("a group whose run loses an input of a failed target its member reaches, three times", func(t *testing.T) {
		t.Parallel()
		var file mergebot.FailedTargetsFile
		if err := json.Unmarshal(stagingFile(t, "staging-failed-targets.json"), &file); err != nil {
			t.Fatal(err)
		}
		target := &file.Targets[0]
		target.Status, target.Class, target.Infrastructure, target.Log = "FAILED_TO_BUILD", "execution.ACTION_INPUT_LOST", true, "pkg/x.go: lost input"
		target.Inputs, target.FailedInputKeys = xInputs, nil
		file.Infrastructure = target.BuildFailureMark()
		data, err := json.Marshal(file)
		if err != nil {
			t.Fatal(err)
		}
		jobs := failureEntries(data)
		jobs[0].Name = "bazel"
		r, d := pushStagingRig(t)
		d.ended = map[int64]string{100: "failure"}
		r.g.jobs[100] = pushRedJobs()
		r.g.failures[100] = mergebot.RunFailures{Jobs: jobs}
		r.g.jobs[200] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
		r.step(t)
		r.step(t)
		s := r.first(t)
		if len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushRunsAgain || s.Verdict != "" || s.Cancels["bazel"] != 1 || len(recoveryLeft(t, r)) != 0 {
			t.Fatalf("the run whose reached target lost an input did not run the group again: staging=%+v; %s", s, r.logs.String())
		}
		for _, run := range []int64{200, 300} {
			d.ended[run], r.g.jobs[run], r.g.failures[run] = "failure", r.g.jobs[100], r.g.failures[100]
		}
		r.step(t)
		if s = r.first(t); s.Verdict != mergebot.StagingCancelledThrice || len(s.Pushes) != 3 || s.Cancels["bazel"] != 3 {
			t.Fatalf("the third run whose reached target lost an input did not stop the staging: %+v; %s", s, r.logs.String())
		}
	})
}

// A base run whose test failed to build for a fault of the build service gave no result of that
// test, so it does not stop another base run with the same failure records from showing that the
// base already fails it: the member whose change reaches the test does not leave. A base run whose
// test failed with other records still does.
func TestMergeBotStagingBaseSkipsABuildServiceFaultOfTheBase(t *testing.T) {
	t.Parallel()
	const job = "test-x86_64 (1)"
	options := []string{"--config=ci"}
	inputs := []string{"pkg/BUILD.bazel", "pkg/x.go"}
	file := func(targets ...mergebot.FailedTarget) *mergebot.FailedTargetsFile {
		return &mergebot.FailedTargetsFile{Version: mergebot.FailedTargetsVersion, Complete: true, GlobalNames: []string{"MODULE.bazel"},
			Packages: []string{"", "pkg"}, BazelOptions: options, LegDefects: &[]string{}, Targets: targets}
	}
	failed := func(record string) mergebot.FailedTarget {
		return mergebot.FailedTarget{Label: "//pkg:x_test", Status: "FAILED", Inputs: inputs, Records: []string{record}}
	}
	evicted := mergebot.FailedTarget{Label: "//pkg:x_test", Status: "FAILED_TO_BUILD", Inputs: inputs,
		Class: "actionRewinding.LOST_INPUT_TOO_MANY_TIMES", Infrastructure: true, Log: "pkg/x.go: lost input"}
	faulted := file(evicted)
	faulted.Infrastructure = evicted.BuildFailureMark()
	jobs := []mergebot.FailedJob{{Name: job, Evidence: mergebot.FailedTargetEvidence{File: file(failed("assertion X"))}}}
	members := []mergebot.MemberChange{change(7, "pkg/x.go")}
	for _, tc := range []struct {
		name   string
		second *mergebot.FailedTargetsFile
		want   mergebot.CauseVerdict
		leave  []int
	}{
		{"a fault of the build service in the second base run", faulted, mergebot.CauseLands, nil},
		{"control: other failure records in the second base run", file(failed("assertion Y")), mergebot.CauseLeaves, []int{7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := []mergebot.BaseFile{
				{Run: 90, Attempt: 1, Job: job, File: file(failed("assertion X"))},
				{Run: 91, Attempt: 1, Job: job, File: tc.second},
			}
			wantVerdict(t, mergebot.FindStagingCause(jobs, members, base), tc.want, tc.leave)
		})
	}
}

// A base run's failed-target file shows that the base already fails a target only where it reads
// as a cause of its own. A file marked for a Bazel exit that gives its job no result (8, or 36 where
// it names the build graph and the files the job runs) or for an exit a member's change can cause
// (33) is not compared, so the member whose change reaches the same failure leaves. The same file
// with no exit clears that failure, and the group lands.
func TestMergeBotStagingBaseSkipsABaseFileThatSetsAnExit(t *testing.T) {
	t.Parallel()
	const job = "test-x86_64 (1)"
	failed := mergebot.FailedTarget{Label: "//pkg:x_test", Status: "FAILED", Inputs: []string{"pkg/BUILD.bazel", "pkg/x.go"}, Records: []string{"assertion X"}}
	file := func(exit int32) *mergebot.FailedTargetsFile {
		f := &mergebot.FailedTargetsFile{Version: mergebot.FailedTargetsVersion, Complete: true, GlobalNames: []string{"MODULE.bazel"},
			Packages: []string{"", "pkg"}, BazelOptions: []string{"--config=ci"}, LegDefects: &[]string{}, ExecutedFiles: &[]string{},
			Targets: []mergebot.FailedTarget{failed}}
		if exit != 0 {
			f.Complete, f.Infrastructure, f.InfrastructureExit = false, fmt.Sprintf("Bazel exited %d, none of 0, 1 and 3", exit), exit
			f.LegDefects = &[]string{fmt.Sprintf("the verdict is FAIL, complete false: BuildFinished exit %d", exit)}
		}
		return f
	}
	jobs := []mergebot.FailedJob{{Name: job, Evidence: mergebot.FailedTargetEvidence{File: file(0)}}}
	members := []mergebot.MemberChange{change(7, "pkg/x.go")}
	for _, tc := range []struct {
		name  string
		exit  int32
		want  mergebot.CauseVerdict
		leave []int
	}{
		{"control: a base file with no exit", 0, mergebot.CauseLands, nil},
		{"a base file whose Bazel was interrupted", 8, mergebot.CauseLeaves, []int{7}},
		{"a base file whose Bazel exited 36", 36, mergebot.CauseLeaves, []int{7}},
		{"a base file whose Bazel exited 33", 33, mergebot.CauseLeaves, []int{7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := []mergebot.BaseFile{{Run: 90, Attempt: 1, Job: job, File: file(tc.exit)}}
			wantVerdict(t, mergebot.FindStagingCause(jobs, members, base), tc.want, tc.leave)
		})
	}
}

// The writer records how many failed targets it left out of the file, as failed_targets_left_out:
// each one whose inputs did not read whole and each one it cut to fit the reader's size. A file
// marked for a Bazel exit of the build service (32, 34, 36, 38 or 39) gives no result only where
// that count is 0, whatever the words of its leg defects, also where the cut dropped them. A file
// with no count, as an older writer writes it, keeps every failed target only where no leg defect
// ends with the words that writer gives a target it leaves out and its leg defects were not dropped.
func TestMergeBotRedGroupReadsTheCountOfLeftOutTargets(t *testing.T) {
	t.Parallel()
	const mark = "Bazel exited 36, none of 0, 1 and 3"
	exitDefect := "the verdict is FAIL, complete false: BuildFinished exit 36"
	unreached := []mergebot.MemberChange{change(1, "b/b.go"), change(2, "a/README.md")}
	jobs := func(t *testing.T, leftOut string, legDefects *[]string) []mergebot.FailedJob {
		t.Helper()
		var file mergebot.FailedTargetsFile
		if err := json.Unmarshal(marked(t, failedTargets(t, false, aTest), mark, 36), &file); err != nil {
			t.Fatal(err)
		}
		file.LegDefects = legDefects
		data, err := json.Marshal(file)
		if err != nil {
			t.Fatal(err)
		}
		if leftOut != "" {
			data = []byte(strings.Replace(string(data), `{"version":2,`, `{"version":2,"failed_targets_left_out":`+leftOut+`,`, 1))
		}
		return failureEntries(data)
	}
	for _, tc := range []struct {
		name       string
		leftOut    string
		legDefects *[]string
		want       mergebot.CauseVerdict
	}{
		{"one failed target left out, in other words", "1", &[]string{exitDefect, "//b:b_test did not read"}, mergebot.CauseSplits},
		{"no failed target left out", "0", &[]string{exitDefect}, mergebot.CauseRunsAgain},
		{"no failed target left out, the leg defects dropped", "0", nil, mergebot.CauseRunsAgain},
		{"no count, a failed target left out", "", &[]string{exitDefect, "//b:b_test" + mergebot.LeftOutUnread}, mergebot.CauseSplits},
		{"no count, the leg defects dropped", "", nil, mergebot.CauseSplits},
		{"no count, every failed target kept", "", &[]string{exitDefect}, mergebot.CauseRunsAgain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := mergebot.FindCause(jobs(t, tc.leftOut, tc.legDefects), unreached)
			if tc.want == mergebot.CauseSplits && !strings.Contains(c.Unknown, mark) {
				t.Fatalf("cause %+v, want an unknown cause that copies %q", c, mark)
			}
			wantVerdict(t, c, tc.want, nil)
		})
	}
}
