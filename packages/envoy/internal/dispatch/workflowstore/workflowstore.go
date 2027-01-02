// Package workflowstore is the one place in the tree that writes `workflow_nodes` and
// `workflow_tuples`: an issue's steps, plans and milestones. A run is one node of kind KindStep,
// a Legion plan one node of kind KindPlan, a claim plan one node of kind graphstore.KindClaimPlan,
// and a milestone one node of kind KindMilestone. A `part_of` relation places each node under its
// issue. Each field is an attribute, stated by one value tuple and held on the node row, which
// is the projection of its tuples. Nothing here updates or deletes a tuple.
// A run that the daemon makes of a task of a task-form plan has no node
// unless the daemon imported it: an attempt of the task holds it, with its starts and its reports.
// IssuesRuns answers the runs of an issue whichever form holds them.
//
// The Legion daemon writes a run twice, at its start and at its end, under one id, and the two
// writes can arrive in either order, or more than once; the rating of a retro is a third write of
// the retro's run, in any order with the other two, and the commits a run started and ended at,
// with the check a fix run fixes, are one more, in any order with the others. For an issue a draw
// put in an experiment's group, it also writes the run's identity with the experiment and the
// variant after each of the run's own writes, in any order with them too. It writes a run's plan
// under one id too, when the work starts and again at each later version of the owner's plan that
// Legion takes. So a write makes the node when none exists and never refuses for its order, but
// for an edit of a plan's text: it names the version it edits, and is refused ErrTaskStale where
// the plan holds another. A run's write sets each field the node does not hold yet, but
// returned_to, which only the write that sets the result sets, and leaves each field it holds
// (PutStep); it sets the experiment and the variant together or neither. A plan's source,
// document, version and tasks are one fact.
// A higher version replaces it whole. The same version of the same source and document can fill
// missing block IDs or attesters without replacing recorded fields (PutPlan). The reads
// of an issue answer each run with its number, which no write stores (IssuesRuns), and the plan of
// its newest run (NewestPlan); the read of a project (ProjectPlans) answers each of its finished
// issues with its plan, its ratings, its time, its count of failed steps, its count of fixes, and
// the experiment and the variant the step records of its newest run name, nil where they name
// none. That read also counts each issue's runs against their set model. PlansOfIssues answers the
// same of the issues it is given by key. A node's write that appends a tuple signals its issue on
// RunsChannel at its commit, and a write of an attempt's run appends an event of its issue, so
// IssueRunsRevision rises with each such commit.
//
// People and sessions write milestones through the issue API. The store dates each write
// and removal so IssueMilestones can read the milestones at an earlier time.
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
// For task-form plans this package owns task custody, launch authorization,
// report standing, failure rounds and evidence of delivery. A caller holds the
// issue lock across a write's read and transition; history never grants custody.
//
// This package and prioritystore use graphstore's vocabulary. Their table columns match
// the corresponding columns in graph_nodes and graph_tuples.
package workflowstore

