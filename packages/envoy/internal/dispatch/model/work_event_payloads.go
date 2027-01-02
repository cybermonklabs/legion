package model

import (
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// WorkflowReportAccepted binds workflow.report.accepted writers and readers to its payload type.
var WorkflowReportAccepted = declareEventPayload[report.Wake](report.Event)

// WorkflowTaskChanged binds workflow.task.changed writers and readers to its payload type.
var WorkflowTaskChanged = declareEventPayload[report.TaskChanged](report.TaskChangedEvent)

// WorkflowTaskGitHubReadinessChanged binds workflow.task.github_readiness.changed writers and readers
// to its payload type.
var WorkflowTaskGitHubReadinessChanged = declareEventPayload[report.TaskGitHubReadinessWake](report.TaskGitHubReadinessChangedEvent)

// WorkflowWaitDeclaredEventPayload is `workflow.wait.declared`: the wait, the revision of the ask it
// waits on, and its deadline, which a wait with none leaves out.
type WorkflowWaitDeclaredEventPayload struct {
	AskID       string     `json:"ask_id"`
	AskRevision int        `json:"ask_revision"`
	Deadline    *time.Time `json:"deadline,omitempty"`
	WaitID      string     `json:"wait_id"`
}

// WorkflowWaitDeclared binds workflow.wait.declared writers and readers to its payload type.
var WorkflowWaitDeclared = declareEventPayload[WorkflowWaitDeclaredEventPayload]("workflow.wait.declared")

// WorkflowWaitAcknowledgedEventPayload is `workflow.wait.acknowledged`: the wait, what the
// acknowledgement did with it, and the one event it acknowledges, either the ask's answer or the
// declaration whose deadline passed.
type WorkflowWaitAcknowledgedEventPayload struct {
	AnswerEventID   int64  `json:"answer_event_id,omitempty"`
	DeadlineEventID int64  `json:"deadline_event_id,omitempty"`
	Disposition     string `json:"disposition"`
	WaitID          string `json:"wait_id"`
}

// WorkflowWaitAcknowledged binds workflow.wait.acknowledged writers and readers to its payload type.
var WorkflowWaitAcknowledged = declareEventPayload[WorkflowWaitAcknowledgedEventPayload]("workflow.wait.acknowledged")

// ResultRecorded binds result.recorded writers and readers to its payload type.
var ResultRecorded = declareEventPayload[CheckResultEventPayload]("result.recorded")

// ResultRetracted binds result.retracted writers and readers to its payload type.
var ResultRetracted = declareEventPayload[CheckResultRetractedEventPayload]("result.retracted")

// CheckResultSupersededEventPayload is `result.superseded`: the result that stands and the earlier
// result of the same check that it supersedes. It names the check and the two results alone, because
// it does not say which issue recorded each.
type CheckResultSupersededEventPayload struct {
	CheckBlockID string `json:"check_block_id"`
	ResultID     string `json:"result_id"`
	Supersedes   string `json:"supersedes"`
}

// ResultSuperseded binds result.superseded writers and readers to its payload type.
var ResultSuperseded = declareEventPayload[CheckResultSupersededEventPayload]("result.superseded")

// TestReportRecordedEventPayload is `test_report.recorded`: the stored test report, its run, the
// commit it is bound to (a pull request's head, or the commit a main report tested) and, for a
// pull request's report, the pull request.
type TestReportRecordedEventPayload struct {
	ReportID    int64  `json:"report_id"`
	Repository  string `json:"repository"`
	RunKind     string `json:"run_kind"`
	RunID       int64  `json:"run_id"`
	RunAttempt  int    `json:"run_attempt"`
	CommitSHA   string `json:"commit_sha"`
	PullRequest int64  `json:"pull_request,omitempty"`
}

// TestReportRecorded binds test_report.recorded writers and readers to its payload type.
var TestReportRecorded = declareEventPayload[TestReportRecordedEventPayload]("test_report.recorded")

// CheckStateChanged binds check.state_changed writers and readers to its payload type.
var CheckStateChanged = declareEventPayload[CheckStateChangedEventPayload](CheckStateChangedEventType)

// StepRecorded binds step.recorded writers and readers to its payload type.
var StepRecorded = declareEventPayload[StepRecordedEventPayload](StepRecordedEventType)

// PlanRecorded binds plan.recorded writers and readers to its payload type.
var PlanRecorded = declareEventPayload[PlanRecordedEventPayload](PlanRecordedEventType)

// MilestoneRecordedEventType signals that an issue's milestones changed.
const MilestoneRecordedEventType = "milestone.recorded"

// MilestoneRecordedEventPayload names the issue and milestone that changed or was removed.
type MilestoneRecordedEventPayload struct {
	Issue          string                   `json:"issue"`
	ID             string                   `json:"id"`
	Removed        bool                     `json:"removed"`
	ExpectedChange *MilestoneExpectedChange `json:"expected_change,omitempty"`
	StatusChange   *MilestoneStatusChange   `json:"status_change,omitempty"`
}

// MilestoneExpectedChange records the previous and new expected delivery times.
type MilestoneExpectedChange struct {
	Before *time.Time `json:"before"`
	After  *time.Time `json:"after"`
}

// MilestoneStatusChange records a change to the explicit status or its reason.
type MilestoneStatusChange struct {
	Before      *string `json:"before" enum:"not_started,under_way,blocked"`
	After       *string `json:"after" enum:"not_started,under_way,blocked"`
	NoteChanged bool    `json:"note_changed"`
}

// MilestoneRecorded binds milestone.recorded writers and readers to its payload type.
var MilestoneRecorded = declareEventPayload[MilestoneRecordedEventPayload](MilestoneRecordedEventType)

// HandoffRecorded binds handoff.recorded writers and readers to its payload type.
var HandoffRecorded = declareEventPayload[HandoffRecordedEventPayload]("handoff.recorded")

// PullRequestFinalizedEventPayload is `pull_request.finalized`: one merged or closed pull request of
// the issue, its head and base, and whether its merge was a protected one.
type PullRequestFinalizedEventPayload struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Head       string `json:"head"`
	Merge      string `json:"merge"`
	State      string `json:"state"`
	Base       string `json:"base"`
	Protected  bool   `json:"protected"`
}

// PullRequestFinalized binds pull_request.finalized writers and readers to its payload type.
var PullRequestFinalized = declareEventPayload[PullRequestFinalizedEventPayload]("pull_request.finalized")

// DecisionKeptEventPayload is `decision.kept`: the decision a person keeps as it stands, and the
// document version in which its text last changed.
type DecisionKeptEventPayload struct {
	ArtifactID     string `json:"artifact_id"`
	BlockID        string `json:"block_id"`
	ChangedVersion int    `json:"changed_version"`
}

// DecisionKept binds decision.kept writers and readers to its payload type.
var DecisionKept = declareEventPayload[DecisionKeptEventPayload]("decision.kept")

// NodeChanged binds node.changed writers and readers to its payload type.
var NodeChanged = declareEventPayload[NodeChangedEventPayload](NodeChangedEventType)

// ControllerFeed binds controller.feed writers and readers to its payload type.
var ControllerFeed = declareEventPayload[ControllerFeedEventPayload](ControllerFeedEventType)
