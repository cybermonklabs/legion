// Package workflowstore is the one place in the tree that writes `workflow_nodes` and
// `workflow_tuples`: the record of each run of each step of an issue's workflow, and the plan each
// run of the issue ran from. A run is one node of kind KindStep and a plan one node of kind
// KindPlan, each part of its issue by one `part_of` relation; each of its fields is an attribute,
// stated by one value tuple and held on the node row, which is the projection of its tuples
// (store/migrations/20261116235202_workflow_nodes.up.sql). Nothing here updates a tuple and
// nothing deletes one.
//
// The Legion daemon writes a run twice, at its start and at its end, under one id, and the two
// writes can arrive in either order, or more than once; the rating of a retro is a third write of
// the retro's run, in any order with the other two, and the commits a run started and ended at,
// with the check a fix run fixes, are one more, in any order with the others. For an issue a draw
// put in an experiment's group, it also writes the run's identity with the experiment and the
// variant after each of the run's own writes, in any order with them too. It writes a run's plan
// under one id too, when the work starts and again at each later version of the owner's plan that
// Legion takes. So a write never refuses for its order, and makes the node when none exists. A
// run's write sets each field the node does not hold yet, but returned_to, which only the write
// that sets the result sets, and leaves each field it holds (PutStep); it sets the experiment and
// the variant together or neither. A plan's source, document, version and tasks are one fact.
// A higher version replaces it whole. The same version of the same source and document can fill
// missing block IDs or attesters without replacing recorded fields (PutPlan). The reads
// of an issue answer each run with its attempt, which no write stores (IssueSteps), and the plan of
// its newest run (NewestPlan); the read of a project (ProjectPlans) answers each of its finished
// issues with its plan, its ratings, its time, its count of failed steps, its count of fixes, and
// the experiment and the variant the step records of its newest run name, nil where they name
// none. That read also counts each issue's runs against their set model. A run's write that
// appends a tuple signals its issue on RunsChannel at its commit, and IssueRunsRevision counts the
// tuples of an issue's runs, which each such commit raises.
//
// A run of role acceptance has a second writer beside the daemon: the issue's assignee, or a
// session acting with the assignee's person-scoped token, records an acceptance under an id of its
// own, and may write only a run it made itself (PutOwnAcceptance). Each run answers the actor that
// made it (Step.MadeBy), which tells the two apart.
//
// An attestation that names a pull request uses a distinct node kind so an older reader cannot
// mistake it for an unnamed verdict. Per-run nodes keep each source's corrections and give the
// verification writer a node change even when that source's newest attestation stays unchanged.
//
// This package and prioritystore use graphstore's vocabulary. Their table columns match
// the corresponding columns in graph_nodes and graph_tuples.
package workflowstore

import (
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The workflow node kinds and the kinds their relations reach.
const (
	KindStep                   = "step"
	KindPlan                   = "plan"
	KindAttestation            = "attestation"
	KindPullRequestAttestation = "pull_request_attestation"
	KindAttestationRun         = "attestation_run"
	KindIssue                  = "issue"
	KindHandoff                = "handoff"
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
	// ErrStepInput is a value outside its form, a write that would make a node and does not name
	// the step's identity (its task, kind, step, role and generation), or a type, a rating or a
	// fix_check that the kind the write names or the kind the node holds does not take
	// (typeOfKind, ratingOfKind, fixCheckOfKind). The error's text names the field and the rule.
	ErrStepInput = errors.New("step input")
	// ErrStepUnmade is the second case of ErrStepInput, a write of an id no node holds that does
	// not name the step's identity, so it makes none: errors.Is answers both for it.
	ErrStepUnmade = errors.New("no step of this id, and the write does not name its identity")
	// ErrStepOtherIssue is a write of an id whose node is part of another issue.
	ErrStepOtherIssue = errors.New("the step is a step of another issue")
	// ErrStepOtherWriter is a write that may touch only a run its own writer made
	// (PutOwnAcceptance), of an id whose node another writer made.
	ErrStepOtherWriter = errors.New("the step is a record another writer made")
	// ErrAttestationInput is an attestation's value outside its form, or a write that leaves out a
	// field every attestation write names. The error's text names the field and the rule.
	ErrAttestationInput = errors.New("attestation input")
	// ErrPlanInput is a plan's value outside its form, or a plan write that does not name its
	// generation, its source and its tasks. The error's text names the field and the rule.
	ErrPlanInput = errors.New("plan input")
	// ErrPlanOtherIssue is a plan write of an id whose node is part of another issue.
	ErrPlanOtherIssue = errors.New("the plan is a plan of another issue")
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
	ID      string   `json:"id"`
	BlockID string   `json:"block_id,omitempty"`
	Steps   []string `json:"steps"`
	// Needs are the tasks of the plan this task needs, each by its id, as the daemon resolved
	// them when it took the plan; [] for a task that needs none, and nil where the write carried
	// no needs (a daemon of the release before), which stores no member and reads as not recorded.
	// A Dispatch of the release before ignores the member, so a node it stored reads the same.
	Needs *[]string `json:"needs,omitempty"`
	// Attesters are the steps of the plan whose attested inputs hold this task, each its task and
	// its place in that task, as the daemon's engine computes them when it takes the plan; [] for a
	// task the plan requires no attestation of, and nil where the daemon does not record
	// attesters. A reader that needs attesters must not treat an omitted list as none required.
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
