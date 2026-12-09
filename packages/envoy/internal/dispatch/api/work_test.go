package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workgraph"
	"github.com/sjawhar/envoy/internal/testwait"
)

type canonicalRig struct {
	*brokerTokenRig
	caller                                      *brokerCaller
	source, view, composition, destination      string
	managerClaim, destinationClaim, workerClaim string
	subject                                     canonicalWorkSource
}

func newCanonicalRig(t *testing.T, enabled bool) *canonicalRig {
	t.Helper()
	rig := &canonicalRig{brokerTokenRig: newBrokerTokenRigOn(t, testServerOptions{canonicalWorkflowsEnabled: enabled, documentClock: clocktest.Held()}), caller: newBrokerCaller(t)}
	rig.source = createTestIssue(t, rig.handler, "ACME", "Original work")
	makeIssue := func(title string) string {
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "ACME", "title": title}, "alice")
		canonicalStatus(t, response, http.StatusCreated)
		return decodeBody[model.Issue](t, response).Key
	}
	rig.view, rig.composition, rig.destination = makeIssue("Contextual view"), makeIssue("Composition"), makeIssue("Destination")
	rig.managerClaim, rig.destinationClaim, rig.workerClaim = "canonical-sub-owner-claim-a", "canonical-sub-owner-claim-b", "original-worker-claim"
	for _, session := range []string{"legion-daemon:ACME", "manager-a", "manager-b", "worker", "unrelated"} {
		token := liveNamedToken(rig.caller.jkt)
		token.Session, token.Projects = session, []string{"ACME"}
		if session == "legion-daemon:ACME" {
			token.Scope = ciphertoken.ScopeLegionStatus
		}
		rig.broker.Says(session, token)
	}
	plan := map[string]any{"generation": 1, "source": "default", "tasks": []map[string]any{
		{"id": "build", "steps": []string{"implementer"}, "needs": []string{}},
		{"id": "test", "steps": []string{"tester"}, "needs": []string{}},
	}}
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPut, "/api/v2/issues/"+rig.source+"/plans/"+uuid.NewString(), plan, ""), http.StatusOK)
	rig.subject = canonicalWorkSource{Kind: "task", Issue: rig.source, Block: "build", Generation: 1}
	return rig
}

func (rig *canonicalRig) request(t *testing.T, session, method, path string, body any, key string) *http.Request {
	t.Helper()
	request := rig.caller.presenting(t, method, path, session, body)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}

func (rig *canonicalRig) send(t *testing.T, session, method, path string, body any, key string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.serve(rig.request(t, session, method, path, body, key))
}

func canonicalStatus(t *testing.T, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), want)
	}
}

func canonicalCode(t *testing.T, response *httptest.ResponseRecorder, want int, code string) {
	t.Helper()
	canonicalStatus(t, response, want)
	got, _ := refusalOf(t, response)
	if got != code {
		t.Fatalf("refusal=%s, want %s: %s", got, code, response.Body.String())
	}
}

func (rig *canonicalRig) selection(id string) canonicalSelectionInput {
	return canonicalSelectionInput{OperationID: id, PreparedState: json.RawMessage(`{"reference":"source-prepare-1"}`),
		Composition:                 canonicalWorkSource{Kind: "workflow", Issue: rig.composition, Generation: 1},
		CompositionIssue:            rig.composition,
		SelectedVersions:            []canonicalSourceVersion{{Issue: rig.source, Generation: 1}},
		ExpectedManagementRevisions: map[string]int64{workgraph.OriginID(rig.subject.original()): 0},
		AgreedVerification:          json.RawMessage(`[{"check":"build","version":1}]`),
		Bindings: []canonicalBindingInput{{Source: rig.subject, ViewIssue: rig.view, SourceWriter: "legion-daemon:ACME",
			ManagerSession: "manager-a", ManagerClaim: rig.managerClaim, ManagerClaimIssue: rig.source, AssignedAllocation: "allocation-a"}},
		Reservations: []canonicalReservationChange{{WorkID: workgraph.OriginID(rig.subject.original()), Kind: "management", Action: "acquire",
			HolderSession: "manager-a", HolderClaim: rig.managerClaim, HolderClaimIssue: rig.source, Allocation: "allocation-a"}}}
}

func (rig *canonicalRig) activate(t *testing.T) model.WorkOperationReceipt {
	t.Helper()
	response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", rig.selection("initial-selection"), "initial-selection-http")
	canonicalStatus(t, response, http.StatusOK)
	operation := decodeBody[model.WorkOperationReceipt](t, response)
	if operation.Status != "committed" {
		t.Fatalf("activation=%+v", operation)
	}
	return operation
}

func (rig *canonicalRig) read(t *testing.T, issue string) model.IssueWorkView {
	t.Helper()
	response := rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/issues/"+issue+"/work", nil, "")
	canonicalStatus(t, response, http.StatusOK)
	return decodeBody[model.IssueWorkView](t, response)
}

