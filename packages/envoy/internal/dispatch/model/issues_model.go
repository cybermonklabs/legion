package model

import (
	"time"
)

// IssueClaim is the session or human currently working an issue: the actor that claimed it
// and when. At most one issue claim exists at a time. It is not the issue's Route (where
// messages on the issue are delivered, which may be a role) and not its Assignee (the human
// who answers its asks).
type IssueClaim struct {
	Actor Actor     `json:"actor"`
	At    time.Time `json:"at"`
}

// IssueClaimEventPayload is the payload of issue.claimed and issue.released. Claim is the
// claim now in force (nil on a release); Previous is the claim this one replaced or cleared,
// so a takeover names whose work was taken and the outbox can tell that session. Reason is
// "claimed", "takeover", "forced", "released", or "closed". Repo and ResolvedRepo are the
// issue's, as on every issue event. Ancestors is the issue's parent chain, parent first up to
// the root ([] for a root), read in the write's own transaction as IssueEventPayload's is, and
// absent from an event written before it existed.
type IssueClaimEventPayload struct {
	Key          string      `json:"key"`
	Status       string      `json:"status"`
	Repo         *string     `json:"repo"`
	ResolvedRepo *string     `json:"resolved_repo"`
	Claim        *IssueClaim `json:"claim"`
	Previous     *IssueClaim `json:"previous_claim,omitempty"`
	Reason       string      `json:"reason"`
	Ancestors    []string    `json:"ancestors,omitzero"`
}

// ProgressCount is done of total: the task items of a spec, or the direct children of an issue.
// Done is at most Total.
type ProgressCount struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

// IssueProgress is an issue's progress as GitHub counts an issue's: Tasks the task-list items
// (`- [ ]` / `- [x]`, nested lists included) of its primary document as its latest version
// renders, nil when that document has none (or has not been counted yet, which the background
// count after a deploy closes); Children its direct children (every status, icebox included),
// done being `status = 'done'`, nil when it has none. Tasks is read from the counts a version
// write stores on the issue (tasks_done, tasks_total); Children is computed from the children's
// statuses on every read. It sits on every issue of the read, the list and the pinned list, and
// never on an event payload, which is why it is a field of displaymodel.IssueSummary and of the
// read response rather than of Issue.
type IssueProgress struct {
	Tasks    *ProgressCount `json:"tasks"`
	Children *ProgressCount `json:"children"`
}

// IssueAdvance is one `advances` relation of an issue as a read answers it: the priority the
// work advances, and whether the issue states the relation itself or inherits it from an issue
// above it. Every read answers entries rather than bare ids, because the two cannot be told
// apart by an id alone and only an own relation is a write's to retract. A write carries the
// other shape, a bare list of priority ids, which states the issue's own relations and nothing
// else (internal/dispatch/api/issues/issuekit/issue_advances.go).
type IssueAdvance struct {
	ID        string `json:"id"`
	Inherited bool   `json:"inherited"`
}

// Route statuses: whether an issue's route reaches a running session right now.
const (
	// RouteLive is a role whose holder is live, or a routed session that is live.
	RouteLive = "live"
	// RouteHolderUnresponsive is a role whose holder, or a routed session that, is past the
	// listener's live window and inside its gone horizon: it has missed heartbeats, it has not
	// ended, and it still holds its role and its claims. The route reaches it - a message is
	// stored for it and waits - so it is told apart from RouteLive, never folded into
	// RouteNoHolder (dispatch://INFRA-392).
	RouteHolderUnresponsive = "holder_unresponsive"
	// RouteNoHolder is a role nobody holds (unclaimed, or its holder gone), or a session the
	// registry holds no live or unresponsive record of. A read also answers it to a reader who may
	// not see the session that the route reaches, or the project of its role.
	RouteNoHolder = "no_holder"
	// RouteUnknown is a route read while the listener gave no list to judge it by; it is never
	// read as live, nor as no_holder.
	RouteUnknown = "unknown"
)

// ClaimHolderUnknown is what an issue read says about the session holding its claim when it
// cannot judge: the listener gave it no list. A reader who may not see that session gets it too,
// while the claim cannot be taken. It is this read's own answer and never a state the registry
// reports - those are the registry's own three, which a reader names through the listener client
// (envoy.StateLive, envoy.StateUnresponsive, envoy.StateGone).
const ClaimHolderUnknown = "unknown"

