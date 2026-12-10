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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	rig.view, rig.composition, rig.destination = rig.makeIssue(t, "Contextual view"), rig.makeIssue(t, "Composition"), rig.makeIssue(t, "Destination")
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

func (rig *canonicalRig) makeIssue(t *testing.T, title string) string {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "ACME", "title": title}, "alice")
	canonicalStatus(t, response, http.StatusCreated)
	return decodeBody[model.Issue](t, response).Key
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

// workID is the canonical identity of source's original.
func (source canonicalWorkSource) workID() string { return workgraph.OriginID(source.original()) }

// commitOriginalWorkflow commits the first selection of issue's own composition: it registers
// issue's original workflow at generation as canonical work, selects no source version and binds
// no work, and answers the committed operation. It writes through workgraph's own writers (Intent
// and Commit) in one transaction of database, for a test whose server cannot take the write
// through POST /api/v2/work-selections: a server that leaves canonical entry off, as a deployment
// does by default, or that checks no broker token, the one credential that proves the session the
// route requires. The operation is login's, written as the session of the Legion daemon of
// issue's project, which its registration names as the workflow's source writer.
func commitOriginalWorkflow(t *testing.T, database *store.Store, issue string, generation int64, login string) workgraph.WorkOperationReceipt {
	t.Helper()
	source := canonicalWorkSource{Kind: workgraph.KindWorkflow, Issue: issue, Generation: generation}
	actor := workgraph.Actor{Login: login, Session: legionDaemonSessionOf(issue), Sources: []string{issue}}
	workflow := canonicalSourceRegistration{Source: source, ID: source.workID(), Writer: actor.Session}.registration()
	operation := workgraph.OperationInput{ID: uuid.NewString(), Actor: actor, SourceIssues: actor.Sources,
		PreparedState: json.RawMessage(`{"reference":"seeded-original-workflow"}`)}
	intent, err := workgraph.Intent(workgraph.SelectionInput{Operation: operation, CompositionIssue: issue, CompositionWorkID: workflow.WorkID,
		SelectedVersions: []workgraph.CanonicalSourceVersion{}, Registrations: []workgraph.WorkRegistration{workflow}})
	if err != nil {
		t.Fatalf("prepare the selection that registers %s's original workflow: %v", issue, err)
	}
	var committed workgraph.WorkOperationReceipt
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		var err error
		committed, err = workgraph.Commit(t.Context(), tx, intent)
		return err
	}); err != nil {
		t.Fatalf("commit the selection that registers %s's original workflow: %v", issue, err)
	}
	if committed.Status != workgraph.StatusCommitted {
		t.Fatalf("the selection that registers %s's original workflow is %s, want %s: %+v", issue, committed.Status, workgraph.StatusCommitted, committed)
	}
	return committed
}

func (rig *canonicalRig) selection(id string) canonicalSelectionInput {
	return canonicalSelectionInput{OperationID: id, PreparedState: json.RawMessage(`{"reference":"source-prepare-1"}`),
		Composition:                 canonicalWorkSource{Kind: "workflow", Issue: rig.composition, Generation: 1},
		CompositionIssue:            rig.composition,
		SelectedVersions:            []workgraph.CanonicalSourceVersion{{Issue: rig.source, Generation: 1}},
		ExpectedManagementRevisions: map[string]int64{rig.subject.workID(): 0},
		AgreedVerification:          json.RawMessage(fmt.Sprintf(`[{"issue":%q,"check":"build","version":1}]`, rig.source)),
		Bindings: []canonicalBindingInput{{Source: rig.subject, ViewIssue: rig.view, SourceWriter: "legion-daemon:ACME",
			ManagerSession: "manager-a", ManagerClaim: rig.managerClaim, ManagerClaimIssue: rig.source, AssignedAllocation: "allocation-a"}},
		Reservations: []canonicalReservationChange{{WorkID: rig.subject.workID(), Kind: "management", Action: "acquire",
			HolderSession: "manager-a", HolderClaim: rig.managerClaim, HolderClaimIssue: rig.source, Allocation: "allocation-a"}}}
}

func (rig *canonicalRig) activate(t *testing.T) workgraph.WorkOperationReceipt {
	t.Helper()
	response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", rig.selection("initial-selection"), "initial-selection-http")
	canonicalStatus(t, response, http.StatusOK)
	operation := decodeBody[workgraph.WorkOperationReceipt](t, response)
	if operation.Status != "committed" {
		t.Fatalf("activation=%+v", operation)
	}
	return operation
}

func (rig *canonicalRig) read(t *testing.T, issue string) workgraph.IssueWorkView {
	t.Helper()
	response := rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/issues/"+issue+"/work", nil, "")
	canonicalStatus(t, response, http.StatusOK)
	return decodeBody[workgraph.IssueWorkView](t, response)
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

// transition hands the subject over from manager-a to manager-b, and names no parent or allocation
// change.
func (rig *canonicalRig) transition(id string) canonicalTransitionInput {
	return canonicalTransitionInput{OperationID: id, PreparedState: json.RawMessage(`{"reference":"handover-source-state-1"}`),
		ExpectedManagementRevision: 1, ManagerSession: "manager-b", ManagerClaim: rig.destinationClaim, ManagerClaimIssue: rig.destination}
}

func (rig *canonicalRig) acknowledge(t *testing.T, session string, operation workgraph.WorkOperationReceipt, key string) *httptest.ResponseRecorder {
	t.Helper()
	claim, issue := rig.managerClaim, rig.source
	for _, required := range operation.Required {
		if required.WorkID == rig.subject.workID() && required.Kind == "manager" && required.Session == session {
			claim, issue = required.Claim, required.ClaimIssue
		}
	}
	return rig.send(t, session, http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations",
		canonicalReservationInput{OperationID: operation.OperationID, Digest: operation.PayloadSHA256, Action: "acknowledge", Kind: "manager", HolderClaim: claim, HolderClaimIssue: issue}, key)
}

func TestCanonicalCapabilitiesReflectServerState(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			rig := newCanonicalRig(t, enabled)
			response := rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-capability", nil, "")
			canonicalStatus(t, response, http.StatusOK)
			capability := decodeBody[workgraph.WorkCapability](t, response)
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
			canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v1/work-capability", nil, ""), http.StatusNotFound)
			canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-capability?as_of=2020-01-01T00:00:00Z", nil, ""), http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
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
	selection.ExpectedManagementRevisions[positive.subject.workID()] = 1
	selection.Reservations = nil
	prepared := positive.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+positive.subject.workID()+"/transitions", positive.transition("existing-pending-consent"), "existing-pending-consent")
	canonicalStatus(t, prepared, http.StatusAccepted)
	pending := decodeBody[workgraph.WorkOperationReceipt](t, prepared)
	// A default-configured second server reads already-bound work but cannot add a control operation.
	other, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: positive.database, brokerTokens: stubBrokerTokens(t, positive.broker), documentClock: clocktest.Held()})
	before = positive.structuralState(t)
	for _, request := range []struct {
		path    string
		body    any
		session string
	}{
		{"/api/v2/work-selections", selection, "legion-daemon:ACME"},
		{"/api/v2/work/" + positive.subject.workID() + "/reservations", canonicalReservationInput{OperationID: "disabled-reservation", PreparedState: json.RawMessage(`{"reference":"source-1"}`), Kind: "execution", Action: "acquire", HolderSession: "worker", HolderClaim: positive.workerClaim, HolderClaimIssue: positive.source}, "legion-daemon:ACME"},
		{"/api/v2/work/" + positive.subject.workID() + "/transitions", positive.transition("disabled-transition"), "legion-daemon:ACME"},
		{"/api/v2/work/" + positive.subject.workID() + "/reservations", canonicalReservationInput{OperationID: pending.OperationID, Action: "acknowledge", Kind: "manager", Digest: pending.PayloadSHA256, HolderClaim: positive.managerClaim, HolderClaimIssue: positive.source}, "manager-a"},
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
	other.ServeHTTP(response, rig.request(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations",
		canonicalReservationInput{OperationID: "off-reacquire", PreparedState: json.RawMessage(`{"reference":"off-state"}`), Kind: "execution", Action: "acquire", ExpectedRevision: 2, HolderSession: "worker", HolderClaim: rig.workerClaim, HolderClaimIssue: rig.source}, "off-reacquire"))
	canonicalCode(t, response, http.StatusConflict, "CANONICAL_WORKFLOWS_DISABLED")
	rig.unchanged(t, before)
	read := httptest.NewRecorder()
	other.ServeHTTP(read, rig.request(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/issues/"+rig.view+"/work", nil, ""))
	canonicalStatus(t, read, http.StatusOK)
	view := decodeBody[workgraph.IssueWorkView](t, read)
	if len(view.Bindings) != 1 || len(view.Reservations) != 2 || view.Bindings[0].WorkID != rig.subject.workID() {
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
	other.ExpectedManagementRevisions[rig.subject.workID()] = 1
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
	compositionID := selection.Composition.workID()
	selection.ExpectedCompositionRevision = 1
	selection.ExpectedManagementRevisions = map[string]int64{workflow.workID(): 0}
	selection.Bindings = []canonicalBindingInput{{Source: workflow, ViewIssue: childIssue,
		ContainingWorkflowID: &compositionID, SourceWriter: "legion-daemon:ACME"}}
	selection.Reservations = nil
	response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "child-workflow-view")
	canonicalStatus(t, response, http.StatusOK)
	if receipt := decodeBody[workgraph.WorkOperationReceipt](t, response); receipt.Status != "committed" {
		t.Fatalf("child workflow view did not commit: %+v", receipt)
	}
	if after := rig.executionResources(t); !bytes.Equal(before, after) {
		t.Fatalf("recording a child workflow view added execution resources:\nbefore %s\nafter %s", before, after)
	}

	for _, expected := range []struct{ issue, workID string }{
		{rig.view, rig.subject.workID()}, {childIssue, workflow.workID()},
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
	parent2ID := secondParent.Composition.workID()

	initial := rig.selection("bind-under-first-parent")
	parent1ID := initial.Composition.workID()
	initial.Bindings[0].ContainingWorkflowID = &parent1ID
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", initial, "bind-under-first-parent"), http.StatusOK)
	before := rig.read(t, rig.view)
	if len(before.Works) != 1 || len(before.Bindings) != 1 {
		t.Fatalf("initial task view=%+v", before)
	}
	// The WorkID is the original's coordinates alone: neither the containing workflow nor
	// the contextual issue is an input of workgraph.OriginID.
	workID := before.Works[0].WorkID
	if workID != rig.subject.workID() {
		t.Fatalf("canonical WorkID=%q, want the original's coordinate ID %q", workID, rig.subject.workID())
	}
	binding := before.Bindings[0]
	if binding.BindingID == "" || binding.WorkID != workID || binding.ContainingWorkflowID == nil ||
		*binding.ContainingWorkflowID != parent1ID {
		t.Fatalf("initial binding does not name the first parent: %+v", binding)
	}
	if source := rig.read(t, rig.source); !slices.ContainsFunc(source.Works, func(work workgraph.WorkRecord) bool {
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

	// The handover names its move from the first parent to the second as a reparent, and names the
	// management revision of each parent; it names no allocation change.
	change := rig.transition("change-containing-workflow")
	change.ParentChange = &workgraph.CanonicalParentChange{Kind: workgraph.ParentReparent, ExpectedContainingWorkflowID: &parent1ID, ContainingWorkflowID: &parent2ID}
	change.ExpectedManagementRevisions = map[string]int64{parent1ID: 0, parent2ID: 0}
	path := "/api/v2/work/" + workID + "/transitions"
	pending := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, change, "change-parent-pending")
	canonicalStatus(t, pending, http.StatusAccepted)
	operation := decodeBody[workgraph.WorkOperationReceipt](t, pending)
	canonicalStatus(t, rig.acknowledge(t, "manager-a", operation, "change-parent-manager-a"), http.StatusAccepted)
	canonicalStatus(t, rig.acknowledge(t, "manager-b", operation, "change-parent-manager-b"), http.StatusAccepted)
	committed := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, change, "change-parent-commit")
	canonicalStatus(t, committed, http.StatusOK)
	if receipt := decodeBody[workgraph.WorkOperationReceipt](t, committed); receipt.Status != "committed" {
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
		if !slices.ContainsFunc(view.Works, func(work workgraph.WorkRecord) bool { return work.WorkID == workID }) {
			t.Fatalf("%s no longer reports the original WorkID %s: %+v", issue, workID, view)
		}
		if len(view.Bindings) != 1 || view.Bindings[0].BindingID != binding.BindingID ||
			view.Bindings[0].WorkID != workID || view.Bindings[0].ContainingWorkflowID == nil ||
			*view.Bindings[0].ContainingWorkflowID != parent2ID ||
			view.Bindings[0].ManagementRevision != binding.ManagementRevision+1 ||
			view.Bindings[0].AssignedAllocation != binding.AssignedAllocation {
			t.Fatalf("%s replaced the binding, did not move it to the second parent, or changed the allocation it names no change of: %+v", issue, view)
		}
	}
	// A parent change that names as current the parent the work has left is stale: it is refused
	// 409 and changes nothing.
	stale := canonicalTransitionInput{OperationID: "detach-from-the-first-parent", PreparedState: json.RawMessage(`{"reference":"detach-source-state"}`),
		ExpectedManagementRevision: binding.ManagementRevision + 1, ExpectedManagementRevisions: map[string]int64{parent1ID: 0},
		ParentChange: &workgraph.CanonicalParentChange{Kind: workgraph.ParentDetach, ExpectedContainingWorkflowID: &parent1ID}}
	unchanged := rig.structuralState(t)
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, path, stale, "detach-from-the-first-parent"), http.StatusConflict, "WORK_REVISION_CONFLICT")
	rig.unchanged(t, unchanged)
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
		body.ExpectedManagementRevisions[rig.subject.workID()] = 1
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
	staleSource.ExpectedManagementRevisions[rig.subject.workID()] = 1
	staleSource.Bindings, staleSource.Reservations = nil, nil
	staleSource.SelectedVersions = []workgraph.CanonicalSourceVersion{{Issue: rig.source, Generation: 0}}
	unchanged := rig.structuralState(t)
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", staleSource, "stale-source-version"), http.StatusConflict, "WORK_REVISION_CONFLICT")
	rig.unchanged(t, unchanged)
	staleReceipt := rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+staleSource.OperationID, nil, "")
	canonicalStatus(t, staleReceipt, http.StatusOK)
	if receipt := decodeBody[workgraph.WorkOperationReceipt](t, staleReceipt); receipt.Status != "refused" {
		t.Fatalf("stale source receipt=%+v", receipt)
	}
	// Two dispositions of one work in one selection are refused as input before any write: no
	// pending receipt, and no insert that meets the first disposition at its primary key. The
	// control, the same selection with one of them, is valid and waits for its holders' consent.
	cancel := canonicalDispositionInput{WorkID: rig.subject.workID(), Kind: "cancel", Reason: "The source owner cancelled this work",
		ArchivalRefs: json.RawMessage(`[{"repository":"acme/widget","head":"retained-head","tag":"archive/cancelled"}]`)}
	repeated := rig.selection("repeated-disposition")
	repeated.ExpectedCompositionRevision = 2
	repeated.ExpectedManagementRevisions[rig.subject.workID()] = 1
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
		canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations", body, "worker-http-"+action), http.StatusOK)
	}
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPut, "/api/v2/issues/"+rig.source+"/steps/"+uuid.NewString(),
		map[string]any{"generation": 1, "task": "build", "step": 1, "kind": "step", "role": "implementer", "session": "worker", "started_at": stepStart}, "original-worker-start"), http.StatusOK)
}

