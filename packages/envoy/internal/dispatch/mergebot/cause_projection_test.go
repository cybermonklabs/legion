package mergebot

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRunCauseProjectionPreservesMetadataAndNeverMutatesInputs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		cause     Cause
		verdict   string
		decision  CauseVerdict
		named     []int
		tests     []string
		cancelled bool
	}{
		{name: "leaves", cause: Cause{Complete: true, Targets: []CauseTarget{{Label: "//z:test", Members: []int{3}}, {Label: "//a:test", Members: []int{1}}, {Label: "//a:test", Members: []int{1}}}}, verdict: "leaves", decision: CauseLeaves, named: []int{1, 3}, tests: []string{"//a:test", "//z:test"}},
		{name: "splits", cause: Cause{Complete: true, Cancelled: true, Targets: []CauseTarget{{Label: "//z:test", Members: []int{4, 2, 4}}, {Label: "//a:test", Members: []int{2, 3}}}}, verdict: "splits", decision: CauseSplits, named: []int{2, 3, 4}, tests: []string{"//a:test", "//z:test"}, cancelled: true},
		{name: "unknown_with_known_partial_targets", cause: Cause{Unknown: "another job has no metadata", Complete: true, Targets: []CauseTarget{{Label: "//z:test", Members: []int{2}}, {Label: "//a:test", Members: []int{1}}}}, verdict: "unknown", decision: CauseSplits, tests: []string{"//a:test", "//z:test"}},
		{name: "unrelated", cause: Cause{Complete: true, Targets: []CauseTarget{{Label: "//outside:test"}}}, verdict: "lands", decision: CauseLands, tests: []string{"//outside:test"}},
		{name: "cancelled_unrelated", cause: Cause{Complete: true, Cancelled: true, Targets: []CauseTarget{{Label: "//outside:test"}}}, verdict: "runs_again", decision: CauseRunsAgain, tests: []string{"//outside:test"}, cancelled: true},
		{name: "incomplete_unrelated", cause: Cause{Targets: []CauseTarget{{Label: "//outside:test"}}}, verdict: "splits", decision: CauseSplits, tests: []string{"//outside:test"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			metadata := RunCause{Repo: "acme/widgets", Run: 42, Attempt: 1, GroupSHA: "recorded-sha", At: time.Now().UTC(), Verdict: "old", Named: []int{99}, Tests: []string{"old"}, Cancelled: !tc.cancelled}
			beforeMetadata, err := json.Marshal(metadata)
			if err != nil {
				t.Fatal(err)
			}
			beforeCause, err := json.Marshal(tc.cause)
			if err != nil {
				t.Fatal(err)
			}
			got, decision := runCauseOf(metadata, tc.cause)
			if decision != tc.decision {
				t.Fatalf("typed decision=%s, want %s", decision, tc.decision)
			}
			if got.Repo != metadata.Repo || got.Run != 42 || got.Attempt != 1 || got.GroupSHA != "recorded-sha" || !got.At.Equal(metadata.At) {
				t.Fatalf("projection changed caller metadata: %+v", got)
			}
			if got.Verdict != tc.verdict || !reflect.DeepEqual(got.Named, tc.named) || !reflect.DeepEqual(got.Tests, tc.tests) || got.Cancelled != tc.cancelled {
				t.Fatalf("cause projection = %+v", got)
			}
			afterMetadata, err := json.Marshal(metadata)
			if err != nil {
				t.Fatal(err)
			}
			afterCause, err := json.Marshal(tc.cause)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(beforeMetadata, afterMetadata) || !bytes.Equal(beforeCause, afterCause) {
				t.Fatal("projection mutated caller metadata or the cause")
			}
		})
	}
}

// GitHub's merge queue names each merge group's branch after the pull request and the group's
// base: gh-readonly-queue/main/pr-<number>-<commit>, the commit 40 hex digits in a repository whose
// objects GitHub names in SHA-1 and 64 in one it names in SHA-256. Either is a merge group's ref,
// with the pull request read from it; any other length is none.
func TestAMergeGroupRefNamesItsBaseInEitherObjectFormat(t *testing.T) {
	t.Parallel()
	for _, base := range []string{strings.Repeat("f6", 20), strings.Repeat("f6", 32)} {
		match := mergeGroupRef.FindStringSubmatch("refs/heads/gh-readonly-queue/main/pr-8338-" + base)
		if match == nil || match[1] != "8338" {
			t.Errorf("the merge group ref at a %d-digit base reads %q, want pull request 8338", len(base), match)
		}
	}
	for _, base := range []string{strings.Repeat("f", 39), strings.Repeat("f", 41), strings.Repeat("f", 63), strings.Repeat("f", 65)} {
		if match := mergeGroupRef.FindStringSubmatch("refs/heads/gh-readonly-queue/main/pr-8338-" + base); match != nil {
			t.Errorf("the ref at a %d-digit base reads as a merge group's %q, want none", len(base), match)
		}
	}
}