import (
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The workflow node kinds and the kinds their relations reach.
const (
	KindStep                   = graphstore.KindStep
	KindPlan                   = graphstore.KindPlan
	KindMilestone              = graphstore.KindMilestone
	KindAttestation            = graphstore.KindAttestation
	KindPullRequestAttestation = graphstore.KindPullRequestAttestation
	KindAttestationRun         = graphstore.KindAttestationRun
	KindIssue                  = "issue"
	KindHandoff                = "handoff"
)

// RoleAcceptance is the role of a run that accepts a task's work: the daemon's run of the
// architect's acceptance, and an acceptance the issue's assignee records (PutOwnAcceptance).
const RoleAcceptance = "acceptance"

// KindValue is the to_kind of an attribute tuple (tuple.toKind): its to_id (tuple.toID) holds the
// value itself rather than an address.
const KindValue = "value"

// The two relations a node states. RelationPartOf is written once, by the write that makes the
// node, to the issue; RelationReports is written once, by the write that sets a run's report, to
// the handoff the ending role's completion named.
const (
	RelationPartOf  = "part_of"
	RelationReports = "reports"
)

// Visibility and state, the two base attributes every node carries. A run and a plan are visible
// to every reader of their project, and no write ends one: a run that ended keeps its node.
const (
	VisibilityProject = "project"
	StateLive         = "live"
)

// NoEvent is the source_event of every row this store writes. A route writes the store directly:
// the daemon writes steps and plans, and people and sessions write milestones. The route appends
// the record's event in the same transaction. Dispatch event ids start above zero.
const NoEvent int64 = 0

// The three kinds of a run. StepKindStep is a step a plan names, at its place from 1; the retro and
// the merge are acts of Legion that no plan names, so their place is 0 and their kind tells them
// apart. Each is the one word contracts gives it, which the Legion daemon reads too.
const (
	StepKindStep  = contracts.StepKindStep
	StepKindRetro = contracts.StepKindRetro
	StepKindMerge = contracts.StepKindMerge
)

// The three results of a run that ended, each the word contracts gives it. A run that still runs
// has none.
const (
	ResultPassed  = contracts.StepResultPassed
	ResultFailed  = contracts.StepResultFailed
	ResultStopped = contracts.StepResultStopped
)

// The attributes of a step, each the name of its value tuples and of its key in the node row's
// `attributes`. A retro's run alone also holds AttributeRating and AttributeRatingReason: the
// rating, 1 to 5, the agent that did the retro gave the plan the issue ran, and its reason. A run of
// an issue that a draw put in an experiment also holds AttributeExperiment and AttributeVariant:
// the experiment and the variant drawn. A run's end states AttributeSetModel, the model its role
// set its agent to. It also states AttributeAnswers, each model that answered the agent during the
// run with its count of calls, and AttributeProfile, the role profile the launch of its agent ran
// (Legion's `legacy` or `rebuilt`): a run a Legion daemon before the profile ended holds none, and
// reads as none, never as a guess. The answers' value tuple holds them as JSON text, as a plan's
// tasks are held. A run may hold AttributeStartCommit and AttributeEndCommit, the commits its
// task's head was at when it started and when it ended, and a fix, a run of kind step that fixes a
// CI check failed at that head, holds AttributeFixCheck, the block id of that check in the issue's
// Verification document. A run may hold AttributeRepo and AttributePullRequest, the repository and
// the number of the pull request it worked on, both or neither.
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
	AttributeStartOrdinal = "start_ordinal"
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

// The attributes of a plan beside its issue, its project and its generation: its source, the
// owner's document and version it was read from (both empty for the source default, whose version
// 0 an owner's later version replaces), and its tasks, whose value tuple holds them as JSON text.
const (
	AttributeSource              = "source"
	AttributeArtifactID          = "artifact_id"
	AttributeVersion             = "version"
	AttributeTasks               = "tasks"
	AttributePlanGroup           = "plan_group"
	attributePlanTextEditReceipt = "text_edit_receipt"
)

// RecordFields are the names of set, the attributes PutStep or PutPlan answers it set, that its
// record carries, each the JSON name of a field of model.StepRecord or model.PlanRecord: every one
// but the project, start ordinal and internal plan text edit receipt.
func RecordFields(set []string) []string {
	return slices.DeleteFunc(slices.Clone(set), func(name string) bool {
		return name == AttributeProject || name == AttributeStartOrdinal || name == attributePlanTextEditReceipt
	})
}

// The two sources of a plan: the owner's document, or the plan the Legion daemon selects itself:
// the project's default steps or, for an owner-alone issue, its owner's implementer and acceptance
// tasks, or, for one opened from a pull request, only its owner's acceptance, which merges that
// pull request.
const (
	PlanSourceDefault = "default"
	PlanSourceOwner   = "owner"
)

// The refusals a caller maps to an answer of its own. They are the only ones, and one case of the
// first a caller may answer apart: a write is never refused for its order or for stating again a
// field the node already holds.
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
	// (PutOwnAcceptance), of an id whose node another writer made, or a write that would make the
	// node of an attempt, by any writer but the daemon of the project that runs the attempt.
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

// Step is one run of one step, as its node holds it. Place is the step's place in its task, the
// attribute `step`: from 1 for kind step, 0 for a retro and a merge; it is not named Step, which
// StepRead's embedded Step would shadow. A text field the node does not hold reads "", Place 0,
// and a time, ReturnedTo, Rating or Experiment nil; a ReturnedTo of 0 is place 0 (StepWrite).
// Answers is nil where the node holds none, and an empty list is a run whose agent made no call.
// StartCommit and EndCommit are the commits the task's head was at when the run started and when it
// ended, and FixCheck is the block id of the CI check a fix run fixes. PullRequest is the pull
// request the run worked on, nil where the node holds none. MadeBy is the actor whose write made
// the node (workflow_nodes.made_by): a legion-daemon session for a run the daemon recorded, and a
// person, with the session it acted through, for an acceptance the assignee recorded
// (PutOwnAcceptance).
// MadeAt is the first write's time (workflow_nodes.made_at); a retry does not move it.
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
	StartOrdinal                                                                                         *int64
}