func (rig *canonicalRig) structuralState(t *testing.T) []byte {
	t.Helper()
	var state []byte
	err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_object(
		'works', (select coalesce(jsonb_agg(to_jsonb(w) order by work_id), '[]'::jsonb) from canonical_works w),
		'work_nodes', (select coalesce(jsonb_agg(to_jsonb(n) order by id), '[]'::jsonb) from graph_nodes n where kind = 'canonical_work'),
		'work_facts', (select coalesce(jsonb_agg(to_jsonb(f) order by seq), '[]'::jsonb) from graph_tuples f where from_kind = 'canonical_work'),
		'bindings', (select coalesce(jsonb_agg(to_jsonb(b) order by binding_id), '[]'::jsonb) from canonical_work_bindings b),
		'reservations', (select coalesce(jsonb_agg(to_jsonb(r) order by reservation_id), '[]'::jsonb) from canonical_work_reservations r),
		'selections', (select coalesce(jsonb_agg(to_jsonb(s) order by composition_issue), '[]'::jsonb) from canonical_work_selections s),
		'dispositions', (select coalesce(jsonb_agg(to_jsonb(d) order by work_id, selection_issue, selection_revision), '[]'::jsonb) from canonical_work_dispositions d),
		'workflow_nodes', (select coalesce(jsonb_agg(to_jsonb(n) order by kind, id), '[]'::jsonb) from workflow_nodes n),
		'workflow_facts', (select coalesce(jsonb_agg(to_jsonb(f) order by seq), '[]'::jsonb) from workflow_tuples f),
		'issues', (select coalesce(jsonb_agg(to_jsonb(i) order by key), '[]'::jsonb) from issues i)
	)`).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func (rig *canonicalRig) unchanged(t *testing.T, before []byte) {
	t.Helper()
	if after := rig.structuralState(t); !bytes.Equal(before, after) {
		t.Fatalf("refusal/preparation changed structural or original worker state:\nbefore %s\nafter %s", before, after)
	}
}

func (rig *canonicalRig) transition(id string) canonicalTransitionInput {
	return canonicalTransitionInput{OperationID: id, PreparedState: json.RawMessage(`{"reference":"handover-source-state-1"}`),
		ExpectedManagementRevision: 1, ManagerSession: "manager-b", ManagerClaim: rig.destinationClaim, ManagerClaimIssue: rig.destination, AssignedAllocation: "allocation-b"}
}

func (rig *canonicalRig) acknowledge(t *testing.T, session string, operation model.WorkOperationReceipt, key string) *httptest.ResponseRecorder {
	t.Helper()
	claim, issue := rig.managerClaim, rig.source
	for _, required := range operation.Required {
		if required.WorkID == workgraph.OriginID(rig.subject.original()) && required.Kind == "manager" && required.Session == session {
			claim, issue = required.Claim, required.ClaimIssue
		}
	}
	return rig.send(t, session, http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations",
		canonicalReservationInput{OperationID: operation.OperationID, Digest: operation.PayloadSHA256, Action: "acknowledge", Kind: "manager", HolderClaim: claim, HolderClaimIssue: issue}, key)
}

func TestCanonicalCapabilitiesReflectServerState(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			rig := newCanonicalRig(t, enabled)
			response := rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-capabilities", nil, "")
			canonicalStatus(t, response, http.StatusOK)
			capability := decodeBody[model.WorkCapabilities](t, response)
			if capability.ProtocolVersion != workgraph.ProtocolVersion || capability.Enabled != enabled {
				t.Fatalf("capability=%+v enabled=%t", capability, enabled)
			}
			before := rig.structuralState(t)
			written := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", rig.selection("capability-write"), "capability-write")
			if enabled {
				canonicalStatus(t, written, http.StatusOK)
			} else {
				canonicalCode(t, written, http.StatusConflict, "CANONICAL_WORKFLOWS_DISABLED")
				rig.unchanged(t, before)
			}
			canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v1/work-capabilities", nil, ""), http.StatusNotFound)
			canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-capabilities?as_of=2020-01-01T00:00:00Z", nil, ""), http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
		})
	}
}

func TestOperationsRefuseBeforeCanonicalActivation(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, false)
	before := rig.structuralState(t)
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", rig.selection("disabled-selection"), "disabled-selection"), http.StatusConflict, "CANONICAL_WORKFLOWS_DISABLED")
	rig.unchanged(t, before)
	// Legacy plan writes still use their original production path while entry is off.
	legacy := rig.send(t, "legion-daemon:ACME", http.MethodPut, "/api/v2/issues/"+rig.destination+"/plans/"+uuid.NewString(),
		map[string]any{"generation": 1, "source": "default", "tasks": []map[string]any{{"id": "legacy", "steps": []string{"implementer"}}}}, "legacy-plan")
	canonicalStatus(t, legacy, http.StatusOK)
	if plan := decodeBody[model.PlanRecord](t, legacy); len(plan.Tasks) != 1 || plan.Tasks[0].ID != "legacy" {
		t.Fatalf("legacy plan=%+v", plan)
	}
	var canonicalRows int
	if err := rig.database.Pool.QueryRow(t.Context(), `select (select count(*) from canonical_works) + (select count(*) from canonical_work_operations) +
		(select count(*) from graph_nodes where kind in ('canonical_work','canonical_work_operation'))`).Scan(&canonicalRows); err != nil || canonicalRows != 0 {
		t.Fatalf("disabled entry created %d canonical rows: %v", canonicalRows, err)
	}
	positive := newCanonicalRig(t, true)
	positive.activate(t)
	selection := positive.selection("disabled-existing-selection")
	selection.ExpectedCompositionRevision = 1
	selection.ExpectedManagementRevisions[workgraph.OriginID(positive.subject.original())] = 1
	selection.Reservations = nil
	prepared := positive.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(positive.subject.original())+"/transitions", positive.transition("existing-pending-consent"), "existing-pending-consent")
	canonicalStatus(t, prepared, http.StatusAccepted)
	pending := decodeBody[model.WorkOperationReceipt](t, prepared)
	// A default-configured second server reads already-bound work but cannot add a control operation.
	other, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: positive.database, brokerTokens: stubBrokerTokens(t, positive.broker), documentClock: clocktest.Held()})
	before = positive.structuralState(t)
	for _, request := range []struct {
		path    string
		body    any
		session string
	}{
		{"/api/v2/work-selections", selection, "legion-daemon:ACME"},
		{"/api/v2/work/" + workgraph.OriginID(positive.subject.original()) + "/reservations", canonicalReservationInput{OperationID: "disabled-reservation", PreparedState: json.RawMessage(`{"reference":"source-1"}`), Kind: "execution", Action: "acquire", HolderSession: "worker", HolderClaim: positive.workerClaim, HolderClaimIssue: positive.source}, "legion-daemon:ACME"},
		{"/api/v2/work/" + workgraph.OriginID(positive.subject.original()) + "/transitions", positive.transition("disabled-transition"), "legion-daemon:ACME"},
		{"/api/v2/work/" + workgraph.OriginID(positive.subject.original()) + "/reservations", canonicalReservationInput{OperationID: pending.OperationID, Action: "acknowledge", Kind: "manager", Digest: pending.PayloadSHA256, HolderClaim: positive.managerClaim, HolderClaimIssue: positive.source}, "manager-a"},
	} {
		response := httptest.NewRecorder()
		other.ServeHTTP(response, positive.request(t, request.session, http.MethodPost, request.path, request.body, uuid.NewString()))
		canonicalCode(t, response, http.StatusConflict, "CANONICAL_WORKFLOWS_DISABLED")
		positive.unchanged(t, before)
	}
}

func TestDisabledEntryNeverRestoresLegacyExecutionForABoundUnit(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.activate(t)
	rig.startWorker(t)
	before := rig.structuralState(t)
	other, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: rig.database, brokerTokens: stubBrokerTokens(t, rig.broker), documentClock: clocktest.Held()})
	response := httptest.NewRecorder()
	other.ServeHTTP(response, rig.request(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations",
		canonicalReservationInput{OperationID: "off-reacquire", PreparedState: json.RawMessage(`{"reference":"off-state"}`), Kind: "execution", Action: "acquire", ExpectedRevision: 2, HolderSession: "worker", HolderClaim: rig.workerClaim, HolderClaimIssue: rig.source}, "off-reacquire"))
	canonicalCode(t, response, http.StatusConflict, "CANONICAL_WORKFLOWS_DISABLED")
	rig.unchanged(t, before)
	read := httptest.NewRecorder()
	other.ServeHTTP(read, rig.request(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/issues/"+rig.view+"/work", nil, ""))
	canonicalStatus(t, read, http.StatusOK)
	view := decodeBody[model.IssueWorkView](t, read)
	if len(view.Bindings) != 1 || len(view.Reservations) != 2 || view.Bindings[0].WorkID != workgraph.OriginID(rig.subject.original()) {
		t.Fatalf("disabled entry lost its canonical fence: %+v", view)
	}
}

func TestOneCanonicalWorkHasOneBinding(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.activate(t)
	before := rig.structuralState(t)
	other := rig.selection("another-binding")
	other.ExpectedCompositionRevision = 1
	other.ExpectedManagementRevisions[workgraph.OriginID(rig.subject.original())] = 1
	other.Bindings[0].ViewIssue = rig.destination
	other.Reservations = nil
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", other, "another-binding"), http.StatusConflict, "WORK_BINDING_CONFLICT")
	rig.unchanged(t, before)
	if source, view := rig.read(t, rig.source), rig.read(t, rig.view); len(source.Bindings) != 1 || len(view.Bindings) != 1 || source.Bindings[0].BindingID != view.Bindings[0].BindingID {
		t.Fatalf("source/view have different bindings: %+v %+v", source, view)
	}
}

func (rig *canonicalRig) executionResources(t *testing.T) []byte {
	t.Helper()
	// PR links, observed heads, delivery facts and canonical merge inclusions cover
	// pull requests. Every step node and its history count, including retro and merge
	// runs. All check results and retractions include after-merge/default-branch
	// production looks. Released execution reservations still count as resources.
	var inventory []byte
	err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_object(
		'issue_external_links', (select coalesce(jsonb_agg(to_jsonb(l) order by issue_key, url), '[]'::jsonb) from issue_external_links l),
		'pull_request_heads', (select coalesce(jsonb_agg(to_jsonb(h) order by repo, number), '[]'::jsonb) from pull_request_heads h),
		'delivery_pull_requests', (select coalesce(jsonb_agg(to_jsonb(p) order by repo, number), '[]'::jsonb) from delivery_pull_requests p),
		'canonical_work_merge_inclusions', (select coalesce(jsonb_agg(to_jsonb(m) order by inclusion_id), '[]'::jsonb) from canonical_work_merge_inclusions m),
		'workflow_nodes', (select coalesce(jsonb_agg(to_jsonb(n) order by id), '[]'::jsonb) from workflow_nodes n where kind = 'step'),
		'workflow_tuples', (select coalesce(jsonb_agg(to_jsonb(f) order by seq), '[]'::jsonb) from workflow_tuples f where from_kind = 'step'),
		'check_results', (select coalesce(jsonb_agg(to_jsonb(c) order by id), '[]'::jsonb) from check_results c),
		'check_result_retractions', (select coalesce(jsonb_agg(to_jsonb(r) order by result_id), '[]'::jsonb) from check_result_retractions r),
		'canonical_work_reservations', (select coalesce(jsonb_agg(to_jsonb(r) order by reservation_id), '[]'::jsonb) from canonical_work_reservations r where kind = 'execution')
	)`).Scan(&inventory)
	if err != nil {
		t.Fatal(err)
	}
	return inventory
}

