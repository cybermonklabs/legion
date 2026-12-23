package workflowstore

import (
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	KindStep        = "step"
	KindPlan        = "plan"
	KindAttestation = "attestation"
	KindIssue       = "issue"
	KindHandoff     = "handoff"
)

const RoleAcceptance = "acceptance"

const KindValue = "value"

const (
	RelationPartOf  = "part_of"
	RelationReports = "reports"
)

const (
	VisibilityProject = "project"
	StateLive         = "live"
)

const NoEvent int64 = 0

const (
	StepKindStep  = contracts.StepKindStep
	StepKindRetro = contracts.StepKindRetro
	StepKindMerge = contracts.StepKindMerge
)

const (
	ResultPassed  = contracts.StepResultPassed
	ResultFailed  = contracts.StepResultFailed
	ResultStopped = contracts.StepResultStopped
)

const (
	AttributeIssue        = "issue"
	AttributeProject      = "project"
	AttributeGeneration   = "generation"
	AttributeTask         = "task"
	AttributeStep         = "step"
	AttributeKind         = "kind"
	AttributeRole         = "role"
	AttributeType         = "type"
	AttributeAgent        = "agent"
	AttributeSession      = "session"
	AttributeModel        = "model"
	AttributeSetModel     = "set_model"
	AttributeProfile      = "profile"
	AttributeAnswers      = "answers"
	AttributeStartedAt    = "started_at"
	AttributeEndedAt      = "ended_at"
	AttributeResult       = "result"
	AttributeReturnedTo   = "returned_to"
	AttributeReport       = "report"
	AttributeRating       = "rating"
	AttributeRatingReason = "rating_reason"
	AttributeExperiment   = "experiment"
	AttributeVariant      = "variant"
	AttributeStartCommit  = "start_commit"
	AttributeEndCommit    = "end_commit"
	AttributeFixCheck     = "fix_check"
	AttributeRepo         = "repo"
	AttributePullRequest  = "pull_request"
)

const (
	AttributeSource     = "source"
	AttributeArtifactID = "artifact_id"
	AttributeVersion    = "version"
	AttributeTasks      = "tasks"
)

func RecordFields(set []string) []string {
	return slices.DeleteFunc(slices.Clone(set), func(name string) bool { return name == AttributeProject })
}

const (
	PlanSourceDefault = "default"
	PlanSourceOwner   = "owner"
)

var (
	ErrStepInput        = errors.New("step input")
	ErrStepUnmade       = errors.New("no step of this id, and the write does not name its identity")
	ErrStepOtherIssue   = errors.New("the step is a step of another issue")
	ErrStepOtherWriter  = errors.New("the step is a record another writer made")
	ErrAttestationInput = errors.New("attestation input")
	ErrPlanInput        = errors.New("plan input")
	ErrPlanOtherIssue   = errors.New("the plan is a plan of another issue")
)

type Step struct {
	ID, Issue, Project, Task, Kind, Role, Type, Agent, Session, Model, SetModel, Profile, Result, Report string
	StartCommit, EndCommit, FixCheck                                                                     string
	Generation                                                                                           int64
	Place                                                                                                int
	ReturnedTo                                                                                           *int
	Rating                                                                                               *StepRating
	Experiment                                                                                           *StepExperiment
	PullRequest                                                                                          *StepPullRequest
	Answers                                                                                              *[]StepAnswer
	StartedAt, EndedAt                                                                                   *time.Time
	MadeAt                                                                                               time.Time
	MadeBy                                                                                               model.Actor
}

type StepAnswer struct {
	Model string `json:"model"`
	Calls int64  `json:"calls"`
}

type StepRating struct {
	Rating int
	Reason string
}

type StepExperiment struct {
	Experiment string
	Variant    string
}

type StepPullRequest struct {
	Repo   string
	Number int
}

type StepWrite struct {
	ID, Issue                                                                                 string
	Project, Task, Kind, Role, Type, Agent, Session, Model, SetModel, Profile, Result, Report *string
	StartCommit, EndCommit, FixCheck                                                          *string
	Generation                                                                                *int64
	Place, ReturnedTo                                                                         *int
	Rating                                                                                    *StepRating
	Experiment                                                                                *StepExperiment
	PullRequest                                                                               *StepPullRequest
	Answers                                                                                   *[]StepAnswer
	StartedAt, EndedAt                                                                        *time.Time
}

type StepRead struct {
	Step
	Attempt int
}

type PlanTask struct {
	ID        string          `json:"id"`
	BlockID   string          `json:"block_id,omitempty"`
	Steps     []string        `json:"steps"`
	Needs     *[]string       `json:"needs,omitempty"`
	Attesters *[]PlanAttester `json:"attesters,omitempty"`
}

type PlanAttester = model.PlanAttester

type Plan struct {
	ID, Issue, Project, Source string
	Generation                 int64
	Document                   *PlanDocument
	Tasks                      []PlanTask
}

type PlanDocument struct {
	ArtifactID string
	Version    int
}

type PlanWrite struct {
	ID, Issue       string
	Project, Source *string
	Generation      *int64
	Document        PlanDocument
	Tasks           []PlanTask
}

type IssuePlan struct {
	Issue, Title       string
	ClosedAt           time.Time
	Plan               *Plan
	Ratings            []Rating
	StartedAt, EndedAt *time.Time
	FailedSteps        int
	Experiment         *StepExperiment
	SetModelSteps      SetModelSteps
	Fixes              int
}

type SetModelSteps struct {
	On, Off, Unknown int
}

type Rating struct {
	Rating  int
	Reason  string
	StepID  string
	EndedAt *time.Time
}

type Window struct {
	Since, Until *time.Time
}

type PlansFilter struct {
	PlannedOrRated bool
	Limit          int
}

type PlansRead struct {
	Issues               []IssuePlan
	Total, FinishedTotal int
}
