package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskStatesUseOnlyTheProvenDaemonAndAcknowledgeOldWrites(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	caller := newBrokerCaller(t)
	for _, project := range []string{brokerTestProject, "OTH"} {
		requireTaken(t, "create project "+project, rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
			"key": project, "name": project,
		}), http.StatusCreated)
	}
	makeIssue := func(project string) string {
		return createdIssue(t, "file the issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "Task state", "force": true, "labels": []string{"legion"},
		})).Key
	}
	own, other := makeIssue(brokerTestProject), makeIssue("OTH")
	const daemon = "task-state-daemon"
	const architect = "task-state-architect"
	const unscoped = "task-state-daemon-without-legion-status"
	rig.broker.Says(daemon, liveDaemonToken(caller.jkt))
	rig.broker.Says(architect, liveNamedToken(caller.jkt))
	withoutScope := liveDaemonToken(caller.jkt)
	withoutScope.Scope = "dispatch.write"
	rig.broker.Says(unscoped, withoutScope)
	path := func(issue string) string { return "/api/v2/issues/" + issue + "/task-state-set" }
	selectPlan := func(issue string, generation int) {
		t.Helper()
		route := "/api/v1/issues/" + issue + "/plans/" + uuid.NewString()
		put := rig.serve(caller.presenting(t, http.MethodPut, route, daemon, defaultPlanBody(nil, generation)))
		requireTaken(t, "publish the selected plan", put, http.StatusOK)
	}
	assertItem := func(issue string, state string, revision int) {
		t.Helper()
		read := rig.asPerson(t, http.MethodGet, "/api/v2/issues/"+issue+"/items", nil)
		requireTaken(t, "read Legion item", read, http.StatusOK)
		var items struct {
			Items []struct {
				Kind      string `json:"kind"`
				TaskState string `json:"task_state"`
				Revision  int    `json:"revision"`
			} `json:"items"`
		}
		if err := json.Unmarshal(read.Body.Bytes(), &items); err != nil || len(items.Items) != 1 ||
			items.Items[0].Kind != "legion" || items.Items[0].TaskState != state || items.Items[0].Revision != revision {
			t.Fatalf("item list = %s (%v), want one Legion item with state %q and revision %d", read.Body.String(), err, state, revision)
		}
	}
	selectPlan(own, 1)
	selectPlan(other, 1)
	assertItem(own, "", 0)
	write := func(generation, seq int, state string) map[string]any {
		return map[string]any{"plan_generation": generation, "seq": seq, "tasks": []map[string]string{{"task_id": "default", "state": state}}}
	}
	type ack struct {
		Generation int  `json:"plan_generation"`
		Seq        int  `json:"seq"`
		Superseded bool `json:"superseded"`
	}
	assertWrite := func(issue string, gen, seq int, state string, want ack) {
		t.Helper()
		response := rig.serve(caller.presenting(t, http.MethodPut, path(issue), daemon, write(gen, seq, state)))
		requireTaken(t, fmt.Sprintf("publish %s generation %d seq %d", issue, gen, seq), response, http.StatusOK)
		var got ack
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || got != want {
			t.Fatalf("ack = %s (%v), want %+v", response.Body.String(), err, want)
		}
	}
	assertRevision := func(issue string, want int) {
		t.Helper()
		response := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue+"/legion", nil)
		requireTaken(t, "read issue revision", response, http.StatusOK)
		var got struct {
			Revision *int `json:"task_state_revision"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || got.Revision == nil || *got.Revision != want {
			t.Fatalf("revision = %s (%v), want %d", response.Body.String(), err, want)
		}
	}
	first := write(1, 1, "running")
	first["tasks"] = append(first["tasks"].([]map[string]string), map[string]string{"task_id": "side", "state": "waiting"})
	requireTaken(t, "write two task states", rig.serve(caller.presenting(t, http.MethodPut, path(own), daemon, first)), http.StatusOK)
	assertRevision(own, 1)
	assertItem(own, "running", 1)
	assertWrite(own, 1, 2, "passed", ack{1, 2, false})
	assertPassed := func() {
		t.Helper()
		assertRevision(own, 2)
		assertItem(own, "passed", 2)
		states, revision, err := workflowstore.IssueTaskStates(t.Context(), rig.database.Pool, own, 1)
		if err != nil || len(states) != 1 || states["default"] != "passed" || revision != 2 {
			t.Fatalf("current snapshot=%v revision=%d error=%v, want only default=passed at revision 2", states, revision, err)
		}
	}
	assertPassed()
	assertWrite(own, 1, 1, "running", ack{1, 2, true})
	assertPassed()
	assertWrite(own, 1, 2, "done", ack{1, 2, false})
	assertPassed()
	assertWrite(other, 2, 1, "done", ack{2, 1, false})
	assertWrite(other, 1, 9, "stopped", ack{2, 1, true})
	assertRevision(other, 1)
	assertItem(other, "", 0)
	selectPlan(other, 2)
	assertItem(other, "done", 1)
	for _, token := range []string{architect, unscoped} {
		refused := rig.serve(caller.presenting(t, http.MethodPut, path(own), token, write(1, 3, "done")))
		requireRefused(t, refused, http.StatusForbidden, "STEP_WRITER")
		assertPassed()
	}
	if states, revision, err := workflowstore.IssueTaskStates(t.Context(), rig.database.Pool, other, 1); err != nil || states != nil || revision != 0 {
		t.Fatalf("a snapshot of generation 2 leaked into generation 1: snapshot=%v revision=%d error=%v", states, revision, err)
	}
	invalid := rig.serve(caller.presenting(t, http.MethodPut, path(own), daemon, write(1, 3, "invented")))
	requireRefused(t, invalid, http.StatusBadRequest, "INVALID_BODY")
	assertPassed()
	assertWrite(own, 1, 3, "passed", ack{1, 3, false})
	assertPassed()
	assertWrite(own, 1, 2, "running", ack{1, 3, true})
	assertPassed()
	cleared := rig.serve(caller.presenting(t, http.MethodPut, path(own), daemon, map[string]any{
		"plan_generation": 1, "seq": 4, "tasks": []any{},
	}))
	requireTaken(t, "clear task states", cleared, http.StatusOK)
	assertRevision(own, 3)
	assertItem(own, "", 0)
	states, revision, err := workflowstore.IssueTaskStates(t.Context(), rig.database.Pool, own, 1)
	if err != nil || len(states) != 0 || revision != 3 {
		t.Fatalf("after clearing: snapshot=%v revision=%d error=%v", states, revision, err)
	}

	// A real issue in a private project that the daemon cannot access is
	// indistinguishable from a key that names no issue.
	if _, err := rig.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'OTH'`); err != nil {
		t.Fatal(err)
	}
	denied := func(issue string) string {
		t.Helper()
		response := rig.serve(caller.presenting(t, http.MethodPut, path(issue), daemon, write(2, 2, "stopped")))
		requireRefused(t, response, http.StatusForbidden, "PROJECT_SCOPE")
		return response.Body.String()
	}
	if private, missing := denied(other), denied("OTH-999"); private != missing {
		t.Fatalf("forbidden private issue replied %s, want the same reply as a missing issue: %s", private, missing)
	}
}
