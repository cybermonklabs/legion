package mergebot_test

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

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
// splits. So does an artifact the reader cannot read, one of a version it does not know, one with
// no build graph and one with no failed target. Beside such a job, or one that wrote no artifact,
// a member that another job's failed test proves as its only possible cause still leaves; with no
// such member the group splits. A fault in the file of the proving test, or a member change the
// reader could not read, keeps every member in.
func TestMergeBotRedGroupSplitsWhenTheCauseIsUnknown(t *testing.T) {
	t.Parallel()
	members := []mergebot.MemberChange{change(1, "a/a.go"), change(2, "b/b.go")}
	current := fmt.Sprintf(`"version":%d`, mergebot.FailedTargetsVersion)
	wrongVersion := strings.Replace(string(failedTargets(t, true, aTest)), current, `"version":99`, 1)
	if wrongVersion == string(failedTargets(t, true, aTest)) {
		t.Fatalf("the fixture holds no %s to replace", current)
	}
	noGraph := editFile(t, failedTargets(t, true, nil), func(f *mergebot.FailedTargetsFile) {
		f.Packages = nil
		f.Targets = []mergebot.FailedTarget{{Label: "//b:b_test", Status: "FAILED", Inputs: []string{"b/b.go"}}}
	})
	unbuilt := mergebot.FailedTarget{Label: "//b:gen", Status: "FAILED_TO_BUILD"}
	unbuiltBeside := editFile(t, failedTargets(t, true, nil), func(f *mergebot.FailedTargetsFile) { f.Targets = []mergebot.FailedTarget{unbuilt} })
	unbuiltWith := editFile(t, failedTargets(t, true, aTest), func(f *mergebot.FailedTargetsFile) { f.Targets = append(f.Targets, unbuilt) })
	marked := editFile(t, failedTargets(t, true, aTest), func(f *mergebot.FailedTargetsFile) { f.Infrastructure = "Bazel ended with no exit code" })
	for _, tc := range []struct {
		name      string
		artifacts [][]byte
		members   []mergebot.MemberChange
		ownWords  bool
		verdict   mergebot.CauseVerdict
		leave     []int
	}{
		{name: "no artifact", ownWords: true, verdict: mergebot.CauseSplits},
		{name: "a failed job that wrote none", artifacts: [][]byte{failedTargets(t, true, aTest), nil}, ownWords: true, verdict: mergebot.CauseLeaves, leave: []int{1}},
		{name: "a failed job that wrote none beside a test no member reaches", artifacts: [][]byte{failedTargets(t, true, aTest), nil},
			members: []mergebot.MemberChange{change(2, "b/b.go")}, ownWords: true, verdict: mergebot.CauseSplits},
		{name: "a failed job that wrote none beside a test two members reach", artifacts: [][]byte{nil, failedTargets(t, true, aTest)},
			members: []mergebot.MemberChange{change(1, "a/a.go"), change(2, "a/BUILD.bazel")}, ownWords: true, verdict: mergebot.CauseSplits},
		{name: "a failed job that wrote none and a truncated member", artifacts: [][]byte{failedTargets(t, true, aTest), nil},
			members: []mergebot.MemberChange{change(1, "a/a.go"), {Number: 2, Truncated: true}}, ownWords: true, verdict: mergebot.CauseSplits},
		{name: "bytes that are no JSON", artifacts: [][]byte{[]byte("not json")}, verdict: mergebot.CauseSplits},
		{name: "bytes that are no JSON beside a proving test", artifacts: [][]byte{failedTargets(t, true, aTest), []byte("not json")}, verdict: mergebot.CauseLeaves, leave: []int{1}},
		{name: "a version this reader does not know", artifacts: [][]byte{[]byte(wrongVersion)}, ownWords: true, verdict: mergebot.CauseSplits},
		{name: "a version this reader does not know beside a proving test", artifacts: [][]byte{failedTargets(t, true, aTest), []byte(wrongVersion)}, ownWords: true, verdict: mergebot.CauseLeaves, leave: []int{1}},
		{name: "no build graph beside a proving test", artifacts: [][]byte{noGraph, failedTargets(t, true, aTest)}, ownWords: true, verdict: mergebot.CauseLeaves, leave: []int{1}},
		{name: "no failed target in any file", artifacts: [][]byte{failedTargets(t, true, nil)}, ownWords: true, verdict: mergebot.CauseSplits},
		{name: "a file with no failed target beside a proving test", artifacts: [][]byte{failedTargets(t, true, aTest), failedTargets(t, true, nil)}, ownWords: true, verdict: mergebot.CauseLeaves, leave: []int{1}},
		{name: "a target that failed to build for no known cause in another file", artifacts: [][]byte{unbuiltBeside, failedTargets(t, true, aTest)}, verdict: mergebot.CauseLeaves, leave: []int{1}},
		{name: "a target that failed to build for no known cause beside the proving test", artifacts: [][]byte{unbuiltWith}, verdict: mergebot.CauseSplits},
		{name: "an infrastructure mark on the proving test's file", artifacts: [][]byte{marked}, verdict: mergebot.CauseSplits},
	} {
		changes := members
		if tc.members != nil {
			changes = tc.members
		}
		c := mergebot.FindCause(failureEntries(tc.artifacts...), changes)
		if c.Unknown == "" {
			t.Errorf("%s: cause %+v, want unknown", tc.name, c)
			continue
		}
		if c.UnknownNamesOnlyMembers != tc.ownWords {
			t.Errorf("%s: cause %+v says that it names only members: %t, want %t", tc.name, c, c.UnknownNamesOnlyMembers, tc.ownWords)
		}
		if got, leave := c.Verdict(); got != tc.verdict || !slices.Equal(leave, tc.leave) {
			t.Errorf("%s: verdict %q leaving %v, want %q leaving %v", tc.name, got, leave, tc.verdict, tc.leave)
		}
	}
}