func TestAKeyedWorkTransitionKeepsItsCommittedReceipt(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.activate(t)
	rig.startWorker(t)
	held := rig.read(t, rig.source)
	executionBefore := canonicalExecutionReservation(t, held)
	// The handover's body leaves out allocation_change, so it keeps the allocation as stored.
	body := rig.transition("handover")
	path := "/api/v2/work/" + rig.subject.workID() + "/transitions"
	before := rig.structuralState(t)
	pending := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, body, "handover-pending")
	canonicalStatus(t, pending, http.StatusAccepted)
	operation := decodeBody[workgraph.WorkOperationReceipt](t, pending)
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
	other.ServeHTTP(secondAck, rig.request(t, "manager-b", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations",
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
	receipt := decodeBody[workgraph.WorkOperationReceipt](t, committed)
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
	if handed := after.Bindings[0]; handed.AssignedAllocation != held.Bindings[0].AssignedAllocation {
		t.Fatalf("a handover whose body leaves out allocation_change left the allocation %q, want %q as stored",
			handed.AssignedAllocation, held.Bindings[0].AssignedAllocation)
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
	canonicalCode(t, rig.send(t, "unrelated", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/transitions", body, "annotation"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	rig.unchanged(t, before)
	// The legacy shared token still cannot supply proven consent by naming a daemon or manager in a body.
	response := bearerRequest(t, rig.handler, http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/transitions", map[string]any{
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
	canonicalCode(t, rig.send(t, "unrelated", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations", body, "unauthorized-source"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	rig.unchanged(t, before)
	// Holding legion-status without session proof, or proving another source daemon, is not this source's authority.
	other := liveNamedToken(rig.caller.jkt)
	other.Session, other.Projects, other.Scope = "legion-daemon:OTHER", []string{"OTHER"}, ciphertoken.ScopeLegionStatus
	rig.broker.Says("other-source", other)
	canonicalCode(t, rig.send(t, "other-source", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations", body, "other-source"), http.StatusForbidden, "WORK_UNAUTHORIZED")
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
			body.ExpectedManagementRevisions[rig.subject.workID()] = 1
			body.Bindings = nil
			body.Reservations = []canonicalReservationChange{{WorkID: rig.subject.workID(), Kind: kind,
				Action: "release", ExpectedRevision: revision}}
			before := rig.structuralState(t)
			response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", body, "release-pending")
			canonicalStatus(t, response, http.StatusAccepted)
			pending := decodeBody[workgraph.WorkOperationReceipt](t, response)
			required := workgraph.WorkConsent{WorkID: rig.subject.workID(), Kind: kind, Session: holder,
				Claim: claim, ClaimIssue: rig.source, Revision: revision}
			if pending.Status != "pending" || !slices.Contains(pending.Required, required) || slices.Contains(pending.Acknowledgements, required) {
				t.Fatalf("release did not require its live holder: %+v", pending)
			}
			rig.unchanged(t, before)
			canonicalStatus(t, rig.send(t, holder, http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations",
				canonicalReservationInput{OperationID: pending.OperationID, Digest: pending.PayloadSHA256, Kind: kind,
					Action: "acknowledge", HolderClaim: claim, HolderClaimIssue: rig.source}, "release-holder-consent"), http.StatusAccepted)
			rig.unchanged(t, before)
			committed := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", body, "release-commit")
			canonicalStatus(t, committed, http.StatusOK)
			if operation := decodeBody[workgraph.WorkOperationReceipt](t, committed); operation.Status != "committed" {
				t.Fatalf("consented release did not commit: %+v", operation)
			}
			view := rig.read(t, rig.source)
			if slices.ContainsFunc(view.Reservations, func(reservation workgraph.WorkReservationRecord) bool {
				return reservation.WorkID == rig.subject.workID() && reservation.Kind == kind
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

// TestAStaleExecutionAcquireOnAWorkflowIsARevisionConflictThroughEitherRoute: a reservation change
// checks its expected revision before it checks that its work may hold the kind, through a
// selection and through POST /api/v2/work/{id}/reservations alike. The subject's containing
// workflow holds no execution reservation, so an execution acquire on it that expects revision 1
// is stale: each route answers 409 WORK_REVISION_CONFLICT, changes nothing and keeps the refusal.
func TestAStaleExecutionAcquireOnAWorkflowIsARevisionConflictThroughEitherRoute(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	parent, _ := rig.bindInsideAManagedWorkflow(t)
	acquire := canonicalReservationChange{WorkID: parent, Kind: "execution", Action: "acquire", ExpectedRevision: 1,
		HolderSession: "worker", HolderClaim: rig.workerClaim, HolderClaimIssue: rig.source}
	selection := rig.selection("stale-workflow-execution-selection")
	selection.ExpectedCompositionRevision = 1
	selection.ExpectedManagementRevisions = map[string]int64{parent: 0}
	selection.Bindings, selection.Reservations = nil, []canonicalReservationChange{acquire}
	reservation := canonicalReservationInput{OperationID: "stale-workflow-execution-reservation", PreparedState: json.RawMessage(`{"reference":"worker-source-state"}`),
		Kind: acquire.Kind, Action: acquire.Action, ExpectedRevision: acquire.ExpectedRevision,
		HolderSession: acquire.HolderSession, HolderClaim: acquire.HolderClaim, HolderClaimIssue: acquire.HolderClaimIssue}
	before := rig.structuralState(t)
	for _, request := range []struct {
		path, operation string
		body            any
	}{
		{"/api/v2/work-selections", selection.OperationID, selection},
		{"/api/v2/work/" + parent + "/reservations", reservation.OperationID, reservation},
	} {
		response := rig.send(t, "legion-daemon:ACME", http.MethodPost, request.path, request.body, request.operation)
		if response.Code != http.StatusConflict {
			t.Fatalf("a stale execution acquire on a workflow through %s answered %d %s, want 409 WORK_REVISION_CONFLICT",
				request.path, response.Code, response.Body.String())
		}
		canonicalCode(t, response, http.StatusConflict, "WORK_REVISION_CONFLICT")
		rig.unchanged(t, before)
		stored := rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+request.operation, nil, "")
		canonicalStatus(t, stored, http.StatusOK)
		if operation := decodeBody[workgraph.WorkOperationReceipt](t, stored); operation.Status != "refused" || operation.ErrorCode != "WORK_REVISION_CONFLICT" {
			t.Fatalf("a stale execution acquire on a workflow refused through %s was stored %+v, want refused WORK_REVISION_CONFLICT", request.path, operation)
		}
	}
}

// TestAManagersExecutionAcquireOnAWorkflowIsRefusedBeforeAnyConsent: only an original task holds
// an execution reservation. manager-b manages the subject's containing workflow but is not its
// source writer: its claim passes the reservation's authority check, and its acquire would wait
// for the source writer's consent. Its execution acquire on that workflow through
// POST /api/v2/work/{id}/reservations is refused 400 WORK_INPUT at once instead: nothing changes
// and no operation is stored.
func TestAManagersExecutionAcquireOnAWorkflowIsRefusedBeforeAnyConsent(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	parent, _ := rig.bindInsideAManagedWorkflow(t)
	body := canonicalReservationInput{OperationID: "workflow-execution-by-its-manager", PreparedState: json.RawMessage(`{"reference":"worker-source-state"}`),
		Kind: "execution", Action: "acquire", HolderSession: "worker", HolderClaim: rig.workerClaim, HolderClaimIssue: rig.source}
	before := rig.structuralState(t)
	response := rig.send(t, "manager-b", http.MethodPost, "/api/v2/work/"+parent+"/reservations", body, body.OperationID)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("an execution acquire on a workflow by its manager, who is not its source, answered %d %s, want 400 WORK_INPUT before any consent",
			response.Code, response.Body.String())
	}
	canonicalCode(t, response, http.StatusBadRequest, "WORK_INPUT")
	rig.unchanged(t, before)
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+body.OperationID, nil, ""), http.StatusNotFound, "WORK_NOT_FOUND")
}

func TestCanonicalConsentPinsOperationDigestClaimAndPreparedState(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.activate(t)
	body := rig.transition("pinned-consent")
	path := "/api/v2/work/" + rig.subject.workID() + "/transitions"
	pending := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, body, "pinned-consent")
	canonicalStatus(t, pending, http.StatusAccepted)
	op := decodeBody[workgraph.WorkOperationReceipt](t, pending)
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
		canonicalCode(t, rig.send(t, "manager-a", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations", wrong.input, uuid.NewString()), wrong.status, wrong.code)
		rig.unchanged(t, before)
	}
	canonicalCode(t, rig.acknowledge(t, "unrelated", op, "not-a-holder"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	wrongClaim := canonicalReservationInput{OperationID: op.OperationID, Digest: op.PayloadSHA256, Action: "acknowledge", Kind: "manager",
		HolderClaim: "another-full-claim", HolderClaimIssue: rig.source}
	canonicalCode(t, rig.send(t, "manager-a", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations", wrongClaim, "wrong-full-claim"), http.StatusForbidden, "WORK_UNAUTHORIZED")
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
	// Project access is read through the same rule as other graph reads. A contextual view
	// cannot expose an original to another project's reader after its source becomes private.
	otherProject := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PUBLIC", "name": "Public readers"}, "alice")
	canonicalStatus(t, otherProject, http.StatusCreated)
	contextView := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "ACME", "title": "Second context"}, "alice")
	canonicalStatus(t, contextView, http.StatusCreated)
	viewKey := decodeBody[model.Issue](t, contextView).Key
	// A second real selection binds another original into a view of the work's own source.
	subject := rig.subject
	subject.Block = "test"
	selection := rig.selection("second-context-view")
	selection.ExpectedCompositionRevision = 1
	selection.Bindings[0].Source, selection.Bindings[0].ViewIssue = subject, viewKey
	selection.ExpectedManagementRevisions = map[string]int64{subject.workID(): 0}
	selection.Reservations = nil
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "second-context-view"), http.StatusOK)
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
	canonicalCode(t, rig.send(t, "public-reader", http.MethodGet, "/api/v2/issues/"+viewKey+"/work", nil, ""), http.StatusNotFound, "WORK_NOT_FOUND")
	canonicalCode(t, rig.send(t, "public-reader", http.MethodGet, "/api/v2/work-operations/"+op.OperationID, nil, ""), http.StatusForbidden, "WORK_UNAUTHORIZED")
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/issues/"+rig.view+"/work?as_of=2020-01-01T00:00:00Z", nil, ""), http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
}

// bindInsideAForeignWorkflow binds the rig's subject inside the workflow of an issue of OTHER: ACME's
// source writer writes that issue's first plan, and a first selection of the rig's composition,
// which binds the subject to manager-a, also selects that plan, registering its workflow, and names
// it as the subject's containing workflow. It answers the issue.
func (rig *canonicalRig) bindInsideAForeignWorkflow(t *testing.T) string {
	t.Helper()
	foreign := createTestIssue(t, rig.handler, "OTHER", "Foreign containing workflow")
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPut, "/api/v2/issues/"+foreign+"/plans/"+uuid.NewString(),
		map[string]any{"generation": 1, "source": "default", "tasks": []map[string]any{{"id": "build", "steps": []string{"implementer"}}}}, "foreign-workflow-plan"), http.StatusOK)
	parent := canonicalWorkSource{Kind: "workflow", Issue: foreign, Generation: 1}.workID()
	activation := rig.selection("bind-inside-a-foreign-workflow")
	activation.SelectedVersions = append(activation.SelectedVersions, workgraph.CanonicalSourceVersion{Issue: foreign, Generation: 1})
	activation.Bindings[0].ContainingWorkflowID = &parent
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", activation, "bind-inside-a-foreign-workflow"), http.StatusOK)
	return foreign
}

// TestAWriteRefusesABindingWhoseContainingWorkflowItsReadRefuses: the subject is bound inside the
// workflow of an issue of OTHER, and a handover of it has every consent. Once OTHER is private,
// ACME's source writer cannot see that workflow, so the read of the subject's view refuses it 404
// WORK_NOT_FOUND. The handover names no parent change, yet it walks the work's binding as the read
// does, its containing workflow included: it is refused as the read is, and changes nothing.
func TestAWriteRefusesABindingWhoseContainingWorkflowItsReadRefuses(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.bindInsideAForeignWorkflow(t)
	path := "/api/v2/work/" + rig.subject.workID() + "/transitions"
	handover := rig.transition("handover-inside-a-hidden-workflow")
	pending := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, handover, "hidden-workflow-pending")
	canonicalStatus(t, pending, http.StatusAccepted)
	operation := decodeBody[workgraph.WorkOperationReceipt](t, pending)
	canonicalStatus(t, rig.acknowledge(t, "manager-a", operation, "hidden-workflow-manager-a"), http.StatusAccepted)
	canonicalStatus(t, rig.acknowledge(t, "manager-b", operation, "hidden-workflow-manager-b"), http.StatusAccepted)
	rig.makePrivate(t, "OTHER")
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/issues/"+rig.view+"/work", nil, ""), http.StatusNotFound, "WORK_NOT_FOUND")
	before := rig.structuralState(t)
	committed := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, handover, "hidden-workflow-commit")
	if committed.Code != http.StatusNotFound {
		t.Fatalf("a handover of a work inside a workflow its caller cannot see answered %d %s, want 404 WORK_NOT_FOUND as the read answers",
			committed.Code, committed.Body.String())
	}
	canonicalCode(t, committed, http.StatusNotFound, "WORK_NOT_FOUND")
	rig.unchanged(t, before)
}

// TestAWriteTakesTheOwnerLocksOfTheWorkflowItsWorkIsBoundInside: a write checks each named work's
// binding as its read does, its containing workflow included
// (TestAWriteRefusesABindingWhoseContainingWorkflowItsReadRefuses), and takes the owner locks of
// that workflow's issue and project with the rest, so a change to who sees that workflow cannot
// commit between the check and the write. The subject is bound inside the workflow of an issue of
// OTHER. While this test holds that issue's owner lock, and then OTHER's, a handover of the subject
// waits on it (storetest.AwaitOwnerLockWaiter), and answers 202 once the lock is released.
func TestAWriteTakesTheOwnerLocksOfTheWorkflowItsWorkIsBoundInside(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	foreign := rig.bindInsideAForeignWorkflow(t)
	path := "/api/v2/work/" + rig.subject.workID() + "/transitions"
	handover := rig.transition("handover-inside-a-foreign-workflow")
	for _, held := range []struct {
		name  string
		owner store.Owner
	}{
		{"issue", store.IssueOwner(foreign)},
		{"project", store.ProjectOwner("OTHER")},
	} {
		t.Run(held.name, func(t *testing.T) {
			holder, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the holder: %v", err)
			}
			defer func() { _ = holder.Rollback(t.Context()) }()
			if err := store.LockOwner(t.Context(), holder, held.owner); err != nil {
				t.Fatalf("hold the owner lock of %s: %v", held.owner.Key, err)
			}
			request := rig.request(t, "legion-daemon:ACME", http.MethodPost, path, handover, "foreign-workflow-handover-"+held.name)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- rig.serve(request) }()
			if early, answeredEarly, _ := storetest.AwaitOwnerLockWaiter(t, rig.database, "the handover", answered); answeredEarly {
				t.Fatalf("a handover of a work bound inside the workflow of %s answered %d %s while this test held the owner lock of %s: "+
					"the write does not lock the containing workflow it checks", foreign, early.Code, early.Body.String(), held.owner.Key)
			}
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatalf("release the owner lock of %s: %v", held.owner.Key, err)
			}
			canonicalStatus(t, testwait.Receive(t, "the handover's answer once the owner lock was released", answered), http.StatusAccepted)
		})
	}
}

// TestABindingIntoAnotherSourcesIssueIsRefused: a binding's view is an issue whose recorded source
// writer the selection's actor is. ACME's source writer binding its own original into an issue of
// OTHER's source is refused 403 WORK_UNAUTHORIZED at once, though the same selection also releases
// manager-a's management reservation, which waits for manager-a's consent: the view is checked
// before any consent, so no operation is stored and nothing changes. That issue's one view slot
// stays free: OTHER's own source writer then binds a work of its own there.
func TestABindingIntoAnotherSourcesIssueIsRefused(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.activate(t)
	foreign := createTestIssue(t, rig.handler, "OTHER", "Another source's issue")
	subject := rig.subject
	subject.Block = "test"
	selection := rig.selection("foreign-view")
	selection.ExpectedCompositionRevision = 1
	selection.Bindings[0].Source, selection.Bindings[0].ViewIssue = subject, foreign
	selection.ExpectedManagementRevisions = map[string]int64{subject.workID(): 0, rig.subject.workID(): 1}
	selection.Reservations = []canonicalReservationChange{{WorkID: rig.subject.workID(), Kind: "management", Action: "release", ExpectedRevision: 1}}
	before := rig.structuralState(t)
	refused := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "foreign-view")
	if refused.Code != http.StatusForbidden {
		t.Fatalf("a binding into another source's issue answered %d %s, want 403 WORK_UNAUTHORIZED before any consent", refused.Code, refused.Body.String())
	}
	canonicalCode(t, refused, http.StatusForbidden, "WORK_UNAUTHORIZED")
	rig.unchanged(t, before)
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+selection.OperationID, nil, ""), http.StatusNotFound, "WORK_NOT_FOUND")

	writer := liveNamedToken(rig.caller.jkt)
	writer.Session, writer.Projects, writer.Scope = "legion-daemon:OTHER", []string{"OTHER"}, ciphertoken.ScopeLegionStatus
	rig.broker.Says("other-writer", writer)
	own := canonicalWorkSource{Kind: "workflow", Issue: foreign}
	bound := canonicalSelectionInput{OperationID: "own-view", PreparedState: json.RawMessage(`{"reference":"other-source-prepare-1"}`),
		Composition: own, CompositionIssue: foreign, SelectedVersions: []workgraph.CanonicalSourceVersion{},
		ExpectedManagementRevisions: map[string]int64{own.workID(): 0},
		Bindings:                    []canonicalBindingInput{{Source: own, ViewIssue: foreign, SourceWriter: writer.Session}}}
	committed := rig.send(t, "other-writer", http.MethodPost, "/api/v2/work-selections", bound, "own-view")
	canonicalStatus(t, committed, http.StatusOK)
	if receipt := decodeBody[workgraph.WorkOperationReceipt](t, committed); receipt.Status != "committed" {
		t.Fatalf("OTHER's binding into its own issue did not commit: %+v", receipt)
	}
	read := rig.send(t, "other-writer", http.MethodGet, "/api/v2/issues/"+foreign+"/work", nil, "")
	canonicalStatus(t, read, http.StatusOK)
	if view := decodeBody[workgraph.IssueWorkView](t, read); len(view.Bindings) != 1 || view.Bindings[0].WorkID != own.workID() || view.Bindings[0].ViewIssue != foreign {
		t.Fatalf("%s does not view OTHER's own work: %+v", foreign, view)
	}
}

