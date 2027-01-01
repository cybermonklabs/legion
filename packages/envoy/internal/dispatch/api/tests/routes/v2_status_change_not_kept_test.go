//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func TestAKeyedV2StatusChangePlanWhoseAnswerIsNotKeptAnswersItsProblemWithTheChanges(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRuleRig(t, false)
	parent := rig.File(t, "Parent closed with its child", "in_progress", "")
	_ = rig.File(t, "Child closed with its parent", "in_progress", parent)
	const key = "status-change-plan-not-kept"
	plan := map[string]any{"status": "done", "include_children": true, "dry_run": true}
	if first := apitest.KeyedRequest(t, rig.Handler, http.MethodPatch, "/api/v2/issues/"+parent, plan, "alice", key); first.Code != http.StatusOK {
		t.Fatalf("the keyed plan of a close: status=%d body=%s", first.Code, first.Body.String())
	}
	tag, err := rig.Database.Pool.Exec(context.Background(), `update request_keys set response = null where idempotency_key = $1`, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("drop the kept answer of the key: %d rows, %v", tag.RowsAffected(), err)
	}
	replayed := apitest.KeyedRequest(t, rig.Handler, http.MethodPatch, "/api/v2/issues/"+parent, plan, "alice", key)
	if replayed.Code != http.StatusOK || replayed.Header().Get("Content-Type") != apirefusal.ProblemContentType {
		t.Fatalf("the replay of a close's plan whose answer is not kept: status=%d content-type=%q body=%s, want 200 %s",
			replayed.Code, replayed.Header().Get("Content-Type"), replayed.Body.String(), apirefusal.ProblemContentType)
	}
	var problem struct {
		Code    string           `json:"code"`
		Detail  string           `json:"detail"`
		Error   string           `json:"error"`
		Changed *json.RawMessage `json:"changed"`
	}
	if err := json.Unmarshal(replayed.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode the replay %s: %v", replayed.Body.String(), err)
	}
	if problem.Code != contracts.IdempotencyAnswerNotKept || problem.Detail != problem.Error || problem.Changed == nil {
		t.Errorf("the replay is %s, want %s with detail equal to error and the status change's changed member", replayed.Body.String(), contracts.IdempotencyAnswerNotKept)
	}
}
