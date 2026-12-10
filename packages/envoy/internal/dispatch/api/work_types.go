package api

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/workgraph"
)

// canonicalWorkSource names an original public workflow or task, never a daemon's
// private task/run handle. A workflow with no plan has no block or definition.
type canonicalWorkSource struct {
	Kind               string `json:"kind" enum:"workflow,task"`
	Issue              string `json:"issue"`
	Block              string `json:"block"`
	Generation         int64  `json:"generation"`
	DefinitionDocument string `json:"definition_document"`
	DefinitionVersion  int    `json:"definition_version"`
}

func (source canonicalWorkSource) original() workgraph.EnsureWorkInput {
	return workgraph.EnsureWorkInput{Kind: source.Kind, OriginProject: legionProjectOf(source.Issue), OriginIssue: source.Issue,
		OriginBlock: source.Block, OriginGeneration: source.Generation,
		DefinitionDocument: source.DefinitionDocument, DefinitionVersion: source.DefinitionVersion}
}

type canonicalBindingInput struct {
	Source               canonicalWorkSource `json:"source"`
	ViewIssue            string              `json:"view_issue"`
	ContainingWorkflowID *string             `json:"containing_workflow_id"`
	SourceWriter         string              `json:"source_writer"`
	ManagerSession       string              `json:"manager_session"`
	ManagerClaim         string              `json:"manager_claim"`
	ManagerClaimIssue    string              `json:"manager_claim_issue"`
	AssignedAllocation   string              `json:"assigned_allocation"`
}

type canonicalDispositionInput struct {
	WorkID            string          `json:"work_id"`
	Kind              string          `json:"kind" enum:"cancel,transfer"`
	Reason            string          `json:"reason"`
	ArchivalRefs      json.RawMessage `json:"archival_refs"`
	DestinationWorkID *string         `json:"destination_work_id"`
}

func (in canonicalDispositionInput) write() workgraph.WorkDispositionRecord {
	return workgraph.WorkDispositionRecord{WorkID: in.WorkID, Kind: in.Kind, Reason: in.Reason,
		ArchivalRefs: in.ArchivalRefs, DestinationWorkID: in.DestinationWorkID}
}

type canonicalReservationChange struct {
	WorkID           string `json:"work_id"`
	Kind             string `json:"kind" enum:"management,execution"`
	Action           string `json:"action" enum:"acquire,consume,release"`
	ExpectedRevision int64  `json:"expected_revision"`
	HolderSession    string `json:"holder_session"`
	HolderClaim      string `json:"holder_claim"`
	HolderClaimIssue string `json:"holder_claim_issue"`
	Allocation       string `json:"allocation"`
	StepRef          string `json:"step_ref"`
}

func (in canonicalReservationChange) write() workgraph.ReservationInput {
	return workgraph.ReservationInput{WorkID: in.WorkID, Kind: in.Kind, Action: in.Action,
		ExpectedRevision: in.ExpectedRevision, HolderSession: in.HolderSession, HolderClaim: in.HolderClaim, HolderClaimIssue: in.HolderClaimIssue,
		Allocation: in.Allocation, StepRef: in.StepRef}
}

// canonicalSelectionInput is the body of POST /api/v2/work-selections. AgreedVerification is a
// list of workgraph.CanonicalAgreedCheck, held as the request sent it so that agreedChecks can
// refuse any other shape as 400 WORK_INPUT rather than the decoder's INVALID_JSON, and can tell a
// null from a body that leaves the member out, which adds no check.
type canonicalSelectionInput struct {
	OperationID                 string                             `json:"operation_id"`
	PreparedState               json.RawMessage                    `json:"prepared_state"`
	Composition                 canonicalWorkSource                `json:"composition"`
	CompositionIssue            string                             `json:"composition_issue"`
	ExpectedCompositionRevision int64                              `json:"expected_composition_revision"`
	SelectedVersions            []workgraph.CanonicalSourceVersion `json:"selected_versions"`
	ExpectedManagementRevisions map[string]int64                   `json:"expected_management_revisions"`
	AgreedVerification          json.RawMessage                    `json:"agreed_verification,omitempty"`
	Bindings                    []canonicalBindingInput            `json:"bindings"`
	Reservations                []canonicalReservationChange       `json:"reservations"`
	Dispositions                []canonicalDispositionInput        `json:"dispositions"`
}

// agreedChecks reads the body's agreed checks strictly: none for a body that leaves the member
// out, and workgraph.ErrInvalidInput for a null, a value that is no list, or an entry that is no
// {"issue", "check", "version"} object of those types alone, an unknown member among them.
// workgraph.Intent refuses an entry whose issue or check is blank or whose version is below 1.
func (in canonicalSelectionInput) agreedChecks() ([]workgraph.CanonicalAgreedCheck, error) {
	if len(in.AgreedVerification) == 0 {
		return nil, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(in.AgreedVerification))
	decoder.DisallowUnknownFields()
	var checks []workgraph.CanonicalAgreedCheck
	if err := decoder.Decode(&checks); err != nil || checks == nil {
		return nil, fmt.Errorf(`%w: agreed_verification is a list of checks {"issue": "<issue key>", "check": "<block id>", "version": <1 or more>}, each with no other member`,
			workgraph.ErrInvalidInput)
	}
	return checks, nil
}

// Acknowledgements use this same reservations route. operation_id and digest
// identify a pending decision; the credential alone supplies its participant.
type canonicalReservationInput struct {
	OperationID      string          `json:"operation_id"`
	PreparedState    json.RawMessage `json:"prepared_state"`
	Kind             string          `json:"kind" enum:"management,execution,source,manager"`
	Action           string          `json:"action" enum:"acquire,acknowledge,consume,release"`
	ExpectedRevision int64           `json:"expected_revision"`
	HolderSession    string          `json:"holder_session"`
	HolderClaim      string          `json:"holder_claim"`
	HolderClaimIssue string          `json:"holder_claim_issue"`
	Allocation       string          `json:"allocation"`
	StepRef          string          `json:"step_ref"`
	Digest           string          `json:"digest"`
}

// canonicalTransitionInput changes what it names of a bound work: its manager (a handover), its
// containing workflow (parent_change, a reparent or a detach) and its assigned allocation
// (allocation_change), each change from the value it names as current. A body that leaves a
// change out keeps the stored value: a missing or null parent_change is no detach.
type canonicalTransitionInput struct {
	OperationID                 string                               `json:"operation_id"`
	PreparedState               json.RawMessage                      `json:"prepared_state"`
	ExpectedManagementRevision  int64                                `json:"expected_management_revision"`
	ExpectedManagementRevisions map[string]int64                     `json:"expected_management_revisions"`
	CompositionIssue            string                               `json:"composition_issue"`
	ExpectedCompositionRevision *int64                               `json:"expected_composition_revision"`
	ManagerSession              string                               `json:"manager_session"`
	ManagerClaim                string                               `json:"manager_claim"`
	ManagerClaimIssue           string                               `json:"manager_claim_issue"`
	ParentChange                *workgraph.CanonicalParentChange     `json:"parent_change"`
	AllocationChange            *workgraph.CanonicalAllocationChange `json:"allocation_change"`
	Disposition                 *canonicalDispositionInput           `json:"disposition"`
}
