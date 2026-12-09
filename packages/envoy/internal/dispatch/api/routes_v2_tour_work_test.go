package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workgraph"
)

func init() {
	addTourSteps("work", canonicalWorkTourSteps)
	readRowDrives["GET /api/v2/work-capabilities"] = rowDrive{target: "/api/v2/work-capabilities", fromMemory: "the protocol version and parsed entry setting are server configuration"}
	readRowDrives["GET /api/v2/issues/{key}/work"] = rowDrive{target: "/api/v2/issues/$issue/work", statement: statementOf(`\bfrom\s+canonical_works\s+w\b`)}
	readRowDrives["GET /api/v2/work-operations/{operation}"] = rowDrive{target: "/api/v2/work-operations/$workOperation", statement: statementOf(`\bfrom\s+canonical_work_operations\s+o\b`)}
}

type canonicalTourWork struct {
	source       canonicalWorkSource
	selection    canonicalSelectionInput
	caller       tourCaller
	manager      tourCaller
	managerClaim string
	operation    model.WorkOperationReceipt
}

// canonicalTourOriginal registers an existing issue's original unplanned workflow
// through the production selection route. It makes no task, run or synthetic id.
func canonicalTourOriginal(t *testing.T, tour *routeTour) canonicalTourWork {
	t.Helper()
	issue := tour.issue(t)
	project := legionProjectOf(issue.Key)
	key := newBrokerCaller(t)
	token := uuid.NewString()
	answer := liveNamedToken(key.jkt)
	answer.Session, answer.Scope, answer.Projects = legionDaemonSessionOf(issue.Key), ciphertoken.ScopeLegionStatus, []string{project}
	tour.brokerTokens.Says(token, answer)
	caller := tourCaller{Token: token, Broker: key}
	managerToken := uuid.NewString()
	managerAnswer := liveNamedToken(key.jkt)
	managerAnswer.Session, managerAnswer.Projects = tourSession, nil
	tour.brokerTokens.Says(managerToken, managerAnswer)
	manager := tourCaller{Token: managerToken, Broker: key}
	claim := "canonical-owner-" + uuid.NewString()
	source := canonicalWorkSource{Kind: "workflow", Issue: issue.Key}
	selection := canonicalSelectionInput{OperationID: uuid.NewString(), PreparedState: json.RawMessage(`{"reference":"prepared-original-workflow"}`),
		Composition: source, CompositionIssue: issue.Key, SelectedVersions: []workgraph.CanonicalSourceVersion{},
		ExpectedManagementRevisions: map[string]int64{source.workID(): 0},
		Bindings:                    []canonicalBindingInput{{Source: source, ViewIssue: issue.Key, SourceWriter: answer.Session, ManagerSession: tourSession, ManagerClaim: claim, ManagerClaimIssue: issue.Key}}}
	request := tourRequest{Body: selection, As: caller}
	response := tour.send(t, tour.requireMounted(t, http.MethodPost, "/work-selections"), request, uuid.NewString())
	canonicalStatus(t, response, http.StatusOK)
	return canonicalTourWork{source: source, selection: selection, caller: caller, manager: manager, managerClaim: claim,
		operation: decodeBody[model.WorkOperationReceipt](t, response)}
}

func canonicalTourConsented(t *testing.T, tour *routeTour, original canonicalTourWork, pattern string, body any) tourRequest {
	t.Helper()
	request := tourRequest{Path: map[string]string{"id": original.source.workID()}, As: original.manager, Body: body}
	prepared := tour.send(t, tour.requireMounted(t, http.MethodPost, pattern), request, uuid.NewString())
	canonicalStatus(t, prepared, http.StatusAccepted)
	operation := decodeBody[model.WorkOperationReceipt](t, prepared)
	acknowledgement := tourRequest{Path: request.Path, As: original.caller, Body: canonicalReservationInput{
		OperationID: operation.OperationID, Digest: operation.PayloadSHA256, Kind: "source", Action: "acknowledge"}}
	canonicalStatus(t, tour.send(t, tour.requireMounted(t, http.MethodPost, "/work/{id}/reservations"), acknowledgement, uuid.NewString()), http.StatusAccepted)
	return request
}

