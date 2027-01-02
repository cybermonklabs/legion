package model

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// HandoffSummary is one phase handoff without its body: what GET /api/v1/issues/{key}/handoffs
// lists, newest first, and what POST /api/v1/issues/{key}/handoffs/{phase} answers; GET
// /api/v2/issues/{key}/handoffs lists it as each row's handoff (api.handoffV2), and POST
// /api/v2/issues/{key}/handoffs answers it. Phase is a lowercase slug (Legion writes plan,
// implement, test and review), Version counts from 1 within the issue and phase, and Author is the
// session that wrote it. CheckStatesSerial is the serial of the issue's newest
// check.state_changed event (CheckStateChangedEventPayload.Serial) before a test handoff's
// handoff.recorded, where an earlier release stored one (handoffs.check_states_serial); a test
// handoff of this release waits for no check state and stores none (issues.recordHandoff), so every
// handoff it writes omits it. StepSession is the session of the step the handoff reports, which the
// Legion daemon of the issue's own project names when it writes the handoff a step's completion
// carries as itself (issues.HandoffStepSession, handoffs.step_session); a handoff an agent writes of
// its own step holds none, since there Author is that session, and omits it.
type HandoffSummary struct {
	ID                string    `json:"id"`
	IssueKey          string    `json:"issue_key"`
	Phase             string    `json:"phase"`
	Version           int       `json:"version"`
	Author            Actor     `json:"author"`
	CreatedAt         time.Time `json:"created_at"`
	CheckStatesSerial *int64    `json:"check_states_serial,omitempty"`
	StepSession       *string   `json:"step_session,omitempty"`
}

// Handoff is one phase handoff with its body: Body is the exact text the session sent, one JSON
// object, stored as text so a read answers the bytes written.
type Handoff struct {
	HandoffSummary
	Body string `json:"body"`
}

// HandoffRecordedEventPayload is `handoff.recorded`: a session recorded Version of the issue's
// Phase handoff, the record HandoffID. It never carries the body; a reader fetches the record.
// WaitsFor is what the body says the handoff waits for (HandoffWaitsFor), as the body lists it, so
// the event store can tell a handoff that waits inside its stage visit from one that ends it; it is
// absent where the body names no wait, and on each event a release before it wrote.
type HandoffRecordedEventPayload struct {
	HandoffID string   `json:"handoff_id"`
	Phase     string   `json:"phase"`
	Version   int      `json:"version"`
	WaitsFor  []string `json:"waits_for,omitempty"`
}

// HandoffWaitsFor is the body's `waits_for` member where it is a non-empty list of texts, in the
// body's order, and nil where the body is no JSON object or its `waits_for` is missing, null, an
// empty list or anything but a list of texts. The member's name is case-sensitive. The body is
// stored as text and keeps an escaped U+0000 (`\u0000`) as written. The event is jsonb, which
// cannot hold U+0000, so the event replaces each decoded U+0000 with U+FFFD
// (text.StorableReplacement). The handoff still waits, and the null character does not fail the write.
// The read passes over the other members and ends at the first entry of the list that is neither a
// text nor null.
func HandoffWaitsFor(body string) []string {
	options := jsonv2.JoinOptions(json.DefaultOptionsV1(), jsonv2.MatchCaseInsensitiveNames(false), json.ReportErrorsWithLegacySemantics(false))
	var handoff struct {
		WaitsFor jsontext.Value `json:"waits_for"`
	}
	if jsonv2.Unmarshal([]byte(body), &handoff, options) != nil {
		return nil
	}
	var members []*string
	if jsonv2.Unmarshal(handoff.WaitsFor, &members, options) != nil || len(members) == 0 {
		return nil
	}
	waits := make([]string, 0, len(members))
	for _, member := range members {
		if member == nil {
			return nil
		}
		waits = append(waits, text.StorableReplacement(*member))
	}
	return waits
}

