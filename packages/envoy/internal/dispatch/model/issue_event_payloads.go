package model

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// These declarations bind the issue.* writers and readers to their payload types.
var (
	IssueCreated                       = declareEventPayloadRead("issue.created", readIssueEventPayload)
	IssueUpdated                       = declareEventPayloadRead("issue.updated", readIssueEventPayload)
	IssueClosed                        = declareEventPayloadRead("issue.closed", readIssueEventPayload)
	IssueClaimed                       = declareEventPayload[IssueClaimEventPayload]("issue.claimed")
	IssueReleased                      = declareEventPayload[IssueClaimEventPayload]("issue.released")
	IssueStopped                       = declareEventPayload[IssueStoppedEventPayload](contracts.DispatchIssueStopped)
	IssueRoleHoldersChanged            = declareEventPayload[IssueRoleHoldersChangedEventPayload]("issue.role_holders_changed")
	IssueRoleFailed                    = declareEventPayload[IssueRoleFailedEventPayload](IssueRoleFailedEventType)
	IssueEligibilityChanged            = declareEventPayload[IssueEligibilityChangedEventPayload](IssueEligibilityChangedEventType)
	IssueDeployed                      = declareEventPayload[IssueDeployedEventPayload]("issue.deployed")
	IssuePullRequestAttributionChanged = declareEventPayload[IssuePullRequestAttributionEventPayload]("issue.pull_request_attribution_changed")
	IssuePullRequestClosed             = declareEventPayload[IssuePullRequestClosedEventPayload]("issue.pull_request_closed")
)

// These declarations bind the writers and readers of the events a child's write appends on its
// parent to their payload types.
var (
	ChildAdded   = declareEventPayload[ChildEventPayload](contracts.DispatchChildAdded)
	ChildRemoved = declareEventPayload[ChildEventPayload](contracts.DispatchChildRemoved)
	ChildStatus  = declareEventPayload[ChildStatusEventPayload](contracts.DispatchChildStatus)
)

// IssueStoppedEventPayload is the payload of issue.stopped: the issue whose stop reached the event's
// owner, and why it stopped. BySeq is that issue's last_seq, which the event's insert fills from its
// row (events.Broker.QueueAppend) after the stopping event moved it, so no writer sets it.
type IssueStoppedEventPayload struct {
	By    string `json:"by"`
	Cause string `json:"cause"`
	BySeq int64  `json:"by_seq"`
}

// StopSourceIssue is the key of the issue whose last_seq the event's insert records as by_seq.
func (p IssueStoppedEventPayload) StopSourceIssue() string { return p.By }

// IssueRoleHoldersChangedEventPayload is the payload of issue.role_holders_changed: the issue's role
// holders after a write that moved them, and before it. Each is [] for none.
type IssueRoleHoldersChangedEventPayload struct {
	Key             string                  `json:"key"`
	Holders         []IssueRoleHolderRecord `json:"holders"`
	PreviousHolders []IssueRoleHolderRecord `json:"previous_holders"`
}