func canonicalWorkTourSteps() []tourStep {
	workMissing := []tourMissing{{Param: "id", Value: "11111111-1111-4111-8111-111111111111", Code: apicode.WorkNotFound}}
	return []tourStep{
		{Method: http.MethodGet, Pattern: "/work-capabilities", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest { return tourRequest{As: tourPerson("alice")} }},
		{Method: http.MethodGet, Pattern: "/issues/{key}/work", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				original := canonicalTourOriginal(t, tour)
				return tourRequest{Path: map[string]string{"key": original.source.Issue}, As: original.caller}
			}, Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.WorkNotFound}}},
		{Method: http.MethodPost, Pattern: "/work-selections", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				original := canonicalTourOriginal(t, tour)
				original.selection.OperationID, original.selection.ExpectedCompositionRevision = uuid.NewString(), 1
				return tourRequest{Body: original.selection, As: original.caller}
			}},
		{Method: http.MethodPost, Pattern: "/work/{id}/reservations", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				original := canonicalTourOriginal(t, tour)
				body := canonicalReservationInput{OperationID: uuid.NewString(), PreparedState: json.RawMessage(`{"reference":"prepared-management"}`),
					Kind: "management", Action: "acquire", HolderSession: tourSession, HolderClaim: original.managerClaim, HolderClaimIssue: original.source.Issue}
				return canonicalTourConsented(t, tour, original, "/work/{id}/reservations", body)
			}, Missing: workMissing},
		{Method: http.MethodPost, Pattern: "/work/{id}/transitions", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				original := canonicalTourOriginal(t, tour)
				body := canonicalTransitionInput{OperationID: uuid.NewString(), PreparedState: json.RawMessage(`{"reference":"prepared-allocation"}`),
					ManagerSession: tourSession, ManagerClaim: original.managerClaim, ManagerClaimIssue: original.source.Issue,
					AllocationChange: &workgraph.CanonicalAllocationChange{AssignedAllocation: "allocation-a"}}
				return canonicalTourConsented(t, tour, original, "/work/{id}/transitions", body)
			}, Missing: workMissing},
		{Method: http.MethodGet, Pattern: "/work-operations/{operation}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				original := canonicalTourOriginal(t, tour)
				return tourRequest{Path: map[string]string{"operation": original.operation.OperationID}, As: original.caller}
			}, Missing: []tourMissing{{Param: "operation", Value: "11111111-1111-4111-8111-111111111111", Code: apicode.WorkNotFound}}},
	}
}

func (w *driveWorld) seedCanonicalWork(t *testing.T) {
	t.Helper()
	issue := w.values["issue"]
	key, token := w.caller, "canonical-source-writer"
	answer := liveNamedToken(key.jkt)
	answer.Person, answer.Session, answer.Scope, answer.Projects = drivePerson, legionDaemonSessionOf(issue), ciphertoken.ScopeLegionStatus, []string{driveProject}
	w.rig.broker.Says(token, answer)
	source := canonicalWorkSource{Kind: "workflow", Issue: issue}
	body := canonicalSelectionInput{OperationID: uuid.NewString(), PreparedState: json.RawMessage(`{"reference":"read-drive-source-state"}`),
		Composition: source, CompositionIssue: issue, SelectedVersions: []workgraph.CanonicalSourceVersion{}}
	response := w.rig.serve(key.presenting(t, http.MethodPost, "/api/v2/work-selections", token, body))
	canonicalStatus(t, response, http.StatusOK)
	w.values["workOperation"] = decodeBody[model.WorkOperationReceipt](t, response).OperationID
}
