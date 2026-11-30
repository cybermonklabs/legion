package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestTheReplayResendsAMovedDueDate proves W5: an issue.updated whose payload moves due_date from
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
