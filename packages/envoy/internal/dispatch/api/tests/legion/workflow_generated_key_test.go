//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// Dispatch tells the merge, retro and production tasks that it makes itself by a key that begins
// with generated/. A plan that gives such a key to a task of its own is refused, and nothing of it is stored.
func TestAPlanCannotGiveATaskAGeneratedKey(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name string
		send func(t *testing.T, rig testserver.TaskWorkflowRig, plan map[string]any) *httptest.ResponseRecorder
	}{
		{"import", func(t *testing.T, rig testserver.TaskWorkflowRig, plan map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			plan["id"] = uuid.NewString()
			return rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{"import_id": uuid.NewString(), "attempts": []any{}, "plan": plan})
		}},
		{"plan", func(t *testing.T, rig testserver.TaskWorkflowRig, plan map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, plan)
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			planned := func(id, block string) map[string]any {
				return map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{{"id": id, "block_id": block, "role": "implementer", "merges": false}}}
			}
			stored := func() (rows int) {
				t.Helper()
				if err := rig.Database.Pool.QueryRow(t.Context(), `select (select count(*) from workflow_nodes) + (select count(*) from workflow_task_imports)
					+ (select count(*) from workflow_task_slots) + (select count(*) from events)`).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			before := stored()
			for _, key := range []string{"generated/merger/9/default/join", "generated/"} {
				if answer := write.send(t, rig, planned("work", key)); answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), `"PLAN_INPUT"`) {
					t.Errorf("a plan with the task key %q answered %d %s, want 400 PLAN_INPUT", key, answer.Code, answer.Body.String())
				}
				if now := stored(); now != before {
					t.Errorf("a refused plan with the task key %q left %d rows, want the %d before it", key, now, before)
				}
			}
			apitest.WantStatus(t, "take a task named generated-docs", write.send(t, rig, planned("generated-docs", "generated-docs")), http.StatusOK)
		})
	}
}