// IssueClaimLiveness is what an issue read says about the session holding its claim: its state,
// when it was last seen, and from when another agent may take or release the claim without a
// person's force. Like IssueRouteReach it is resolved on read from the server's copy of the
// listener's session list, at most 5 s old, stored in no table and never part of an event
// payload - which is why it sits beside Issue rather than in IssueClaim, the payload of every
// issue.claimed and issue.released event. A claim write judges the holder again, against the
// listener's authoritative per-session read, so a read and a write of the same moment can
// disagree by the age of that copy.
//
// Every field is null when nobody holds the issue, and when a person does: a human holder has no
// session state to read, and only a person releases their claim. TakeableAt is null for a live
// holder, which no waiting frees, and for an unknown one, which the read cannot judge.
//
// To a reader who may not see the session that holds the claim, HolderState is gone and TakeableAt the
// time of the read where the claim can be taken, and else HolderState is unknown. LastSeen is null.
type IssueClaimLiveness struct {
	HolderState *string    `json:"holder_state"`
	LastSeen    *time.Time `json:"last_seen"`
	TakeableAt  *time.Time `json:"takeable_at"`
}

// DuplicateCandidate is a potential duplicate issue proposed before creation.
type DuplicateCandidate struct {
	Key         string `json:"key"`
	Title       string `json:"title"`
	Status      string `json:"status" closedset:"issue_status"`
	Snippet     string `json:"snippet"`
	SharedTerms int    `json:"shared_terms"`
	Href        string `json:"href"`
}

// NearCopyCheck is one row of near_copy_checks: one answer the near-copy gate gave an issue
// create. Outcome is refused (the gate refused it and nothing was written: every 409
// POSSIBLE_DUPLICATE has this row, written before the answer; so does a refusal whose row landed
// unseen when the create let in past it then failed), forced (written past a refusal with
// `force`), nudged (written, its closest open issue named as a likely duplicate), passed (written
// with nothing named, forced or not) or not_made (the gate made no check that could stop the
// create, and it went in unchecked), and Reason says why a check was not made: bound (the read ran
// out of its bound or its request went away), failed (the read failed) or unrecorded (the read
// found a near copy, but the row of its refusal could not be confirmed, so it refused nothing);
// null for every other outcome. Force is whether the create asked for `force`.
//
// Spec is the spec as sent, held for a refused create alone, which has no issue to hold it ("" for
// one that sent none); it is absent from a list of checks and from every other row.
// SpecSHA256 is the spec's sha256 in hex on every row. Issue is the issue the create wrote, null
// for a refusal. Candidates are the candidates the gate read at or above NudgeScore, at most
// five, best score first, with each one's title as it then stood; RefuseScore and NudgeScore are
// the bars the build read them against, and BuildCommit is the legion commit it was built from,
// null for a build nothing stamped. ReadMS is how long the create waited on the gate's read, in
// milliseconds, from the gate's start until the read returned, its transaction's rollback
// included, and ReadStage the step the read was in when it answered or ended: connect (taking a
// pool connection, opening the read transaction and reading the creator's access), terms (picking
// the new text's rarest words), keys (reading the lexemes the project's issue keys give) or score
// (scoring the project's open issues, which every answered read ends in); a row whose reason is
// bound or failed says by them at which step its read was waiting. Both are null together on a row
// written before Dispatch recorded them.
type NearCopyCheck struct {
	ID          string                   `json:"id"`
	CreatedAt   time.Time                `json:"created_at"`
	Project     string                   `json:"project"`
	ActorKind   string                   `json:"actor_kind"`
	ActorID     string                   `json:"actor_id"`
	Outcome     string                   `json:"outcome" enum:"refused,forced,nudged,passed,not_made"`
	Reason      *string                  `json:"reason" enum:"bound,failed,unrecorded"`
	Force       bool                     `json:"force"`
	Title       string                   `json:"title"`
	Spec        *string                  `json:"spec,omitempty"`
	SpecSHA256  string                   `json:"spec_sha256"`
	Parent      *string                  `json:"parent"`
	Issue       *string                  `json:"issue"`
	Candidates  []NearCopyCheckCandidate `json:"candidates"`
	RefuseScore float64                  `json:"refuse_score"`
	NudgeScore  float64                  `json:"nudge_score"`
	BuildCommit *string                  `json:"build_commit"`
	ReadMS      *int                     `json:"read_ms"`
	ReadStage   *string                  `json:"read_stage" enum:"connect,terms,keys,score"`
}

