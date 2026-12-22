package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func init() {
	addTourSteps("sub-workflow-bindings", func() []tourStep {
		return []tourStep{{
			Method: http.MethodPost, Pattern: "/issues/{key}/sub-workflow-bindings", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				parent := tour.issue(t)
				project := tour.projectOf(t, parent)
				artifact := tour.issueDocument(t, parent.Key, "plan.md", subWorkflowTestMarkdown)
				caller := newBrokerCaller(t)
				const token = "sub-workflow-tour-daemon"
				tour.brokerTokens.Says(token, liveDaemonTokenOf(caller.jkt, project))
				return tourRequest{Path: map[string]string{"key": parent.Key}, As: tourCaller{Token: token, Broker: caller}, Key: uuid.NewString(),
					Body: subWorkflowTestViewInput(parent.Key, artifact)}
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
		}}
	})
}

func subWorkflowTestChild(t *testing.T, handler http.Handler, parent, title string) string {
	t.Helper()
	response := wantStatus(t, "create child", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LEG", "parent": parent, "title": title, "force": true,
	}, "alice"), http.StatusCreated)
	return decodeBody[model.Issue](t, response).Key
}

type subWorkflowTestReceipt struct {
	Child    string `json:"child"`
	Revision int64  `json:"revision"`
	View     bool   `json:"view"`
}

func subWorkflowTestRig(t *testing.T) (*brokerTokenRig, func(string, string, map[string]any) *httptest.ResponseRecorder) {
	t.Helper()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "sub-workflow-daemon"
	rig.broker.Says(token, liveDaemonTokenOf(caller.jkt, "LEG"))
	return rig, func(parent, key string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		path := "/api/v2/issues/" + parent + "/sub-workflow-bindings"
		req := caller.presenting(t, http.MethodPost, path, token, body)
		req.Header.Set("Idempotency-Key", key)
		return rig.serve(req)
	}
}

const subWorkflowTestMarkdown = ":::plan_task{#group owner=\"implementer\"}\nCollect the results\n:::\n"

func subWorkflowTestSource(t *testing.T, handler http.Handler, parent string) model.Artifact {
	t.Helper()
	plan := wantStatus(t, "source document", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+parent+"/artifacts", map[string]any{
		"name": "plan.md", "content": subWorkflowTestMarkdown,
	}, "alice"), http.StatusCreated)
	return decodeBody[struct{ Artifact model.Artifact }](t, plan).Artifact
}

func subWorkflowTestViewInput(parent string, artifact model.Artifact) map[string]any {
	return map[string]any{"parent": parent, "generation": 1, "task": "group", "block_id": parent + "/plan-md#group@1", "view": true, "artifact_id": artifact.ID, "version": 1}
}

