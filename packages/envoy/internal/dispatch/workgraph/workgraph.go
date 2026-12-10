// Package workgraph writes canonical work and its unique lookup projections in the
// caller's transaction. Callers authenticate the actor, check source access and
// resolve recorded source writers under the owner locks. Holder liveness supplies
// no consent. Callers lock every event owner in canonical order before appending
// any event, and roll back a transaction when a writer fails. No writer opens a
// transaction or calls another service. Workflow plans and task progress remain
// workflowstore's concern.
//
// Intent prepares the only input accepted by Commit and RecordRefusal. Read and
// write results are this package's records (records.go), including their JSON wire forms.
package workgraph

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

const (
	ProtocolVersion       = 1
	KindOperationNode     = graphstore.KindCanonicalWorkOperation
	KindNode              = graphstore.KindCanonicalWork
	KindWorkflow          = "workflow"
	KindTask              = "task"
	ReservationManagement = "management"
	ReservationExecution  = "execution"
	StateActive           = "active"
	StateConsumed         = "consumed"
	StateReleased         = "released"
	OperationSelection    = "selection"
	OperationReservation  = "reservation"
	OperationTransition   = "transition"
	StatusPending         = "pending"
	StatusCommitted       = "committed"
	StatusRefused         = "refused"
	ConsentSource         = "source"
	ConsentManager        = "manager"
	ActionAcquire         = "acquire"
	ActionConsume         = "consume"
	ActionRelease         = "release"
	DispositionCancel     = "cancel"
	DispositionTransfer   = "transfer"
	ParentReparent        = "reparent"
	ParentDetach          = "detach"
)

// The Go sets of the closed words each canonical table's CHECK constraint holds its column to
// (migration 20261210030531).
var (
	// WorkKinds are the kinds of canonical work: canonical_works.kind, which ensureWork checks.
	WorkKinds = []string{KindWorkflow, KindTask}
	// ReservationKinds are the kinds of a reservation: canonical_work_reservations.kind, which
	// validateReservation checks.
	ReservationKinds = []string{ReservationManagement, ReservationExecution}
	// ReservationStates are the states a reservation's row may hold: canonical_work_reservations.state.
	ReservationStates = []string{StateActive, StateConsumed, StateReleased}
	// DispositionKinds are the kinds of a disposition: canonical_work_dispositions.kind, which
	// checkDisposition checks.
	DispositionKinds = []string{DispositionCancel, DispositionTransfer}
	// OperationKinds are the kinds of an operation: canonical_work_operations.operation_kind.
	OperationKinds = []string{OperationSelection, OperationReservation, OperationTransition}
	// OperationStatuses are the statuses an operation's row may hold: canonical_work_operations.status.
	OperationStatuses = []string{StatusPending, StatusCommitted, StatusRefused}
)

var (
	ErrInvalidInput        = errors.New("invalid canonical work input")
	ErrNotFound            = errors.New("canonical work record not found")
	ErrRevisionConflict    = errors.New("canonical work revision conflict")
	ErrReservationConflict = errors.New("canonical work already has a live reservation")
	ErrBindingConflict     = errors.New("canonical work or view already has an active binding")
	ErrOperationConflict   = errors.New("canonical work operation key has another payload")
	ErrConsentRequired     = errors.New("canonical work holder has not acknowledged handover")
	ErrUnauthorized        = errors.New("canonical work source authority required")
)

// Actor contains authority established by the API from the authenticated
// credential and locked source records. Sources names recorded progress writers,
// not projects inferred from a body or a same-spelled role. Views names the issues a
// binding may take as its view: each issue whose own recorded source writer the caller is, the
// writer of that issue's newest plan, else its project's Legion daemon. Sources grants no view:
// the origin issue of a work the caller writes at that work's generation is no view of the caller's
// unless the caller also writes the issue itself.
type Actor struct {
	Login   string           `json:"-"`
	Session string           `json:"-"`
	Claims  []ClaimReference `json:"-"`
	Sources []string         `json:"-"`
	Views   []string         `json:"-"`
}