func TestAChildViewAddsNoExecutionResources(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	child := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "ACME", "title": "Child workflow view", "parent": rig.composition, "force": true}, "alice")
	canonicalStatus(t, child, http.StatusCreated)
	childIssue := decodeBody[model.Issue](t, child).Key

	before := rig.executionResources(t)
	rig.activate(t)
	if after := rig.executionResources(t); !bytes.Equal(before, after) {
		t.Fatalf("recording a task view added execution resources:\nbefore %s\nafter %s", before, after)
	}
	taskView := rig.read(t, rig.view)
	if len(taskView.Reservations) != 1 || taskView.Reservations[0].Kind != "management" {
		t.Fatalf("activation did not keep only its requested management reservation: %+v", taskView)
	}

	workflow := canonicalWorkSource{Kind: "workflow", Issue: rig.source, Generation: 1}
	selection := rig.selection("child-workflow-view")
	compositionID := workgraph.OriginID(selection.Composition.original())
	selection.ExpectedCompositionRevision = 1
	selection.ExpectedManagementRevisions = map[string]int64{workgraph.OriginID(workflow.original()): 0}
	selection.Bindings = []canonicalBindingInput{{Source: workflow, ViewIssue: childIssue,
		ContainingWorkflowID: &compositionID, SourceWriter: "legion-daemon:ACME"}}
	selection.Reservations = nil
	response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "child-workflow-view")
	canonicalStatus(t, response, http.StatusOK)
	if receipt := decodeBody[model.WorkOperationReceipt](t, response); receipt.Status != "committed" {
		t.Fatalf("child workflow view did not commit: %+v", receipt)
	}
	if after := rig.executionResources(t); !bytes.Equal(before, after) {
		t.Fatalf("recording a child workflow view added execution resources:\nbefore %s\nafter %s", before, after)
	}

	for _, expected := range []struct{ issue, workID string }{
		{rig.view, workgraph.OriginID(rig.subject.original())}, {childIssue, workgraph.OriginID(workflow.original())},
	} {
		view := rig.read(t, expected.issue)
		if len(view.Works) != 1 || view.Works[0].WorkID != expected.workID ||
			len(view.Bindings) != 1 || view.Bindings[0].WorkID != expected.workID ||
			view.Bindings[0].ViewIssue != expected.issue || view.Bindings[0].BindingID == "" {
			t.Fatalf("%s does not view the bound canonical work: %+v", expected.issue, view)
		}
		if expected.issue == childIssue && (view.Bindings[0].ContainingWorkflowID == nil ||
			*view.Bindings[0].ContainingWorkflowID != compositionID) {
			t.Fatalf("child view lost its containing workflow: %+v", view)
		}
		for _, reservation := range view.Reservations {
			if reservation.Kind == "execution" {
				t.Fatalf("view created an execution reservation: %+v", reservation)
			}
		}
	}
	var executions int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from canonical_work_reservations r
		join canonical_work_bindings b on b.work_id = r.work_id where r.kind = 'execution'`).Scan(&executions); err != nil {
		t.Fatal(err)
	}
	if executions != 0 {
		t.Fatalf("bound work has %d execution reservations, want none", executions)
	}
}

func TestCanonicalIdentityDoesNotContainParentage(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	secondParent := rig.selection("register-second-parent")
	secondParent.Composition.Issue, secondParent.CompositionIssue = rig.destination, rig.destination
	secondParent.ExpectedManagementRevisions = nil
	secondParent.Bindings, secondParent.Reservations = nil, nil
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", secondParent, "register-second-parent"), http.StatusOK)
	parent2ID := workgraph.OriginID(secondParent.Composition.original())

	initial := rig.selection("bind-under-first-parent")
	parent1ID := workgraph.OriginID(initial.Composition.original())
	initial.Bindings[0].ContainingWorkflowID = &parent1ID
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", initial, "bind-under-first-parent"), http.StatusOK)
	before := rig.read(t, rig.view)
	if len(before.Works) != 1 || len(before.Bindings) != 1 {
		t.Fatalf("initial task view=%+v", before)
	}
	// The WorkID is the original's coordinates alone: neither the containing workflow nor
	// the contextual issue is an input of workgraph.OriginID.
	workID := before.Works[0].WorkID
	if workID != workgraph.OriginID(rig.subject.original()) {
		t.Fatalf("canonical WorkID=%q, want the original's coordinate ID %q", workID, workgraph.OriginID(rig.subject.original()))
	}
	binding := before.Bindings[0]
	if binding.BindingID == "" || binding.WorkID != workID || binding.ContainingWorkflowID == nil ||
		*binding.ContainingWorkflowID != parent1ID {
		t.Fatalf("initial binding does not name the first parent: %+v", binding)
	}
	if source := rig.read(t, rig.source); !slices.ContainsFunc(source.Works, func(work model.WorkRecord) bool {
		return work.WorkID == workID
	}) {
		t.Fatalf("source does not report the contextual view's WorkID %s: %+v", workID, source)
	}

	readIdentity := func() (row, node, attributes []byte) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(t.Context(), `select to_jsonb(w), to_jsonb(n), n.attributes
			from canonical_works w join graph_nodes n on n.kind = 'canonical_work' and n.id = w.work_id::text
			where w.work_id = $1::uuid`, workID).Scan(&row, &node, &attributes); err != nil {
			t.Fatal(err)
		}
		return
	}
	rowBefore, nodeBefore, attributes := readIdentity()
	for _, parent := range []string{parent1ID, parent2ID} {
		if bytes.Contains(rowBefore, []byte(parent)) {
			t.Fatalf("canonical identity row contains parent %s: %s", parent, rowBefore)
		}
		if bytes.Contains(attributes, []byte(parent)) {
			t.Fatalf("canonical identity node attributes contain parent %s: %s", parent, attributes)
		}
	}

	change := rig.transition("change-containing-workflow")
	change.ContainingWorkflowID = &parent2ID
	change.ExpectedManagementRevisions = map[string]int64{parent2ID: 0}
	path := "/api/v2/work/" + workID + "/transitions"
	pending := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, change, "change-parent-pending")
	canonicalStatus(t, pending, http.StatusAccepted)
	operation := decodeBody[model.WorkOperationReceipt](t, pending)
	canonicalStatus(t, rig.acknowledge(t, "manager-a", operation, "change-parent-manager-a"), http.StatusAccepted)
	canonicalStatus(t, rig.acknowledge(t, "manager-b", operation, "change-parent-manager-b"), http.StatusAccepted)
	committed := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, change, "change-parent-commit")
	canonicalStatus(t, committed, http.StatusOK)
	if receipt := decodeBody[model.WorkOperationReceipt](t, committed); receipt.Status != "committed" {
		t.Fatalf("parent change did not commit: %+v", receipt)
	}

	rowAfter, nodeAfter, _ := readIdentity()
	if !bytes.Equal(rowBefore, rowAfter) {
		t.Fatalf("parent change rewrote the canonical identity row:\nbefore %s\nafter %s", rowBefore, rowAfter)
	}
	if !bytes.Equal(nodeBefore, nodeAfter) {
		t.Fatalf("parent change rewrote the canonical identity node:\nbefore %s\nafter %s", nodeBefore, nodeAfter)
	}
	for _, issue := range []string{rig.source, rig.view} {
		view := rig.read(t, issue)
		if !slices.ContainsFunc(view.Works, func(work model.WorkRecord) bool { return work.WorkID == workID }) {
			t.Fatalf("%s no longer reports the original WorkID %s: %+v", issue, workID, view)
		}
		if len(view.Bindings) != 1 || view.Bindings[0].BindingID != binding.BindingID ||
			view.Bindings[0].WorkID != workID || view.Bindings[0].ContainingWorkflowID == nil ||
			*view.Bindings[0].ContainingWorkflowID != parent2ID ||
			view.Bindings[0].ManagementRevision != binding.ManagementRevision+1 {
			t.Fatalf("%s replaced the binding or did not move it to the second parent: %+v", issue, view)
		}
	}
}

func TestWorkSelectionCASIsAtomic(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.activate(t)
	rig.startWorker(t)
	before := rig.read(t, rig.source)
	hold, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(t.Context())
	if err := store.LockOwner(t.Context(), hold, store.IssueOwner(rig.composition)); err != nil {
		t.Fatal(err)
	}
	answers := make(chan *httptest.ResponseRecorder, 2)
	for i := range 2 {
		body := rig.selection(fmt.Sprintf("cas-%d", i))
		body.ExpectedCompositionRevision = 1
		body.ExpectedManagementRevisions[workgraph.OriginID(rig.subject.original())] = 1
		body.Bindings, body.Reservations = nil, nil
		request := rig.request(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", body, fmt.Sprintf("cas-http-%d", i))
		go func() { answers <- rig.serve(request) }()
	}
	awaitLockWaiters(t, rig.database, 2)
	if err := hold.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	wins, conflicts := 0, 0
	for range 2 {
		answer := testwait.Receive(t, "both competing canonical CAS answers", answers)
		switch answer.Code {
		case http.StatusOK:
			wins++
		case http.StatusConflict:
			canonicalCode(t, answer, http.StatusConflict, "WORK_REVISION_CONFLICT")
			conflicts++
		default:
			t.Fatalf("CAS answer=%d %s", answer.Code, answer.Body.String())
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("CAS race=%d winners %d conflicts", wins, conflicts)
	}
	after := rig.read(t, rig.source)
	if !reflect.DeepEqual(before.Bindings, after.Bindings) || !reflect.DeepEqual(before.Reservations, after.Reservations) {
		t.Fatalf("CAS changed worker/binding state: before %+v after %+v", before, after)
	}
	if selection := rig.read(t, rig.composition).Selection; selection == nil || selection.CompositionRevision != 2 {
		t.Fatalf("CAS selection=%+v", selection)
	}
	staleSource := rig.selection("stale-source-version")
	staleSource.ExpectedCompositionRevision = 2
	staleSource.ExpectedManagementRevisions[workgraph.OriginID(rig.subject.original())] = 1
	staleSource.Bindings, staleSource.Reservations = nil, nil
	staleSource.SelectedVersions = []canonicalSourceVersion{{Issue: rig.source, Generation: 0}}
	unchanged := rig.structuralState(t)
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", staleSource, "stale-source-version"), http.StatusConflict, "WORK_REVISION_CONFLICT")
	rig.unchanged(t, unchanged)
	staleReceipt := rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+staleSource.OperationID, nil, "")
	canonicalStatus(t, staleReceipt, http.StatusOK)
	if receipt := decodeBody[model.WorkOperationReceipt](t, staleReceipt); receipt.Status != "refused" {
		t.Fatalf("stale source receipt=%+v", receipt)
	}
	// Two dispositions of one work in one selection are refused as input before any write: no
	// pending receipt, and no insert that meets the first disposition at its primary key. The
	// control, the same selection with one of them, is valid and waits for its holders' consent.
	cancel := canonicalDispositionInput{WorkID: workgraph.OriginID(rig.subject.original()), Kind: "cancel", Reason: "The source owner cancelled this work",
		ArchivalRefs: json.RawMessage(`[{"repository":"acme/widget","head":"retained-head","tag":"archive/cancelled"}]`)}
	repeated := rig.selection("repeated-disposition")
	repeated.ExpectedCompositionRevision = 2
	repeated.ExpectedManagementRevisions[workgraph.OriginID(rig.subject.original())] = 1
	repeated.Bindings, repeated.Reservations = nil, nil
	repeated.Dispositions = []canonicalDispositionInput{cancel, cancel}
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", repeated, "repeated-disposition"), http.StatusBadRequest, "WORK_INPUT")
	rig.unchanged(t, unchanged)
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+repeated.OperationID, nil, ""), http.StatusNotFound, "WORK_NOT_FOUND")
	single := repeated
	single.OperationID, single.Dispositions = "single-disposition", []canonicalDispositionInput{cancel}
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", single, "single-disposition"), http.StatusAccepted)
	rig.unchanged(t, unchanged)
}

func (rig *canonicalRig) startWorker(t *testing.T) {
	t.Helper()
	for _, action := range []string{"acquire", "consume"} {
		body := canonicalReservationInput{OperationID: "worker-" + action, PreparedState: json.RawMessage(`{"reference":"worker-source-state"}`), Kind: "execution", Action: action,
			HolderSession: "worker", HolderClaim: rig.workerClaim, HolderClaimIssue: rig.source, Allocation: "allocation-a"}
		if action == "consume" {
			body.ExpectedRevision, body.StepRef = 1, rig.source+"/1/build/1/"+rig.workerClaim
		}
		canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations", body, "worker-http-"+action), http.StatusOK)
	}
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPut, "/api/v2/issues/"+rig.source+"/steps/"+uuid.NewString(),
		map[string]any{"generation": 1, "task": "build", "step": 1, "kind": "step", "role": "implementer", "session": "worker", "started_at": stepStart}, "original-worker-start"), http.StatusOK)
}

func TestAKeyedWorkTransitionKeepsItsCommittedReceipt(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.activate(t)
	rig.startWorker(t)
	executionBefore := canonicalExecutionReservation(t, rig.read(t, rig.source))
	body := rig.transition("handover")
	path := "/api/v2/work/" + workgraph.OriginID(rig.subject.original()) + "/transitions"
	before := rig.structuralState(t)
	pending := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, body, "handover-pending")
	canonicalStatus(t, pending, http.StatusAccepted)
	operation := decodeBody[model.WorkOperationReceipt](t, pending)
	rig.unchanged(t, before)
	// A fresh HTTP key evaluates the pending transition again. Before any acknowledgement, that
	// evaluation changes nothing: it answers the stored pending receipt and appends no graph fact
	// of the operation. The control: the acknowledgement that follows appends.
	operationFacts := func() int {
		t.Helper()
		var count int
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples
			where from_kind = 'canonical_work_operation' and from_id = $1`, body.OperationID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	pendingFacts := operationFacts()
	if pendingFacts == 0 {
		t.Fatal("the pending transition wrote no operation graph facts")
	}
	recheck := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, body, "handover-pending-recheck")
	canonicalStatus(t, recheck, http.StatusAccepted)
	if !bytes.Equal(recheck.Body.Bytes(), pending.Body.Bytes()) {
		t.Fatalf("a fresh-key re-check that changed nothing answered %s, want the stored pending receipt %s", recheck.Body.String(), pending.Body.String())
	}
	if recheckFacts := operationFacts(); recheckFacts != pendingFacts {
		t.Fatalf("a fresh-key re-check that changed nothing left %d operation graph facts, want %d", recheckFacts, pendingFacts)
	}
	rig.unchanged(t, before)
	canonicalStatus(t, rig.acknowledge(t, "manager-a", operation, "manager-a-consent"), http.StatusAccepted)
	if acknowledgedFacts := operationFacts(); acknowledgedFacts <= pendingFacts {
		t.Fatalf("manager-a's acknowledgement left %d operation graph facts, want more than %d", acknowledgedFacts, pendingFacts)
	}
	// A second real server sees consent from the database, not a process cache.
	other, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: rig.database, canonicalWorkflowsEnabled: true, brokerTokens: stubBrokerTokens(t, rig.broker), documentClock: clocktest.Held()})
	secondAck := httptest.NewRecorder()
	other.ServeHTTP(secondAck, rig.request(t, "manager-b", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations",
		canonicalReservationInput{OperationID: operation.OperationID, Digest: operation.PayloadSHA256, Action: "acknowledge", Kind: "manager", HolderClaim: rig.destinationClaim, HolderClaimIssue: rig.destination}, "manager-b-consent"))
	canonicalStatus(t, secondAck, http.StatusAccepted)
	rig.unchanged(t, before)
	// An answered pending key must not be re-evaluated once enough consent exists.
	same := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, body, "handover-pending")
	canonicalStatus(t, same, http.StatusAccepted)
	if !bytes.Equal(same.Body.Bytes(), pending.Body.Bytes()) || same.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("same HTTP key did not replay its pending answer: %s", same.Body.String())
	}
	committed := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, body, "handover-complete")
	canonicalStatus(t, committed, http.StatusOK)
	receipt := decodeBody[model.WorkOperationReceipt](t, committed)
	if receipt.OperationID != "handover" {
		t.Fatalf("opaque operation id was rewritten: %q", receipt.OperationID)
	}
	if receipt.Status != "committed" || len(receipt.Acknowledgements) != len(receipt.Required) {
		t.Fatalf("receipt=%+v", receipt)
	}
	after := rig.read(t, rig.source)
	if len(after.Bindings) != 1 || after.Bindings[0].ManagerSession != "manager-b" || after.Bindings[0].ManagementRevision != 2 {
		t.Fatalf("handover=%+v", after)
	}
	executionAfter := canonicalExecutionReservation(t, after)
	if !sameCanonicalReservation(executionBefore, executionAfter) {
		t.Fatalf("handover changed original worker coordinates or timestamps: %+v != %+v", executionBefore, executionAfter)
	}
	var graphFacts int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where from_kind = 'canonical_work_operation' and from_id = $1 and kind = 'canonical_operation'`, body.OperationID).Scan(&graphFacts); err != nil || graphFacts < 4 {
		t.Fatalf("operation graph history=%d, %v", graphFacts, err)
	}
	stable := rig.structuralState(t)
	loseAnswer(t, rig.database, "handover-complete")
	recovered := httptest.NewRecorder()
	other.ServeHTTP(recovered, rig.request(t, "legion-daemon:ACME", http.MethodPost, path, body, "handover-complete"))
	canonicalStatus(t, recovered, http.StatusOK)
	if !bytes.Equal(recovered.Body.Bytes(), committed.Body.Bytes()) {
		t.Fatalf("lost answer changed receipt: %s != %s", recovered.Body.String(), committed.Body.String())
	}
	retry := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, body, "handover-durable-retry")
	canonicalStatus(t, retry, http.StatusOK)
	if !bytes.Equal(retry.Body.Bytes(), committed.Body.Bytes()) {
		t.Fatalf("committed retry changed receipt: %s", retry.Body.String())
	}
	rig.unchanged(t, stable)
	var factsAfter int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where from_kind = 'canonical_work_operation' and from_id = $1 and kind = 'canonical_operation'`, body.OperationID).Scan(&factsAfter); err != nil || factsAfter != graphFacts {
		t.Fatalf("retry appended operation history: %d != %d (%v)", factsAfter, graphFacts, err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update request_keys set created_at = now() - interval '2 days' where idempotency_key = 'handover-complete'`); err != nil {
		t.Fatal(err)
	}
	if err := sweepRequestKeys(t.Context(), rig.database.Pool); err != nil {
		t.Fatal(err)
	}
	afterExpiry := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, body, "handover-complete")
	canonicalStatus(t, afterExpiry, http.StatusOK)
	if !bytes.Equal(afterExpiry.Body.Bytes(), committed.Body.Bytes()) {
		t.Fatalf("request-key expiry lost durable receipt: %s", afterExpiry.Body.String())
	}
	rig.unchanged(t, stable)
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where from_kind = 'canonical_work_operation' and from_id = $1 and kind = 'canonical_operation'`, body.OperationID).Scan(&factsAfter); err != nil || factsAfter != graphFacts {
		t.Fatalf("expiry retry appended operation history: %d != %d (%v)", factsAfter, graphFacts, err)
	}
	oversized := body
	oversized.OperationID = strings.Repeat("x", graphstore.MaxAddressBytes+1)
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, path, oversized, "oversized-operation"), http.StatusBadRequest, "WORK_INPUT")
	rig.unchanged(t, stable)
	lookedUp := rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+body.OperationID, nil, "")
	canonicalStatus(t, lookedUp, http.StatusOK)
	if !bytes.Equal(lookedUp.Body.Bytes(), committed.Body.Bytes()) {
		t.Fatalf("operation lookup did not return exact durable receipt: %s", lookedUp.Body.String())
	}
}

