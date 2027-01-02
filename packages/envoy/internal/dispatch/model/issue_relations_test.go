package model

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestAnIssueEventHoldsBlockedByAlone(t *testing.T) {
	t.Parallel()
	for _, issue := range []Issue{
		{},
		{BlockedBy: []string{"CORE-2"}, Needs: []string{"CORE-2"}},
	} {
		payload := NewIssueEventPayload(issue, ReferenceChanges{})
		if payload.Issue.Needs != nil {
			t.Fatalf("the payload's issue holds needs %v, which the event does not send", payload.Issue.Needs)
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		var blockedBy []string
		if err := json.Unmarshal(fields["blocked_by"], &blockedBy); err != nil || blockedBy == nil || !slices.Equal(blockedBy, issue.BlockedBy) {
			t.Fatalf("blocked_by = %s, want %v, err %v", fields["blocked_by"], issue.BlockedBy, err)
		}
		if needs, sent := fields["needs"]; sent {
			t.Fatalf("the event holds needs %s beside blocked_by", needs)
		}
	}
}

func TestIssueDependencyCopiesFollowStoredBlockedBy(t *testing.T) {
	t.Parallel()
	for _, stored := range [][]string{nil, {}, {"CORE-2"}} {
		blockedBy, needs := stored, []string{"IGNORED-1"}
		NormalizeIssueDependencies(&blockedBy, &needs)
		if blockedBy == nil || needs == nil || !slices.Equal(blockedBy, stored) || !slices.Equal(needs, stored) {
			t.Fatalf("stored %v: blocked_by %v, needs %v", stored, blockedBy, needs)
		}
	}
}