func subWorkflowTestTasks(t *testing.T, handler http.Handler, key string) []map[string]any {
	t.Helper()
	v1 := decodeBody[struct{ Tasks []map[string]any }](t, wantStatus(t, "steps v1", dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/steps", nil, "alice"), http.StatusOK))
	v2 := decodeBody[struct{ Items []map[string]any }](t, wantStatus(t, "step tasks v2", dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"/step-tasks", nil, "alice"), http.StatusOK))
	if asJSON(t, v1.Tasks) != asJSON(t, v2.Items) {
		t.Fatalf("step tasks differ: v1 %s; v2 %s", asJSON(t, v1.Tasks), asJSON(t, v2.Items))
	}
	return v1.Tasks
}

// Dropping the binding or creating different runs on the view fails the identical-record comparison;
// an unbound child and the read after a new plan removes the link must both stay empty.
func TestInlineSubWorkflowReadsTheDeclaringTasks(t *testing.T) {
	t.Parallel()
	rig, send := subWorkflowTestRig(t)
	handler := rig.handler
	parent := createTestIssue(t, handler, "LEG", "Declaring issue")
	artifact := subWorkflowTestSource(t, handler, parent)
	input := subWorkflowTestViewInput(parent, artifact)
	view := decodeBody[subWorkflowTestReceipt](t, wantStatus(t, "create view", send(parent, uuid.NewString(), input), http.StatusOK)).Child
	unbound := subWorkflowTestChild(t, handler, parent, "Unbound issue")
	actor := daemonSessionOf("LEG")
	planID := uuid.NewString()
	top := map[string]any{"id": "group", "block_id": input["block_id"], "owner": "implementer", "steps": []string{"sub-owner"}}
	plain := map[string]any{"id": "separate", "steps": []string{"implementer"}}
	publish := func(version int, tasks ...map[string]any) {
		t.Helper()
		putPlanRecordOK(t, handler, parent, planID, map[string]any{
			"actor": actor, "source": "owner", "generation": 1, "artifact_id": artifact.ID, "version": version, "tasks": tasks,
		})
	}
	// A plan write never carries the view key. A matching graph binding must supply it.
	publish(1, top, plain)
	if listed := subWorkflowTestTasks(t, handler, parent); len(listed) != 2 || listed[0]["view"] != view || listed[1]["view"] != nil {
		t.Errorf("parent tasks before any part: %s; only group should link to %s", asJSON(t, listed), view)
	}
	before := subWorkflowTestTasks(t, handler, view)
	if len(before) != 1 || before[0]["task"] != "group" || asJSON(t, before[0]["steps"]) != "[]" {
		t.Errorf("view before parts: %s; want group and no attempts", asJSON(t, before))
	}
	publish(2, top, map[string]any{"id": "part", "part_of": "group", "steps": []string{"implementer"}},
		map[string]any{"id": "nested", "part_of": "part", "steps": []string{"implementer"}}, plain)
	revision := func(key string) string {
		t.Helper()
		return decodeBody[struct {
			Revision string `json:"bound_steps_revision"`
		}](t, wantStatus(t, "Legion steps revision",
			dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/legion", nil, "alice"), http.StatusOK)).Revision
	}
	beforeView, beforeControl := revision(view), revision(unbound)
	start := time.Now()
	for _, task := range []string{"part", "nested", "separate"} {
		putStepOK(t, handler, parent, uuid.NewString(), withFields(implementerStart(actor), map[string]any{"task": task, "step": 1, "started_at": start}))
	}
	putStepOK(t, handler, parent, uuid.NewString(), withFields(implementerStart(actor), map[string]any{"task": "part", "step": 1, "started_at": start.Add(time.Second)}))
	if beforeView == "" || revision(view) == beforeView || revision(unbound) != beforeControl {
		t.Error("only the bound view's revision must move when a parent run changes")
	}
	parentTasks := subWorkflowTestTasks(t, handler, parent)
	if len(parentTasks) != 4 {
		t.Fatalf("parent tasks: %s; want four", asJSON(t, parentTasks))
	}
	if got := subWorkflowTestTasks(t, handler, view); asJSON(t, got) != asJSON(t, parentTasks[:3]) {
		t.Errorf("view tasks: %s; want declaring subtree %s", asJSON(t, got), asJSON(t, parentTasks[:3]))
	}
	if got := subWorkflowTestTasks(t, handler, unbound); len(got) != 0 {
		t.Errorf("unbound child has steps: %s", asJSON(t, got))
	}
	var indexes int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_tuples where kind = 'binds' and to_kind = 'issue' and to_id = $1`, view).Scan(&indexes); err != nil || indexes != 1 {
		t.Errorf("binding index has %d tuples: %v", indexes, err)
	}
	publish(3, plain)
	if got := subWorkflowTestTasks(t, handler, view); len(got) != 0 {
		t.Errorf("a historical binding still supplies steps: %s", asJSON(t, got))
	}
}

// Treating a W alias as runnable either rejects it or puts it in the parent's acceptance gate.
// The published plan alone binds a W child; the inline owner's acceptance and an explicit
// acceptance on its part must both remain in the gate, with their own pull requests.
func TestBoundSubWorkflowUsesTheChildsRunsAndNoParentAcceptance(t *testing.T) {
	t.Parallel()
	rig, _ := subWorkflowTestRig(t)
	handler := rig.handler
	parent := createTestIssue(t, handler, "LEG", "Parent workflow")
	child := subWorkflowTestChild(t, handler, parent, "Child workflow")
	actor := daemonSessionOf("LEG")
	putPlanRecordOK(t, handler, child, uuid.NewString(), defaultPlanBody(actor, 1))
	childRun := putStepOK(t, handler, child, uuid.NewString(), implementerStart(actor))
	planBody := defaultPlanBody(actor, 1)
	planBody["tasks"] = []map[string]any{
		{"id": "reference", "block_id": "child-source", "issue": child, "owner": "implementer"},
		{"id": "inline", "owner": "implementer", "steps": []string{"sub-owner", "acceptance:owner"}},
		{"id": "part", "part_of": "inline", "steps": []string{"implementer", "acceptance:owner"}},
	}
	planID := uuid.NewString()
	for _, invalid := range []map[string]any{
		{"id": "ordinary"}, {"id": "split", "steps": []string{"implementer"}, "part_of": "missing"},
		{"id": "bad-owner", "steps": []string{"implementer"}, "owner": "bad owner"},
		{"id": "bad-issue", "owner": "implementer", "issue": "not-a-key"},
	} {
		bad := withFields(planBody, map[string]any{"tasks": []map[string]any{invalid}})
		wantStatus(t, "invalid plan task", putPlanRecord(t, handler, parent, planID, bad), http.StatusBadRequest)
	}
	putPlanRecordOK(t, handler, parent, planID, planBody)
	var bindings int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_tuples where from_kind = 'plan' and from_id = $1 and kind = 'binds' and to_id = $2`, planID, child).Scan(&bindings); err != nil || bindings != 1 {
		t.Fatalf("plan publication recorded %d child bindings, error %v; want one", bindings, err)
	}
	run := putStepOK(t, handler, parent, uuid.NewString(), withFields(implementerStart(actor), map[string]any{
		"task": "inline", "role": "acceptance", "type": "review", "repo": "acme/widgets", "pull_request": 42,
	}))
	partRun := putStepOK(t, handler, parent, uuid.NewString(), withFields(implementerStart(actor), map[string]any{
		"task": "part", "role": "acceptance", "type": "review", "repo": "acme/widgets", "pull_request": 43,
	}))
	acceptance, err := workflowstore.AcceptanceSteps(t.Context(), rig.database.Pool, parent, "legion-daemon:LEG")
	if err != nil || len(acceptance) != 2 || acceptance[0].ID != run.ID || acceptance[1].ID != partRun.ID ||
		run.Repo == nil || *run.Repo != "acme/widgets" || run.PullRequest == nil || *run.PullRequest != 42 ||
		partRun.Repo == nil || *partRun.Repo != "acme/widgets" || partRun.PullRequest == nil || *partRun.PullRequest != 43 {
		t.Fatalf("acceptance = %+v, error = %v; want inline acceptance on acme/widgets#42 and part acceptance on #43 only", acceptance, err)
	}
	read := subWorkflowTestTasks(t, handler, parent)
	if len(read) != 3 || read[0]["issue"] != child || asJSON(t, read[0]["children"]) != asJSON(t, subWorkflowTestTasks(t, handler, child)) {
		t.Fatalf("parent tasks = %s; want a reference holding the child's original tasks", asJSON(t, read))
	}
	flat := decodeBody[struct{ Items []model.StepRecord }](t, wantStatus(t, "flat steps", dispatchRequest(t, handler, http.MethodGet,
		"/api/v2/issues/"+parent+"/steps", nil, "alice"), http.StatusOK))
	if len(flat.Items) != 3 || flat.Items[0].ID != childRun.ID || flat.Items[1].ID != run.ID || flat.Items[2].ID != partRun.ID {
		t.Errorf("flat parent steps = %s; want the child's and parent's original runs in order", asJSON(t, flat.Items))
	}
	wantStatus(t, "add child check", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+child+"/artifacts", map[string]any{
		"name": "verification.md", "content": tourChecks,
	}, "alice"), http.StatusCreated)
	if _, err := legion.PutSettings(t.Context(), rig.database.Pool, "LEG", "http://127.0.0.1:1", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	recordReady := func(generation int) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(t.Context(), `
			insert into legion_observations (project, issue_key, field, value, observed_at)
			values ('LEG', $1, 'sub_workflows',
				jsonb_build_object('reference', jsonb_build_object('generation',$2::bigint,'block_id','child-source','work_ready',true)), clock_timestamp())
		`, parent, generation); err != nil {
			t.Fatal(err)
		}
	}
	recordReady(2)
	if wrong := subWorkflowTestTasks(t, handler, parent)[0]; wrong["work_ready"] != nil {
		t.Errorf("a readiness observation for another generation was applied: %v", wrong)
	}
	recordReady(1)
	ready := subWorkflowTestTasks(t, handler, parent)[0]
	for _, path := range []string{"/api/v1/issues/" + child + "/steps", "/api/v2/issues/" + child + "/step-tasks"} {
		view := decodeBody[struct {
			WorkReady           *bool `json:"work_ready"`
			VerificationPending *bool `json:"verification_pending"`
		}](t, wantStatus(t, "read child progress", dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK))
		if ready["work_ready"] != true || ready["verification_pending"] != true ||
			view.WorkReady == nil || !*view.WorkReady || view.VerificationPending == nil || !*view.VerificationPending {
			t.Errorf("parent = %v, %s = %s; want ready work with verification still pending on both", ready, path, asJSON(t, view))
		}
	}
	putPlanRecordOK(t, handler, parent, uuid.NewString(), defaultPlanBody(actor, 2))
	unbound := subWorkflowTestTasks(t, handler, parent)
	if len(unbound) == 0 || unbound[0]["children"] != nil || unbound[0]["issue"] != nil {
		t.Errorf("a newer plan without the binding still lists the child: %s", asJSON(t, unbound))
	}
}

// The replay returns the original persisted view instead of filing another issue.
// Asking the route for a separate workflow is refused and must not file a view.
func TestSubWorkflowBindingCreatesOneViewOnReplay(t *testing.T) {
	t.Parallel()
	rig, send := subWorkflowTestRig(t)
	parent := createTestIssue(t, rig.handler, "LEG", "Declaring workflow")
	view := subWorkflowTestViewInput(parent, subWorkflowTestSource(t, rig.handler, parent))
	key := uuid.NewString()
	expectRefusal(t, "not an inline view", send(parent, uuid.NewString(), withFields(view, map[string]any{"view": false})),
		http.StatusBadRequest, apicode.InvalidBody.Name(), "view: true")
	first := decodeBody[subWorkflowTestReceipt](t, wantStatus(t, "create view", send(parent, key, view), http.StatusOK))
	again := decodeBody[subWorkflowTestReceipt](t, wantStatus(t, "replay create view", send(parent, key, view), http.StatusOK))
	if first != again || !first.View || first.Child == "" || first.Revision < 1 {
		t.Fatalf("create = %+v, replay = %+v; want the same view receipt", first, again)
	}
	created := decodeBody[model.Issue](t, wantStatus(t, "read view", dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+first.Child, nil, "alice"), http.StatusOK))
	if created.Parent == nil || *created.Parent != parent || created.Title != "Collect the results" {
		t.Errorf("view = %+v; want the declaring task's title under its parent", created)
	}
	spec := wantStatus(t, "read the view's requirements", dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+first.Child+"/artifacts/spec/text", nil, "alice"), http.StatusOK)
	if !strings.Contains(spec.Body.String(), "dispatch://"+parent+"/artifact/plan-md#b-group@v1") {
		t.Errorf("the view's requirements do not link the source task at version 1: %s", spec.Body.String())
	}
	var made int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from issues where parent_key = $1 and title = 'Collect the results'`, parent).Scan(&made); err != nil || made != 1 {
		t.Fatalf("created views = %d (error %v); want 1", made, err)
	}
	next := decodeBody[subWorkflowTestReceipt](t, wantStatus(t, "bind view in a new generation", send(parent, uuid.NewString(), withFields(view, map[string]any{"generation": 2})), http.StatusOK))
	if next.Child != first.Child || next.Revision <= first.Revision || !next.View {
		t.Errorf("new generation receipt = %+v; want a fresh revision for the same view", next)
	}

	// The new key reaches the reservation conflict, but replaying the original key still
	// returns its original receipt, not the conflict or the newer generation's receipt.
	expectRefusal(t, "reserve the old generation again", send(parent, uuid.NewString(), view),
		http.StatusConflict, apicode.SubWorkflowBindingConflict.Name(), "already has a reservation")
	replayed := wantStatus(t, "replay the first reservation after the child is reserved again",
		send(parent, key, view), http.StatusOK)
	if got := decodeBody[subWorkflowTestReceipt](t, replayed); got != first || replayed.Header().Get("Idempotency-Replayed") != "?1" {
		t.Fatalf("same-key replay = %+v; want the original receipt %+v and a replay marker", got, first)
	}
}

// Applying the ordinary create's scope to the view request prevents the view from
// being filed. Only the daemon on the bind route is exempt; the architect's own
// creates still require issue-create at either API version.
func TestInlineViewCreateKeepsTheOrdinaryIssueCreateScope(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	parent := createTestIssue(t, rig.handler, "LEG", "Parent of a scoped view")
	artifact := subWorkflowTestSource(t, rig.handler, parent)
	view := subWorkflowTestViewInput(parent, artifact)
	caller := newBrokerCaller(t)
	const daemonToken = "view-create-scope-daemon"
	rig.broker.Says(daemonToken, liveDaemonTokenOf(caller.jkt, "LEG"))
	const architectToken = "view-create-scope-architect"
	architect := liveNamedToken(caller.jkt)
	architect.Session, architect.Scope, architect.Projects = "ses_architect_without_issue_create", "", []string{"LEG"}
	rig.broker.Says(architectToken, architect)
	publishRoleHolders(t, rig.handler, parent, []issueRoleHolder{{Role: "architect", Session: architect.Session}})

	for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
		rig.requireCreateRefused(t, func() *http.Request {
			return caller.presenting(t, http.MethodPost, path, architectToken, map[string]any{
				"project": "LEG", "parent": parent, "title": "An architect's own create", "force": true,
			})
		})
	}

	path := "/api/v2/issues/" + parent + "/sub-workflow-bindings"
	requestView := func() *http.Request {
		request := caller.presenting(t, http.MethodPost, path, daemonToken, view)
		request.Header.Set("Idempotency-Key", uuid.NewString())
		return request
	}
	pattern := "POST /api/v2" + subWorkflowBindingPattern
	route := introspectionRoute(t, rig.served.routes(), pattern)
	// Only the mount seen by the create changes. Authentication, the decoded view
	// request and the database are those of the bind route.
	route.Handler = withMountedRoute(tableRoute(t, "POST /api/v2/issues"), loneCRWarner{}, route.Handler)
	control := http.NewServeMux()
	control.HandleFunc(pattern, rig.served.routeHandler(route))
	awaitBackgroundWrites(t, rig.served)
	before := issueCreateRowCounts(t, rig.database)
	asArchitect := caller.presenting(t, http.MethodPost, path, architectToken, view)
	asArchitect.Header.Set("Idempotency-Key", uuid.NewString())
	expectRefusal(t, "an architect tries to bind a view", rig.serve(asArchitect),
		http.StatusForbidden, apicode.RoleHolderForbidden.Name(), "project daemon")
	refused := httptest.NewRecorder()
	control.ServeHTTP(refused, requestView())
	awaitBackgroundWrites(t, rig.served)
	requireIssueCreateRefused(t, rig.database, refused, before)
	if b, err := workflowstore.ReadBinding(t.Context(), rig.database.Pool, parent, view["block_id"].(string)); err != nil || b.Revision != 0 {
		t.Fatalf("the control left a binding: %+v (error %v)", b, err)
	}

	receipt := decodeBody[subWorkflowTestReceipt](t, wantStatus(t, "the daemon creates the view", rig.serve(requestView()), http.StatusOK))
	if receipt.Child == "" || receipt.Revision <= 0 || !receipt.View {
		t.Fatalf("bind receipt = %+v; want a created view", receipt)
	}
	if got := issueCreateRowCounts(t, rig.database)["issues"]; got != before["issues"]+1 {
		t.Fatalf("the successful bind left %d issues; want %d", got, before["issues"]+1)
	}
	created := decodeBody[model.Issue](t, wantStatus(t, "read the view", dispatchRequest(t, rig.handler, http.MethodGet,
		"/api/v1/issues/"+receipt.Child, nil, "alice"), http.StatusOK))
	if created.Parent == nil || *created.Parent != parent || created.CreatedBy == nil ||
		created.CreatedBy.Kind != "session" || created.CreatedBy.ID != "legion-daemon:LEG" || !created.CreatedBy.Proven {
		t.Errorf("created view %s has parent %v and actor %+v; want a child of %s filed by the proven daemon", created.Key, created.Parent, created.CreatedBy, parent)
	}
}

// Missing the marker in any ingest surface would make an inline view look runnable.
// A native sibling written through the normal route must have no marker on those surfaces.
func TestInlineViewMarkerReachesDaemonIssueReadsAndEvents(t *testing.T) {
	t.Parallel()
	rig, send := subWorkflowTestRig(t)
	parent := createTestIssue(t, rig.handler, "LEG", "Declaring issue for view markers")
	plain := subWorkflowTestChild(t, rig.handler, parent, "A real child workflow")
	body := subWorkflowTestViewInput(parent, subWorkflowTestSource(t, rig.handler, parent))
	view := decodeBody[subWorkflowTestReceipt](t, wantStatus(t, "create view", send(parent, uuid.NewString(), body), http.StatusOK)).Child
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		return wantStatus(t, path, dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
	}
	check := func(surface, key string, fields map[string]any) {
		t.Helper()
		if key == view && fields["sub_workflow_view"] != true || key == plain && fields["sub_workflow_view"] != nil {
			t.Errorf("%s: issue %s has marker %v", surface, key, fields["sub_workflow_view"])
		}
	}
	checkList := func(path string, list []map[string]any) {
		t.Helper()
		found := map[string]bool{}
		for _, fields := range list {
			key, _ := fields["key"].(string)
			found[key] = true
			check(path, key, fields)
		}
		if !found[view] || !found[plain] {
			t.Errorf("%s omitted the view or its native sibling: %s", path, asJSON(t, list))
		}
	}
	for _, key := range []string{view, plain} {
		for _, path := range []string{"/api/v1/issues/" + key, "/api/v2/issues/" + key + "?exclude=artifacts"} {
			check(path, key, decodeBody[map[string]any](t, get(path)))
		}
		path := "/api/v1/issues/" + key
		wantStatus(t, "edit issue", dispatchRequest(t, rig.handler, http.MethodPatch, path, map[string]any{"title": "Edited " + key}, "alice"), http.StatusOK)
		events := decodeBody[[]struct {
			Type    string
			Payload map[string]any
		}](t, get(path+"/events"))
		found := map[string]bool{}
		for _, event := range events {
			if event.Type == "issue.created" || event.Type == "issue.updated" {
				found[event.Type] = true
				check(event.Type, key, event.Payload)
			}
		}
		if !found["issue.created"] || !found["issue.updated"] {
			t.Errorf("issue %s never had both a create and an update: %v", key, found)
		}
	}
	path := "/api/v1/issues?parent=" + parent
	checkList(path, decodeBody[[]map[string]any](t, get(path)))
	for _, path := range []string{"/api/v1/issues/" + parent, "/api/v2/issues/" + parent + "?exclude=artifacts&include=children"} {
		checkList(path, decodeBody[struct{ Children []map[string]any }](t, get(path)).Children)
	}
}
