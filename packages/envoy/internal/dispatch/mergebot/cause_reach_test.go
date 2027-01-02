package mergebot_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// A job that Bazel ended for a fault of the build service (exit 32, 34, 36, 38 or 39) with no
// failed target can still be a member's own fault, where the member changed a file that the job
// runs outside Bazel, such as a script or a tool that ci-executed.json lists. The file names those
// files once for the job, and a member that changed one makes the exit an unknown cause, so the
// group splits instead of running again. A member that changed another file leaves the run with no
// result. A file that does not list the files its job runs, as an older writer writes it, cannot
// show that no member changed one, so its exit is an unknown cause too.
func TestMergeBotRedGroupAFileTheJobRunsIsAPossibleCauseOfAServiceExit(t *testing.T) {
	t.Parallel()
	const script = ".github/ci/jobs/setup.sh"
	for _, exit := range []int32{32, 34, 36, 38, 39} {
		t.Run(fmt.Sprintf("exit_%d", exit), func(t *testing.T) {
			t.Parallel()
			mark := fmt.Sprintf("Bazel exited %d, none of 0, 1 and 3", exit)
			file := withExecutedFiles(t, marked(t, failedTargets(t, false, nil), mark, exit), []string{script, "tools/x.go"})
			for _, tc := range []struct {
				name, changed string
				want          mergebot.CauseVerdict
			}{
				{"a member changed a script the job runs", script, mergebot.CauseSplits},
				{"a member changed a tool the job runs", "tools/x.go", mergebot.CauseSplits},
				{"control: no member changed a file the job runs", "README.md", mergebot.CauseRunsAgain},
			} {
				c := mergebot.FindCause(failureEntries(file), []mergebot.MemberChange{change(1, "b/b.go"), change(2, tc.changed)})
				if tc.want == mergebot.CauseSplits && (!strings.Contains(c.Unknown, mark) || len(c.NoResult) != 0) {
					t.Fatalf("%s: cause %+v, want an unknown cause that copies %q and no job with no result", tc.name, c, mark)
				}
				if tc.want == mergebot.CauseRunsAgain && (c.Unknown != "" || len(c.NoResult) != 1) {
					t.Fatalf("%s: cause %+v, want the job with no result and no unknown cause", tc.name, c)
				}
				wantVerdict(t, c, tc.want, nil)
			}
			older := withExecutedFiles(t, marked(t, failedTargets(t, false, nil), mark, exit), nil)
			c := mergebot.FindCause(failureEntries(older), []mergebot.MemberChange{change(1, "b/b.go"), change(2, "README.md")})
			if !strings.Contains(c.Unknown, mark) || len(c.NoResult) != 0 {
				t.Fatalf("a file that lists no file the job runs: cause %+v, want an unknown cause that copies %q", c, mark)
			}
			wantVerdict(t, c, mergebot.CauseSplits, nil)
		})
	}
}