// NearCopyCheckCandidate is one issue the near-copy gate read for a create, with the score it
// read and the title the issue held at that moment.
type NearCopyCheckCandidate struct {
	Key   string  `json:"key"`
	Title string  `json:"title"`
	Score float64 `json:"score"`
}

// IssueChild is a child item embedded in an issue detail response. The subtree counts
// include the child itself, every status (icebox included); done is `status = 'done'`.
// ActiveAt is the newest updated_at anywhere in the child's subtree. Needs and Claim are the
// child's own, each left out when it has none: Needs the sorted keys of the issues it waits on,
// the elements of Issue's blocked_by, and Claim the claim holding it, in Issue's shape.
// Blockers describes those issues in key order, or [] when there are none. PlanNeeds is the
// child's stored qualified plan needs into other issues, as IssuePlanNeed names them, left out
// when it holds none or the read did not read them.
type IssueChild struct {
	Key           string          `json:"key"`
	Title         string          `json:"title"`
	Status        string          `json:"status" closedset:"issue_status"`
	SubtreeDone   int             `json:"subtree_done"`
	SubtreeTotal  int             `json:"subtree_total"`
	ActiveAt      time.Time       `json:"active_at"`
	ExternalLinks []ExternalLink  `json:"external_links"`
	Needs         []string        `json:"needs,omitempty"`
	PlanNeeds     []IssuePlanNeed `json:"plan_needs,omitempty"`
	Blockers      []IssueBlocker  `json:"blockers" nullable:"false"`
	Claim         *IssueClaim     `json:"claim,omitempty"`
}

// IssueBlocker is an issue that a child waits on, as it stood at the time of the read.
type IssueBlocker struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status" closedset:"issue_status"`
}

// IssuePlanNeed is one qualified plan need from a waiting task to another issue or a task of it.
// Issue names the issue at the far end of the read. Task identifies the waiting task and Reference
// is the qualified reference as stored in its plan.
type IssuePlanNeed struct {
	Issue     string `json:"issue"`
	Task      string `json:"task"`
	Reference string `json:"reference"`
}

// IssueEventCause is IssueEventPayload.Cause: the kind of write that changed the issue, and the
// issue that write was of.
type IssueEventCause struct {
	Kind  string `json:"kind"`
	Issue string `json:"issue"`
}

// ForcedCreate is IssueEventPayload.Forced: what the near-copy refusal named when a create went
// past it with `force`. Past carries no omitempty and no omitzero, so an empty list survives the
// write: that is the create whose check did not answer, which the weekly count reports apart
// from the overrides.
type ForcedCreate struct {
	Past []string `json:"past"`
}

// NewIssueEventPayload builds the payload of an `issue.*` event. A write that indexes no text
// (a patch, a close) passes an empty ReferenceChanges.
func NewIssueEventPayload(issue Issue, changes ReferenceChanges) IssueEventPayload {
	NormalizeIssueDependencies(&issue.BlockedBy, &issue.Needs)
	return IssueEventPayload{
		Issue:                   issue,
		ReferenceChangesPayload: NewReferenceChangesPayload(changes),
	}
}

// StatusChangeAnswer is an issue after a change of its status, and each issue that the change moved.
type StatusChangeAnswer struct {
	Issue   Issue               `json:"issue"`
	Changed []StatusChangeEntry `json:"changed" nullable:"false"`
}

// AnswersIssue has the repeat of each answer that holds this one cut to the issues that its caller sees.
func (StatusChangeAnswer) AnswersIssue() bool { return true }

// StatusChangeEntry is one issue that a change of a status moved.
type StatusChangeEntry struct {
	Key             string  `json:"key"`
	Status          string  `json:"status" closedset:"issue_status"`
	Parent          *string `json:"parent"`
	PreviousLastSeq int     `json:"previous_last_seq"`
	Issue           *Issue  `json:"issue,omitempty"`
}

// StatusChangeRefusal refuses a change of a status, with the issues that it moved before.
type StatusChangeRefusal struct {
	Code    string              `json:"code"`
	Error   string              `json:"error"`
	Changed []StatusChangeEntry `json:"changed"`
}

// StatusChangeConflict is a StatusChangeRefusal that names the issues whose status is in the way.
type StatusChangeConflict struct {
	Code    string                      `json:"code"`
	Error   string                      `json:"error"`
	Issues  []ParentStatusConflictIssue `json:"issues"`
	Changed []StatusChangeEntry         `json:"changed"`
}

