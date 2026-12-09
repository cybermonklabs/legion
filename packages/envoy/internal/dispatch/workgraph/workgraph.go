// Package workgraph writes canonical work and its unique lookup projections in the
// caller's transaction. Callers authenticate the actor, check source access and resolve
// remote liveness before opening that transaction. A silent manager is still a holder.
// Callers lock every event owner in canonical order before appending any event, and
// roll back a transaction when a writer fails. No writer opens a transaction or calls
// another service. Workflow plans and task progress remain workflowstore's concern.
package workgraph

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	ProtocolVersion       = 1
	KindNode              = "canonical_work"
	KindWorkflow          = "workflow"
	KindTask              = "task"
	ReservationManagement = "management"
	ReservationExecution  = "execution"
	StateActive           = "active"
	StateConsumed         = "consumed"
	StateReleased         = "released"
)

var (
	ErrInvalidInput        = errors.New("invalid canonical work input")
	ErrNotFound            = errors.New("canonical work record not found")
	ErrRevisionConflict    = errors.New("canonical work revision conflict")
	ErrReservationConflict = errors.New("canonical work already has a live reservation")
	ErrBindingConflict     = errors.New("canonical work or view already has an active binding")
	ErrOperationConflict   = errors.New("canonical work operation key has another payload")
	ErrManagerLive         = errors.New("canonical work holder has not acknowledged handover")
	ErrUnauthorized        = errors.New("canonical work source authority required")
)

// Queryer is shared by a pool and a transaction.
type Queryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Actor is authenticated authority supplied by the caller, never decoded from a
// request body. Daemon means the credential proved the source project's daemon.
// Session and Claim identify the current manager or reservation holder exactly.
type Actor struct {
	Login   string
	Session string
	Claim   string
	Project string
	Daemon  bool
}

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
	ManagementRevision   int64     `json:"management_revision"`
	AssignedAllocation   string    `json:"assigned_allocation"`
	Active               bool      `json:"active"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

type Reservation struct {
	ReservationID  string    `json:"reservation_id"`
	WorkID         string    `json:"work_id"`
	Kind           string    `json:"kind"`
	HolderSession  string    `json:"holder_session"`
	HolderClaim    string    `json:"holder_claim"`
	Allocation     string    `json:"allocation"`
	Revision       int64     `json:"revision"`
	StepRef        string    `json:"step_ref"`
	State          string    `json:"state"`
	AcknowledgedBy string    `json:"acknowledged_by"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type Selection struct {
	CompositionIssue    string          `json:"composition_issue"`
	CompositionWorkID   string          `json:"composition_work_id"`
	CompositionRevision int64           `json:"composition_revision"`
	SelectedVersions    json.RawMessage `json:"selected_versions"`
	AgreedVerification  json.RawMessage `json:"agreed_verification"`
	Dispositions        json.RawMessage `json:"dispositions"`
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

// Operation retains a keyed decision beyond an HTTP idempotency key's lifetime.
// Receipt is public result JSON, not an internal task or run handle.
type Operation struct {
	OperationID       string          `json:"operation_id"`
	ActorLogin        string          `json:"actor_login"`
	ActorSession      string          `json:"actor_session"`
	OperationKind     string          `json:"operation_kind"`
	PayloadSHA256     string          `json:"payload_sha256"`
	ExpectedRevisions json.RawMessage `json:"expected_revisions"`
	PreparedState     json.RawMessage `json:"prepared_state"`
	Acknowledgements  []string        `json:"acknowledgements"`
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
	Actor              Actor
	SourceEvent        int64
}

type BindWorkInput struct {
	BindingID            string
	WorkID               string
	ViewIssue            string
	ContainingWorkflowID *string
	DefinitionDocument   string
	DefinitionVersion    int
	SourceWriter         string
	ManagerSession       string
	ManagerClaim         string
	AssignedAllocation   string
	Actor                Actor
	SourceEvent          int64
}

type OperationInput struct {
	ID               string
	Actor            Actor
	PayloadSHA256    string
	PreparedState    json.RawMessage
	Acknowledgements []string
	SourceEvent      int64
}

// SelectionInput names the existing canonical composition workflow. The caller
// resolves CompositionWorkID from its public source coordinates before this write.
type SelectionInput struct {
	Operation                   OperationInput
	CompositionIssue            string
	CompositionWorkID           string
	ExpectedCompositionRevision int64
	SelectedVersions            json.RawMessage
	ExpectedManagementRevisions map[string]int64
	AgreedVerification          json.RawMessage
	Bindings                    []BindWorkInput
	Reservations                []ReservationInput
	Dispositions                []Disposition
}

type ReservationInput struct {
	Operation        OperationInput
	WorkID           string
	Kind             string
	Action           string
	ExpectedRevision int64
	HolderSession    string
	HolderClaim      string
	Allocation       string
	StepRef          string
}

// TransitionInput is a prepared change of management or parentage. The exact
// prepared source state and source/destination acknowledgements are kept on its
// operation. Dispositions are prepared here and committed only by CommitSelection.
type TransitionInput struct {
	Operation                   OperationInput
	WorkID                      string
	ExpectedManagementRevision  int64
	CompositionIssue            string
	ExpectedCompositionRevision *int64
	ManagerSession              string
	ManagerClaim                string
	ContainingWorkflowID        *string
	AssignedAllocation          string
	Disposition                 *Disposition
}