func TestWorkOwnershipIsNotAnIssueAnnotation(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.activate(t)
	before := rig.structuralState(t)
	body := rig.transition("annotation")
	body.ManagerSession, body.ManagerClaim = "unrelated", rig.managerClaim
	canonicalCode(t, rig.send(t, "unrelated", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/transitions", body, "annotation"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	rig.unchanged(t, before)
	// The legacy shared token still cannot supply proven consent by naming a daemon or manager in a body.
	response := bearerRequest(t, rig.handler, http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/transitions", map[string]any{
		"operation_id": "body-authority", "prepared_state": map[string]string{"reference": "source"},
		"actor": daemonSessionOf("ACME"), "acknowledgements": []string{"manager-a", "manager-b"}, "expected_management_revision": 1,
		"manager_session": "manager-b", "manager_claim": rig.destinationClaim, "manager_claim_issue": rig.destination,
	})
	canonicalCode(t, response, http.StatusForbidden, "WORK_UNAUTHORIZED")
	rig.unchanged(t, before)
}

func TestWorkReservationRefusesAnUnauthorizedSource(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.activate(t)
	before := rig.structuralState(t)
	body := canonicalReservationInput{OperationID: "unauthorized-source", PreparedState: json.RawMessage(`{"reference":"source"}`), Kind: "execution", Action: "acquire", HolderSession: "worker", HolderClaim: rig.workerClaim, HolderClaimIssue: rig.source}
	canonicalCode(t, rig.send(t, "unrelated", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations", body, "unauthorized-source"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	rig.unchanged(t, before)
	// Holding legion-status without session proof, or proving another source daemon, is not this source's authority.
	other := liveNamedToken(rig.caller.jkt)
	other.Session, other.Projects, other.Scope = "legion-daemon:OTHER", []string{"OTHER"}, ciphertoken.ScopeLegionStatus
	rig.broker.Says("other-source", other)
	canonicalCode(t, rig.send(t, "other-source", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations", body, "other-source"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	rig.unchanged(t, before)
	for _, kind := range []string{"management", "execution"} {
		t.Run("selection-release-"+kind, func(t *testing.T) {
			rig := newCanonicalRig(t, true)
			rig.activate(t)
			holder, claim, revision := "manager-a", rig.managerClaim, int64(1)
			if kind == "execution" {
				rig.startWorker(t)
				holder, claim, revision = "worker", rig.workerClaim, 2
			}
			body := rig.selection("release-only-" + kind)
			body.ExpectedCompositionRevision = 1
			body.ExpectedManagementRevisions[workgraph.OriginID(rig.subject.original())] = 1
			body.Bindings = nil
			body.Reservations = []canonicalReservationChange{{WorkID: workgraph.OriginID(rig.subject.original()), Kind: kind,
				Action: "release", ExpectedRevision: revision}}
			before := rig.structuralState(t)
			response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", body, "release-pending")
			canonicalStatus(t, response, http.StatusAccepted)
			pending := decodeBody[model.WorkOperationReceipt](t, response)
			required := model.WorkConsent{WorkID: workgraph.OriginID(rig.subject.original()), Kind: kind, Session: holder,
				Claim: claim, ClaimIssue: rig.source, Revision: revision}
			if pending.Status != "pending" || !slices.Contains(pending.Required, required) || slices.Contains(pending.Acknowledgements, required) {
				t.Fatalf("release did not require its live holder: %+v", pending)
			}
			rig.unchanged(t, before)
			canonicalStatus(t, rig.send(t, holder, http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations",
				canonicalReservationInput{OperationID: pending.OperationID, Digest: pending.PayloadSHA256, Kind: kind,
					Action: "acknowledge", HolderClaim: claim, HolderClaimIssue: rig.source}, "release-holder-consent"), http.StatusAccepted)
			rig.unchanged(t, before)
			committed := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", body, "release-commit")
			canonicalStatus(t, committed, http.StatusOK)
			if operation := decodeBody[model.WorkOperationReceipt](t, committed); operation.Status != "committed" {
				t.Fatalf("consented release did not commit: %+v", operation)
			}
			view := rig.read(t, rig.source)
			if slices.ContainsFunc(view.Reservations, func(reservation model.WorkReservationRecord) bool {
				return reservation.WorkID == workgraph.OriginID(rig.subject.original()) && reservation.Kind == kind
			}) {
				t.Fatalf("consented release left a live %s holder: %+v", kind, view)
			}
			if kind == "management" && (len(view.Bindings) != 1 || view.Bindings[0].ManagerSession != "" ||
				view.Bindings[0].ManagerClaim != "" || view.Bindings[0].ManagerClaimIssue != "") {
				t.Fatalf("consented management release kept its manager: %+v", view)
			}
		})
	}
}

func TestCanonicalConsentPinsOperationDigestClaimAndPreparedState(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.activate(t)
	body := rig.transition("pinned-consent")
	path := "/api/v2/work/" + workgraph.OriginID(rig.subject.original()) + "/transitions"
	pending := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, body, "pinned-consent")
	canonicalStatus(t, pending, http.StatusAccepted)
	op := decodeBody[model.WorkOperationReceipt](t, pending)
	before := rig.structuralState(t)
	// An operation id no decision holds is a missing operation; a digest that is not the pending
	// decision's is another intent under its id.
	for _, wrong := range []struct {
		input  canonicalReservationInput
		status int
		code   string
	}{
		{canonicalReservationInput{OperationID: "other-operation", Digest: op.PayloadSHA256, Action: "acknowledge", Kind: "manager", HolderClaim: rig.managerClaim, HolderClaimIssue: rig.source},
			http.StatusNotFound, "WORK_NOT_FOUND"},
		{canonicalReservationInput{OperationID: op.OperationID, Digest: strings.Repeat("0", 64), Action: "acknowledge", Kind: "manager", HolderClaim: rig.managerClaim, HolderClaimIssue: rig.source},
			http.StatusConflict, "WORK_OPERATION_CONFLICT"},
	} {
		canonicalCode(t, rig.send(t, "manager-a", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations", wrong.input, uuid.NewString()), wrong.status, wrong.code)
		rig.unchanged(t, before)
	}
	canonicalCode(t, rig.acknowledge(t, "unrelated", op, "not-a-holder"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	wrongClaim := canonicalReservationInput{OperationID: op.OperationID, Digest: op.PayloadSHA256, Action: "acknowledge", Kind: "manager",
		HolderClaim: "another-full-claim", HolderClaimIssue: rig.source}
	canonicalCode(t, rig.send(t, "manager-a", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations", wrongClaim, "wrong-full-claim"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	changed := body
	changed.PreparedState = json.RawMessage(`{"reference":"different-prepared-state"}`)
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, path, changed, "changed-preparation"), http.StatusConflict, "WORK_OPERATION_CONFLICT")
	changed = body
	changed.ExpectedManagementRevision++
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, path, changed, "changed-revision-vector"), http.StatusConflict, "WORK_OPERATION_CONFLICT")
}

func TestCanonicalReceiptAndContextViewKeepSourceAccess(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	op := rig.activate(t)
	// Project access is read through the same rule as other graph reads. A public
	// contextual view cannot expose an original after its source becomes private.
	otherProject := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PUBLIC", "name": "Public views"}, "alice")
	canonicalStatus(t, otherProject, http.StatusCreated)
	publicView := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "PUBLIC", "title": "Public context"}, "alice")
	canonicalStatus(t, publicView, http.StatusCreated)
	publicKey := decodeBody[model.Issue](t, publicView).Key
	// A second real selection binds another original into the cross-project view.
	subject := rig.subject
	subject.Block = "test"
	selection := rig.selection("cross-project-view")
	selection.ExpectedCompositionRevision = 1
	selection.Bindings[0].Source, selection.Bindings[0].ViewIssue = subject, publicKey
	selection.ExpectedManagementRevisions = map[string]int64{workgraph.OriginID(subject.original()): 0}
	selection.Reservations = nil
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "cross-project-view"), http.StatusOK)
	// Project visibility has a store writer rather than a public patch field.
	if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, "ACME", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reader := liveNamedToken(rig.caller.jkt)
	reader.Session, reader.Projects = "public-reader", []string{"PUBLIC"}
	reader.Person = "bob"
	rig.broker.Says("public-reader", reader)
	canonicalCode(t, rig.send(t, "public-reader", http.MethodGet, "/api/v2/issues/"+publicKey+"/work", nil, ""), http.StatusNotFound, "WORK_NOT_FOUND")
	canonicalCode(t, rig.send(t, "public-reader", http.MethodGet, "/api/v2/work-operations/"+op.OperationID, nil, ""), http.StatusForbidden, "WORK_UNAUTHORIZED")
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/issues/"+rig.view+"/work?as_of=2020-01-01T00:00:00Z", nil, ""), http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
}

func TestCanonicalSilentOrUnavailableHolderNeverSuppliesConsent(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"live", "unresponsive", "gone", "unavailable"} {
		t.Run(state, func(t *testing.T) {
			rig := newCanonicalRig(t, true)
			rig.activate(t)
			// The stand-in answers as Envoy's listener does: its session list (GET /v1/sessions) is a
			// list of session rows, and a session's record (GET /v1/registry/{id}) is that row alone.
			sessions := fmt.Sprintf(`[{"session_id":"manager-a","state":%q},{"session_id":"manager-b","state":%q}]`, state, state)
			var asked atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked.Add(1)
				switch {
				case state == "unavailable":
					w.WriteHeader(http.StatusServiceUnavailable)
				case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
					_, _ = w.Write([]byte(sessions))
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
					writeSessionRecord(t, w, sessions, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer listener.Close()
			other, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: rig.database, canonicalWorkflowsEnabled: true,
				brokerTokens: stubBrokerTokens(t, rig.broker), documentClock: clocktest.Held(), envoyURL: listener.URL})
			before := rig.structuralState(t)
			earlier := asked.Load()
			response := httptest.NewRecorder()
			other.ServeHTTP(response, rig.request(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/transitions", rig.transition("silent-"+state), "silent-"+state))
			// The canonical write reads no liveness, so it asks the listener nothing.
			if during := asked.Load() - earlier; during != 0 {
				t.Fatalf("%s: the canonical write asked the listener %d times, want none", state, during)
			}
			canonicalStatus(t, response, http.StatusAccepted)
			op := decodeBody[model.WorkOperationReceipt](t, response)
			if op.Status != "pending" {
				t.Fatalf("%s changed the pending decision: %+v", state, op)
			}
			for _, required := range []model.WorkConsent{
				{WorkID: workgraph.OriginID(rig.subject.original()), Kind: "manager", Session: "manager-a", Claim: rig.managerClaim, ClaimIssue: rig.source, Revision: 1},
				{WorkID: workgraph.OriginID(rig.subject.original()), Kind: "manager", Session: "manager-b", Claim: rig.destinationClaim, ClaimIssue: rig.destination, Revision: 1},
			} {
				if !slices.Contains(op.Required, required) {
					t.Fatalf("%s lost its operation-bound holder consent: %+v", state, op)
				}
			}
			if slices.ContainsFunc(op.Acknowledgements, func(consent model.WorkConsent) bool {
				return consent.Session == "manager-a" || consent.Session == "manager-b"
			}) {
				t.Fatalf("%s supplied consent: %+v", state, op)
			}
			rig.unchanged(t, before)
		})
	}
}

func canonicalExecutionReservation(t *testing.T, view model.IssueWorkView) model.WorkReservationRecord {
	t.Helper()
	for _, reservation := range view.Reservations {
		if reservation.Kind == "execution" {
			return reservation
		}
	}
	t.Fatal("the original execution reservation is missing")
	return model.WorkReservationRecord{}
}

func sameCanonicalReservation(a, b model.WorkReservationRecord) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) || !a.UpdatedAt.Equal(b.UpdatedAt) {
		return false
	}
	b.CreatedAt, b.UpdatedAt = a.CreatedAt, a.UpdatedAt
	return a == b
}

func TestCanonicalConsentDoesNotFollowAChangedBinding(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.activate(t)
	path := "/api/v2/work/" + workgraph.OriginID(rig.subject.original()) + "/transitions"
	old := rig.transition("old-prepared-intent")
	response := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, old, "old-prepared-intent")
	canonicalStatus(t, response, http.StatusAccepted)
	pending := decodeBody[model.WorkOperationReceipt](t, response)
	canonicalStatus(t, rig.acknowledge(t, "manager-a", pending, "old-a"), http.StatusAccepted)
	canonicalStatus(t, rig.acknowledge(t, "manager-b", pending, "old-b"), http.StatusAccepted)
	current := rig.transition("current-prepared-intent")
	current.PreparedState = json.RawMessage(`{"reference":"new-source-preparation"}`)
	before := rig.structuralState(t)
	next := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, current, "current-pending")
	canonicalStatus(t, next, http.StatusAccepted)
	rig.unchanged(t, before)
	nextOperation := decodeBody[model.WorkOperationReceipt](t, next)
	if len(nextOperation.Acknowledgements) == len(nextOperation.Required) {
		t.Fatal("another operation's consent authorized a new preparation")
	}
	canonicalStatus(t, rig.acknowledge(t, "manager-a", nextOperation, "current-a"), http.StatusAccepted)
	canonicalStatus(t, rig.acknowledge(t, "manager-b", nextOperation, "current-b"), http.StatusAccepted)
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, path, current, "current-commit"), http.StatusOK)
	before = rig.structuralState(t)
	canonicalCode(t, rig.acknowledge(t, "manager-a", pending, "stale-binding-ack"), http.StatusConflict, "WORK_REVISION_CONFLICT")
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, path, old, "stale-binding-commit"), http.StatusConflict, "WORK_REVISION_CONFLICT")
	rig.unchanged(t, before)
	refused := rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+old.OperationID, nil, "")
	canonicalStatus(t, refused, http.StatusOK)
	if receipt := decodeBody[model.WorkOperationReceipt](t, refused); receipt.Status != "refused" || receipt.ErrorCode != "WORK_REVISION_CONFLICT" {
		t.Fatalf("stale preparation did not retain its durable refusal: %+v", receipt)
	}
}