func editFile(t *testing.T, data []byte, edit func(*mergebot.FailedTargetsFile)) []byte {
	t.Helper()
	var file mergebot.FailedTargetsFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	edit(&file)
	out, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A staging run where another job shows no member as the only cause of a failure, and a failed
// test reaches #2 alone, ends with #2 leaving for that test, and the run's record names #2. Such a
// job wrote no failed-target file, wrote one the reader cannot read, or ran past its time limit. A
// bot that lets such a job split the group fails here. A fault in the proving test's own file
// still splits the group, and so does a job past its time limit beside a test no member reaches.
func TestMergeBotRedGroupAProvenMemberLeavesBesideAJobThatProvesNothing(t *testing.T) {
	t.Parallel()
	marked := editFile(t, failedTargets(t, true, xTest), func(f *mergebot.FailedTargetsFile) { f.Infrastructure = "Bazel ended with no exit code" })
	for _, tc := range []struct {
		name     string
		files    [][]byte
		timedOut bool
		leaves   bool
	}{
		{name: "no_file", files: [][]byte{failedTargets(t, true, xTest), nil}, leaves: true},
		{name: "unreadable_file", files: [][]byte{failedTargets(t, true, xTest), []byte("not json")}, leaves: true},
		{name: "timed_out_job", files: [][]byte{failedTargets(t, true, xTest)}, timedOut: true, leaves: true},
		{name: "fault_in_the_proving_file", files: [][]byte{marked}},
		{name: "timed_out_job_beside_a_test_no_member_reaches", files: [][]byte{failedTargets(t, true, zTest)}, timedOut: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.g.jobs[100] = redStagingJobs()
			if tc.timedOut {
				r.g.jobs[100] = append(r.g.jobs[100], mergebot.RunJob{Name: "go (2)", HeadSHA: "sha", Status: "completed", Conclusion: "timed_out", Steps: 1})
			}
			r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(tc.files...)}
			r.step(t)
			if !tc.leaves {
				requireDepartures(t, r, mergebot.StagingSplits)
				return
			}
			requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, "//pkg:x_test", 2)
			s := r.first(t)
			causes, err := r.s.RunCausesBetween(t.Context(), stagingRepo, s.StartedAt, s.EndedAt.Add(time.Microsecond))
			if err != nil || len(causes) != 1 || causes[0].Verdict != string(mergebot.CauseLeaves) || !slices.Equal(causes[0].Named, []int{2}) ||
				!slices.Equal(causes[0].Tests, []string{"//pkg:x_test"}) {
				t.Fatalf("run causes = %+v, %v; want one that names #2 for //pkg:x_test", causes, err)
			}
		})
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

