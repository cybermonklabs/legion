package workgraph

import (
	"encoding/json"
	"time"
)

// WorkCapability is the server's canonical-work protocol and entry setting.
type WorkCapability struct {
	ProtocolVersion int  `json:"protocol_version"`
	Enabled         bool `json:"enabled"`
}

// WorkRecord identifies original work independently of its current parent or manager.
type WorkRecord struct {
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

type WorkBindingRecord struct {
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

type WorkReservationRecord struct {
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

// WorkSelectionRecord is a composition issue's selection at its revision: the source versions it
// selected and the agreed checks every selection of it has added. Neither holds private task or
// workflow handles.
type WorkSelectionRecord struct {
	CompositionIssue    string                   `json:"composition_issue"`
	CompositionWorkID   string                   `json:"composition_work_id"`
	CompositionRevision int64                    `json:"composition_revision"`
	SelectedVersions    []CanonicalSourceVersion `json:"selected_versions"`
	AgreedVerification  []CanonicalAgreedCheck   `json:"agreed_verification"`
	Dispositions        []WorkDispositionRecord  `json:"dispositions"`
	OperationID         string                   `json:"operation_id"`
	UpdatedAt           time.Time                `json:"updated_at"`
}

// The members of a selection's stored JSON that hold the entries SelectionEntryFilter judges: the
// agreed checks and the dispositions, each tagged so on SelectionInput and on WorkSelectionRecord.
// The filter reads these members of the stored JSON by name, not through those types, so each must
// equal its fields' JSON tag.
const (
	agreedVerificationMember = "agreed_verification"
	dispositionsMember       = "dispositions"
)

type WorkDispositionRecord struct {
	WorkID            string          `json:"work_id"`
	SelectionIssue    string          `json:"selection_issue"`
	SelectionRevision int64           `json:"selection_revision"`
	Kind              string          `json:"kind"`
	Reason            string          `json:"reason"`
	ArchivalRefs      json.RawMessage `json:"archival_refs"`
	DestinationWorkID *string         `json:"destination_work_id"`
	CommittedAt       time.Time       `json:"committed_at"`
}

type WorkMergeInclusionRecord struct {
	InclusionID       string          `json:"inclusion_id"`
	WorkID            string          `json:"work_id"`
	Repository        string          `json:"repository"`
	SourceHeads       json.RawMessage `json:"source_heads"`
	PullRequestNumber int             `json:"pull_request_number"`
	MergeCommit       string          `json:"merge_commit"`
	RecordedAt        time.Time       `json:"recorded_at"`
}

type IssueWorkView struct {
	Works           []WorkRecord               `json:"works"`
	Bindings        []WorkBindingRecord        `json:"bindings"`
	Reservations    []WorkReservationRecord    `json:"reservations"`
	Selection       *WorkSelectionRecord       `json:"selection"`
	Dispositions    []WorkDispositionRecord    `json:"dispositions"`
	MergeInclusions []WorkMergeInclusionRecord `json:"merge_inclusions"`
}

// WorkConsent names one exact participant in a prepared operation. The server
// records acknowledgements only from credentials that prove this session and claim.
type WorkConsent struct {
	WorkID     string `json:"work_id"`
	Kind       string `json:"kind"`
	Session    string `json:"session"`
	Claim      string `json:"claim"`
	ClaimIssue string `json:"claim_issue"`
	Revision   int64  `json:"revision"`
}

// WorkOperationReceipt is a durable decision, including its public result. An answer of it leaves
// out the entries its reader cannot see (SelectionEntryFilter). A pending transition has not
// activated its prepared disposition.
type WorkOperationReceipt struct {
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
	Required          []WorkConsent   `json:"required"`
	Acknowledgements  []WorkConsent   `json:"acknowledgements"`
	Status            string          `json:"status"`
	HTTPStatus        int             `json:"http_status"`
	ErrorCode         string          `json:"error_code"`
	Receipt           json.RawMessage `json:"receipt"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
}