// StepAnswer is one model that answered a run's agent, with its count of calls, 1 or more. Its
// JSON names are the ones the node row holds. It has the fields of model.StepAnswer and of the
// step write's body, which the routes convert between. So a field added to one alone fails the
// build rather than being dropped.
type StepAnswer = graphstore.StepAnswer

// StepRating is the rating the agent that did a retro gave the plan its issue ran, 1 to 5, with
// its reason: one value, so a rating is never held or written without its reason, nor a reason
// without its rating. A write's Reason "" states no reason, which the write refuses.
type StepRating struct {
	Rating int
	Reason string
}

// StepExperiment is the experiment a draw put a run's issue in and the variant it drew there: one
// value, so a run never holds or is written one without the other. Each is a name of 1 to 32
// characters of a-z, 0-9 and `-`, the daemon's rule for the names its settings declare.
type StepExperiment struct {
	Experiment string
	Variant    string
}

// StepPullRequest is the pull request a run worked on: its repository, owner/name as GitHub names
// it, and its number. They are one value, so a run never holds or is written a repository without
// its number, nor a number without its repository. A write's Repo "" or Number 0 states none of
// that half, which the write refuses. The Legion daemon names the pull request the run worked on
// from its step record.
type StepPullRequest struct {
	Repo   string
	Number int
}

// StepWrite is one write of a run: the id and the issue it writes, and each field it states, nil
// where it states nothing. An empty text states nothing either, so a write that knows no model
// leaves the model to a later write that knows it. ReturnedTo is the place a run returned its task
// to, and 0 is a place: the retro's and the merge's, which a place alone does not tell apart.
// Nothing moves back to the merge, the last phase, so a ReturnedTo of 0 is a return to the retro.
// Only a retro takes a Rating. Any run takes an Experiment and a PullRequest. Answers pointing to
// an empty list states a run whose agent made no call, which a nil Answers does not: it states
// nothing. A commit is a whole commit id (commitid.Valid), and only a run of kind step takes a
// FixCheck, which has the form of a block id.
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
	StartOrdinal                                                                              *int64
}

// StepRead is a run as the read of its issue answers it: its facts, and its attempt, the place of
// the run among the issue's runs of the same task, step and kind, from 1. Returned says that its
// work went back. Starts, TeamProject, PullRequests and Document are empty for a run that a step
// node alone holds: each start that a session took up, first to last; the project whose agents made
// it; each pull request that one of its starts with a session, or its report, names; and the plan
// document and version it ran on.
type StepRead struct {
	Step
	Attempt      int
	Starts       []RunStart
	TeamProject  string
	Returned     bool
	PullRequests []StepPullRequest
	Document     *report.StepPlanDocument

	recorded *StepPullRequest
}

// PlanTask is the saved task definition. A nil Needs or Attesters means the
// older daemon did not state it; an explicit empty list means none are required.
type PlanTask report.AttemptPlanTask

// PlanAttester is one step of a plan that attests a task's work: the attesting task and the place
// of the step in it, from 1. It is model.PlanAttester, the one type of the pair in the route's
// body, this store and the answer, so a task converts between the three whole.
type PlanAttester = model.PlanAttester

// Plan is the plan one run of an issue ran from, as its node holds it: its source, the owner's
// document (nil for the source default) and its tasks.
type Plan struct {
	ID, Issue, Project, Source string
	Group                      string
	Generation                 int64
	Document                   *PlanDocument
	TextEditBaseVersion        *int
	Tasks                      []PlanTask
}

