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

func TestMergeBotRedGroupLandsWhenNoMemberReachesTheFailedTest(t *testing.T) {
	t.Parallel()
	c := mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), []mergebot.MemberChange{change(1, "b/b.go"), change(2, "a/README.md")})
	if c.Unknown != "" || len(c.Targets) != 1 || len(c.Targets[0].Members) != 0 {
		t.Fatalf("cause %+v, want //a:a_test reached by no member", c)
	}
	wantVerdict(t, c, mergebot.CauseLands, nil)
}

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

func TestMergeBotRedGroupTwoMembersReachingTheFailedTestSplit(t *testing.T) {
	t.Parallel()
	c := mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), []mergebot.MemberChange{change(1, "a/BUILD.bazel"), change(2, "a/a.go"), change(3, "b/b.go")})
	if c.Unknown != "" || !slices.Equal(reachers(t, c, "//a:a_test"), []int{1, 2}) {
		t.Fatalf("cause %+v, want //a:a_test reached by #1 and #2", c)
	}
	wantVerdict(t, c, mergebot.CauseSplits, nil)
}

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
		if got, leave := c.Verdict(); got != mergebot.CauseSplits || leave != nil {
			t.Errorf("%s: verdict %q leaving %v, want %q", name, got, leave, mergebot.CauseSplits)
		}
	}
}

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

func TestMergeBotRedGroupAGlobalFileReachesEveryFailedTest(t *testing.T) {
	t.Parallel()
	for _, global := range []string{"MODULE.bazel", "packages/x/go.mod", "bazel/go/defs.bzl", ".github/workflows/ci-job-x.yaml"} {
		c := mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), []mergebot.MemberChange{change(1, "b/b.go"), change(2, global)})
		if got := reachers(t, c, "//a:a_test"); !slices.Equal(got, []int{2}) {
			t.Errorf("a change to %s: cause %+v, want //a:a_test reached by #2", global, c)
		}
	}
	c := mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), []mergebot.MemberChange{{Number: 3, Removed: []string{"bazel/old.bzl"}}})
	if got := reachers(t, c, "//a:a_test"); !slices.Equal(got, []int{3}) {
		t.Errorf("a removed .bzl: cause %+v, want //a:a_test reached by #3", c)
	}
	c = mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), []mergebot.MemberChange{change(4, ".github/workflows-notes.md")})
	if got := reachers(t, c, "//a:a_test"); len(got) != 0 {
		t.Errorf("a file beside the workflows directory: cause %+v, want //a:a_test reached by none", c)
	}
}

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

func TestMergeBotRedGroupATruncatedFileListLeavesTheCauseUnknown(t *testing.T) {
	t.Parallel()
	c := mergebot.FindCause(failureEntries(failedTargets(t, true, aTest)), []mergebot.MemberChange{change(1, "b/b.go"), {Number: 2, Files: []string{"b/c.go"}, Truncated: true}})
	if c.Unknown == "" {
		t.Fatal("truncated changes were treated as a known cause")
	}
	wantVerdict(t, c, mergebot.CauseSplits, nil)
}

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
			if !strings.Contains(c.Unknown, "//a:a_test") || !strings.Contains(c.Unknown, tc.reason) {
				t.Fatalf("cause %+v, want an unknown cause naming //a:a_test and %q", c, tc.reason)
			}
			wantVerdict(t, c, mergebot.CauseSplits, nil)
			beside := failedTargets(t, true, map[string][]string{"//b:b_test": {"b/BUILD.bazel", "b/b.go"}})
			c = mergebot.FindCause(failureEntries(beside, buildFailure(t, tc.class, tc.infra, tc.log)), members)
			wantVerdict(t, c, mergebot.CauseSplits, nil)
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
		if !strings.Contains(c.Unknown, "Bazel exited 36") || len(c.Targets) != 1 {
			t.Fatalf("cause %+v, want unknown for the exit, its failed test kept", c)
		}
		wantVerdict(t, c, mergebot.CauseSplits, nil)
	})
}
