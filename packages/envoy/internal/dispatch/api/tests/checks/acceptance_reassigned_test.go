//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func assigneeAcceptanceBody(head string, end time.Time) map[string]any {
	return map[string]any{
		"task": contracts.AssigneeAcceptanceTask, "step": contracts.AssigneeAcceptancePlace,
		"kind": contracts.AssigneeAcceptanceKind, "role": contracts.AssigneeAcceptanceRole,
		"generation": contracts.AssigneeAcceptanceGeneration, "result": "passed", "ended_at": end,
		"repo": "acme/widgets", "pull_request": 12, "end_commit": head,
	}
}

// An acceptance stands as it was written: after the issue moves from alice to bob, alice's
// acceptance of acme/widgets#12 is still the pull request's acceptance, Dispatch refuses her any
// new acceptance and keeps the old one, and bob's newer acceptance, written under a random id
// since alice made the record under the head's acceptance id, replaces it.
func TestAcceptanceForPRKeepsAFormerAssigneesAcceptanceAfterAReassignment(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Accepted, then reassigned")
	accepted := func(t *testing.T) (string, string) {
		t.Helper()
		step, found, err := workflowstore.AcceptanceForPR(context.Background(), database.Pool, issue, "acme/widgets", 12, "feature/x")
		if err != nil {
			t.Fatalf("read the acceptance of #12: %v", err)
		}
		if !found {
			return "", ""
		}
		head, _ := workflowstore.AcceptedCommit(step)
		return step.ID, head
	}
	put := func(login, id, head string, end time.Time) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+id, assigneeAcceptanceBody(head, end), login)
	}

	hers := workflowstore.AcceptanceStepID(issue, "acme/widgets", 12, apitest.HexOf("a"))
	if written := put("alice", hers, apitest.HexOf("a"), apitest.StepEnd.Add(time.Hour)); written.Code != http.StatusOK {
		t.Fatalf("alice's acceptance: status=%d body=%s, want 200", written.Code, written.Body.String())
	}
	if moved := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"assignee": "bob"}, "alice"); moved.Code != http.StatusOK {
		t.Fatalf("reassign to bob: status=%d body=%s", moved.Code, moved.Body.String())
	}
	if id, head := accepted(t); id != hers || head != apitest.HexOf("a") {
		t.Fatalf("after the reassignment #12 answers %s at %q, want alice's acceptance %s at aaaa…", id, head, hers)
	}

	refused := put("alice", workflowstore.AcceptanceStepID(issue, "acme/widgets", 12, apitest.HexOf("b")), apitest.HexOf("b"), apitest.StepEnd.Add(time.Minute))
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.StepWriter.V1Name() {
		t.Fatalf("alice's acceptance after the reassignment: status=%d body=%s, want 403 STEP_WRITER", refused.Code, refused.Body.String())
	}
	if id, head := accepted(t); id != hers || head != apitest.HexOf("a") {
		t.Fatalf("after alice's refused write #12 answers %s at %q, want her acceptance %s at aaaa…", id, head, hers)
	}

	if under := put("bob", hers, apitest.HexOf("a"), apitest.StepEnd.Add(2*time.Minute)); under.Code != http.StatusForbidden {
		t.Fatalf("bob's write under alice's acceptance id: status=%d body=%s, want 403", under.Code, under.Body.String())
	}
	his := uuid.NewString()
	if written := put("bob", his, apitest.HexOf("a"), apitest.StepEnd.Add(2*time.Minute)); written.Code != http.StatusOK {
		t.Fatalf("bob's acceptance under a random id: status=%d body=%s, want 200", written.Code, written.Body.String())
	}
	if id, head := accepted(t); id != his || head != apitest.HexOf("a") {
		t.Fatalf("after bob's acceptance #12 answers %s at %q, want his acceptance %s at aaaa…", id, head, his)
	}

	later := workflowstore.AcceptanceStepID(issue, "acme/widgets", 12, apitest.HexOf("b"))
	if written := put("bob", later, apitest.HexOf("b"), apitest.StepEnd.Add(3*time.Minute)); written.Code != http.StatusOK {
		t.Fatalf("bob's acceptance of the new head: status=%d body=%s, want 200", written.Code, written.Body.String())
	}
	if id, head := accepted(t); id != later || head != apitest.HexOf("b") {
		t.Fatalf("after bob accepts the new head #12 answers %s at %q, want %s at bbbb…", id, head, later)
	}
}