// On a staging, a failed test that reads the whole tree and names the paths of its failure can
// have been caused only by a member that changed one of those paths, their package or a global
// file. The reader finds the members of such a test by that one rule, also where Bazel exited for a
// fault of the build service: a member that changed only another input of the test leaves the run
// with no result, as it lands the group where Bazel gave no such exit, and a member that changed a
// named path makes the exit an unknown cause. Outside a staging the rule is the inputs' rule, so
// there such a member reaches the test. Only a test that failed names the paths of its failure, so
// a test that timed out takes the inputs' rule too.
func TestMergeBotStagingFindsTheMembersOfAWholeTreeTestByOneRule(t *testing.T) {
	t.Parallel()
	const label = "//:gazelle_test"
	var file mergebot.FailedTargetsFile
	if err := json.Unmarshal(failedTargets(t, true, map[string][]string{
		label: {"BUILD.bazel", "a/BUILD.bazel", "a/a.go", "b/BUILD.bazel", "b/b.go"},
	}), &file); err != nil {
		t.Fatal(err)
	}
	file.Targets[0].WholeTree, file.Targets[0].NamedPaths = true, []string{"a/a.go"}
	plain, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	const mark = "Bazel exited 36, none of 0, 1 and 3"
	exited := marked(t, plain, mark, 36)
	other := []mergebot.MemberChange{change(1, "README.md"), change(2, "b/b.go")}
	named := []mergebot.MemberChange{change(1, "README.md"), change(2, "a/a.go")}

	wantVerdict(t, mergebot.FindStagingCause(failureEntries(plain), other, nil), mergebot.CauseLands, nil)
	wantVerdict(t, mergebot.FindStagingCause(failureEntries(plain), named, nil), mergebot.CauseLeaves, []int{2})

	c := mergebot.FindStagingCause(failureEntries(exited), other, nil)
	if c.Unknown != "" || len(c.NoResult) != 1 || len(c.Targets) != 1 || len(c.Targets[0].Members) != 0 {
		t.Fatalf("exit 36, a member that changed an input the failure does not name: cause %+v, want the job with no result and %s naming no member", c, label)
	}
	wantVerdict(t, c, mergebot.CauseRunsAgain, nil)

	c = mergebot.FindStagingCause(failureEntries(exited), named, nil)
	if !strings.Contains(c.Unknown, mark) || len(c.NoResult) != 0 {
		t.Fatalf("exit 36, a member that changed a named path: cause %+v, want an unknown cause that copies %q", c, mark)
	}
	wantVerdict(t, c, mergebot.CauseSplits, nil)

	c = mergebot.FindCause(failureEntries(exited), other)
	if !strings.Contains(c.Unknown, mark) || len(c.NoResult) != 0 {
		t.Fatalf("exit 36 outside a staging, a member that changed an input: cause %+v, want an unknown cause that copies %q", c, mark)
	}
	wantVerdict(t, c, mergebot.CauseSplits, nil)

	file.Targets[0].Status = "TIMEOUT"
	timedOut, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	wantVerdict(t, mergebot.FindStagingCause(failureEntries(timedOut), other, nil), mergebot.CauseLeaves, []int{2})
}

// The writer names each checkout file that .bazelrc or MODULE.bazel names by its path, as
// global_files, and keeps its base name among the global names for a reader that does not read
// global_files. A member reaches such a file only by changing that path: a file of the same name in
// another directory reaches nothing, while a global name the file does not list by path, such as
// go.mod, still reaches every failed target wherever it is. A file with no global_files, as an older
// writer writes it, reads each global name as before, in every directory.
func TestMergeBotRedGroupAGlobalFileReachesOnlyByItsPath(t *testing.T) {
	t.Parallel()
	const older = `{"version":2,"complete":true,"global_names":["MODULE.bazel","downloader.cfg","go.mod","tool.pin"],"global_suffixes":[".bzl"],"global_dirs":[],"packages":["","a","b"],"targets":[{"label":"//a:a_test","status":"FAILED","inputs":["a/BUILD.bazel","a/a.go"]}]}`
	newer := strings.Replace(older, `"global_dirs":[]`, `"global_dirs":[],"global_files":[".github/actions/setup-bazel/downloader.cfg","tool.pin"]`, 1)
	for _, tc := range []struct {
		file, changed string
		want          mergebot.CauseVerdict
		leave         []int
	}{
		{newer, ".github/actions/setup-bazel/downloader.cfg", mergebot.CauseLeaves, []int{2}},
		{newer, "tool.pin", mergebot.CauseLeaves, []int{2}},
		{newer, "docs/downloader.cfg", mergebot.CauseLands, nil},
		{newer, "b/tool.pin", mergebot.CauseLands, nil},
		{newer, "b/go.mod", mergebot.CauseLeaves, []int{2}},
		{newer, "MODULE.bazel", mergebot.CauseLeaves, []int{2}},
		{older, "docs/downloader.cfg", mergebot.CauseLeaves, []int{2}},
		{older, "b/tool.pin", mergebot.CauseLeaves, []int{2}},
		{older, "README.md", mergebot.CauseLands, nil},
	} {
		c := mergebot.FindCause(failureEntries([]byte(tc.file)), []mergebot.MemberChange{change(1, "b/b.go"), change(2, tc.changed)})
		if got, leave := c.Verdict(); got != tc.want || !slices.Equal(leave, tc.leave) {
			t.Errorf("a change to %s, global_files given %t: %s leaving %v, want %s leaving %v (%+v)", tc.changed, tc.file == newer, got, leave, tc.want, tc.leave, c)
		}
	}
}
