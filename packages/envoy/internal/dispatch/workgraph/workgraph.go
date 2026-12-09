// Package workgraph writes canonical work and its unique lookup projections in the
// caller's transaction. Callers authenticate the actor, check source access and
// resolve recorded source writers under the owner locks. Holder liveness supplies
// no consent. Callers lock every event owner in canonical order before appending
// any event, and roll back a transaction when a writer fails. No writer opens a
// transaction or calls another service. Workflow plans and task progress remain
// workflowstore's concern.
package workgraph

import (
	"encoding/json"
	"errors"
	"time"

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
)

// The Go sets of the closed words each canonical table's CHECK constraint holds its column to
// (migration 20261209063000).
var (
	// WorkKinds are the kinds of canonical work: canonical_works.kind, which EnsureWork checks.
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
// not projects inferred from a body or a same-spelled role.
type Actor struct {
	Login   string           `json:"-"`
	Session string           `json:"-"`
	Claims  []ClaimReference `json:"-"`
	Sources []string         `json:"-"`
}

// ClaimReference is an opaque source-issued reference qualified by its public
// owner issue. A role name or a role-holder publication cannot establish it.
type ClaimReference struct {
	Issue     string
	Reference string
}

// Work identifies original work independently of its current parent or manager.
// The records below decode the JSON that Postgres builds from their rows, and the
// API answers each one as the model record with the same fields and JSON names.
type Work struct {
	WorkID             string    `json:"work_id"`
	Kind               string    `json:"kind"`
	OriginProject      string    `json:"origin_project"`
	OriginIssue        string    `json:"origin_issue"`
	OriginBlock        string    `json:"origin_block"`
	OriginGeneration   int64     `json:"origin_generation"`
	DefinitionDocument string    `json:"definition_document"`
	DefinitionVersion  int       `json:"definition_version"`
	CreatedAt          time.Time `json:"created_at"`
}

type Binding struct {
	BindingID            string    `json:"binding_id"`
	WorkID               string    `json:"work_id"`
	ViewIssue            string    `json:"view_issue"`
	ContainingWorkflowID *string   `json:"containing_workflow_id"`
	DefinitionDocument   string    `json:"definition_document"`
	DefinitionVersion    int       `json:"definition_version"`
	SourceWriter         string    `json:"source_writer"`
	ManagerSession       string    `json:"manager_session"`
	ManagerClaim         string    `json:"manager_claim"`
	ManagerClaimIssue    string    `json:"manager_claim_issue"`
	ManagementRevision   int64     `json:"management_revision"`
	AssignedAllocation   string    `json:"assigned_allocation"`
	Active               bool      `json:"active"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

type Reservation struct {
	ReservationID    string    `json:"reservation_id"`
	WorkID           string    `json:"work_id"`
	Kind             string    `json:"kind"`
	HolderSession    string    `json:"holder_session"`
	HolderClaim      string    `json:"holder_claim"`
	HolderClaimIssue string    `json:"holder_claim_issue"`
	Allocation       string    `json:"allocation"`
	Revision         int64     `json:"revision"`
	StepRef          string    `json:"step_ref"`
	State            string    `json:"state"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// Selection keeps the source-version vector and agreed checks as public
// coordinate JSON. Neither vector contains private task or workflow handles.
type Selection struct {
	CompositionIssue    string          `json:"composition_issue"`
	CompositionWorkID   string          `json:"composition_work_id"`
	CompositionRevision int64           `json:"composition_revision"`
	SelectedVersions    json.RawMessage `json:"selected_versions"`
	AgreedVerification  json.RawMessage `json:"agreed_verification"`
	Dispositions        []Disposition   `json:"dispositions"`
	OperationID         string          `json:"operation_id"`
	UpdatedAt           time.Time       `json:"updated_at"`
}

type Disposition struct {
	WorkID            string          `json:"work_id"`
	SelectionIssue    string          `json:"selection_issue"`
	SelectionRevision int64           `json:"selection_revision"`
	Kind              string          `json:"kind"`
	Reason            string          `json:"reason"`
	ArchivalRefs      json.RawMessage `json:"archival_refs"`
	DestinationWorkID *string         `json:"destination_work_id"`
	CommittedAt       time.Time       `json:"committed_at"`
}

type MergeInclusion struct {
	InclusionID       string          `json:"inclusion_id"`
	WorkID            string          `json:"work_id"`
	Repository        string          `json:"repository"`
	SourceHeads       json.RawMessage `json:"source_heads"`
	PullRequestNumber int             `json:"pull_request_number"`
	MergeCommit       string          `json:"merge_commit"`
	RecordedAt        time.Time       `json:"recorded_at"`
}

type IssueWork struct {
	Works           []Work           `json:"works"`
	Bindings        []Binding        `json:"bindings"`
	Reservations    []Reservation    `json:"reservations"`
	Selection       *Selection       `json:"selection"`
	Dispositions    []Disposition    `json:"dispositions"`
	MergeInclusions []MergeInclusion `json:"merge_inclusions"`
}

// Dependency is an original's current control state, read in one snapshot.
type Dependency struct {
	Work         Work          `json:"work"`
	Binding      *Binding      `json:"binding"`
	Reservations []Reservation `json:"reservations"`
}

// Consent names one exact participant in a prepared operation. The server
// records acknowledgements only from credentials that prove this session and claim.
type Consent struct {
	WorkID     string `json:"work_id"`
	Kind       string `json:"kind"`
	Session    string `json:"session"`
	Claim      string `json:"claim"`
	ClaimIssue string `json:"claim_issue"`
	Revision   int64  `json:"revision"`
}

// Operation is a durable decision, including its exact public result.
// A pending transition has not activated its prepared disposition.
type Operation struct {
	OperationID       string          `json:"operation_id"`
	ActorLogin        string          `json:"actor_login"`
	ActorSession      string          `json:"actor_session"`
	OperationKind     string          `json:"operation_kind"`
	PayloadSHA256     string          `json:"payload_sha256"`
	ExpectedRevisions json.RawMessage `json:"expected_revisions"`
	PreparedState     json.RawMessage `json:"prepared_state"`
	Intent            json.RawMessage `json:"intent"`
	WorkIDs           []string        `json:"work_ids"`
	ScopeIssues       []string        `json:"scope_issues"`
	Required          []Consent       `json:"required"`
	Acknowledgements  []Consent       `json:"acknowledgements"`
	Status            string          `json:"status"`
	HTTPStatus        int             `json:"http_status"`
	ErrorCode         string          `json:"error_code"`
	Receipt           json.RawMessage `json:"receipt"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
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
func (registration WorkRegistration) Work() Work {
	return Work{WorkID: registration.WorkID, Kind: registration.Kind, OriginProject: registration.OriginProject,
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

	payloadSHA256     string
	intent            json.RawMessage
	workIDs           []string
	scopeIssues       []string
	expected          json.RawMessage
	required          []Consent
	acknowledgements  []Consent
	workID            string
	compositionIssue  string
	reservationKind   string
	reservationAction string
	project           string
	existing          bool
}

// SelectionInput names a canonical composition workflow and its validated sources.
// Missing originals are registered only after the operation has every consent.
type SelectionInput struct {
	Operation                   OperationInput     `json:"operation"`
	CompositionIssue            string             `json:"composition_issue"`
	CompositionWorkID           string             `json:"composition_work_id"`
	ExpectedCompositionRevision int64              `json:"expected_composition_revision"`
	SelectedVersions            json.RawMessage    `json:"selected_versions"`
	SourceWorkIDs               []string           `json:"source_work_ids"`
	Registrations               []WorkRegistration `json:"registrations"`
	ExpectedManagementRevisions map[string]int64   `json:"expected_management_revisions"`
	AgreedVerification          json.RawMessage    `json:"agreed_verification"`
	Bindings                    []BindWorkInput    `json:"bindings"`
	Reservations                []ReservationInput `json:"reservations"`
	Dispositions                []Disposition      `json:"dispositions"`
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

// TransitionInput is a prepared change of management or parentage. The exact
// prepared source state and source/destination acknowledgements are kept on its
// operation. Dispositions are prepared here and committed only by CommitSelection.
type TransitionInput struct {
	Operation                   OperationInput   `json:"operation"`
	WorkID                      string           `json:"work_id"`
	ExpectedManagementRevision  int64            `json:"expected_management_revision"`
	CompositionIssue            string           `json:"composition_issue"`
	ExpectedCompositionRevision *int64           `json:"expected_composition_revision"`
	ManagerSession              string           `json:"manager_session"`
	ManagerClaim                string           `json:"manager_claim"`
	ManagerClaimIssue           string           `json:"manager_claim_issue"`
	ContainingWorkflowID        *string          `json:"containing_workflow_id"`
	AssignedAllocation          string           `json:"assigned_allocation"`
	Disposition                 *Disposition     `json:"disposition"`
	ExpectedManagementRevisions map[string]int64 `json:"expected_management_revisions"`
}