// StepRecord is one run of one step of an issue's workflow, as the Legion daemon wrote it at the
// run's start and at its end (PUT /api/v1/issues/{key}/steps/{id}, and PUT
// /api/v2/issues/{key}/steps/{id}) and as the read of the issue lists it. Task is the plan's task,
// `default` for an issue whose owner gave no plan; Step is the step's place in the task from 1, and
// 0 for a retro and a merge, which Kind tells apart. Type is "" for those two kinds, Agent the
// claim token of the role that ran it ("" for a merge GitHub made), Session the claim's session
// and Model `<provider>/<model>`, or the model alone where the agent named no provider, each ""
// where the daemon knew none. Model is the model that answered the agent last. SetModel is the
// model the role set its agent to, "" where the record names none. Answers is each model that
// answered the agent's calls during the run, with its count of calls. It is null where the record
// does not know them, and [] for a run whose agent made no call. Profile is the role profile the
// launch of the run's agent ran (Legion's `legacy` or `rebuilt`), which the run's end names, null
// where the record names none: a run of a Legion daemon before the profile, or one still running,
// reads as none and never as a guess. Generation is the issue's run,
// and Attempt, which no write stores, the place of this run among the issue's runs of the same
// task, step and kind, from 1. Result is passed, failed or stopped, "" while the run still runs;
// ReturnedTo is the place a failed or stopped run returned its task to, 0 being the retro's and
// the merge's place, and Report the handoff its ending role named, each null where the run has
// none. Rating and RatingReason are a retro's alone: the rating, 1 to 5, that the agent that did
// the retro gave the plan the issue ran, and its reason, each null where the record holds none
// (PUT /api/v1/issues/{key}/steps/{id}/rating, and PUT /api/v2/issues/{key}/steps/{id}/rating,
// write them). Experiment and Variant are the experiment a draw put the issue in and the variant it
// drew there, each null where the record holds none (PUT
// /api/v1/issues/{key}/steps/{id}/experiment, and PUT /api/v2/issues/{key}/steps/{id}/experiment,
// write them). StartCommit and EndCommit are the commits the task's head was at when the run
// started and when it ended, and FixCheck, a step's alone, the block id of the CI check a fix run
// fixes, each null where the record holds none (PUT /issues/{key}/steps/{id}/commit-set, one row
// /api/v1 and /api/v2 both serve, writes them). Repo and PullRequest are the pull request the run
// worked on, its repository as owner/name and its number, both null where the record holds none:
// a run of a Legion daemon before the field, or one that named no pull request (PUT
// /api/v1/issues/{key}/steps/{id}, and PUT /api/v2/issues/{key}/steps/{id}, write them).
// On a steps read PlanDocument is the document and version of the run's plan in force at its
// start; null when its generation has no plan version made at or before its start, or that
// version has no document. A run with no start takes the newest plan of its generation. A write
// answers null because it does not read the plan.
type StepRecord = report.StepRecord

// StepAnswer is one model that answered a step's agent, named as StepRecord.Model names one, with
// its count of calls during the step, 1 or more.
type StepAnswer = report.StepAnswer

// StepPlanDocument identifies the document and version a workflow plan was made from.
type StepPlanDocument = report.StepPlanDocument

// AttestationRecord keeps the task block identities and source pull request, even when another
// source supplies the verdict, heads and run provenance. Repo and PullRequest are both null for
// an unnamed record. Report is null when the run named no handoff.
type AttestationRecord struct {
	Issue           string    `json:"issue"`
	Generation      int64     `json:"generation"`
	Task            string    `json:"task"`
	Attester        string    `json:"attester"`
	TaskBlockID     string    `json:"task_block_id,omitempty"`
	AttesterBlockID string    `json:"attester_block_id,omitempty"`
	Place           int       `json:"place"`
	Repo            *string   `json:"repo"`
	PullRequest     *int      `json:"pull_request"`
	Step            string    `json:"step"`
	Entry           int64     `json:"entry"`
	Attempt         int64     `json:"attempt"`
	SourceHead      string    `json:"source_head"`
	ReadHead        string    `json:"read_head"`
	Verdict         string    `json:"verdict" enum:"pass,fail,read"`
	Report          *string   `json:"report"`
	Writer          Actor     `json:"writer"`
	WrittenAt       time.Time `json:"written_at"`
}

