package model

import (
	"time"
)

// IssueAttestations is GET /issues/{key}/attestations on /api/v1 and /api/v2. It orders visible
// verdicts by generation, attested task, attesting task and place. If the latest plan of a
// generation gives any task a block ID, a verdict needs both block IDs and both must match.
// If that plan has no block IDs or has not arrived, only verdicts without block IDs are visible.
// An issue with no matching evidence answers [].
type IssueAttestations struct {
	Issue        string              `json:"issue"`
	Attestations []AttestationRecord `json:"attestations"`
}

// StepTask is one task of an issue: what the issue's newest plan says of it, and every run of its
// steps, in the order they ran. Needs are the tasks of that plan this task needs, each by its id,
// as the plan node records them, [] for a task that needs none; null where the node did not record
// them (a daemon of the release before wrote the plan, or a Dispatch of the release before took the
// write and dropped its needs) and for a task the plan does not hold. It is a pointer, as
// PlanTask.Needs is, so null and [] are two values of the type and not a nil and an empty slice.
// Planned are the steps that plan gives the task, in order, each with where it stands; absent for
// a task the plan does not hold, which only its runs show. Steps are [] for a task of the plan
// none of whose steps ran.
// Document is the document and version of the newest workflow plan for a task it holds, and null
// for a task only runs name or a plan with no document.
type StepTask struct {
	Document *StepPlanDocument `json:"document"`
	Task     string            `json:"task"`
	Needs    *[]string         `json:"needs"`
	Planned  []PlannedStep     `json:"planned,omitempty"`
	Steps    []StepRecord      `json:"steps"`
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
// (api.issueStepTasks): GET /api/v2/issues/{key}/step-tasks pages its Tasks, and GET
// /api/v2/issues/{key}/steps its runs, task after task. Its Tasks are the tasks of the issue's
// newest plan, in the plan's order, each with its needs, its planned steps and every run of them;
// then every other task with a run, in the order of each such task's first run. An issue with no
// plan and no run answers no task; a key no issue carries answers 404 NOT_FOUND on /api/v1, and no
// IssueSteps.
type IssueSteps struct {
	Issue string     `json:"issue"`
	Tasks []StepTask `json:"tasks"`
}

// PlanTask is one task of a plan: its id, a slug unique in the plan (`default` for the one task of
// an issue whose owner gave no plan, or whose experiment's group takes none from its owner), its
// steps in order, each a role or `role:key` or such steps joined by `+`, which run together
// (`tester+reviewer`), and the tasks of the plan it needs, each by its id, []
// for a task that needs none and null where the write that recorded the plan carried no needs.
// Attesters are the steps of the plan that attest this task's work, each its task and its place in
// that task: [] where the plan requires no attestation of it, and null where the write that recorded
// the plan carried none, which no check reads as none required. It has the fields of
// workflowstore.PlanTask, which the route converts it from.
type PlanTask struct {
	ID        string          `json:"id"`
	BlockID   string          `json:"block_id,omitempty"`
	Steps     []string        `json:"steps"`
	Needs     *[]string       `json:"needs"`
	Attesters *[]PlanAttester `json:"attesters"`
}

// PlanRecord is the plan one run of an issue ran from, as the Legion daemon wrote it when that
// run's work started and replaced it at each later version of the owner's plan that Legion took
// (PUT /api/v1/issues/{key}/plans/{id}, and PUT /api/v2/issues/{key}/plans/{id}): its run
// (Generation), its source, the owner's document and the version of it the plan was read from
// (both null for the source default, the default steps of an issue whose owner gave none, or
// whose experiment's group takes none from its owner), and its tasks.
type PlanRecord struct {
	ID         string     `json:"id"`
	Issue      string     `json:"issue"`
	Generation int64      `json:"generation"`
	Source     string     `json:"source" enum:"default,owner"`
	ArtifactID *string    `json:"artifact_id"`
	Version    *int       `json:"version"`
	Tasks      []PlanTask `json:"tasks"`
}

// PlanRecordedEventPayload is `plan.recorded`: one write of the plan of one run of an issue. It
// carries the plan as the write's route answers it (PlanRecord), and Changed, each field of the
// plan that write set, named as the plan names it and in the order the store states them; the
// first write of a plan names `issue` among them. A write that sets no field of the plan appends
// no event, so a write sent again, or one of a version at or below the one the plan holds, is none.
type PlanRecordedEventPayload struct {
	PlanRecord
	Changed []string `json:"changed"`
}

// PlanRating is the rating of one retro of a finished issue: the rating, 1 to 5, the agent that did
// the retro gave the plan, its reason, the retro's step record and the moment it ended, null where
// its end never reached Dispatch.
type PlanRating struct {
	Rating  int        `json:"rating"`
	Reason  string     `json:"reason"`
	StepID  string     `json:"step_id"`
	EndedAt *time.Time `json:"ended_at"`
}

// FinishedIssue is one issue of a project that is done and closed, as GET
// /api/v1/projects/{key}/plans and GET /api/v2/projects/{key}/plans list it: its plan (that of its
// newest run, null for an issue whose work started before Legion wrote plans or that Legion never
// ran), the rating of each of its retros in the order they ran, the earliest start and the latest
// end of its step records and the whole seconds between them (each null where no record holds one,
// and the seconds null too where that end is before that start), its count of step records of kind
// step that failed, the experiment a draw put it in and the variant it drew there, as the step
// records of its newest run name them (each null where they name none), and its count of fixes,
// the step records that name a fix_check. SetModelSteps counts its step records that name an agent
// against their set model.
type FinishedIssue struct {
	Issue           string        `json:"issue"`
	Title           string        `json:"title"`
	ClosedAt        time.Time     `json:"closed_at"`
	Plan            *PlanRecord   `json:"plan"`
	Ratings         []PlanRating  `json:"ratings"`
	StartedAt       *time.Time    `json:"started_at"`
	EndedAt         *time.Time    `json:"ended_at"`
	DurationSeconds *int64        `json:"duration_seconds"`
	FailedSteps     int           `json:"failed_steps"`
	Experiment      *string       `json:"experiment"`
	Variant         *string       `json:"variant"`
	SetModelSteps   SetModelSteps `json:"set_model_steps"`
	Fixes           int           `json:"fixes"`
}

// SetModelSteps counts the step records of one finished issue that name an agent, each record in
// one count. On counts a record that names its set model, knows its answers and names no other
// model, [] included. Off counts a record that names its set model, knows its answers and names
// another model. Unknown counts every other record.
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
