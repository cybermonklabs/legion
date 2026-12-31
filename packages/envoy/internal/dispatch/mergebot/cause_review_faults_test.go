package mergebot_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// The cases of the INFRA-8286 reviewer's fault file (zz_fault_test.go) for findings 2, 3 and 4 of
// review 6572025622, each with the verdict it must give. The files are as a writer writes them:
// where a row needs what this change's writer adds, executed_files or the package of the target
// that --run_under labels in global_dirs, the row names it, and the writer's own tests
// (cmd/merge-bot-check) show that it writes them.
func TestMergeBotReviewFaultsFindTheirCauses(t *testing.T) {
	t.Parallel()
	const head = `"version":2,"global_names":[".bazelrc","MODULE.bazel","WORKSPACE","go.mod"],"global_suffixes":[".bzl"],"global_dirs":%s,"packages":["","a","b","bazel/sh","docs"],"leg_defects":%s,"bazel_options":["--config=ci"]%s`
	mark := func(exit int) string {
		return fmt.Sprintf(`,"infrastructure":"Bazel exited %d, none of 0, 1 and 3","infrastructure_exit":%d`, exit, exit)
	}
	const (
		none     = `["the verdict names no failed target"]`
		noDirs   = `[]`
		runUnder = `["bazel/sh"]`
		older    = ``
		executed = `,"executed_files":[".github/scripts/ci-build-and-test.sh",".github/workflows/ci.yaml"]`
	)
	file := func(dirs, defects, listed, rest string) string {
		return `{` + fmt.Sprintf(head, dirs, defects, listed) + rest + `}`
	}
	script := mergebot.MemberChange{Number: 1, Files: []string{".github/scripts/ci-build-and-test.sh"}}
	wrapper := mergebot.MemberChange{Number: 1, Files: []string{"bazel/sh/test-path.sh"}}
	doc := mergebot.MemberChange{Number: 1, Files: []string{"docs/x.md"}}
	other := mergebot.MemberChange{Number: 2, Files: []string{"b/other.go"}}
	failed := `{"label":"//a:a_test","status":"FAILED","inputs":["a/BUILD.bazel","a/a.go",".github/scripts/ci-build-and-test.sh"]}`
	lost := `{"label":"//a:lib","status":"FAILED_TO_BUILD","class":"actionRewinding.LOST_INPUT_TOO_MANY_TIMES","infrastructure":true,"inputs":["a/BUILD.bazel","a/lib.go",".github/scripts/ci-build-and-test.sh"]}`
	lostMark := `,"infrastructure":"//a:lib failed to build for a cause of infrastructure (actionRewinding.LOST_INPUT_TOO_MANY_TIMES)"`
	whole := `{"label":"//:format_test","status":"FAILED","whole_tree":true,"named_paths":["a/BUILD.bazel"],"inputs":["BUILD.bazel","a/BUILD.bazel","docs/x.md"]}`
	for _, tc := range []struct {
		name    string
		file    string
		members []mergebot.MemberChange
		want    mergebot.CauseVerdict
	}{
		// Finding 2: not runs_again (main gives splits).
		{"1 exit 36, no failed target, member changed the CI script, file of an older writer", file(noDirs, none, older, `,"complete":false`+mark(36)+`,"targets":[]`), []mergebot.MemberChange{script, other}, mergebot.CauseSplits},
		{"1 exit 36, no failed target, member changed the CI script, executed files listed", file(noDirs, none, executed, `,"complete":false`+mark(36)+`,"targets":[]`), []mergebot.MemberChange{script, other}, mergebot.CauseSplits},
		{"2 exit 32, no failed target, member changed the CI script, file of an older writer", file(noDirs, none, older, `,"complete":false`+mark(32)+`,"targets":[]`), []mergebot.MemberChange{script, other}, mergebot.CauseSplits},
		{"2 exit 32, no failed target, member changed the CI script, executed files listed", file(noDirs, none, executed, `,"complete":false`+mark(32)+`,"targets":[]`), []mergebot.MemberChange{script, other}, mergebot.CauseSplits},
		{"2 control: exit 32, no failed target, no member changed a file the job runs", file(noDirs, none, executed, `,"complete":false`+mark(32)+`,"targets":[]`), []mergebot.MemberChange{doc, other}, mergebot.CauseRunsAgain},
		{"3 exit 36, one failed target, member changed the CI script", file(noDirs, "[]", executed, `,"complete":true`+mark(36)+`,"targets":[`+failed+`]`), []mergebot.MemberChange{script, other}, mergebot.CauseSplits},
		// Finding 4: anything but lands, with the global_dirs the writer now writes.
		{"4 failed test, member changed the test wrapper", file(runUnder, "[]", executed, `,"complete":true,"targets":[`+failed+`]`), []mergebot.MemberChange{wrapper, other}, mergebot.CauseLeaves},
		{"5 failed test and lost cache, member changed the test wrapper", file(runUnder, "[]", executed, `,"complete":true`+lostMark+`,"targets":[`+failed+`,`+lost+`]`), []mergebot.MemberChange{wrapper, other}, mergebot.CauseSplits},
		// Row 6 stays lands; finding 3: row 7 runs again.
		{"6 whole-tree test names another path, no exit", file(noDirs, "[]", executed, `,"complete":true,"targets":[`+whole+`]`), []mergebot.MemberChange{doc, other}, mergebot.CauseLands},
		{"7 whole-tree test names another path, exit 36", file(noDirs, "[]", executed, `,"complete":true`+mark(36)+`,"targets":[`+whole+`]`), []mergebot.MemberChange{doc, other}, mergebot.CauseRunsAgain},
		{"7 control: whole-tree test, exit 36, member changed a named path", file(noDirs, "[]", executed, `,"complete":true`+mark(36)+`,"targets":[`+whole+`]`), []mergebot.MemberChange{{Number: 1, Files: []string{"a/BUILD.bazel"}}, other}, mergebot.CauseSplits},
	} {
		t.Run(strings.ReplaceAll(tc.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			evidence := mergebot.DecodeFailedTargets([]byte(tc.file))
			if evidence.DecodeError != nil {
				t.Fatalf("%s: %v", tc.name, evidence.DecodeError)
			}
			c := mergebot.FindStagingCause([]mergebot.FailedJob{{Name: "bazel", Evidence: evidence}}, tc.members, nil)
			if got, leave := c.Verdict(); got != tc.want {
				t.Fatalf("verdict %s leaving %v (unknown %q), want %s", got, leave, c.Unknown, tc.want)
			}
		})
	}
}
