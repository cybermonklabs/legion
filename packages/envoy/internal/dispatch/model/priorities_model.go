package model

import (
	"time"
)

// PriorityWork is the work that advances one priority, by the issue's own relation or by one an
// issue above it states. ByStatus counts the open issues in each lifecycle status, every status
// of IssueStatuses present and 0 where none stands there, so a reader adds the columns it draws
// — in flight is `in_progress`, `testing`, `needs_review` and `retro`, waiting is `todo` and
// `triage`, parked is `backlog` and `icebox` — and no grouping is fixed by the server.
//
// Claimed is how many of those open issues a session holds now, OpenAsks the open asks on them,
// and ClosedLast7Days the issues that advance the priority and closed within the last seven days,
// which is work finished rather than work standing.
//
// NewestEventAt is the newest created_at among the events of last_seq of the issues that advance
// the priority, one event of each issue read by the unique (issue_key, seq) of events, and it is
// null when none of those issues has an event.
type PriorityWork struct {
	ByStatus        map[string]int `json:"by_status" description:"The open issues in each lifecycle status."`
	Claimed         int            `json:"claimed" description:"The open issues that a session holds now."`
	OpenAsks        int            `json:"open_asks" description:"The open asks on the open issues."`
	ClosedLast7Days int            `json:"closed_last_7_days" description:"The issues closed in the last seven days."`
	NewestEventAt   *time.Time     `json:"newest_event_at" description:"When the newest event of any of these issues was written, and null where none has one."`
}

// WorkUnderNoPriority is the first fault: an open issue in `in_progress`, `testing`,
// `needs_review` or `retro` that advances no live priority, by its own relation or by one above
// it. Count is every such issue; ByProject counts them by project, holding only the projects with
// one; Issues carries the newest 50 by the time each issue last changed. A priority whose state is
// `gone` is no priority, so the work under it is counted here.
type WorkUnderNoPriority struct {
	Count     int             `json:"count"`
	ByProject map[string]int  `json:"by_project"`
	Issues    []PriorityIssue `json:"issues"`
}

// PriorityWorkParked is the second fault: an open issue in `backlog` or `icebox` whose own row
// names a live priority that no issue above it carries; a child that only inherits a priority, or
// restates one an issue above it carries, is none. Count is every such issue; ByPriority counts
// them by each priority so named, an issue naming two counted under each, so the counts may add
// to more than Count; Issues carries the 50 moved there most recently.
type PriorityWorkParked struct {
	Count      int             `json:"count"`
	ByPriority map[string]int  `json:"by_priority"`
	Issues     []PriorityIssue `json:"issues"`
}

// PriorityIssue is one row of either fault list: the issue, its project, its status, who holds it
// and when it last changed, which is how long it has stood as it is.
//
// Advances are the live priorities the issue advances, its own relations and the inherited ones,
// as the entries every issue read and listing row answers (IssueAdvance): one per priority, in
// id order, each saying whether the issue states it or inherits it from an issue above it. It is
// empty on a row of the first fault, which is the list of the work that advances none.
//
// MovedAt and MovedBy are the second fault's two cells: when the issue was moved into `backlog`
// or `icebox` and who moved it, read from the newest `issue.updated` event whose `changed` names
// `status` and whose status is one of those two. Both are null on a row of the first fault, and
// on an issue whose events do not reach back to the move — that issue stays in the list, since
// the fault is the work standing there and not the record of how it arrived. No reason is
// answered: a status change records none (dispatch://INFRA-2934).
type PriorityIssue struct {
	Key       string         `json:"key"`
	Title     string         `json:"title"`
	Project   string         `json:"project"`
	Status    string         `json:"status" closedset:"issue_status"`
	Assignee  *string        `json:"assignee"`
	Claim     *IssueClaim    `json:"claim"`
	ChangedAt time.Time      `json:"changed_at"`
	Advances  []IssueAdvance `json:"advances"`
	MovedAt   *time.Time     `json:"moved_at"`
	MovedBy   *Actor         `json:"moved_by"`
}

// The Change of a PriorityEventPayload: a create, a PATCH of its attributes or its place in the
// order, and a delete, which writes the state gone.
const (
	PriorityCreated = "created"
	PriorityChanged = "updated"
	PriorityDeleted = "deleted"
)

// IssueStatusesInFlight is the four statuses work is running in, and IssueStatusesParked the two
// an issue stands parked in. They are groupings of IssueStatuses, named here because the reading
// of the priorities is written against both of them in two places — the route's two fault lists
// (api/issues/priority_queries.go) and the seeded corpus's own report of those faults
// (cmd/dispatch-seed) — and one list each is better than a copy per reader. The counts a
// priority answers are per status and never per grouping, so nothing but a fault is fixed by
// them (model.PriorityWork).
var (
	IssueStatusesInFlight = []string{"in_progress", "testing", "needs_review", "retro"}
	IssueStatusesParked   = []string{"icebox", "backlog"}
)
