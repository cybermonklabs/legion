package mergebot

import (
	"bytes"
	"encoding/json"
	"reflect"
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