// TestAnIncompleteClaimIsRefusedAlikeWhetherOrNotAHiddenWorkExists: a write whose own claim names
// some but not all of its session, its claim and its claim issue is refused 400 WORK_INPUT before
// any record is read, so the refusal never shows whether a work its caller cannot see exists.
// OTHER's own source writer binds OTHER's original workflow into its own issue
// (TestABindingIntoAnotherSourcesIssueIsRefused), a second issue of OTHER registers its original
// workflow unbound (commitOriginalWorkflow), and OTHER becomes private. A session whose token names
// no project, and who sees neither work, sends a handover that names manager_claim alone to the
// bound work, to the unbound work and to an ID that names no work, and a management acquire that
// names holder_claim alone to the bound work and to that ID. A selection's build returns each
// binding's manager claim and each reservation's holder claim, so the session also sends POST
// /api/v2/work-selections: a selection whose one binding binds the bound work's original and
// names manager_claim alone, and a selection whose one management acquire names holder_claim
// alone, of the bound work and of that ID. Each is refused 400 WORK_INPUT, nothing changes and no
// operation is stored.
func TestAnIncompleteClaimIsRefusedAlikeWhetherOrNotAHiddenWorkExists(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	writer := liveNamedToken(rig.caller.jkt)
	writer.Session, writer.Projects, writer.Scope = "legion-daemon:OTHER", []string{"OTHER"}, ciphertoken.ScopeLegionStatus
	rig.broker.Says("other-writer", writer)
	boundIssue := createTestIssue(t, rig.handler, "OTHER", "A hidden bound work's origin and view")
	bound := canonicalWorkSource{Kind: workgraph.KindWorkflow, Issue: boundIssue}
	binding := canonicalSelectionInput{OperationID: "bind-a-hidden-work", PreparedState: json.RawMessage(`{"reference":"other-source-prepare-1"}`),
		Composition: bound, CompositionIssue: boundIssue, SelectedVersions: []workgraph.CanonicalSourceVersion{},
		ExpectedManagementRevisions: map[string]int64{bound.workID(): 0},
		Bindings:                    []canonicalBindingInput{{Source: bound, ViewIssue: boundIssue, SourceWriter: writer.Session}}}
	committed := rig.send(t, "other-writer", http.MethodPost, "/api/v2/work-selections", binding, "bind-a-hidden-work")
	canonicalStatus(t, committed, http.StatusOK)
	if receipt := decodeBody[workgraph.WorkOperationReceipt](t, committed); receipt.Status != workgraph.StatusCommitted {
		t.Fatalf("OTHER's binding into its own issue is %s, want %s: %+v", receipt.Status, workgraph.StatusCommitted, receipt)
	}
	created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "OTHER", "title": "A hidden unbound work's origin"}, "alice")
	canonicalStatus(t, created, http.StatusCreated)
	unboundIssue := decodeBody[model.Issue](t, created).Key
	unbound := canonicalWorkSource{Kind: workgraph.KindWorkflow, Issue: unboundIssue}
	commitOriginalWorkflow(t, rig.database, unboundIssue, unbound.Generation, brokerTestPerson)
	rig.makePrivate(t, "OTHER")
	// A dev box session's token names no project, so the project check lets each write reach the
	// handler: it would refuse a token that names ACME an ID of private OTHER and an ID that names no
	// work alike, before the handler runs.
	prober := personScopedTokenAnswer(rig.caller.jkt)
	prober.Session = "unscoped-manager"
	rig.broker.Says("unscoped-manager", prober)
	for _, issue := range []string{boundIssue, unboundIssue} {
		read := rig.send(t, "unscoped-manager", http.MethodGet, "/api/v2/issues/"+issue+"/work", nil, "")
		if read.Code != http.StatusNotFound {
			t.Fatalf("the caller read the work of %s, an issue of private OTHER, %d %s, want 404 WORK_NOT_FOUND: it sees the work it must not see",
				issue, read.Code, read.Body.String())
		}
		canonicalCode(t, read, http.StatusNotFound, "WORK_NOT_FOUND")
	}
	absent := canonicalWorkSource{Kind: workgraph.KindWorkflow, Issue: rig.source, Generation: 2}.workID()
	handover := canonicalTransitionInput{OperationID: "incomplete-manager-claim", PreparedState: json.RawMessage(`{"reference":"handover-source-state-1"}`),
		ExpectedManagementRevision: 1, ManagerClaim: rig.destinationClaim}
	acquire := canonicalReservationInput{OperationID: "incomplete-holder-claim", PreparedState: json.RawMessage(`{"reference":"management-source-state"}`),
		Kind: "management", Action: "acquire", HolderClaim: rig.managerClaim}
	bindBound := rig.selection("incomplete-binding-claim")
	bindBound.SelectedVersions, bindBound.AgreedVerification, bindBound.Reservations = []workgraph.CanonicalSourceVersion{}, nil, nil
	bindBound.ExpectedManagementRevisions = map[string]int64{bound.workID(): 1}
	bindBound.Bindings = []canonicalBindingInput{{Source: bound, ViewIssue: rig.view, SourceWriter: writer.Session, ManagerClaim: rig.managerClaim}}
	// reserving is one selection whose one management acquire, of id, names holder_claim alone.
	reserving := func(id string) canonicalSelectionInput {
		selection := rig.selection("incomplete-reservation-claim")
		selection.SelectedVersions, selection.AgreedVerification, selection.Bindings = []workgraph.CanonicalSourceVersion{}, nil, nil
		selection.ExpectedManagementRevisions = map[string]int64{id: 1}
		selection.Reservations = []canonicalReservationChange{{WorkID: id, Kind: "management", Action: "acquire", HolderClaim: rig.managerClaim}}
		return selection
	}
	reserveBound, reserveAbsent := reserving(bound.workID()), reserving(absent)
	before := rig.structuralState(t)
	for index, refused := range []struct {
		target, path string
		body         any
	}{
		{"a handover of a bound work of private OTHER", "/api/v2/work/" + bound.workID() + "/transitions", handover},
		{"a handover of an unbound work of private OTHER", "/api/v2/work/" + unbound.workID() + "/transitions", handover},
		{"a handover of an ID that names no work", "/api/v2/work/" + absent + "/transitions", handover},
		{"a management acquire of a bound work of private OTHER", "/api/v2/work/" + bound.workID() + "/reservations", acquire},
		{"a management acquire of an ID that names no work", "/api/v2/work/" + absent + "/reservations", acquire},
		{"a selection binding a work of private OTHER", "/api/v2/work-selections", bindBound},
		{"a selection reserving a bound work of private OTHER", "/api/v2/work-selections", reserveBound},
		{"a selection reserving an ID that names no work", "/api/v2/work-selections", reserveAbsent},
	} {
		response := rig.send(t, "unscoped-manager", http.MethodPost, refused.path, refused.body, fmt.Sprintf("incomplete-claim-%d", index))
		if response.Code != http.StatusBadRequest {
			t.Fatalf("an incomplete claim on %s answered %d %s, want 400 WORK_INPUT whether or not a hidden work exists",
				refused.target, response.Code, response.Body.String())
		}
		canonicalCode(t, response, http.StatusBadRequest, "WORK_INPUT")
		rig.unchanged(t, before)
	}
	var stored int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from canonical_work_operations where operation_id = any($1::text[])`,
		[]string{handover.OperationID, acquire.OperationID, bindBound.OperationID, reserveBound.OperationID}).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("the refused incomplete claims stored %d operations (%v), want none", stored, err)
	}
}

// TestAViewIsAnIssueWhoseOwnWriterTheCallerIs: a binding's view is an issue whose own recorded
// source writer the caller is, the writer of that issue's newest plan. ACME's source writer wrote
// the first plan of an issue of OTHER and registered that plan's workflow, so it is the recorded
// writer of a work whose origin is that issue; then OTHER's daemon wrote the issue's newest plan.
// A selection that names that work and binds another work into the issue is refused 403
// WORK_UNAUTHORIZED: no consent and no binding is recorded, and the issue's view slot stays free.
func TestAViewIsAnIssueWhoseOwnWriterTheCallerIs(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	foreign := createTestIssue(t, rig.handler, "OTHER", "Another source's planned issue")
	plan := func(generation int64) map[string]any {
		return map[string]any{"generation": generation, "source": "default", "tasks": []map[string]any{{"id": "build", "steps": []string{"implementer"}}}}
	}
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPut, "/api/v2/issues/"+foreign+"/plans/"+uuid.NewString(), plan(1), "first-foreign-plan"), http.StatusOK)
	// The activation also selects that first plan, which registers its workflow, written by the caller.
	written := canonicalWorkSource{Kind: "workflow", Issue: foreign, Generation: 1}
	activation := rig.selection("register-a-written-foreign-workflow")
	activation.SelectedVersions = append(activation.SelectedVersions, workgraph.CanonicalSourceVersion{Issue: foreign, Generation: 1})
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", activation, "register-a-written-foreign-workflow"), http.StatusOK)
	writer := liveNamedToken(rig.caller.jkt)
	writer.Session, writer.Projects, writer.Scope = "legion-daemon:OTHER", []string{"OTHER"}, ciphertoken.ScopeLegionStatus
	rig.broker.Says("other-writer", writer)
	canonicalStatus(t, rig.send(t, "other-writer", http.MethodPut, "/api/v2/issues/"+foreign+"/plans/"+uuid.NewString(), plan(2), "newest-foreign-plan"), http.StatusOK)
	subject := rig.subject
	subject.Block = "test"
	selection := rig.selection("view-of-a-written-work")
	selection.ExpectedCompositionRevision = 1
	selection.SelectedVersions, selection.AgreedVerification, selection.Reservations = []workgraph.CanonicalSourceVersion{}, nil, nil
	selection.Bindings[0].Source, selection.Bindings[0].ViewIssue = subject, foreign
	selection.ExpectedManagementRevisions = map[string]int64{subject.workID(): 0, written.workID(): 0}
	before := rig.structuralState(t)
	refused := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "view-of-a-written-work")
	if refused.Code != http.StatusForbidden {
		t.Fatalf("a binding into an issue whose newest plan another session wrote answered %d %s, want 403 WORK_UNAUTHORIZED",
			refused.Code, refused.Body.String())
	}
	canonicalCode(t, refused, http.StatusForbidden, "WORK_UNAUTHORIZED")
	rig.unchanged(t, before)
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+selection.OperationID, nil, ""), http.StatusNotFound, "WORK_NOT_FOUND")
	if view := rig.read(t, foreign); len(view.Bindings) != 0 {
		t.Fatalf("the refused binding took %s's view slot: %+v", foreign, view.Bindings)
	}
}

// makePrivate makes project private, with brokerTestPerson as its owner, in one transaction of the
// rig's database.
func (rig *canonicalRig) makePrivate(t *testing.T, project string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: brokerTestPerson}
		if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, project, brokerTestPerson, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, project, model.ProjectPrivate, by)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// checkedIssues is the sorted issues the agreed checks name: none for none.
func checkedIssues(checks []workgraph.CanonicalAgreedCheck) []string {
	var named []string
	for _, check := range checks {
		named = append(named, check.Issue)
	}
	slices.Sort(named)
	return named
}

// TestAWorkViewOmitsTheSelectionEntriesItsReaderCannotSee: a selection on a public composition
// cancels a work of OTHER and drops OTHER's version, and OTHER becomes private. The composition's
// work view leaves out the selection's disposition of that work, and each agreed check naming
// OTHER's issue, for a reader who cannot see OTHER, and answers both to a reader who can.
func TestAWorkViewOmitsTheSelectionEntriesItsReaderCannotSee(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	foreign := createTestIssue(t, rig.handler, "OTHER", "Foreign original")
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPut, "/api/v2/issues/"+foreign+"/plans/"+uuid.NewString(),
		map[string]any{"generation": 1, "source": "default", "tasks": []map[string]any{{"id": "build", "steps": []string{"implementer"}}}}, "foreign-source-plan"), http.StatusOK)
	work := canonicalWorkSource{Kind: "task", Issue: foreign, Block: "build", Generation: 1}
	selected := rig.selection("select-foreign-version")
	selected.SelectedVersions = []workgraph.CanonicalSourceVersion{{Issue: rig.source, Generation: 1}, {Issue: foreign, Generation: 1}}
	selected.AgreedVerification = json.RawMessage(fmt.Sprintf(`[{"issue":%q,"check":"build","version":1},{"issue":%q,"check":"build","version":1}]`, rig.source, foreign))
	selected.ExpectedManagementRevisions = map[string]int64{work.workID(): 0}
	selected.Bindings = []canonicalBindingInput{{Source: work, ViewIssue: rig.view, SourceWriter: "legion-daemon:ACME"}}
	selected.Reservations = nil
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selected, "select-foreign-version"), http.StatusOK)
	// The agreed checks of each selection accumulate, so OTHER's check outlives its version.
	cancelled := rig.selection("cancel-foreign-work")
	cancelled.ExpectedCompositionRevision = 1
	cancelled.AgreedVerification = nil
	cancelled.ExpectedManagementRevisions = map[string]int64{work.workID(): 0}
	cancelled.Bindings, cancelled.Reservations = nil, nil
	cancelled.Dispositions = []canonicalDispositionInput{{WorkID: work.workID(), Kind: "cancel", Reason: "The composition no longer needs this work",
		ArchivalRefs: json.RawMessage(`[{"repository":"other/widget","head":"retained-head","tag":"archive/cancelled"}]`)}}
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", cancelled, "cancel-foreign-work"), http.StatusOK)
	// The inside reader's person owns OTHER, so its token, which names OTHER, still sees it.
	rig.makePrivate(t, "OTHER")
	inside := liveNamedToken(rig.caller.jkt)
	inside.Session, inside.Projects = "inside-reader", []string{"OTHER"}
	rig.broker.Says("inside-reader", inside)
	outside := liveNamedToken(rig.caller.jkt)
	outside.Session, outside.Projects, outside.Person = "outside-reader", []string{"ACME"}, "bob"
	rig.broker.Says("outside-reader", outside)
	// selectionAs is the work each disposition of the composition's selection names, and the sorted
	// issues its agreed checks name, as session reads them.
	selectionAs := func(session string) (disposed, checked []string) {
		t.Helper()
		response := rig.send(t, session, http.MethodGet, "/api/v2/issues/"+rig.composition+"/work", nil, "")
		canonicalStatus(t, response, http.StatusOK)
		selection := decodeBody[workgraph.IssueWorkView](t, response).Selection
		if selection == nil {
			t.Fatalf("%s reads no selection on %s: %s", session, rig.composition, response.Body.String())
		}
		for _, disposition := range selection.Dispositions {
			disposed = append(disposed, disposition.WorkID)
		}
		return disposed, checkedIssues(selection.AgreedVerification)
	}
	both := []string{rig.source, foreign}
	slices.Sort(both)
	if disposed, checked := selectionAs("inside-reader"); !reflect.DeepEqual(disposed, []string{work.workID()}) || !reflect.DeepEqual(checked, both) {
		t.Fatalf("a reader who sees OTHER received dispositions of %q and checks on %q, want %q and %q", disposed, checked, work.workID(), both)
	}
	if disposed, checked := selectionAs("outside-reader"); len(disposed) != 0 || !reflect.DeepEqual(checked, []string{rig.source}) {
		t.Fatalf("a reader who cannot see OTHER received dispositions of %q and checks on %q, want none and %q", disposed, checked, rig.source)
	}
}

// TestAnOperationAnswerOmitsTheSelectionEntriesItsReaderCannotSee: an activation's agreed checks name
// OTHER's issue, and a later selection's receipt carries them. Once OTHER is private, manager-a,
// whose consent the later selection took and who cannot see OTHER, reads both operations without
// that check, in their receipts and in the activation's intent; the actor, through a credential that
// sees OTHER, reads it in each, and reads the later selection exactly as stored.
func TestAnOperationAnswerOmitsTheSelectionEntriesItsReaderCannotSee(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	foreign := createTestIssue(t, rig.handler, "OTHER", "Foreign check")
	activation := rig.selection("checked-activation")
	activation.AgreedVerification = json.RawMessage(fmt.Sprintf(`[{"issue":%q,"check":"build","version":1},{"issue":%q,"check":"build","version":1}]`, rig.source, foreign))
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", activation, "checked-activation"), http.StatusOK)
	// The later selection releases manager-a's management reservation, so it waits for manager-a.
	release := rig.selection("release-management")
	release.ExpectedCompositionRevision = 1
	release.ExpectedManagementRevisions[rig.subject.workID()] = 1
	release.AgreedVerification, release.Bindings = nil, nil
	release.Reservations = []canonicalReservationChange{{WorkID: rig.subject.workID(), Kind: "management", Action: "release", ExpectedRevision: 1}}
	pending := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", release, "release-pending")
	canonicalStatus(t, pending, http.StatusAccepted)
	operation := decodeBody[workgraph.WorkOperationReceipt](t, pending)
	canonicalStatus(t, rig.send(t, "manager-a", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations",
		canonicalReservationInput{OperationID: operation.OperationID, Digest: operation.PayloadSHA256, Kind: "management",
			Action: "acknowledge", HolderClaim: rig.managerClaim, HolderClaimIssue: rig.source}, "release-holder-consent"), http.StatusAccepted)
	committed := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", release, "release-commit")
	canonicalStatus(t, committed, http.StatusOK)
	if receipt := decodeBody[workgraph.WorkOperationReceipt](t, committed); receipt.Status != "committed" {
		t.Fatalf("the consented release did not commit: %+v", receipt)
	}
	// read is the operation id as token reads it.
	read := func(token, id string) *httptest.ResponseRecorder {
		t.Helper()
		response := rig.send(t, token, http.MethodGet, "/api/v2/work-operations/"+id, nil, "")
		canonicalStatus(t, response, http.StatusOK)
		return response
	}
	stored := read("legion-daemon:ACME", operation.OperationID)
	// The actor's person owns OTHER, so the actor's credential that names OTHER still sees it.
	rig.makePrivate(t, "OTHER")
	actor := liveNamedToken(rig.caller.jkt)
	actor.Session, actor.Projects = "legion-daemon:ACME", []string{"OTHER"}
	rig.broker.Says("actor-naming-other", actor)
	// checksIn is the sorted issues the agreed checks name in response's receipt and in its intent's
	// decision.
	checksIn := func(response *httptest.ResponseRecorder) (receipt, intent []string) {
		t.Helper()
		answered := decodeBody[workgraph.WorkOperationReceipt](t, response)
		var selection workgraph.WorkSelectionRecord
		var decided struct {
			Decision struct {
				AgreedVerification []workgraph.CanonicalAgreedCheck `json:"agreed_verification"`
			} `json:"decision"`
		}
		if err := json.Unmarshal(answered.Receipt, &selection); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(answered.Intent, &decided); err != nil {
			t.Fatal(err)
		}
		return checkedIssues(selection.AgreedVerification), checkedIssues(decided.Decision.AgreedVerification)
	}
	both := []string{rig.source, foreign}
	slices.Sort(both)
	if answer := read("actor-naming-other", operation.OperationID); !bytes.Equal(answer.Body.Bytes(), stored.Body.Bytes()) {
		t.Fatalf("the actor's answer, which leaves nothing out, is not the release as stored:\n%s\nwant\n%s", answer.Body.String(), stored.Body.String())
	}
	if receipt, intent := checksIn(read("actor-naming-other", "checked-activation")); !reflect.DeepEqual(receipt, both) || !reflect.DeepEqual(intent, both) {
		t.Fatalf("the actor, who sees OTHER, read the activation's checks on %q in its receipt and %q in its intent, want %q in both", receipt, intent, both)
	}
	if receipt, _ := checksIn(read("actor-naming-other", operation.OperationID)); !reflect.DeepEqual(receipt, both) {
		t.Fatalf("the actor, who sees OTHER, read checks on %q in the release's receipt, want %q", receipt, both)
	}
	if receipt, intent := checksIn(read("manager-a", "checked-activation")); !reflect.DeepEqual(receipt, []string{rig.source}) || !reflect.DeepEqual(intent, []string{rig.source}) {
		t.Fatalf("manager-a, who cannot see OTHER, read the activation's checks on %q in its receipt and %q in its intent, want %q in both", receipt, intent, rig.source)
	}
	if receipt, _ := checksIn(read("manager-a", operation.OperationID)); !reflect.DeepEqual(receipt, []string{rig.source}) {
		t.Fatalf("manager-a, who cannot see OTHER, read checks on %q in the release's receipt, want %q", receipt, rig.source)
	}
}

// TestASelectionRefusesAnAgreedCheckOfAnyOtherShape: an agreed check is {"issue", "check",
// "version"} with a nonblank issue and check, a version of 1 or more, and no other member, so that
// every entry names the issue its readers must see. A selection whose agreed_verification holds an
// entry of any other shape, or is null or no list, answers 400 WORK_INPUT, changes nothing and
// stores no operation.
func TestASelectionRefusesAnAgreedCheckOfAnyOtherShape(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	for _, refused := range []struct {
		name, id string
		agreed   json.RawMessage
	}{
		{"holds an entry with an unknown member", "agreed-check-unknown-member",
			json.RawMessage(fmt.Sprintf(`[{"issue":%q,"check":"build","version":1,"reader":"everyone"}]`, rig.source))},
		{"holds an entry whose issue is no string", "agreed-check-numbered-issue", json.RawMessage(`[{"issue":1,"check":"build","version":1}]`)},
		{"holds an entry that names no issue", "agreed-check-no-issue", json.RawMessage(`[{"check":"build","version":1}]`)},
		{"holds an entry with a blank check", "agreed-check-blank-check", json.RawMessage(fmt.Sprintf(`[{"issue":%q,"check":" ","version":1}]`, rig.source))},
		{"holds an entry whose version is below 1", "agreed-check-version-zero", json.RawMessage(fmt.Sprintf(`[{"issue":%q,"check":"build","version":0}]`, rig.source))},
		{"is no list", "agreed-check-object", json.RawMessage(fmt.Sprintf(`{"issue":%q,"check":"build","version":1}`, rig.source))},
		{"is null", "agreed-check-null", json.RawMessage(`null`)},
	} {
		t.Run(refused.id, func(t *testing.T) {
			selection := rig.selection(refused.id)
			selection.AgreedVerification = refused.agreed
			before := rig.structuralState(t)
			response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, refused.id)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("a selection whose agreed_verification %s answered %d %s, want 400 WORK_INPUT", refused.name, response.Code, response.Body.String())
			}
			canonicalCode(t, response, http.StatusBadRequest, "WORK_INPUT")
			rig.unchanged(t, before)
			canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+refused.id, nil, ""), http.StatusNotFound, "WORK_NOT_FOUND")
		})
	}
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
			other.ServeHTTP(response, rig.request(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/transitions", rig.transition("silent-"+state), "silent-"+state))
			// The canonical write reads no liveness, so it asks the listener nothing.
			if during := asked.Load() - earlier; during != 0 {
				t.Fatalf("%s: the canonical write asked the listener %d times, want none", state, during)
			}
			canonicalStatus(t, response, http.StatusAccepted)
			op := decodeBody[workgraph.WorkOperationReceipt](t, response)
			if op.Status != "pending" {
				t.Fatalf("%s changed the pending decision: %+v", state, op)
			}
			for _, required := range []workgraph.WorkConsent{
				{WorkID: rig.subject.workID(), Kind: "manager", Session: "manager-a", Claim: rig.managerClaim, ClaimIssue: rig.source, Revision: 1},
				{WorkID: rig.subject.workID(), Kind: "manager", Session: "manager-b", Claim: rig.destinationClaim, ClaimIssue: rig.destination, Revision: 1},
			} {
				if !slices.Contains(op.Required, required) {
					t.Fatalf("%s lost its operation-bound holder consent: %+v", state, op)
				}
			}
			if slices.ContainsFunc(op.Acknowledgements, func(consent workgraph.WorkConsent) bool {
				return consent.Session == "manager-a" || consent.Session == "manager-b"
			}) {
				t.Fatalf("%s supplied consent: %+v", state, op)
			}
			rig.unchanged(t, before)
		})
	}
}

func canonicalExecutionReservation(t *testing.T, view workgraph.IssueWorkView) workgraph.WorkReservationRecord {
	t.Helper()
	for _, reservation := range view.Reservations {
		if reservation.Kind == "execution" {
			return reservation
		}
	}
	t.Fatal("the original execution reservation is missing")
	return workgraph.WorkReservationRecord{}
}

func sameCanonicalReservation(a, b workgraph.WorkReservationRecord) bool {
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
	path := "/api/v2/work/" + rig.subject.workID() + "/transitions"
	old := rig.transition("old-prepared-intent")
	response := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, old, "old-prepared-intent")
	canonicalStatus(t, response, http.StatusAccepted)
	pending := decodeBody[workgraph.WorkOperationReceipt](t, response)
	canonicalStatus(t, rig.acknowledge(t, "manager-a", pending, "old-a"), http.StatusAccepted)
	canonicalStatus(t, rig.acknowledge(t, "manager-b", pending, "old-b"), http.StatusAccepted)
	current := rig.transition("current-prepared-intent")
	current.PreparedState = json.RawMessage(`{"reference":"new-source-preparation"}`)
	before := rig.structuralState(t)
	next := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, current, "current-pending")
	canonicalStatus(t, next, http.StatusAccepted)
	rig.unchanged(t, before)
	nextOperation := decodeBody[workgraph.WorkOperationReceipt](t, next)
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
	if receipt := decodeBody[workgraph.WorkOperationReceipt](t, refused); receipt.Status != "refused" || receipt.ErrorCode != "WORK_REVISION_CONFLICT" {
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
	response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/transitions", rig.transition("sub-owner-consent"), "sub-owner-consent")
	canonicalStatus(t, response, http.StatusAccepted)
	pending := decodeBody[workgraph.WorkOperationReceipt](t, response)
	before := rig.structuralState(t)
	canonicalCode(t, rig.acknowledge(t, "folded-holder", pending, "role-is-not-claim-proof"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	wrong := canonicalReservationInput{OperationID: pending.OperationID, Digest: pending.PayloadSHA256, Kind: "manager", Action: "acknowledge",
		HolderClaim: "different-opaque-claim", HolderClaimIssue: rig.source}
	canonicalCode(t, rig.send(t, "manager-a", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations", wrong, "same-session-wrong-reference"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	wrong.HolderClaim, wrong.HolderClaimIssue = rig.managerClaim, rig.destination
	canonicalCode(t, rig.send(t, "manager-a", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations", wrong, "same-session-wrong-claim-issue"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	unproven := bearerRequest(t, rig.handler, http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations", map[string]any{
		"operation_id": pending.OperationID, "digest": pending.PayloadSHA256, "kind": "manager", "action": "acknowledge",
		"holder_session": "manager-a", "holder_claim": rig.managerClaim, "holder_claim_issue": rig.source,
		"actor": map[string]string{"kind": "session", "id": "manager-a"},
	})
	canonicalCode(t, unproven, http.StatusForbidden, "WORK_UNAUTHORIZED")
	rig.unchanged(t, before)
	acknowledged := rig.acknowledge(t, "manager-a", pending, "legitimate-opaque-sub-owner")
	canonicalStatus(t, acknowledged, http.StatusAccepted)
	receipt := decodeBody[workgraph.WorkOperationReceipt](t, acknowledged)
	if !slices.ContainsFunc(receipt.Acknowledgements, func(consent workgraph.WorkConsent) bool {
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
	selection.SelectedVersions = []workgraph.CanonicalSourceVersion{{Issue: foreign, Generation: 1}}
	selection.ExpectedManagementRevisions = map[string]int64{subject.workID(): 0}
	selection.Reservations[0].WorkID = subject.workID()
	response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "foreign-original")
	canonicalStatus(t, response, http.StatusOK)
	receipt := decodeBody[workgraph.WorkOperationReceipt](t, response)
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
		selection.SelectedVersions = []workgraph.CanonicalSourceVersion{{Issue: foreign, Generation: 1}}
		selection.ExpectedManagementRevisions = map[string]int64{subject.workID(): 0}
		selection.Reservations[0].WorkID = subject.workID()
		before := rig.structuralState(t)
		response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "foreign-pending")
		canonicalStatus(t, response, http.StatusAccepted)
		pending := decodeBody[workgraph.WorkOperationReceipt](t, response)
		workflow := canonicalWorkSource{Kind: "workflow", Issue: foreign, Generation: 1}
		for _, id := range []string{subject.workID(), workflow.workID()} {
			required := workgraph.WorkConsent{WorkID: id, Kind: "source", Session: writer.Session}
			if pending.Status != "pending" || !slices.Contains(pending.Required, required) || slices.Contains(pending.Acknowledgements, required) {
				t.Fatalf("new original did not require its recorded writer: %+v", pending)
			}
		}
		rig.unchanged(t, before)
		lookup := rig.send(t, "other-writer", http.MethodGet, "/api/v2/work-operations/"+pending.OperationID, nil, "")
		canonicalStatus(t, lookup, http.StatusOK)
		if operation := decodeBody[workgraph.WorkOperationReceipt](t, lookup); operation.Status != "pending" {
			t.Fatalf("foreign source operation=%+v", operation)
		}
		canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+subject.workID()+"/reservations",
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
		if operation := decodeBody[workgraph.WorkOperationReceipt](t, committed); operation.Status != "committed" {
			t.Fatalf("foreign source consent did not commit: %+v", operation)
		}
		view := rig.read(t, rig.view)
		if len(view.Works) != 1 || view.Works[0].WorkID != subject.workID() || len(view.Bindings) != 1 ||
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
	disposition := canonicalDispositionInput{WorkID: rig.subject.workID(), Kind: "cancel", Reason: "The source owner cancelled this work",
		ArchivalRefs: json.RawMessage(`[{"repository":"acme/widget","head":"retained-head","tag":"archive/cancelled"}]`)}
	preparation := canonicalTransitionInput{OperationID: "prepare-disposition", PreparedState: json.RawMessage(`{"reference":"cancel-prepared-source-state"}`),
		ExpectedManagementRevision: 1, Disposition: &disposition}
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/transitions", preparation, "prepare-disposition"), http.StatusAccepted)
	rig.unchanged(t, before)
	// A disposition is a transition of its own: one that also names an allocation change is
	// refused whole, and neither change is made.
	mixed := preparation
	mixed.OperationID = "prepare-disposition-and-allocation"
	mixed.AllocationChange = &workgraph.CanonicalAllocationChange{ExpectedAssignedAllocation: "allocation-a", AssignedAllocation: "allocation-b"}
	canonicalCode(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/transitions", mixed, "prepare-disposition-and-allocation"), http.StatusBadRequest, "WORK_INPUT")
	rig.unchanged(t, before)
	selection := rig.selection("commit-disposition")
	selection.Composition.Issue, selection.CompositionIssue = rig.destination, rig.destination
	selection.ExpectedManagementRevisions[rig.subject.workID()] = 1
	selection.PreparedState = preparation.PreparedState
	selection.Dispositions = []canonicalDispositionInput{disposition}
	selection.Reservations = []canonicalReservationChange{
		{WorkID: rig.subject.workID(), Kind: "management", Action: "release", ExpectedRevision: 1},
		{WorkID: rig.subject.workID(), Kind: "execution", Action: "release", ExpectedRevision: 2},
	}
	if view := rig.read(t, rig.destination); len(view.Works) != 0 {
		t.Fatalf("new composition already registered: %+v", view)
	}
	response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "disposition-pending")
	canonicalStatus(t, response, http.StatusAccepted)
	pending := decodeBody[workgraph.WorkOperationReceipt](t, response)
	rig.unchanged(t, before)
	lookup := rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+pending.OperationID, nil, "")
	canonicalStatus(t, lookup, http.StatusOK)
	if operation := decodeBody[workgraph.WorkOperationReceipt](t, lookup); operation.Status != "pending" {
		t.Fatalf("new composition operation=%+v", operation)
	}
	canonicalStatus(t, rig.acknowledge(t, "manager-a", pending, "disposition-manager"), http.StatusAccepted)
	canonicalStatus(t, rig.send(t, "manager-a", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations",
		canonicalReservationInput{OperationID: pending.OperationID, Digest: pending.PayloadSHA256, Kind: "management", Action: "acknowledge",
			HolderClaim: rig.managerClaim, HolderClaimIssue: rig.source}, "disposition-management-release"), http.StatusAccepted)
	canonicalStatus(t, rig.send(t, "worker", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations",
		canonicalReservationInput{OperationID: pending.OperationID, Digest: pending.PayloadSHA256, Kind: "execution", Action: "acknowledge", HolderClaim: rig.workerClaim, HolderClaimIssue: rig.source}, "disposition-worker"), http.StatusAccepted)
	rig.unchanged(t, before)
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "disposition-commit"), http.StatusOK)
	view := rig.read(t, rig.source)
	if len(view.Bindings) != 0 || len(view.Reservations) != 0 || len(view.Dispositions) != 1 ||
		view.Dispositions[0].SelectionIssue != rig.destination || view.Dispositions[0].SelectionRevision != 1 {
		t.Fatalf("disposition did not commit with its one selection: %+v", view)
	}
	compositionView := rig.read(t, rig.destination)
	if len(compositionView.Works) != 1 || compositionView.Works[0].WorkID != selection.Composition.workID() {
		t.Fatalf("consented selection did not register its new composition: %+v", compositionView)
	}
	composition := compositionView.Selection
	if composition == nil || composition.CompositionRevision != 1 || !slices.ContainsFunc(composition.AgreedVerification, func(check workgraph.CanonicalAgreedCheck) bool {
		return check.Check == "build"
	}) {
		t.Fatalf("disposition lost its selected revision or agreed verification: %+v", composition)
	}
}

// bindInsideAManagedWorkflow binds the rig's subject, with no manager, into the view inside a
// containing workflow that manager-b manages: the unplanned workflow of an issue of its own, bound
// to that issue. It also binds the unplanned workflow of rig.destination to rig.destination, with no
// manager, as the destination a transfer names. It answers the containing workflow's and the
// destination's work ids; the selection leaves rig.composition at revision 1.
func (rig *canonicalRig) bindInsideAManagedWorkflow(t *testing.T) (parent, destination string) {
	t.Helper()
	parentIssue := rig.makeIssue(t, "Containing workflow")
	parentSource := canonicalWorkSource{Kind: "workflow", Issue: parentIssue, Generation: 1}
	destinationSource := canonicalWorkSource{Kind: "workflow", Issue: rig.destination, Generation: 1}
	parent, destination = parentSource.workID(), destinationSource.workID()
	selection := rig.selection("bind-inside-a-managed-workflow")
	selection.ExpectedManagementRevisions = map[string]int64{rig.subject.workID(): 0, parent: 0, destination: 0}
	selection.Bindings = []canonicalBindingInput{
		{Source: rig.subject, ViewIssue: rig.view, ContainingWorkflowID: &parent, SourceWriter: "legion-daemon:ACME"},
		{Source: parentSource, ViewIssue: parentIssue, SourceWriter: "legion-daemon:ACME",
			ManagerSession: "manager-b", ManagerClaim: rig.destinationClaim, ManagerClaimIssue: rig.destination},
		{Source: destinationSource, ViewIssue: rig.destination, SourceWriter: "legion-daemon:ACME"},
	}
	selection.Reservations = nil
	response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, "bind-inside-a-managed-workflow")
	canonicalStatus(t, response, http.StatusOK)
	if receipt := decodeBody[workgraph.WorkOperationReceipt](t, response); receipt.Status != "committed" {
		t.Fatalf("binding the subject inside a managed workflow did not commit: %+v", receipt)
	}
	return parent, destination
}

// TestADispositionWaitsForTheManagerOfTheWorkflowTheWorkLeaves: a transfer and a cancel each take
// the work out of its containing workflow, so each changes that workflow's composition and waits
// for its manager's consent. The work has no manager and the destination none, so the consent of
// manager-b, the containing workflow's manager, is the one the caller does not give itself: without
// manager-b's acknowledgement the selection answers 202, stays pending and changes nothing; with it
// the same selection commits the disposition.
func TestADispositionWaitsForTheManagerOfTheWorkflowTheWorkLeaves(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"transfer", "cancel"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newCanonicalRig(t, true)
			parent, destination := rig.bindInsideAManagedWorkflow(t)
			disposition := canonicalDispositionInput{WorkID: rig.subject.workID(), Kind: kind, Reason: "The composition no longer holds this work",
				ArchivalRefs: json.RawMessage(`[{"repository":"acme/widget","head":"retained-head","tag":"archive/disposed"}]`)}
			selection := rig.selection(kind + "-out-of-its-workflow")
			selection.ExpectedCompositionRevision = 1
			selection.ExpectedManagementRevisions = map[string]int64{rig.subject.workID(): 0, parent: 0}
			selection.Bindings, selection.Reservations = nil, nil
			if kind == "transfer" {
				disposition.DestinationWorkID = &destination
				selection.ExpectedManagementRevisions[destination] = 0
			}
			selection.Dispositions = []canonicalDispositionInput{disposition}
			leaving := workgraph.WorkConsent{WorkID: parent, Kind: "manager", Session: "manager-b", Claim: rig.destinationClaim, ClaimIssue: rig.destination}
			before := rig.structuralState(t)
			response := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, kind+"-pending")
			if response.Code != http.StatusAccepted {
				t.Fatalf("a %s that the manager of the workflow the work leaves has not acknowledged answered %d %s, want 202 pending",
					kind, response.Code, response.Body.String())
			}
			pending := decodeBody[workgraph.WorkOperationReceipt](t, response)
			if pending.Status != "pending" || !slices.Contains(pending.Required, leaving) || slices.Contains(pending.Acknowledgements, leaving) {
				t.Fatalf("a %s does not wait for the consent of the manager of the workflow the work leaves, %+v: %+v", kind, leaving, pending)
			}
			rig.unchanged(t, before)
			canonicalStatus(t, rig.send(t, "manager-b", http.MethodPost, "/api/v2/work/"+parent+"/reservations",
				canonicalReservationInput{OperationID: pending.OperationID, Digest: pending.PayloadSHA256, Action: "acknowledge", Kind: "manager",
					HolderClaim: rig.destinationClaim, HolderClaimIssue: rig.destination}, kind+"-leaving-manager"), http.StatusAccepted)
			rig.unchanged(t, before)
			committed := rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work-selections", selection, kind+"-commit")
			canonicalStatus(t, committed, http.StatusOK)
			if receipt := decodeBody[workgraph.WorkOperationReceipt](t, committed); receipt.Status != "committed" {
				t.Fatalf("a %s that every manager acknowledged did not commit: %+v", kind, receipt)
			}
			if view := rig.read(t, rig.source); !slices.ContainsFunc(view.Dispositions, func(written workgraph.WorkDispositionRecord) bool {
				return written.WorkID == rig.subject.workID() && written.Kind == kind
			}) {
				t.Fatalf("the committed %s is not the subject's disposition: %+v", kind, view.Dispositions)
			}
			if kind == "transfer" {
				if view := rig.read(t, rig.view); len(view.Bindings) != 1 || view.Bindings[0].ContainingWorkflowID == nil ||
					*view.Bindings[0].ContainingWorkflowID != destination {
					t.Fatalf("the committed transfer did not move the subject into its destination %s: %+v", destination, view.Bindings)
				}
			}
		})
	}
}

// TestADispositionPreparedThroughATransitionNamesTheManagerOfTheWorkflowTheWorkLeaves: a transfer
// and a cancel prepared through POST /api/v2/work/{id}/transitions ask the consent the same
// disposition asks through a selection (TestADispositionWaitsForTheManagerOfTheWorkflowTheWorkLeaves):
// each takes the work out of its containing workflow, so each names manager-b, that workflow's
// manager, in its Required. A prepared disposition answers 202 pending whatever consent it holds,
// so Required is what shows that consent. The preparation changes nothing, before manager-b's
// acknowledgement and after it: once every consent is in, the operation holds the prepared
// disposition as its receipt and stays pending, since only a selection commits a disposition.
func TestADispositionPreparedThroughATransitionNamesTheManagerOfTheWorkflowTheWorkLeaves(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"transfer", "cancel"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newCanonicalRig(t, true)
			parent, destination := rig.bindInsideAManagedWorkflow(t)
			disposition := canonicalDispositionInput{WorkID: rig.subject.workID(), Kind: kind, Reason: "The composition no longer holds this work",
				ArchivalRefs: json.RawMessage(`[{"repository":"acme/widget","head":"retained-head","tag":"archive/disposed"}]`)}
			named := map[string]int64{parent: 0}
			if kind == "transfer" {
				disposition.DestinationWorkID = &destination
				named[destination] = 0
			}
			preparation := canonicalTransitionInput{OperationID: "prepare-" + kind + "-out-of-its-workflow",
				PreparedState: json.RawMessage(`{"reference":"disposition-prepared-source-state"}`), ExpectedManagementRevisions: named, Disposition: &disposition}
			path := "/api/v2/work/" + rig.subject.workID() + "/transitions"
			leaving := workgraph.WorkConsent{WorkID: parent, Kind: "manager", Session: "manager-b", Claim: rig.destinationClaim, ClaimIssue: rig.destination}
			before := rig.structuralState(t)
			response := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, preparation, kind+"-prepare")
			if response.Code != http.StatusAccepted {
				t.Fatalf("a %s prepared through %s answered %d %s, want 202 pending", kind, path, response.Code, response.Body.String())
			}
			pending := decodeBody[workgraph.WorkOperationReceipt](t, response)
			if !slices.Contains(pending.Required, leaving) {
				t.Fatalf("a %s prepared through POST /api/v2/work/{id}/transitions leaves out of Required the manager of the workflow the work leaves, %+v: %+v",
					kind, leaving, pending.Required)
			}
			if pending.Status != "pending" || slices.Contains(pending.Acknowledgements, leaving) {
				t.Fatalf("a %s prepared through %s that the manager of the workflow the work leaves has not acknowledged is %+v, want pending without that consent",
					kind, path, pending)
			}
			rig.unchanged(t, before)
			canonicalStatus(t, rig.send(t, "manager-b", http.MethodPost, "/api/v2/work/"+parent+"/reservations",
				canonicalReservationInput{OperationID: pending.OperationID, Digest: pending.PayloadSHA256, Action: "acknowledge", Kind: "manager",
					HolderClaim: rig.destinationClaim, HolderClaimIssue: rig.destination}, kind+"-leaving-manager"), http.StatusAccepted)
			rig.unchanged(t, before)
			consented := rig.send(t, "legion-daemon:ACME", http.MethodPost, path, preparation, kind+"-consented")
			canonicalStatus(t, consented, http.StatusAccepted)
			prepared := decodeBody[workgraph.WorkOperationReceipt](t, consented)
			var receipt workgraph.WorkDispositionRecord
			if err := json.Unmarshal(prepared.Receipt, &receipt); err != nil || prepared.Status != "pending" ||
				!slices.Contains(prepared.Acknowledgements, leaving) || receipt.WorkID != rig.subject.workID() || receipt.Kind != kind {
				t.Fatalf("a %s prepared through %s that every manager acknowledged is %+v (its receipt: %v), want pending with the prepared %s as its receipt",
					kind, path, prepared, err, kind)
			}
			rig.unchanged(t, before)
		})
	}
}

// TestADispositionNamesTheWorkflowItTakesTheWorkOutOf: a disposition reads the work's containing
// workflow only under the work's lock, so its request names that workflow in
// expected_management_revisions, which locks it and checks its revision. A selection and a
// transition preparation that leave it out are each refused 409 WORK_REVISION_CONFLICT before any
// write: nothing changes, and neither is stored pending, nor with any consent.
func TestADispositionNamesTheWorkflowItTakesTheWorkOutOf(t *testing.T) {
	t.Parallel()
	rig := newCanonicalRig(t, true)
	rig.bindInsideAManagedWorkflow(t)
	cancel := canonicalDispositionInput{WorkID: rig.subject.workID(), Kind: "cancel", Reason: "The composition no longer holds this work",
		ArchivalRefs: json.RawMessage(`[{"repository":"acme/widget","head":"retained-head","tag":"archive/cancelled"}]`)}
	selection := rig.selection("cancel-naming-no-workflow")
	selection.ExpectedCompositionRevision = 1
	selection.ExpectedManagementRevisions = map[string]int64{rig.subject.workID(): 0}
	selection.Bindings, selection.Reservations = nil, nil
	selection.Dispositions = []canonicalDispositionInput{cancel}
	preparation := canonicalTransitionInput{OperationID: "prepare-cancel-naming-no-workflow",
		PreparedState: json.RawMessage(`{"reference":"cancel-prepared-source-state"}`), Disposition: &cancel}
	before := rig.structuralState(t)
	for _, request := range []struct {
		path, operation string
		body            any
	}{
		{"/api/v2/work-selections", selection.OperationID, selection},
		{"/api/v2/work/" + rig.subject.workID() + "/transitions", preparation.OperationID, preparation},
	} {
		response := rig.send(t, "legion-daemon:ACME", http.MethodPost, request.path, request.body, request.operation)
		if response.Code != http.StatusConflict {
			t.Fatalf("a cancel that does not name the workflow it takes the work out of answered %d %s through %s, want 409 WORK_REVISION_CONFLICT",
				response.Code, response.Body.String(), request.path)
		}
		canonicalCode(t, response, http.StatusConflict, "WORK_REVISION_CONFLICT")
		rig.unchanged(t, before)
		// The refusal is kept as every revision conflict is, refused and with no consent.
		stored := rig.send(t, "legion-daemon:ACME", http.MethodGet, "/api/v2/work-operations/"+request.operation, nil, "")
		canonicalStatus(t, stored, http.StatusOK)
		if operation := decodeBody[workgraph.WorkOperationReceipt](t, stored); operation.Status != "refused" ||
			operation.ErrorCode != "WORK_REVISION_CONFLICT" || len(operation.Acknowledgements) != 0 {
			t.Fatalf("a cancel refused through %s for the workflow it does not name was stored %+v, want refused with no consent", request.path, operation)
		}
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
	operation := decodeBody[workgraph.WorkOperationReceipt](t, lookup)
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
	path := "/api/v2/work/" + body.Composition.workID() + "/reservations"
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
	path := "/api/v2/work/" + rig.subject.workID() + "/transitions"
	before := rig.structuralState(t)
	proposal := rig.send(t, "manager-a", http.MethodPost, path, body, "target-proposal")
	canonicalStatus(t, proposal, http.StatusAccepted)
	pending := decodeBody[workgraph.WorkOperationReceipt](t, proposal)
	canonicalCode(t, rig.acknowledge(t, "manager-b", pending, "target-before-source"), http.StatusForbidden, "WORK_UNAUTHORIZED")
	rig.unchanged(t, before)
	canonicalStatus(t, rig.send(t, "legion-daemon:ACME", http.MethodPost, "/api/v2/work/"+rig.subject.workID()+"/reservations",
		canonicalReservationInput{OperationID: pending.OperationID, Digest: pending.PayloadSHA256, Kind: "source", Action: "acknowledge"}, "source-authorizes-exact-target"), http.StatusAccepted)
	canonicalStatus(t, rig.acknowledge(t, "manager-b", pending, "target-after-source"), http.StatusAccepted)
	rig.unchanged(t, before)
	canonicalStatus(t, rig.send(t, "manager-a", http.MethodPost, path, body, "source-authorized-target-commit"), http.StatusOK)
	bound := rig.read(t, rig.source).Bindings[0]
	if bound.ManagerSession != "manager-b" || bound.ManagerClaim != rig.destinationClaim || bound.ManagerClaimIssue != rig.destination {
		t.Fatalf("qualified target did not commit intact: %+v", bound)
	}
}