// IssueAttestations orders visible verdicts by generation, attested task, attesting task,
// place, repository and pull request number, unnamed first. The latest plan of each generation
// selects which task block identities are visible.
type IssueAttestations struct {
	Issue        string              `json:"issue"`
	Attestations []AttestationRecord `json:"attestations"`
}

// StepTask is one task of an issue: what the issue's newest plan says of it, and every run of its
// steps, in the order they ran. Needs are the tasks of that plan this task needs, each by its id,
// as the plan node records them, less each need of an issue the caller cannot see, [] for a task
// with no other; null where the node did not record them (a daemon of the release before wrote the
// plan, or a Dispatch of the release before took the write and dropped its needs) and for a task the
// plan does not hold. It is a pointer, as PlanTask.Needs is, so null and [] are two values of the
// type and not a nil and an empty slice.
// Planned are the steps that plan gives the task, in order, each with where it stands; absent for
// a task the plan does not hold, which only its runs show. Steps are [] for a task of the plan
// none of whose steps ran.
// Document is the document and version of the newest workflow plan for a task it holds, and null
// for a task only runs name or a plan with no document.
type StepTask struct {
	Document   *StepPlanDocument `json:"document"`
	ClaimPlan  *StepClaimPlan    `json:"claim_plan,omitempty"`
	ClaimSteps []ClaimStep       `json:"claim_steps,omitempty" nullable:"false"`
	Task       string            `json:"task"`
	Needs      *[]string         `json:"needs"`
	Planned    []PlannedStep     `json:"planned,omitempty"`
	Steps      []StepRecord      `json:"steps"`
}

// StepClaimPlan identifies the stored version of the ordinary claim holder's plan.
type StepClaimPlan struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

// These states describe work that the claim holder reports directly.
const (
	ClaimStepNotStarted = "not started"
	ClaimStepRunning    = "running"
	ClaimStepDone       = "done"
	ClaimStepDropped    = "dropped"
)

