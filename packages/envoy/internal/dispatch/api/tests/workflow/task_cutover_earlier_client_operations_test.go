//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// TestTaskCutoverKeepsEarlierClientHandoffAndStepOperations converts an issue that the earlier
// release ran by steps, then has an earlier client and the current client work on it together. The
// earlier client's operations and the shapes it reads are those of the earlier release's daemon
// client and dispatch CLI at commit 4803fa099a4d, the previous source that the composed-workflow
// fixtures name, and of the published v1 handoff and step routes: it writes a phase's handoff, reads
// the newest of a phase, lists an issue's handoffs and reads a version by its id, and lists the runs.
// Its review handoff and the current client's report share one count of the review phase, and both
// clients see one run of the review, the one that the earlier release started.
func TestTaskCutoverKeepsEarlierClientHandoffAndStepOperations(t *testing.T) {
	t.Parallel()
	type author struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	type handoff struct {
		ID       string `json:"id"`
		IssueKey string `json:"issue_key"`
		Phase    string `json:"phase"`
		Version  int    `json:"version"`
		Author   author `json:"author"`
		Body     string `json:"body"`
	}
	type run struct {
		ID         string `json:"id"`
		Task       string `json:"task"`
		Step       int    `json:"step"`
		Kind       string `json:"kind"`
		Generation int    `json:"generation"`
		Attempt    int    `json:"attempt"`
	}
	rig := testserver.NewTaskWorkflowRig(t)
	issue, project := rig.Issue.Key, core.LegionProjectOfForTest(rig.Issue.Key)
	implementer, reviewer := rig.Worker(t, "session-earlier-implementer"), rig.Worker(t, "session-earlier-reviewer")
	earlier := func(as testserver.TourCaller, method, path string, body any, want int, members ...string) []byte {
		t.Helper()
		response := apitest.WantStatus(t, "the earlier client's "+method+" "+path,
			rig.Serve(rig.Class("the earlier client", as).Request(t, method, path, body)), want)
		var held map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &held); len(members) != 0 && err != nil {
			t.Fatalf("the earlier client cannot read %s %s as one object: %v", method, path, err)
		}
		for _, member := range members {
			if _, found := held[member]; !found {
				t.Fatalf("%s %s answers %s without %q, which the earlier client reads", method, path, response.Body, member)
			}
		}
		return response.Body.Bytes()
	}
	decode := func(raw []byte, into any) {
		t.Helper()
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatalf("the earlier client cannot decode %s: %v", raw, err)
		}
	}
	summary := []string{"id", "issue_key", "phase", "version", "author", "created_at"}
	write := func(as testserver.TourCaller, phase, body string) handoff {
		t.Helper()
		var written handoff
		decode(earlier(as, http.MethodPost, "/api/v1/issues/"+issue+"/handoffs/"+phase,
			map[string]any{"actor": map[string]any{"kind": "session", "id": as.Token}, "body": body}, http.StatusCreated, summary...), &written)
		return written
	}
	read := func(path string) handoff {
		t.Helper()
		var got handoff
		decode(earlier(reviewer, http.MethodGet, path, nil, http.StatusOK, append(summary, "body")...), &got)
		return got
	}

	apitest.WantStatus(t, "record the earlier release's positional plan", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", "reviewer"}}},
	}), http.StatusOK)
	built := apitest.StartRun(t, rig.Handler, project, issue, "default", "implementer", 1, 1, apitest.At(10))
	apitest.PutStepOK(t, rig.Handler, issue, built, map[string]any{"actor": apitest.DaemonSessionOf(project),
		"task": "default", "step": 1, "kind": "step", "role": "implementer", "generation": 1, "result": "passed", "ended_at": apitest.At(20)})
	const built1 = `{"summary":"Built the parser.","proof":["go test ./... passes."]}`
	implemented := write(implementer, "implement", built1)
	if implemented.Phase != "implement" || implemented.Version != 1 || implemented.IssueKey != issue || implemented.Author != (author{"session", implementer.Token}) {
		t.Fatalf("the earlier implementer's handoff is %+v, want version 1 of the implement phase of %s by %s", implemented, issue, implementer.Token)
	}
	review := apitest.StartRun(t, rig.Handler, project, issue, "default", "reviewer", 2, 1, apitest.At(30))
	var reviewTask string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select 'converted-' || md5(jsonb_build_array($1::text, 1, 'default', 2)::text)`, issue).Scan(&reviewTask); err != nil {
		t.Fatal(err)
	}
	importID, planID, team, binding := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "default", "role": "implementer", "type": "implementation", "merges": false},
			{"id": reviewTask, "role": "reviewer", "type": "review", "needs": []string{"default"}, "merges": false},
		}},
		"completed_without_commit": []string{"default"},
		"attempts": []map[string]any{{"id": review, "task": reviewTask, "team_run": team, "current": true,
			"legacy_task": "default", "legacy_place": 2,
			"launches": []map[string]any{{"number": 1, "session": reviewer.Token, "binding_id": binding,
				"placement": map[string]any{"workspace": "issue", "place_key": "default/" + reviewTask}}}}},
	}), importID, planID, 1)

	if got := read("/api/v1/issues/" + issue + "/handoffs/implement/latest"); got.ID != implemented.ID || got.Version != 1 || got.Body != built1 || got.Author != implemented.Author {
		t.Fatalf("after the upgrade the earlier client reads the newest implement handoff as %+v, want %s, version 1, with the body as written", got, implemented.ID)
	}
	const noted = `{"summary":"Read the implementer's handoff before the upgrade."}`
	earlierReview := write(reviewer, "review", noted)
	if earlierReview.Phase != "review" || earlierReview.Version != 1 || earlierReview.IssueKey != issue || earlierReview.Author != (author{"session", reviewer.Token}) {
		t.Fatalf("after the upgrade the earlier client's review handoff is %+v, want version 1 of the review phase of %s by %s", earlierReview, issue, reviewer.Token)
	}

	const reviewed = `{"summary":"Reviewed the parser.","proof":["The review read every change."]}`
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the current client reports the carried review run",
		rig.Submit(t, review, binding, reviewer, report.Facts{Summary: "Reviewed the parser", Verdict: "pass", Body: reviewed}), http.StatusOK))
	if receipt.Run != review || receipt.Session != reviewer.Token || receipt.HandoffID == "" || receipt.HandoffID == earlierReview.ID {
		t.Fatalf("the current client's report of %s answers the receipt %+v, want one of %s's launch that names a new handoff", review, receipt, reviewer.Token)
	}

	var listed []handoff
	decode(earlier(reviewer, http.MethodGet, "/api/v1/issues/"+issue+"/handoffs", nil, http.StatusOK), &listed)
	type entry struct {
		id, phase string
		version   int
	}
	var entries []entry
	for _, summary := range listed {
		entries = append(entries, entry{summary.ID, summary.Phase, summary.Version})
	}
	if want := []entry{{receipt.HandoffID, "review", 2}, {earlierReview.ID, "review", 1}, {implemented.ID, "implement", 1}}; !slices.Equal(entries, want) {
		t.Fatalf("the earlier client lists the handoffs %+v, want newest first the report's review version 2, its own review version 1 and the implement version 1: %+v", entries, want)
	}
	if got := read("/api/v1/issues/" + issue + "/handoffs/review/latest"); got.ID != receipt.HandoffID || got.Version != 2 || got.Body != reviewed || got.Author != (author{"session", reviewer.Token}) {
		t.Fatalf("the earlier client reads the newest review handoff as %+v, want the current client's report %s, version 2, with the body as sent", got, receipt.HandoffID)
	}
	if got := read("/api/v1/handoffs/" + earlierReview.ID); got.Phase != "review" || got.Version != 1 || got.Body != noted || got.Author != earlierReview.Author {
		t.Fatalf("the earlier client reads review version 1 as %+v, want its own handoff with the body as written", got)
	}
	if receipt.HandoffVersion != 2 {
		t.Fatalf("the current client's receipt names version %d of its handoff %s, want 2, the version that the earlier client reads", receipt.HandoffVersion, receipt.HandoffID)
	}

	var steps struct {
		Issue string `json:"issue"`
		Tasks []struct {
			Task  string `json:"task"`
			Steps []run  `json:"steps"`
		} `json:"tasks"`
	}
	decode(earlier(reviewer, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, http.StatusOK, "issue", "tasks"), &steps)
	var runs []run
	for _, task := range steps.Tasks {
		runs = append(runs, task.Steps...)
	}
	if want := []run{{built, "default", 1, "step", 1, 1}, {review, "default", 2, "step", 1, 1}}; steps.Issue != issue || !slices.Equal(runs, want) {
		t.Fatalf("the earlier client lists the runs of %s as %+v, want the implementer's run and the one run of the review that the earlier release started: %+v", steps.Issue, runs, want)
	}

	page := apitest.DecodeBody[struct {
		Items []run `json:"items"`
	}](t, apitest.WantStatus(t, "the current client reads the runs", rig.Call(t, http.MethodGet, "/steps", testserver.TourPerson("alice"), nil), http.StatusOK))
	current := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		current = append(current, item.ID)
	}
	want := []string{built, review}
	slices.Sort(current)
	slices.Sort(want)
	if !slices.Equal(current, want) {
		t.Fatalf("the current client reads the runs %v, want the same two runs as the earlier client: %v", current, want)
	}
	snapshot := rig.Snapshot(t)
	if len(snapshot.Attempts) != 1 || snapshot.Attempts[0].ID != review || len(snapshot.Attempts[0].Launches) != 1 ||
		snapshot.Attempts[0].Launches[0].Session != reviewer.Token || snapshot.Attempts[0].Report == nil || snapshot.Attempts[0].Report.HandoffID != receipt.HandoffID {
		t.Fatalf("the current client's workflow holds the attempts %+v, want only the carried review %s, launched once to %s, with the report's handoff %s",
			snapshot.Attempts, review, reviewer.Token, receipt.HandoffID)
	}
}
