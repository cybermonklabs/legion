package main

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestTheReplayResendsAMovedDueDate(t *testing.T) {
	t.Parallel()
	const dueDate = "2026-12-03"
	plan := rpPlan(t, rpOptions(), []string{
		rpIssueUpdate(1, rpSession, map[string]any{"title": "renamed", "due_date": nil}),
		rpIssueUpdate(2, rpSession, map[string]any{"title": "renamed", "due_date": dueDate}),
	}, nil)
	if len(plan.Actions) != 2 {
		t.Fatalf("planned %d actions, want one per issue update", len(plan.Actions))
	}
	action := plan.Actions[1]
	wantRoutes(t, action, []string{"GET /api/v1/issues/{key} [fields]"}, []string{"PATCH /api/v1/issues/{key} [fields]"})
	body, err := json.Marshal(lastBody(action))
	if err != nil {
		t.Fatal(err)
	}
	var update struct {
		DueDate string `json:"due_date"`
	}
	if err := json.Unmarshal(body, &update); err != nil {
		t.Fatal(err)
	}
	if update.DueDate != dueDate {
		t.Fatalf("replayed due date = %q, want %q", update.DueDate, dueDate)
	}
}

func TestTheReplayResendsNeedsFromNewAndHistoricalEvents(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fields map[string]any
		want   string
	}{
		{"historical", map[string]any{"blocked_by": []string{"ACME-2"}}, "ACME-2"},
		{"current", map[string]any{"needs": []string{"ACME-3"}, "blocked_by": []string{"ACME-3"}}, "ACME-3"},
		{"mismatched", map[string]any{"needs": []string{"ACME-3"}, "blocked_by": []string{"ACME-2"}}, "ACME-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := rpPlan(t, rpOptions(), []string{rpIssueUpdate(1, rpSession, tc.fields)}, nil)
			if len(plan.Actions) != 1 {
				t.Fatalf("planned %d actions, want one issue update", len(plan.Actions))
			}
			body, err := json.Marshal(lastBody(plan.Actions[0]))
			if err != nil {
				t.Fatal(err)
			}
			var update struct {
				Needs     []string `json:"needs"`
				BlockedBy []string `json:"blocked_by"`
			}
			if err := json.Unmarshal(body, &update); err != nil {
				t.Fatal(err)
			}
			want := []string{tc.want}
			if !slices.Equal(update.Needs, want) || !slices.Equal(update.BlockedBy, want) {
				t.Fatalf("replayed needs = %v and blocked_by = %v, want %v for both", update.Needs, update.BlockedBy, want)
			}
		})
	}
}

func TestTheReplayReconstructsStoredBlockedBy(t *testing.T) {
	t.Parallel()
	log := issueLog{Key: "PRJ-1", Number: 1, Events: []replayEvent{
		mkEvent(t, 1, "PRJ-1", "issue.updated", mins(-1), sess("s0"),
			issueSnap("PRJ-1", "A waiting issue", "open", map[string]any{
				"blocked_by": []string{"PRJ-2"}, "needs": []string{"PRJ-3"},
			})),
	}}
	reconstructed, err := buildState("PRJ", tAt, tUntil, []issueLog{log}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(reconstructed.State.Issues) != 1 {
		t.Fatalf("reconstructed %d issues, want one", len(reconstructed.State.Issues))
	}
	if got := reconstructed.State.Issues[0].BlockedBy; !slices.Equal(got, []string{"PRJ-2"}) {
		t.Fatalf("reconstructed blocked_by = %v, want [PRJ-2]", got)
	}
}
