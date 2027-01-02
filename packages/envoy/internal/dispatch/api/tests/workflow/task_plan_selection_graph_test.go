//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestSuppliedPlanSelectorNeedsTheDocumentsRoleTypeAndMerge(t *testing.T) {
	t.Parallel()
	block := func(role, id, attributes string) string {
		return fmt.Sprintf(":::%s{#%s%s}\nThe work of %s.\n:::\n", role, id, attributes, id)
	}
	on := func(attribute, target string) string {
		return fmt.Sprintf(" %s=\"dispatch://{issue}/artifact/plan-md#b-%s\"", attribute, target)
	}
	authored := block("plan_role", "builder", ` type="implementation"`) + block("plan_task", "build", ` role="builder"`) +
		block("plan_task", "check", ` role="tester"`+on("needs", "build")+on("attests", "build"))
	build := map[string]any{"id": "build", "role": "builder", "type": "implementation", "needs": []string{}}
	check := map[string]any{"id": "check", "role": "tester", "needs": []string{"build"}, "attests": []string{"build"}}
	shadowed := block("plan_role", "tester", ` type="implementation"`) + block("plan_task", "work", ` role="tester" merges="false"`)
	deployed := block("plan_task", "work", ` role="deployed-builder" merges="false"`)
	declared := block("plan_role", "deployed-builder", ` type="implementation"`) + deployed
	withDetail := block("plan_task", "work", ` role="implementer" merges="false"`) + block("plan_task", "step", on("parent", "work")) +
		block("plan_task", "waits", ` role="implementer" merges="false"`+on("needs", "step"))
	work := func(role, kind string) map[string]any {
		return map[string]any{"id": "work", "role": role, "type": kind, "needs": []string{}, "merges": false}
	}
	for _, tc := range []struct {
		name, document string
		tasks          []map[string]any
		selected       bool
	}{
		{name: "the document's graph", document: authored, tasks: []map[string]any{build, check}, selected: true},
		{name: "the built-in tester with its own type", document: authored,
			tasks: []map[string]any{build, apitest.WithFields(check, map[string]any{"type": "testing"})}, selected: true},
		{name: "implementation written as planning", document: authored,
			tasks: []map[string]any{apitest.WithFields(build, map[string]any{"type": "planning"}), check}},
		{name: "the plan role's type left out", document: authored, tasks: []map[string]any{apitest.WithFields(build, map[string]any{"type": ""}), check}},
		{name: "an explicit merge that differs from the authored merge", document: authored,
			tasks: []map[string]any{apitest.WithFields(build, map[string]any{"merges": false}), check}},
		{name: "a producing type for the built-in tester", document: authored,
			tasks: []map[string]any{build, apitest.WithFields(check, map[string]any{"type": "implementation"})}},
		{name: "the daemon's built-in tester beside a plan role of its name", document: shadowed,
			tasks: []map[string]any{work("tester", "testing")}, selected: true},
		{name: "the type of a plan role that renames a built-in role", document: shadowed,
			tasks: []map[string]any{work("tester", "implementation")}},
		{name: "a testing type for the built-in reviewer", document: block("plan_task", "work", ` role="reviewer" merges="false"`),
			tasks: []map[string]any{work("reviewer", "testing")}},
		{name: "a producing type for a role the document does not define", document: deployed,
			tasks: []map[string]any{work("deployed-builder", "implementation")}},
		{name: "a testing type for a role the document does not define", document: deployed,
			tasks: []map[string]any{work("deployed-builder", "testing")}},
		{name: "the type of a role that a plan role declares", document: declared,
			tasks: []map[string]any{work("deployed-builder", "implementation")}, selected: true},
		{name: "the daemon's graph of a document whose task needs a detail", document: withDetail,
			tasks:    []map[string]any{work("implementer", "implementation"), apitest.WithFields(work("implementer", "implementation"), map[string]any{"id": "waits"})},
			selected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", strings.ReplaceAll(tc.document, "{issue}", rig.Issue.Key))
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

// TestTheArchitectsDocumentSelectionAndTheDaemonsWrittenOutPlanBothCarryTheSelector holds that the tasks Dispatch reads
// from a document and the tasks the daemon writes out of it are one graph: the architect's tasks_from_document selection
// and the daemon's relay of the same plan at a newer version of the document each record the architect as the selector.
func TestTheArchitectsDocumentSelectionAndTheDaemonsWrittenOutPlanBothCarryTheSelector(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	block := func(id string) string {
		return fmt.Sprintf("dispatch://%s/artifact/plan-md#b-%s", rig.Issue.Key, id)
	}
	heading := "# The plan"
	document := strings.Join([]string{
		heading,
		":::plan_role{#tester type=\"implementation\"}\nA plan role that names a built-in role.\n:::",
		":::plan_role{#prober type=\"testing\" model=\"fixture-a\"}\nProbe the built widget.\n:::",
		":::plan_task{#work role=\"implementer\" merges=\"false\"}\nBuild the widget.\n:::",
		":::plan_task{#first-step parent=\"" + block("work") + "\"}\nRead the grammar.\n:::",
		":::plan_task{#probe role=\"prober\" merges=\"false\" needs=\"" + block("work") + "\"}\nProbe the widget.\n:::",
		":::plan_task{#test role=\"tester\" needs=\"" + block("work") + "\"}\nTest the widget.\n:::",
		":::plan_task{#check attests=\"" + block("work") + "\"}\nCheck the widget.\n:::",
		"",
	}, "\n\n")
	artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", document, strings.Replace(document, heading, "# The plan, written out", 1))
	testserver.AwaitSettled(t, rig.Database, artifact)
	testserver.ActivateTaskTeamIssue(t, rig)
	architect := rig.Worker(t, "session-architect")
	plan := uuid.NewString()
	requireSelector := func(t *testing.T, what string, response *httptest.ResponseRecorder, before int64) {
		t.Helper()
		apitest.WantStatus(t, what, response, http.StatusOK)
		eventID := planEventAfter(t, rig.RouteTour, rig.Issue.Key, before)
		if selector, found := apitest.AuthorizedPlanSelector(t, rig.Handler, rig.Database, before, eventID); !found || selector != "session-architect" {
			t.Fatalf("%s: the authorized log names selector %q (present %t), want session-architect", what, selector, found)
		}
	}
	before := apitest.EventHead(t, rig.Database)
	requireSelector(t, "the architect's selection from the document", rig.Call(t, http.MethodPut, "/plans/"+plan, architect, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": artifact, "version": 1, "tasks": nil, "tasks_from_document": true,
	}), before)
	task := func(id, role, kind string, more map[string]any) map[string]any {
		written := map[string]any{"id": id, "role": role, "type": kind, "needs": []string{}}
		for name, value := range more {
			written[name] = value
		}
		return written
	}
	before = apitest.EventHead(t, rig.Database)
	requireSelector(t, "the daemon's relay of the plan written out at version 2", callPlanRelay(t, rig, rig.Daemon, "/plans/"+plan, "session-architect",
		map[string]any{"source": "owner", "generation": 1, "artifact_id": artifact, "version": 2, "tasks": []map[string]any{
			task("work", "implementer", "implementation", map[string]any{"merges": false}),
			task("probe", "prober", "testing", map[string]any{"model": "fixture-a", "merges": false, "needs": []string{"work"}}),
			task("test", "tester", "testing", map[string]any{"needs": []string{"work"}}),
			task("check", "reviewer", "review", map[string]any{"attests": []string{"work"}}),
		}}), before)
}
