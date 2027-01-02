// Package model defines Dispatch's persisted and wire entities.
package model

import (
	"encoding/json"
	"time"
)

// AccessGroupEventPayload is `access_group.changed`: one group was made, had its members or owner
// written, or was deleted. A group belongs to no project, so it names no owner: the outbox
// publishes it nowhere and it never notifies (events.Quiet), as a priority's write.
type AccessGroupEventPayload struct {
	Name   string `json:"name"`
	Change string `json:"change"`
}

// GatedStepCriteria and GatedStepSpec are the two design-gate steps Project.GatedSteps names,
// each one a document of the root issue: its Verification document and its primary document.
// GatedStepsKnown is the set in the order the gate runs them, which the route checks a published
// list against. The `decisions` step is gone: no write of this build
// stores it, and a stored list that holds it reads without it (api's GatedStepsWithout).
const (
	GatedStepCriteria = "criteria"
	GatedStepSpec     = "spec"
)

var GatedStepsKnown = []string{GatedStepCriteria, GatedStepSpec}

const ControllerFeedEventType = "controller.feed"

// StepRecordedEventType and PlanRecordedEventType are the events the steps and plans routes
// append for each write of a step record or a run's plan that sets a field (api/issues/steps.go,
// commitRecordWrite).
const (
	StepRecordedEventType = "step.recorded"
	PlanRecordedEventType = "plan.recorded"
)

// RecordEventTypes lists the types published on contracts.DispatchRecordSubject and named in
// server.started's emits. These records name the issue in their payload and leave its last_seq alone.
var RecordEventTypes = []string{StepRecordedEventType, PlanRecordedEventType, MilestoneRecordedEventType}

// RecordEventFields is the fields this build adds to events that existed before it, each
// `<event type>:<field>`, which a server.started announcement carries as emits_fields and stores
// in its row: `handoff.recorded`'s `waits_for` (HandoffRecordedEventPayload), `result.recorded`'s
// `request_id`, `attempt_id` and `ran` (CheckResultEventPayload) and `step.recorded`'s
// `agent_project` and `returned` (StepRecordedEventPayload). A build that adds none says so with an
// empty list rather than none, so a reader tells it from a build of an earlier release.
var RecordEventFields = []string{"handoff.recorded:waits_for", "result.recorded:request_id", "result.recorded:attempt_id", "result.recorded:ran",
	"step.recorded:agent_project", "step.recorded:returned"}

// StepRecordedEventPayload is `step.recorded`: one write of one run of one step of an issue's
// workflow. It carries the record as the read of the issue's steps answers it (StepRecord), but for
// PlanDocument, which is null as in the write's own answer, since a write does not read the plan;
// so a reader of the record's subject learns the run's result, the step it returned its task to and
// its attempt without reading Dispatch, and Changed, each field of the record that write set,
// named as the record names it and in the order the store states them; the first write of a run
// names `issue` among them. A write that sets no field of the record appends no event, so a
// run's start and its end are two events and a write sent again is none. Its attempt is the
// run's place among the issue's runs of its task, step and kind as this write left them (the
// read computes it, no write stores it), so a later write of another run of the same step can
// move it with no event of this run's own. While a project is private, a reader who does not see
// every project gets in its place the run's place at the read among the runs the reader sees, and
// a listener, which cannot count them, leaves it out.
//
// Each write that begins, changes or ends a run that an attempt of a task holds appends the event too,
// and so does a write of the record of such a run. The event then carries the whole run as it is after
// the write, and Changed names each field whose value differs from the event of the run before it, in
// the order of the fields here. A result that is empty and that Changed names is one that no longer
// counts. Such an event alone names AgentProject, the project whose agents made the run, which is empty
// where the record and the attempt name two, and has Returned where the run sent its task back.
type StepRecordedEventPayload struct {
	StepRecord
	AgentProject *string  `json:"agent_project,omitempty"`
	Returned     bool     `json:"returned,omitempty"`
	Changed      []string `json:"changed"`
}

// PlanRecordedEventPayload is `plan.recorded`: one write of the plan of one run of an issue. It
// carries the recorded plan fields (PlanRecord), and Changed, each field of the
// plan that write set, named as the plan names it and in the order the store states them; the
// first write of a plan names `issue` among them. A write that sets no field of the plan appends
// no event, so a write sent again, or one of a version at or below the one the plan holds, is none.
type PlanRecordedEventPayload struct {
	PlanRecord
	Changed []string `json:"changed"`
}

// Event is the immutable event-log record for a Dispatch mutation.
type Event struct {
	ID             int64                      `json:"id"`
	IssueKey       *string                    `json:"issue_key"`
	ArtifactID     *string                    `json:"artifact_id"`
	ProjectKey     *string                    `json:"-"`
	Project        string                     `json:"project"`
	Seq            int                        `json:"seq"`
	Type           string                     `json:"type"`
	Actor          Actor                      `json:"actor"`
	Notify         bool                       `json:"notify"`
	CreatedAt      time.Time                  `json:"created_at"`
	Payload        any                        `json:"payload"`
	Trees          map[string]json.RawMessage `json:"trees,omitempty"`
	Scope          TextScope                  `json:"-"`
	QuotedAskScope TextScope                  `json:"-"`
}