func TestCanonicalSubOwnerConsentUsesItsOwnFullClaim(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.activate(t)
	// This publication names the same role, but no canonical claim. It supplies no authority.
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPut, "/api/v2/issues/"+rig.source+"/role-holder-session-set",
		map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "sub-owner", Session: "folded-holder"}}}, "same-spelled-role"), http.StatusOK)
	token := liveNamedToken(rig.caller.jkt)
	token.Session, token.Projects = "folded-holder", []string{"ACME"}
	rig.broker.Says("folded-holder", token)
	response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/transitions", rig.transition("sub-owner-consent"), "sub-owner-consent")
	canonicalStatus(t, response, http.StatusAccepted)
	pending := decodeBody[model.WorkOperationReceipt](t, response)
	before := rig.structuralState(t)
	canonicalCode(t, rig.acknowledge(t, "folded-holder", pending, "role-is-not-claim-proof"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	wrong := canonicalReservationInput{OperationID: pending.OperationID, Digest: pending.PayloadSHA256, Kind: "manager", Action: "acknowledge",
		HolderClaim: "different-opaque-claim", HolderClaimIssue: rig.source}
	canonicalCode(t, rig.send(t, "manager-a", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations", wrong, "same-session-wrong-reference"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	wrong.HolderClaim, wrong.HolderClaimIssue = rig.managerClaim, rig.destination
	canonicalCode(t, rig.send(t, "manager-a", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations", wrong, "same-session-wrong-claim-issue"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	unproven := bearerRequest(t, rig.handler, http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations", map[string]any{
		"operation_id": pending.OperationID, "digest": pending.PayloadSHA256, "kind": "manager", "action": "acknowledge",
		"holder_session": "manager-a", "holder_claim": rig.managerClaim, "holder_claim_issue": rig.source,
		"actor": map[string]string{"kind": "session", "id": "manager-a"},
	})
	canonicalCode(t, unproven, http.StatusForbidden, "WORK_UNAUTHORIZED")
	rig.unchanged(t, before)
	acknowledged := rig.acknowledge(t, "manager-a", pending, "legitimate-opaque-sub-owner")
	canonicalStatus(t, acknowledged, http.StatusAccepted)
	receipt := decodeBody[model.WorkOperationReceipt](t, acknowledged)
	if !slices.ContainsFunc(receipt.Acknowledgements, func(consent model.WorkConsent) bool {
		return consent.Session == "manager-a" && consent.Claim == rig.managerClaim && consent.ClaimIssue == rig.source && consent.Kind == "manager"
	}) {
		t.Fatalf("the canonical sub-owner's opaque qualified claim was refused: %+v", receipt)
	}
}

func TestCanonicalSourceWriterCanManageAnAccessibleForeignOriginal(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	foreign := createTestIssue(t, rig.handler, "OTHER", "Foreign original")
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPut, "/api/v2/issues/"+foreign+"/plans/"+uuid.NewString(),
		map[string]any{"generation": 1, "source": "default", "tasks": []map[string]any{{"id": "build", "steps": []string{"implementer"}}}}, "foreign-source-plan"), http.StatusOK)
	subject := canonicalWorkSource{Kind: "task", Issue: foreign, Block: "build", Generation: 1}
	selection := rig.selection("foreign-original")
	selection.Bindings[0].Source = subject
	selection.SelectedVersions = []canonicalSourceVersion{{Issue: foreign, Generation: 1}}
	selection.ExpectedManagementRevisions = map[string]int64{workgraph.OriginID(subject.original()): 0}
	selection.Reservations[0].WorkID = workgraph.OriginID(subject.original())
	response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "foreign-original")
	canonicalStatus(t, response, http.StatusOK)
	receipt := decodeBody[model.WorkOperationReceipt](t, response)
	view := rig.read(t, rig.view)
	if len(view.Works) != 1 || view.Works[0].OriginProject != "OTHER" || view.Works[0].OriginIssue != foreign ||
		len(view.Bindings) != 1 || view.Bindings[0].SourceWriter != "legion-daemon:ACME" || view.Bindings[0].ManagerClaim != rig.managerClaim {
		t.Fatalf("foreign original acquired a new origin or lost the actual writer: %+v", view)
	}
	if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, "OTHER", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/issues/"+rig.view+"/work", nil, ""), http.StatusNotFound, "WORK_NOT_FOUND")
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+receipt.OperationID, nil, ""), http.StatusNotFound, "WORK_NOT_FOUND")
	t.Run("another-source-writer", func(t *testing.T) {
		rig := newCanonicalRig(t, true)
		foreign := createTestIssue(t, rig.handler, "OTHER", "Another source writer's original")
		writer := liveNamedToken(rig.caller.jkt)
		writer.Session, writer.Projects, writer.Scope = "legion-daemon:OTHER", []string{"OTHER"}, ciphertoken.ScopeLegionStatus
		rig.broker.Says("other-writer", writer)
		canonicalStatus(t, rig.send(t, "other-writer", http.MethodPut, "/api/v2/issues/"+foreign+"/plans/"+uuid.NewString(),
			map[string]any{"generation": 1, "source": "default", "tasks": []map[string]any{{"id": "build", "steps": []string{"implementer"}}}}, "other-writer-plan"), http.StatusOK)
		subject := canonicalWorkSource{Kind: "task", Issue: foreign, Block: "build", Generation: 1}
		selection := rig.selection("prepare-foreign-original")
		selection.Bindings[0].Source, selection.Bindings[0].SourceWriter = subject, writer.Session
		selection.SelectedVersions = []canonicalSourceVersion{{Issue: foreign, Generation: 1}}
		selection.ExpectedManagementRevisions = map[string]int64{workgraph.OriginID(subject.original()): 0}
		selection.Reservations[0].WorkID = workgraph.OriginID(subject.original())
		before := rig.structuralState(t)
		response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "foreign-pending")
		canonicalStatus(t, response, http.StatusAccepted)
		pending := decodeBody[model.WorkOperationReceipt](t, response)
		workflow := canonicalWorkSource{Kind: "workflow", Issue: foreign, Generation: 1}
		for _, id := range []string{workgraph.OriginID(subject.original()), workgraph.OriginID(workflow.original())} {
			required := model.WorkConsent{WorkID: id, Kind: "source", Session: writer.Session}
			if pending.Status != "pending" || !slices.Contains(pending.Required, required) || slices.Contains(pending.Acknowledgements, required) {
				t.Fatalf("new original did not require its recorded writer: %+v", pending)
			}
		}
		rig.unchanged(t, before)
		lookup := rig.send(t, "other-writer", http.MethodGet, "/api/v2/work-operations/"+pending.OperationID, nil, "")
		canonicalStatus(t, lookup, http.StatusOK)
		if operation := decodeBody[model.WorkOperationReceipt](t, lookup); operation.Status != "pending" {
			t.Fatalf("foreign source operation=%+v", operation)
		}
		canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(subject.original())+"/reservations",
			canonicalReservationInput{OperationID: pending.OperationID, Digest: pending.PayloadSHA256, Kind: "source", Action: "acknowledge"},
			"wrong-unregistered-source"), http.StatusForbidden, "WORK_UNAUTHORIZED")
		rig.unchanged(t, before)
		for _, required := range pending.Required {
			if required.Kind != "source" || required.Session != writer.Session {
				continue
			}
			canonicalStatus(t, rig.send(t, "other-writer", http.MethodPost, "/api/v2/work/"+required.WorkID+"/reservations",
				canonicalReservationInput{OperationID: pending.OperationID, Digest: pending.PayloadSHA256, Kind: "source", Action: "acknowledge"},
				"foreign-source-consent-"+required.WorkID), http.StatusAccepted)
			rig.unchanged(t, before)
		}
		committed := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "foreign-commit")
		canonicalStatus(t, committed, http.StatusOK)
		if operation := decodeBody[model.WorkOperationReceipt](t, committed); operation.Status != "committed" {
			t.Fatalf("foreign source consent did not commit: %+v", operation)
		}
		view := rig.read(t, rig.view)
		if len(view.Works) != 1 || view.Works[0].WorkID != workgraph.OriginID(subject.original()) || len(view.Bindings) != 1 ||
			view.Bindings[0].SourceWriter != writer.Session {
			t.Fatalf("foreign consent did not register the original: %+v", view)
		}
	})
}