// PlanDocument is the document an owner gave as an issue's plan: its artifact id and the version
// of it Legion took, one value, so a plan never holds or names a document without its version, nor
// a version without its document. A write's ArtifactID "" or Version 0 states none of that half,
// which an owner's plan refuses.
type PlanDocument struct {
	ArtifactID string
	Version    int
}

// PlanWrite is one write of a plan: the id and the issue it writes, and each field it states. A
// plan write names its generation, its source and its tasks, and an owner's plan its document; a
// Document left zero states none, as a default plan's does. The project is set once, never
// required.
// CancelAll permits an explicitly empty tasks list after the selector validates the cancellations.
// PassesOverOwner lets a default plan replace an owner's plan, as PutPlan says.
type PlanWrite struct {
	ID, Issue           string
	Group               string
	Project, Source     *string
	Generation          *int64
	Document            PlanDocument
	TextEditBaseVersion *int
	Tasks               []PlanTask
	CancelAll           bool
	PassesOverOwner     bool
}

// IssuePlan is one issue as the read of its project (ProjectPlans, finished issues alone) and the
// read by key (PlansOfIssues) answer it: its close, zero while it is open, its plan (the node of
// its newest run, nil where it has none), every selection its plan nodes recorded (Plans, newest first, each version as it was written), the rating of each
// retro of its runs (nil where no retro rated it; the route answers that as []), the earliest start
// and the latest end its runs hold (each nil where none holds one), its count of step nodes of kind
// step that failed (FailedSteps), its count of runs (Attempts: its step nodes and its task attempts,
// a run that both hold counted once), its count of those runs of kind step that failed (Failures: a
// run that both hold has the result that OverNode gives it), the experiment and the variant the step
// nodes of its newest run name (nil where they name none), and its count of fixes, the runs that
// name a fix_check. SetModelSteps counts its runs that name an agent against their set model.
type IssuePlan struct {
	Issue, Title       string
	ClosedAt           time.Time
	Plan               *Plan
	Plans              []Plan
	Ratings            []Rating
	StartedAt, EndedAt *time.Time
	FailedSteps        int
	Attempts, Failures int
	Experiment         *StepExperiment
	SetModelSteps      SetModelSteps
	Fixes              int
}

// SetModelSteps counts the runs of one issue that name an agent, each run in one count.
// On holds a run that names its set model, knows its answers and names no other model, an empty
// list included. Off holds a run that names its set model, knows its answers and names another
// model. Unknown holds every other run. It has the fields of model.SetModelSteps, which the route
// converts it to. So a field added to one alone fails the build rather than being dropped.
type SetModelSteps struct {
	On, Off, Unknown int
}

// Rating is the rating of one retro: the rating and its reason, the id of the retro's run and the
// moment it ended, nil where its end never arrived. It has the fields of model.PlanRating, which the
// route converts it to, so a field added to one alone fails the build rather than being dropped.
type Rating struct {
	Rating  int
	Reason  string
	StepID  string
	EndedAt *time.Time
}

// Window is a span of time, [Since, Until), each nil for no bound: ProjectPlans bounds the close of
// the issues it lists by it, and the API's window parser answers one for a route's two bounds. It
// is one value so a reader cannot take the two bounds in the wrong order. A bound need not be a
// whole microsecond: ProjectPlans rounds each up to the next one (store.MicrosecondCeiling), which
// keeps its meaning against a close PostgreSQL holds to the microsecond.
type Window struct {
	Since, Until *time.Time
}

// PlansFilter narrows ProjectPlans past its window. PlannedOrRated keeps only an issue that has a
// plan or at least one rating, the issues an owner learns from; Offset skips the newest Offset of
// those by close, and Limit, above 0, keeps the newest Limit of the rest. The zero value keeps
// every finished issue of the window.
type PlansFilter struct {
	PlannedOrRated bool
	Limit          int
	Offset         int
	// Nil allows runs from every project. A non-nil slice lists the projects the reader sees.
	VisibleProjects []string
}

// PlansRead is what ProjectPlans answers: the issues it lists, newest close first; Total, every
// issue the window and PlannedOrRated keep, the ones Limit leaves out among them; and
// FinishedTotal, every finished issue of the window.
type PlansRead struct {
	Issues               []IssuePlan
	Total, FinishedTotal int
}