// ClaimStepTiming keeps the server-recorded times of the step's current state.
type ClaimStepTiming struct {
	State     string     `json:"state" enum:"not started,running,done,dropped"`
	StartedAt *time.Time `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
}

// ClaimStep is a named step or the task itself when the plan names no steps.
type ClaimStep struct {
	ClaimStepTiming
	Step int    `json:"step"`
	Name string `json:"name"`
}

// ClaimStepChange gives the state recorded by a claim holder and any unfinished needs.
type ClaimStepChange struct {
	Task            string    `json:"task"`
	Step            ClaimStep `json:"step"`
	UnfinishedNeeds []string  `json:"unfinished_needs" nullable:"false"`
}

// A claim task can have work under way, be complete, or have every step dropped.
const (
	ClaimTaskNotStarted = "not_started"
	ClaimTaskUnderWay   = "under_way"
	ClaimTaskDone       = "done"
	ClaimTaskDropped    = "dropped"
)

// ClaimTaskTiming summarizes the current steps for the timeline and its readers.
type ClaimTaskTiming struct {
	State     string
	StartedAt *time.Time
	DoneAt    *time.Time
}

// ClaimTaskTimingOf projects task state without inferring a start from an end.
func ClaimTaskTimingOf(steps []ClaimStep) ClaimTaskTiming {
	timing := ClaimTaskTiming{State: ClaimTaskNotStarted}
	var latestEnd *time.Time
	var done, dropped int
	var running bool
	for _, step := range steps {
		if step.StartedAt != nil && (timing.StartedAt == nil || step.StartedAt.Before(*timing.StartedAt)) {
			timing.StartedAt = step.StartedAt
		}
		if step.EndedAt != nil && (latestEnd == nil || step.EndedAt.After(*latestEnd)) {
			latestEnd = step.EndedAt
		}
		switch step.State {
		case ClaimStepDone:
			done++
		case ClaimStepDropped:
			dropped++
		case ClaimStepRunning:
			running = true
		}
	}
	switch {
	case dropped > 0 && dropped == len(steps):
		timing.State = ClaimTaskDropped
	case done > 0 && done+dropped == len(steps):
		timing.State, timing.DoneAt = ClaimTaskDone, latestEnd
	case done > 0 || running:
		timing.State = ClaimTaskUnderWay
	}
	return timing
}

// PlannedStep is one step a plan gives a task, as the steps read answers it: its place in the task,
// from 1, the plan's word for it (a role or `role:key`, each step of a word that joins steps with
// `+` at a place of its own with its own word), and where it stands in the run of the
// issue the plan is of, read from that run's records alone: `not started` where none of them is a
// run of the step, `running` while the newest such run has no end, and that run's result
// (`passed`, `failed` or `stopped`) once it has one. The enum tag is contracts'
// PLANNED_STEP_STATES, which a tag cannot name; TestTheStepRouteNamesContractsWords holds it to
// them.
type PlannedStep struct {
	Step  int    `json:"step"`
	Name  string `json:"name"`
	State string `json:"state" enum:"not started,running,passed,failed,stopped"`
}

// IssueSteps is GET /api/v1/issues/{key}/steps, and what /api/v2 reads page
// (issues.IssueStepTasks): GET /api/v2/issues/{key}/step-tasks pages its Tasks, and GET
// /api/v2/issues/{key}/steps its runs, task after task. Its Tasks are the tasks of the issue's
// newest plan, in the plan's order, each with its needs, its planned steps and every run of them;
// then every other task with a run, in the order of each such task's first run. An issue with no
// plan and no run answers no task; a key no issue carries answers 404 NOT_FOUND on /api/v1, and no
// IssueSteps.
type IssueSteps struct {
	Issue                string     `json:"issue"`
	Tasks                []StepTask `json:"tasks"`
	ClaimTasks           []StepTask `json:"claim_tasks,omitempty" nullable:"false" description:"The current ordinary claim plan, in outline order, on issues without a Legion plan."`
	ConversationSessions []string   `json:"conversation_sessions,omitempty" description:"Recorded run and handoff session IDs whose agent conversation the reader can open."`
}

// PlanTask describes either a role and its attested tasks or a list of positional
// steps. Omitted needs or attesters from an earlier daemon do not mean none.
type PlanTask = report.PlanTask

// PlanTaskGuidance is the skills and docs text a plan gives one task.
type PlanTaskGuidance = report.PlanTaskGuidance

// TaskNeed names the original task occurrence, or the issue's delivery when TaskKey is empty.
type TaskNeed = report.TaskNeed

// TaskDependencyResult is the exact Dispatch evidence used to grant an attempt.
type TaskDependencyResult = report.TaskDependencyResult

// PlanAttester is one step of a plan that attests a task's work: the attesting task, by its id,
// and the place of the step in it, from 1. It is the one type of the pair in the route's body, the
// store and the answer (workflowstore.PlanAttester), so a task converts between them whole.
type PlanAttester = report.PlanAttester

// PlanRecord is the plan one run of an issue ran from, as the Legion daemon wrote it when that
// run's work started and replaced it at each later version of the owner's plan that Legion took
// (PUT /api/v1/issues/{key}/plans/{id}, and PUT /api/v2/issues/{key}/plans/{id}): its run
// (Generation), its source, the owner's document and the version of it the plan was read from
// (both null for the source default, a plan the Legion daemon selected itself), and its tasks.
type PlanRecord = report.PlanRecord

// PlanAttemptSummary names the attempt of one plan task and whether it is running or waiting.
type PlanAttemptSummary = report.PlanAttemptSummary

// PlanRating is the rating of one retro of an issue: the rating, 1 to 5, the agent that did
// the retro gave the plan, its reason, the retro's step record and the moment it ended, null where
// its end never reached Dispatch.
type PlanRating struct {
	Rating  int        `json:"rating"`
	Reason  string     `json:"reason"`
	StepID  string     `json:"step_id"`
	EndedAt *time.Time `json:"ended_at"`
}

// FinishedIssue is one issue of a project that is done and closed, as GET
// /api/v1/projects/{key}/plans and GET /api/v2/projects/{key}/plans list it: its PlanFacts and
// beside them its plan (that of its newest run, null for an issue whose work started before Legion
// wrote plans or that Legion never ran), the whole seconds between StartedAt and EndedAt (null where
// either is, and where that end is before that start) and its count of step records of kind step that
// failed (FailedSteps).
type FinishedIssue struct {
	Issue           string      `json:"issue"`
	Title           string      `json:"title"`
	ClosedAt        time.Time   `json:"closed_at"`
	Plan            *PlanRecord `json:"plan"`
	DurationSeconds *int64      `json:"duration_seconds"`
	FailedSteps     int         `json:"failed_steps"`
	PlanFacts
}

// PlanFacts is what the plans and the runs of one issue say of its work, as a FinishedIssue holds it
// and as a row of GET /api/v2/issues?include=plan_facts does: every plan selection its runs recorded
// (Plans, newest first: the selections of its newest run's plan, then those of each older run's,
// each version as it was written, [] for none), the rating of each of its retros in the order they
// ran, the earliest start and the latest end of its runs (each null where no run holds one), its
// count of runs (Attempts: its step records and its task attempts, an attempt that both hold counted
// once), its count of those runs of kind step that failed (Failures: a step record whose result is
// failed, or a task attempt whose report Dispatch decided as fail where no ended step record holds
// that run), the experiment a draw put it in and the variant it drew there, as the step records of
// its newest run name them (each null where they name none), and its count of fixes, the runs that
// name a fix_check. SetModelSteps counts its runs that name an agent against their set model.
type PlanFacts struct {
	Plans         []PlanRecord  `json:"plans"`
	Ratings       []PlanRating  `json:"ratings"`
	StartedAt     *time.Time    `json:"started_at"`
	EndedAt       *time.Time    `json:"ended_at"`
	Attempts      int           `json:"attempts"`
	Failures      int           `json:"failures"`
	Experiment    *string       `json:"experiment"`
	Variant       *string       `json:"variant"`
	SetModelSteps SetModelSteps `json:"set_model_steps"`
	Fixes         int           `json:"fixes"`
}

// SetModelSteps counts the runs of one issue that name an agent, each run in one count. On
// counts a run whose step record names its set model, knows its answers and names no other model, []
// included. Off counts a run whose step record names its set model, knows its answers and names
// another model. Unknown counts every other run, one that a task attempt alone records among them.
type SetModelSteps struct {
	On      int `json:"on"`
	Off     int `json:"off"`
	Unknown int `json:"unknown"`
}

// ProjectPlans is GET /api/v1/projects/{key}/plans: each finished issue of the project the query
// keeps, newest close first. Total and FinishedTotal are answered with ?limit= alone: Total counts
// every issue the window and ?planned_or_rated= keep, those the limit leaves out among them, and
// FinishedTotal every finished issue of the window; a read without ?limit= carries neither.
type ProjectPlans struct {
	Project       string          `json:"project"`
	Issues        []FinishedIssue `json:"issues"`
	Total         *int            `json:"total,omitempty"`
	FinishedTotal *int            `json:"finished_total,omitempty"`
}