func TestCanonicalDispositionSelectionHasOneCommitDecision(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.activate(t)
	rig.startWorker(t)
	before := rig.structuralState(t)
	disposition := canonicalDispositionInput{WorkID: workgraph.OriginID(rig.subject.original()), Kind: "cancel", Reason: "The source owner cancelled this work",
		ArchivalRefs: json.RawMessage(`[{"repository":"acme/widget","head":"retained-head","tag":"archive/cancelled"}]`)}
	preparation := canonicalTransitionInput{OperationID: "prepare-disposition", PreparedState: json.RawMessage(`{"reference":"cancel-prepared-source-state"}`),
		ExpectedManagementRevision: 1, Disposition: &disposition}
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/transitions", preparation, "prepare-disposition"), http.StatusAccepted)
	rig.unchanged(t, before)
	selection := rig.selection("commit-disposition")
	selection.Composition.Issue, selection.CompositionIssue = rig.destination, rig.destination
	selection.ExpectedManagementRevisions[workgraph.OriginID(rig.subject.original())] = 1
	selection.PreparedState = preparation.PreparedState
	selection.Dispositions = []canonicalDispositionInput{disposition}
	selection.Reservations = []canonicalReservationChange{
		{WorkID: workgraph.OriginID(rig.subject.original()), Kind: "management", Action: "release", ExpectedRevision: 1},
		{WorkID: workgraph.OriginID(rig.subject.original()), Kind: "execution", Action: "release", ExpectedRevision: 2},
	}
	if view := rig.read(t, rig.destination); len(view.Works) != 0 {
		t.Fatalf("new composition already registered: %+v", view)
	}
	response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "disposition-pending")
	canonicalStatus(t, response, http.StatusAccepted)
	pending := decodeBody[model.WorkOperationReceipt](t, response)
	rig.unchanged(t, before)
	lookup := rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+pending.OperationID, nil, "")
	canonicalStatus(t, lookup, http.StatusOK)
	if operation := decodeBody[model.WorkOperationReceipt](t, lookup); operation.Status != "pending" {
		t.Fatalf("new composition operation=%+v", operation)
	}
	canonicalStatus(t, rig.acknowledge(t, "manager-a", pending, "disposition-manager"), http.StatusAccepted)
	canonicalStatus(t, rig.send(t, "manager-a", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations",
		canonicalReservationInput{OperationID: pending.OperationID, Digest: pending.PayloadSHA256, Kind: "management", Action: "acknowledge",
			HolderClaim: rig.managerClaim, HolderClaimIssue: rig.source}, "disposition-management-release"), http.StatusAccepted)
	canonicalStatus(t, rig.send(t, "worker", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations",
		canonicalReservationInput{OperationID: pending.OperationID, Digest: pending.PayloadSHA256, Kind: "execution", Action: "acknowledge", HolderClaim: rig.workerClaim, HolderClaimIssue: rig.source}, "disposition-worker"), http.StatusAccepted)
	rig.unchanged(t, before)
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "disposition-commit"), http.StatusOK)
	view := rig.read(t, rig.source)
	if len(view.Bindings) != 0 || len(view.Reservations) != 0 || len(view.Dispositions) != 1 ||
		view.Dispositions[0].SelectionIssue != rig.destination || view.Dispositions[0].SelectionRevision != 1 {
		t.Fatalf("disposition did not commit with its one selection: %+v", view)
	}
	compositionView := rig.read(t, rig.destination)
	if len(compositionView.Works) != 1 || compositionView.Works[0].WorkID != workgraph.OriginID(selection.Composition.original()) {
		t.Fatalf("consented selection did not register its new composition: %+v", compositionView)
	}
	composition := compositionView.Selection
	if composition == nil || composition.CompositionRevision != 1 || !strings.Contains(string(composition.AgreedVerification), `"build"`) {
		t.Fatalf("disposition lost its selected revision or agreed verification: %+v", composition)
	}
}