// ParentStatusConflictIssue is an issue whose status is in the way of a write, by the rule of a parent's and its children's status.
type ParentStatusConflictIssue struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Status   string `json:"status" closedset:"issue_status"`
	Relation string `json:"relation"`
	Of       string `json:"-" dispatch:"private"`
	Reason   string `json:"-" dispatch:"private"`
	Project  string `json:"-" dispatch:"private"`
	Private  bool   `json:"-" dispatch:"private"`
}

// ParentStatusConflictBody refuses a write whose status is out of line with those issues.
type ParentStatusConflictBody struct {
	Code   string                      `json:"code"`
	Error  string                      `json:"error"`
	Issues []ParentStatusConflictIssue `json:"issues"`
}

// ForeignChildOpen is an open child of another project.
type ForeignChildOpen struct {
	Key     string `json:"key"`
	Project string `json:"project"`
	Status  string `json:"status" closedset:"issue_status"`
	Private bool   `json:"-" dispatch:"private"`
}

// ForeignChildOpenError refuses to accept an issue while children of other projects are open.
type ForeignChildOpenError struct {
	Code   string             `json:"code"`
	Error  string             `json:"error"`
	Issues []ForeignChildOpen `json:"issues"`
}

// IssueNeedsChange names the keys that a write added to what an issue waits for, and those that it removed.
type IssueNeedsChange struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

// Moved reports whether the write changed a link.
func (change IssueNeedsChange) Moved() bool {
	return len(change.Added) > 0 || len(change.Removed) > 0
}

// IssuePatchAnswer is an issue after a write of its fields.
type IssuePatchAnswer struct {
	Issue
	NeedsChange      *IssueNeedsChange `json:"needs_change,omitempty"`
	AdmissionChecked bool              `json:"admission_checked,omitempty"`
}

// AnswersIssue has the repeat of each answer that holds this one cut to the issues that its caller sees.
func (IssuePatchAnswer) AnswersIssue() bool { return true }

// IssueChange is the issue after a write of it, and the other issues that a change of its status moved.
type IssueChange struct {
	IssuePatchAnswer `dispatch:"private"`
	Changed          *[]StatusChangeEntry `json:"changed,omitempty"`
}

// IssueCloseActor is who sent a close request.
type IssueCloseActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// IssueCloseRecord is the record of a close request, and how it ended.
type IssueCloseRecord struct {
	Issue            string              `json:"issue"`
	RequestID        string              `json:"request_id" format:"uuid"`
	ExpectedRevision int64               `json:"expected_revision" minimum:"0"`
	Actor            IssueCloseActor     `json:"actor"`
	Outcome          string              `json:"outcome" enum:"closed,already_closed,refused"`
	Code             *string             `json:"code" enum:"CLOSE_REVISION_STALE,CLOSE_CHILD_OPEN,CLOSE_PULL_REQUEST_OPEN,CLOSE_DELIVERY_MISSING,CLOSE_CHECK_FAILED,CLOSE_CHECK_PENDING,CLOSE_DEFECT_OPEN,CLOSE_ASK_OPEN"`
	Reason           string              `json:"reason"`
	Revision         int64               `json:"revision" minimum:"0"`
	AnsweredAt       time.Time           `json:"answered_at"`
	ReasonDetails    []CloseReasonDetail `json:"-" dispatch:"private"`
	RequestReason    string              `json:"-" dispatch:"private"`
}

// CloseReasonDetail is one thing that a refused close names, for a reader who may not see it.
type CloseReasonDetail struct {
	Key      string               `json:"key,omitempty"`
	Project  string               `json:"project,omitempty"`
	Delivery *CloseDeliveryReason `json:"delivery,omitempty"`
}

// CloseDeliveryReason says which delivery a refused close waits for.
type CloseDeliveryReason struct {
	Base                   string              `json:"base"`
	Joins                  []CloseDeliveryJoin `json:"joins"`
	UnknownDefaultBranches []string            `json:"unknown_default_branches,omitempty"`
}

// CloseDeliveryJoin is a pull request that joins the protected merge of another.
type CloseDeliveryJoin struct {
	Input   string  `json:"input"`
	Pull    string  `json:"pull"`
	Project *string `json:"project"`
}

