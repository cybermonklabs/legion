package mergebot_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const (
	wholeTreeGazelle  = "//:gazelle_test"
	wholeTreeMarkdown = "docs/solutions/github/join-a-job-to-the-ci-router.md"
	wholeTreeDesign   = "packages/design/BUILD.bazel"
)

// The Markdown path is an input of //:tree, but the Gazelle diff names only the BUILD file.
const markdownWholeTreeFile = `{
  "version": 2,
  "complete": false,
  "reason": "//:gazelle_test has tag no-sandbox",
  "bazel_options": ["--config=ci"],
  "leg_defects": [],
  "global_names": ["go.mod", "go.work"],
  "packages": ["", "packages/design"],
  "targets": [{
    "label": "//:gazelle_test", "status": "FAILED", "whole_tree": true,
    "inputs": ["BUILD.bazel", "docs/solutions/github/join-a-job-to-the-ci-router.md", "packages/design/BUILD.bazel"],
    "records": ["packages/design/BUILD.bazel: diff"],
    "named_paths": ["packages/design/BUILD.bazel"],
    "defects": ["no-sandbox"]
  }]
}`

type wholeTreeChanges struct {
	*stagingReads
	files map[int][]string
}

func (r wholeTreeChanges) Changes(_ context.Context, _ string, n int, _ string) (mergebot.MemberChange, error) {
	return mergebot.MemberChange{Number: n, Files: r.files[n]}, nil
}

func markdownWholeTreeRig(t *testing.T, numbers ...int) *stagingRig {
	t.Helper()
	members := make([]mergebot.Member, 0, len(numbers))
	for _, n := range numbers {
		members = append(members, mergebot.Member{Number: n, Head: fmt.Sprintf("head-%d", n)})
	}
	r := redGroupRig(t, members, false, zTest)
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries([]byte(markdownWholeTreeFile))}
	r.b.StagingGitHub = wholeTreeChanges{r.g, map[int][]string{1: {wholeTreeMarkdown}, 2: {wholeTreeDesign}}}
	return r
}

func TestMergeBotWholeTreeTarget(t *testing.T) {
	t.Run("markdown_member_not_named", func(t *testing.T) {
		r := markdownWholeTreeRig(t, 1, 2)
		r.step(t)
		requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, wholeTreeGazelle, 2)
		r.step(t)
		staged := r.all(t)
		if len(staged) != 2 || !slices.Equal(stagedNumbers(staged[1]), []int{1}) {
			t.Fatalf("stagings = %+v; want a second staging with only the Markdown member", staged)
		}
	})
	t.Run("markdown_single_not_own_failure", func(t *testing.T) {
		r := markdownWholeTreeRig(t, 1)
		r.step(t)
		requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftFailedAlone, wholeTreeGazelle, 1)
	})
}