// IssueRoleHolderRecord is a session that holds a role on an issue, and when it was recorded.
type IssueRoleHolderRecord struct {
	Role       string    `json:"role" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session    string    `json:"session"`
	RecordedAt time.Time `json:"recorded_at"`
}

// IssueRoleFailedEventType is the event Dispatch appends on an issue when the issue's Legion daemon
// records that an agent of one of the issue's roles failed. It notifies nobody (events.Quiet).
const IssueRoleFailedEventType = "issue.role_failed"

// The kinds of an agent failure: a launch whose agent never started to run (RoleFailureStartFailed),
// and an agent that ran and whose process the daemon lost (RoleFailureProcessLost).
const (
	RoleFailureStartFailed = "start_failed"
	RoleFailureProcessLost = "process_lost"
)

// RoleFailureKinds lists every kind of an agent failure.
var RoleFailureKinds = []string{RoleFailureStartFailed, RoleFailureProcessLost}

// IssueRoleFailedEventPayload is the payload of issue.role_failed: one failure of an agent of the
// issue's role, as the issue's Legion daemon recorded it. Task is the id or the key of the task the
// agent worked, and TaskIssue the other issue that holds that task, where a team of this issue took
// a task of another issue. Launch is the daemon's number of the launch that failed, and At the time
// the daemon saw the failure. Task, TaskIssue, Session and Detail are left out where the failure
// names none. A reader's frame holds Session as "" where the reader may not see that session, and
// leaves out Task and TaskIssue where the reader may not see the project of TaskIssue or of an issue
// key in Task. One issue holds one such event for each role, task, task issue, launch and kind.
type IssueRoleFailedEventPayload struct {
	Key       string    `json:"key"`
	Kind      string    `json:"kind"`
	Role      string    `json:"role"`
	Task      string    `json:"task,omitempty"`
	TaskIssue string    `json:"task_issue,omitempty"`
	Session   string    `json:"session,omitempty"`
	Cause     string    `json:"cause"`
	Detail    string    `json:"detail,omitempty"`
	Launch    int64     `json:"launch"`
	At        time.Time `json:"at"`
}

// IssueDeployedEventPayload is the payload of issue.deployed: a merged pull request of the issue, and
// the completed deploy run that shipped it.
type IssueDeployedEventPayload struct {
	Repo        string    `json:"repo"`
	Number      int       `json:"number"`
	RunID       int64     `json:"run_id"`
	CompletedAt time.Time `json:"completed_at"`
}

// IssuePullRequestAttributionEventPayload is an issue.pull_request_attribution_changed event's
// payload: the pull request (its repository, number and URL), the issue it left and the issue it
// reached — either is null, never both — the attribution source that decided the new issue ("none"
// where the pull request is now credited to nobody), and the actual deciding input as non-empty
// reason text.
type IssuePullRequestAttributionEventPayload struct {
	Repo   string  `json:"repo"`
	Number int     `json:"number"`
	URL    string  `json:"url"`
	From   *string `json:"from"`
	To     *string `json:"to"`
	Source string  `json:"source"`
	Reason string  `json:"reason"`
}

// IssuePullRequestClosedEventPayload is the payload of issue.pull_request_closed: a pull request that
// Dispatch closed because of its issue, the rule and the issue's status that closed it, since when the
// issue stood so, and the comment that says so on the pull request.
type IssuePullRequestClosedEventPayload struct {
	Repo       string    `json:"repo"`
	Number     int       `json:"number"`
	URL        string    `json:"url"`
	Rule       string    `json:"rule"`
	Status     string    `json:"status"`
	Since      time.Time `json:"since"`
	CommentID  int64     `json:"comment_id"`
	CommentURL string    `json:"comment_url"`
}

// ChildEventPayload is the payload of child.added and child.removed, which a write of an issue's
// parent appends on the parent it reached and on the one it left.
type ChildEventPayload struct {
	ChildKey string `json:"child_key"`
}

// ChildStatusEventPayload is the payload of child.status, which a child's status move appends on its
// parent.
type ChildStatusEventPayload struct {
	ChildKey string `json:"child_key"`
	From     string `json:"from"`
	To       string `json:"to"`
}

func readIssueEventPayload(raw []byte) (payload IssueEventPayload, err error) {
	stored := struct {
		*IssueEventPayload
		Title            *string         `json:"title"`
		ResolvedPriority json.RawMessage `json:"resolved_priority"`
	}{IssueEventPayload: &payload}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return payload, err
	}
	payload.Title, payload.NoTitle = storedText(stored.Title)
	payload.NoResolvedPriority = stored.ResolvedPriority == nil
	if !payload.NoResolvedPriority {
		err = json.Unmarshal(stored.ResolvedPriority, &payload.ResolvedPriority)
	}
	return payload, err
}