// IssueCloseBlocker is one rule that keeps an issue's verified close back, and what breaks it.
type IssueCloseBlocker struct {
	Rule   string                    `json:"rule" enum:"CLOSE_CHILD_OPEN,CLOSE_PULL_REQUEST_OPEN,CLOSE_DELIVERY_MISSING,CLOSE_CHECK_FAILED,CLOSE_CHECK_PENDING,CLOSE_DEFECT_OPEN,CLOSE_ASK_OPEN"`
	Keys   []string                  `json:"keys" nullable:"false"`
	Count  int                       `json:"count" minimum:"0"`
	Checks []IssueCloseCheckDelivery `json:"checks,omitempty" description:"The check and delivery for each outstanding result at a delivered merge."`
}

// IssueCloseCheckDelivery is a check at one delivered merge.
type IssueCloseCheckDelivery struct {
	Check       string `json:"check"`
	Repository  string `json:"repository"`
	PullRequest int    `json:"pull_request,omitempty" minimum:"1"`
	MergeCommit string `json:"merge_commit"`
	ResultID    string `json:"result_id,omitempty"`
}

// IssueCloseVerification lists the delivered merges of an issue and the checks that each still owes.
type IssueCloseVerification struct {
	Selection  string                           `json:"-" dispatch:"private"`
	Deliveries []IssueCloseVerificationDelivery `json:"deliveries" nullable:"false"`
}

// IssueCloseVerificationDelivery is one delivered merge, and the checks that it still owes.
type IssueCloseVerificationDelivery struct {
	Repository  string                  `json:"repository"`
	PullRequest int                     `json:"pull_request,omitempty" minimum:"1"`
	MergeCommit string                  `json:"merge_commit"`
	HasResult   bool                    `json:"has_result" description:"A current recorded result of an applicable check tested a build containing this merge."`
	Checks      []IssueOutstandingCheck `json:"checks" nullable:"false"`
}

// IssueOutstandingCheck is a check that a delivered merge still owes.
type IssueOutstandingCheck struct {
	Check    string `json:"check"`
	ResultID string `json:"result_id,omitempty"`
}

// Milestone holds the plan work grouped under a single outcome of an issue.
type Milestone struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	Order           int            `json:"order"`
	Tasks           []string       `json:"tasks" nullable:"false"`
	DoneAt          *time.Time     `json:"done_at"`
	DueDate         *string        `json:"due_date"`
	DueDateBy       *Actor         `json:"due_date_by"`
	DueDateSetAt    *time.Time     `json:"due_date_set_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	UpdatedBy       Actor          `json:"updated_by"`
	Issues          []string       `json:"issues" nullable:"false"`
	WaitsFor        MilestoneWaits `json:"-"`
	ExpectedAt      *time.Time     `json:"expected_at" required:"true"`
	ExpectedFirstAt *time.Time     `json:"expected_first_at" required:"true"`
	ExpectedSetAt   *time.Time     `json:"expected_set_at" required:"true"`
	ExpectedSetBy   *Actor         `json:"expected_set_by" required:"true"`
	Status          *string        `json:"status" required:"true" enum:"not_started,under_way,blocked"`
	StatusNote      *string        `json:"status_note" required:"true" maxLength:"200"`
	StatusSetAt     *time.Time     `json:"status_set_at" required:"true"`
	StatusSetBy     *Actor         `json:"status_set_by" required:"true"`
}

// MilestoneWaits holds the milestones, issues and asks that one milestone waits for.
type MilestoneWaits struct {
	Milestones []string `json:"milestones" nullable:"false"`
	Issues     []string `json:"issues" nullable:"false"`
	Asks       []string `json:"asks" nullable:"false"`
}

// StatusChangeFrom compares the explicit status and its reason.
func (milestone Milestone) StatusChangeFrom(before *Milestone) *MilestoneStatusChange {
	var previousStatus, previousNote *string
	if before != nil {
		previousStatus, previousNote = before.Status, before.StatusNote
	}
	noteChanged := milestoneTextChanged(previousNote, milestone.StatusNote)
	if !noteChanged && !milestoneTextChanged(previousStatus, milestone.Status) {
		return nil
	}
	return &MilestoneStatusChange{Before: previousStatus, After: milestone.Status, NoteChanged: noteChanged}
}

func milestoneTextChanged(before, after *string) bool {
	return before != after && (before == nil || after == nil || *before != *after)
}
