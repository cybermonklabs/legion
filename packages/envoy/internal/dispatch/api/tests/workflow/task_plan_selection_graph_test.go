//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestSuppliedPlanSelectorNeedsTheDocumentsRoleTypeAndMerge(t *testing.T) {
	t.Parallel()
	build := map[string]any{"id": "build", "role": "builder", "type": "implementation", "needs": []string{}}
	check := map[string]any{"id": "check", "role": "tester", "needs": []string{"build"}, "attests": []string{"build"}}
	for _, tc := range []struct {
		name     string
		tasks    []map[string]any
		selected bool
	}{
		{name: "the document's graph", tasks: []map[string]any{build, check}, selected: true},
		{name: "implementation written as planning", tasks: []map[string]any{apitest.WithFields(build, map[string]any{"type": "planning"}), check}},
		{name: "the plan role's type left out", tasks: []map[string]any{apitest.WithFields(build, map[string]any{"type": ""}), check}},
		{name: "an explicit merge that differs from the authored merge", tasks: []map[string]any{apitest.WithFields(build, map[string]any{"merges": false}), check}},
		{name: "a producing type for a role the document does not define", tasks: []map[string]any{build, apitest.WithFields(check, map[string]any{"type": "implementation"})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			target := "dispatch://" + rig.Issue.Key + "/artifact/plan-md#b-build"
			authored := ":::plan_role{#builder type=\"implementation\"}\nBuild what the task asks.\n:::\n\n" +
				":::plan_task{#build role=\"builder\"}\nBuild the widget.\n:::\n\n" +
				fmt.Sprintf(":::plan_task{#check role=\"tester\" needs=%q attests=%q}\nCheck the widget.\n:::\n", target, target)
			artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", authored)
			testserver.ActivateTaskTeamIssue(t, rig)
			before := apitest.EventHead(t, rig.Database)
			apitest.WantStatus(t, "the daemon relays the architect's plan", callPlanRelay(t, rig, rig.Daemon, "/plans/"+uuid.NewString(), "session-architect",
				map[string]any{"source": "owner", "generation": 1, "artifact_id": artifact, "version": 1, "tasks": tc.tasks}), http.StatusOK)
			eventID := planEventAfter(t, rig.RouteTour, rig.Issue.Key, before)
			selector, found := apitest.AuthorizedPlanSelector(t, rig.Handler, rig.Database, before, eventID)
			if found != tc.selected || tc.selected && selector != "session-architect" {
				t.Fatalf("the authorized log names selector %q (present %t), want present %t", selector, found, tc.selected)
			}
		})
	}
}