// ClaimReference is an opaque source-issued reference qualified by its public
// owner issue. A role name or a role-holder publication cannot establish it.
type ClaimReference struct {
	Issue     string
	Reference string
}

// Dependency is an original's current control state, read in one snapshot.
type Dependency struct {
	Work         WorkRecord              `json:"work"`
	Binding      *WorkBindingRecord      `json:"binding"`
	Reservations []WorkReservationRecord `json:"reservations"`
}

type EnsureWorkInput struct {
	WorkID             string
	Kind               string
	OriginProject      string
	OriginIssue        string
	OriginBlock        string
	OriginGeneration   int64
	DefinitionDocument string
	DefinitionVersion  int
	Actor              Actor `json:"-"`
	SourceEvent        int64 `json:"-"`
}

// WorkRegistration records a validated original and its server-resolved writer.
// It is part of selection intent even before the original has a Work row.
type WorkRegistration struct {
	WorkID             string `json:"work_id"`
	Kind               string `json:"kind"`
	OriginProject      string `json:"origin_project"`
	OriginIssue        string `json:"origin_issue"`
	OriginBlock        string `json:"origin_block"`
	OriginGeneration   int64  `json:"origin_generation"`
	DefinitionDocument string `json:"definition_document"`
	DefinitionVersion  int    `json:"definition_version"`
	SourceWriter       string `json:"source_writer"`
}

// Work returns the original's coordinates without asserting a durable identity.
func (registration WorkRegistration) Work() WorkRecord {
	return WorkRecord{WorkID: registration.WorkID, Kind: registration.Kind, OriginProject: registration.OriginProject,
		OriginIssue: registration.OriginIssue, OriginBlock: registration.OriginBlock, OriginGeneration: registration.OriginGeneration,
		DefinitionDocument: registration.DefinitionDocument, DefinitionVersion: registration.DefinitionVersion}
}

type BindWorkInput struct {
	BindingID            string  `json:"binding_id"`
	WorkID               string  `json:"work_id"`
	ViewIssue            string  `json:"view_issue"`
	ContainingWorkflowID *string `json:"containing_workflow_id"`
	DefinitionDocument   string  `json:"definition_document"`
	DefinitionVersion    int     `json:"definition_version"`
	SourceWriter         string  `json:"source_writer"`
	ManagerSession       string  `json:"manager_session"`
	ManagerClaim         string  `json:"manager_claim"`
	ManagerClaimIssue    string  `json:"manager_claim_issue"`
	AssignedAllocation   string  `json:"assigned_allocation"`
	Actor                Actor   `json:"-"`
	SourceEvent          int64   `json:"-"`
}

type OperationInput struct {
	ID            string            `json:"-"`
	Actor         Actor             `json:"-"`
	PreparedState json.RawMessage   `json:"prepared_state"`
	SourceIssues  []string          `json:"source_issues"`
	SourceEvent   int64             `json:"-"`
	SourceWriters map[string]string `json:"-"`
}

// preparedOperation can only be prepared by Intent or resumed from a durable
// operation. Request fields alone cannot be passed to a commit or refusal writer.
type preparedOperation struct {
	OperationInput
	state             WorkOperationReceipt
	decision          Decision
	workID            string
	compositionIssue  string
	reservationKind   string
	reservationAction string
	project           string
	existing          bool
}

// Decision is one of the three canonical mutations. Its private methods seal the
// set of decisions and keep preparation and commit dispatch inside this package:
// prepare is each decision's part of Intent, and commit its part of Commit.
type Decision interface {
	WithAuthority(Actor, []string, map[string]string, []WorkRegistration) Decision
	workIDs() []string
	prepare(*preparedOperation) (kind string, expected any, err error)
	commit(context.Context, pgx.Tx, preparedOperation) (WorkOperationReceipt, error)
}

// CanonicalSourceVersion names the public workflow and definition selected by a
// decision. Its name is also the public OpenAPI schema name.
type CanonicalSourceVersion struct {
	Issue      string `json:"issue"`
	Generation int64  `json:"generation"`
	Document   string `json:"document"`
	Version    int    `json:"version"`
}