// A target that failed to build for a cause of infrastructure (every class but the action's own
// error, such as a remote cache's eviction), or with no log line or failure class to show the
// failure is its action's own, names no member, even one whose change alone reaches it: the cause
// is unknown, and the group splits, unless a failed target of another file names one member alone,
// which then leaves. So does a file the writer marks infrastructure, for a Bazel exit none of 0, 1
// and 3 or a build failure of the verdict that names no member, kept in the file or not. A
// member's own compile error still names that member, with its log line, and a failed test needs
// no log line.
// On a staging, the infrastructure failure leaves no departure, and the compile error's departure
// keeps its log line for R8's comment. A one-member staging whose run exited 36 with a failed test
// that no member reaches, or that its member alone reaches, ends with an unknown cause, not that
// member's departure.
func TestMergeBotRedGroupNamesNoMemberForAnInfrastructureBuildFailure(t *testing.T) {
	t.Parallel()
	const line = "a/a.go:3:2: undefined: b"
	members := []mergebot.MemberChange{change(1, "b/b.go"), change(2, "a/a.go")}
	for _, tc := range []struct {
		name, class string
		infra       bool
		log, reason string
	}{
		{"an infrastructure class", "spawn.REMOTE_CACHE_EVICTED", true, line, "spawn.REMOTE_CACHE_EVICTED"},
		{"no log line", "spawn.NON_ZERO_EXIT", false, "", "no log"},
		{"no failure class", "", false, line, "no failure class"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := mergebot.FindCause(failureEntries(buildFailure(t, tc.class, tc.infra, tc.log)), members)
			if !strings.Contains(c.Unknown, "//a:a_test") || !strings.Contains(c.Unknown, tc.reason) || c.UnknownNamesOnlyMembers {
				t.Fatalf("cause %+v, want an unknown cause that copies //a:a_test and %q", c, tc.reason)
			}
			wantVerdict(t, c, mergebot.CauseSplits, nil)
			beside := failedTargets(t, true, map[string][]string{"//b:b_test": {"b/BUILD.bazel", "b/b.go"}})
			c = mergebot.FindCause(failureEntries(beside, buildFailure(t, tc.class, tc.infra, tc.log)), members)
			wantVerdict(t, c, mergebot.CauseLeaves, []int{1})
		})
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
	staging := func(t *testing.T, class string, infra bool) (*stagingRig, []mergebot.StagingLeft) {
		t.Helper()
		var file mergebot.FailedTargetsFile
		if err := json.Unmarshal(stagingFile(t, "staging-failed-targets.json"), &file); err != nil {
			t.Fatal(err)
		}
		file.Targets[0].Status, file.Targets[0].Class, file.Targets[0].Infrastructure, file.Targets[0].Log = "FAILED_TO_BUILD", class, infra, "pkg/x.go:7:1: syntax error"
		file.Targets[0].FailedInputKeys = nil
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
	t.Run("a staging's infrastructure failure", func(t *testing.T) {
		t.Parallel()
		r, left := staging(t, "spawn.EXEC_IO_EXCEPTION", true)
		if s := r.first(t); s.Verdict != mergebot.StagingSplits || len(left) != 0 {
			t.Fatalf("verdict %s, departures %+v; want a split and no departure; %s", s.Verdict, left, r.logs.String())
		}
	})
	t.Run("a staging's compile error", func(t *testing.T) {
		t.Parallel()
		r, left := staging(t, "spawn.NON_ZERO_EXIT", false)
		if s := r.first(t); s.Verdict != mergebot.StagingLeaves || len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftOwnFailure ||
			left[0].Test != "//pkg:x_test" || left[0].Log != "pkg/x.go:7:1: syntax error" {
			t.Fatalf("verdict %s, departures %+v; want #2 to leave with its log line; %s", s.Verdict, left, r.logs.String())
		}
	})
	// exited is the failed-target file of the one failed test given that the writer writes for a
	// run that exited 36: not complete, and marked infrastructure.
	exited := func(t *testing.T, targets map[string][]string) []byte {
		t.Helper()
		var file mergebot.FailedTargetsFile
		if err := json.Unmarshal(failedTargets(t, false, targets), &file); err != nil {
			t.Fatal(err)
		}
		file.Infrastructure = "Bazel exited 36, none of 0, 1 and 3"
		data, err := json.Marshal(file)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	for _, tc := range []struct {
		name    string
		targets map[string][]string
		member  mergebot.Member
	}{
		{"a one-member staging that exited 36, its failed test reached by no member", zTest, mergebot.Member{Number: 1, Head: "head-1"}},
		{"a one-member staging that exited 36, its failed test reached by its member alone", xTest, mergebot.Member{Number: 2, Head: "head-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := redGroupRig(t, []mergebot.Member{tc.member}, false, tc.targets)
			r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(exited(t, tc.targets))}
			r.step(t)
			if s := r.first(t); s.Verdict != mergebot.StagingUnknown || len(recoveryLeft(t, r)) != 0 {
				t.Fatalf("verdict %s, departures %+v; want an unknown cause and no departure; %s", s.Verdict, recoveryLeft(t, r), r.logs.String())
			}
		})
	}
	t.Run("a file marked infrastructure", func(t *testing.T) {
		t.Parallel()
		c := mergebot.FindCause(failureEntries(exited(t, aTest)), members)
		if !strings.Contains(c.Unknown, "Bazel exited 36") || len(c.Targets) != 1 || c.UnknownNamesOnlyMembers {
			t.Fatalf("cause %+v, want unknown for the exit, its failed test kept", c)
		}
		wantVerdict(t, c, mergebot.CauseSplits, nil)
	})
	for _, row := range []struct {
		name    string
		targets []mergebot.FailedTarget
	}{
		{"unread memory counters", []mergebot.FailedTarget{{Label: "//a:a_test", Status: "FAILED"}}},
		{"copied build failure", []mergebot.FailedTarget{{Label: "//a:a_test", Status: "FAILED_TO_BUILD", Class: "worker.NO_RESPONSE"}}},
		{"no failed target", nil},
	} {
		t.Run("targets-only infrastructure with "+row.name, func(t *testing.T) {
			t.Parallel()
			file := mergebot.FailedTargetsFile{
				Version: mergebot.FailedTargetsVersion, TargetsOnly: true,
				Infrastructure: "runner failure mentioning #42", Targets: row.targets,
			}
			c := mergebot.FindCause([]mergebot.FailedJob{{Evidence: mergebot.FailedTargetEvidence{File: &file}}}, members)
			if !strings.Contains(c.Unknown, file.Infrastructure) || c.UnknownNamesOnlyMembers {
				t.Fatalf("cause %+v, want the original infrastructure reason with unknown names", c)
			}
			wantVerdict(t, c, mergebot.CauseSplits, nil)
		})
	}
}
