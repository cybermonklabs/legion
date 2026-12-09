package api

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func (source canonicalWorkSource) workID() string { return workgraph.OriginID(source.original()) }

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

func (in canonicalDispositionInput) write() model.WorkDispositionRecord {
	return model.WorkDispositionRecord{WorkID: in.WorkID, Kind: in.Kind, Reason: in.Reason,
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