func TestCanonicalFirstSelectionRefusalKeepsOnlyItsOperation(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	before := rig.structuralState(t)
	body := rig.selection("first-selection-refusal")
	body.ExpectedCompositionRevision = 1
	body.AgreedVerification = nil
	refused := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", body, "first-selection-refusal")
	canonicalCode(t, refused, http.StatusConflict, "WORK_REVISION_CONFLICT")
	rig.unchanged(t, before)
	lookup := rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+body.OperationID, nil, "")
	canonicalStatus(t, lookup, http.StatusOK)
	operation := decodeBody[model.WorkOperationReceipt](t, lookup)
	if operation.Status != "refused" || operation.ErrorCode != "WORK_REVISION_CONFLICT" {
		t.Fatalf("first refusal=%+v", operation)
	}
	var nodes, works int
	if err := rig.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from graph_nodes where kind = 'canonical_work_operation' and id = $1),
		(select count(*) from canonical_works)`, body.OperationID).Scan(&nodes, &works); err != nil || nodes != 1 || works != 0 {
		t.Fatalf("first refusal left %d operation nodes and %d work rows: %v", nodes, works, err)
	}
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", body, "first-refusal-fresh-http-key"), http.StatusConflict, "WORK_REVISION_CONFLICT")
	rig.unchanged(t, before)
	acknowledgement := canonicalReservationInput{OperationID: operation.OperationID, Digest: operation.PayloadSHA256, Kind: "source", Action: "acknowledge"}
	path := "/api/v2/work/" + workgraph.OriginID(body.Composition.original()) + "/reservations"
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, path, acknowledgement, "refused-registration-ack"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	replay := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, acknowledgement, "refused-registration-ack")
	canonicalCode(t, replay, http.StatusForbidden, "WORK_UNAUTHORIZED")
	if replay.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("refused registration lost its keyed acknowledgement receipt: %s", replay.Body.String())
	}
	rig.unchanged(t, before)
	changed := body
	changed.Composition.DefinitionVersion++
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", changed, "changed-composition-definition"), http.StatusConflict, "WORK_OPERATION_CONFLICT")
	rig.unchanged(t, before)
	malformed := body
	malformed.OperationID, malformed.AgreedVerification = "null-agreed-verification", json.RawMessage(`null`)
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", malformed, "null-agreed-verification"), http.StatusBadRequest, "WORK_INPUT")
	rig.unchanged(t, before)
}

func TestCanonicalProposedTargetRequiresSourceAuthorization(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.activate(t)
	body := rig.transition("source-authorizes-target")
	path := "/api/v2/work/" + workgraph.OriginID(rig.subject.original()) + "/transitions"
	before := rig.structuralState(t)
	proposal := rig.send(t, "manager-a", http.MethodPost, path, body, "target-proposal")
	canonicalStatus(t, proposal, http.StatusAccepted)
	pending := decodeBody[model.WorkOperationReceipt](t, proposal)
	canonicalCode(t, rig.acknowledge(t, "manager-b", pending, "target-before-source"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	rig.unchanged(t, before)
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+workgraph.OriginID(rig.subject.original())+"/reservations",
		canonicalReservationInput{OperationID: pending.OperationID, Digest: pending.PayloadSHA256, Kind: "source", Action: "acknowledge"}, "source-authorizes-exact-target"), http.StatusAccepted)
	canonicalStatus(t, rig.acknowledge(t, "manager-b", pending, "target-after-source"), http.StatusAccepted)
	rig.unchanged(t, before)
	canonicalStatus(t, rig.send(t, "manager-a", http.MethodPost, path, body, "source-authorized-target-commit"), http.StatusOK)
	bound := rig.read(t, rig.source).Bindings[0]
	if bound.ManagerSession != "manager-b" || bound.ManagerClaim != rig.destinationClaim || bound.ManagerClaimIssue != rig.destination {
		t.Fatalf("qualified target did not commit intact: %+v", bound)
	}
}