// CanonicalAgreedCheck is one check a selection's participants agreed on: the issue it checks,
// the check's block id there, and the check's version, 1 or more. A selection's agreed checks are
// answered only to a reader who sees each one's issue (SelectionEntryFilter). Its name is also the
// public OpenAPI schema name.
type CanonicalAgreedCheck struct {
	Issue   string `json:"issue"`
	Check   string `json:"check"`
	Version int    `json:"version"`
}

// SelectionInput names a canonical composition workflow and its validated sources.
// Missing originals are registered only after the operation has every consent.
// AgreedVerification adds checks to those the composition's selection already holds; nil adds none.
type SelectionInput struct {
	Operation                   OperationInput           `json:"operation"`
	CompositionIssue            string                   `json:"composition_issue"`
	CompositionWorkID           string                   `json:"composition_work_id"`
	ExpectedCompositionRevision int64                    `json:"expected_composition_revision"`
	SelectedVersions            []CanonicalSourceVersion `json:"selected_versions"`
	SourceWorkIDs               []string                 `json:"source_work_ids"`
	Registrations               []WorkRegistration       `json:"registrations"`
	ExpectedManagementRevisions map[string]int64         `json:"expected_management_revisions"`
	AgreedVerification          []CanonicalAgreedCheck   `json:"agreed_verification"`
	Bindings                    []BindWorkInput          `json:"bindings"`
	Reservations                []ReservationInput       `json:"reservations"`
	Dispositions                []WorkDispositionRecord  `json:"dispositions"`
}

type ReservationInput struct {
	Operation        OperationInput `json:"operation"`
	WorkID           string         `json:"work_id"`
	Kind             string         `json:"kind"`
	Action           string         `json:"action"`
	ExpectedRevision int64          `json:"expected_revision"`
	HolderSession    string         `json:"holder_session"`
	HolderClaim      string         `json:"holder_claim"`
	HolderClaimIssue string         `json:"holder_claim_issue"`
	Allocation       string         `json:"allocation"`
	StepRef          string         `json:"step_ref"`
}

// TransitionInput is a prepared change of a bound work, each change one it names: a handover to
// the manager it names, ParentChange and AllocationChange. A transition that names no change of
// a field keeps the field's stored value, so a handover changes the manager alone. The exact
// prepared source state and the consents are kept on its operation. Dispositions are prepared
// here and committed only by a selection.
type TransitionInput struct {
	Operation                   OperationInput             `json:"operation"`
	WorkID                      string                     `json:"work_id"`
	ExpectedManagementRevision  int64                      `json:"expected_management_revision"`
	CompositionIssue            string                     `json:"composition_issue"`
	ExpectedCompositionRevision *int64                     `json:"expected_composition_revision"`
	ManagerSession              string                     `json:"manager_session"`
	ManagerClaim                string                     `json:"manager_claim"`
	ManagerClaimIssue           string                     `json:"manager_claim_issue"`
	ParentChange                *CanonicalParentChange     `json:"parent_change"`
	AllocationChange            *CanonicalAllocationChange `json:"allocation_change"`
	Disposition                 *WorkDispositionRecord     `json:"disposition"`
	ExpectedManagementRevisions map[string]int64           `json:"expected_management_revisions"`
}

// CanonicalParentChange moves a bound work from the containing workflow it names as current,
// ExpectedContainingWorkflowID (nil for none): a ParentReparent into ContainingWorkflowID, or a
// ParentDetach out of it, which names no new one. Its name is also the public OpenAPI schema name.
type CanonicalParentChange struct {
	Kind                         string  `json:"kind" enum:"reparent,detach"`
	ExpectedContainingWorkflowID *string `json:"expected_containing_workflow_id"`
	ContainingWorkflowID         *string `json:"containing_workflow_id"`
}

// CanonicalAllocationChange replaces a bound work's assigned allocation, from the one it names as
// current. Its name is also the public OpenAPI schema name.
type CanonicalAllocationChange struct {
	ExpectedAssignedAllocation string `json:"expected_assigned_allocation"`
	AssignedAllocation         string `json:"assigned_allocation"`
}
