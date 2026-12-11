package model

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestIssueEventsKeepEqualDependencySpellings(t *testing.T) {
	t.Parallel()
	for _, issue := range []Issue{
		{},
		{Needs: []string{"CORE-2"}},
		{BlockedBy: []string{"CORE-2"}},
		{Needs: []string{}, BlockedBy: []string{"CORE-3"}},
	} {
		payload := NewIssueEventPayload(issue, ReferenceChanges{})
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		var needs, blockedBy []string
		if err := json.Unmarshal(fields["needs"], &needs); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(fields["blocked_by"], &blockedBy); err != nil {
			t.Fatal(err)
		}
		if needs == nil || blockedBy == nil || !slices.Equal(needs, blockedBy) {
			t.Fatalf("dependency spellings differ or are null: %s", encoded)
		}
		want := issue.Needs
		if want == nil {
			want = issue.BlockedBy
		}
		if !slices.Equal(needs, want) {
			t.Fatalf("needs = %v, want %v", needs, want)
		}
	}
}
