package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestTheReplayResendsAMovedDueDate: an issue.updated whose payload moves due_date from
// null to 2026-12-03 is replayed as a PATCH whose body holds "due_date":"2026-12-03".
func TestTheReplayResendsAMovedDueDate(t *testing.T) {
	t.Parallel()
	p := rpPlan(t, rpOptions(), []string{
		rpIssueUpdate(1, rpSession, map[string]any{"title": "renamed", "due_date": nil}),
		rpEvent(2, "issue.updated", "ACME-1", rpSession, 2*time.Second, map[string]any{
			"key": "ACME-1", "title": "renamed", "status": "open",
			"parent": nil, "priority": nil, "labels": []string{}, "route": nil,
			"blocked_by": []string{}, "due_date": "2026-12-03",
		}),
	}, nil)
	if len(p.Actions) != 2 {
		t.Fatalf("planned %d actions, want 2", len(p.Actions))
	}
	a := p.Actions[1]
	wantRoutes(t, a, []string{"GET /api/v1/issues/{key} [fields]"}, []string{"PATCH /api/v1/issues/{key} [fields]"})
	bodyJSON, err := json.Marshal(lastBody(a))
	if err != nil {
		t.Fatalf("marshal PATCH body: %v", err)
	}
	if !strings.Contains(string(bodyJSON), `"due_date":"2026-12-03"`) {
		t.Fatalf("replayed PATCH body = %s, want it to contain \"due_date\":\"2026-12-03\"", string(bodyJSON))
	}
}

func TestTheReplayResendsNeedsFromNewAndHistoricalEvents(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		fields map[string]any
		want   string
	}{
		{"historical", map[string]any{"blocked_by": []string{"ACME-2"}}, "ACME-2"},
		{"current", map[string]any{"needs": []string{"ACME-3"}, "blocked_by": []string{"ACME-3"}}, "ACME-3"},
		{"mismatched", map[string]any{"needs": []string{"ACME-3"}, "blocked_by": []string{"ACME-2"}}, "ACME-2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := map[string]any{
				"key": "ACME-1", "title": "A waiting issue", "status": "open",
				"parent": nil, "priority": nil, "labels": []string{}, "route": nil,
			}
			for field, value := range row.fields {
				body[field] = value
			}
			plan := rpPlan(t, rpOptions(), []string{
				rpEvent(1, "issue.updated", "ACME-1", rpSession, time.Second, body),
			}, nil)
			if len(plan.Actions) != 1 {
				t.Fatalf("planned %d actions, want one issue update", len(plan.Actions))
			}
			encoded, err := json.Marshal(lastBody(plan.Actions[0]))
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatal(err)
			}
			var needs []string
			if err := json.Unmarshal(fields["needs"], &needs); err != nil || len(needs) != 1 || needs[0] != row.want {
				t.Fatalf("replayed needs = %s, want [%s], err %v", fields["needs"], row.want, err)
			}
			var blockedBy []string
			if err := json.Unmarshal(fields["blocked_by"], &blockedBy); err != nil || len(blockedBy) != 1 || blockedBy[0] != row.want {
				t.Fatalf("replayed blocked_by = %s, want [%s], err %v", fields["blocked_by"], row.want, err)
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
	if got := reconstructed.State.Issues[0].BlockedBy; !slices.Equal(got, []string{"PRJ-2"}) {
		t.Fatalf("reconstructed blocked_by = %v, want [PRJ-2]", got)
	}
}
