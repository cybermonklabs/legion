package model

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ExternalLink connects a native issue to an external tracker item.
type ExternalLink struct {
	URL  string `json:"url"`
	Kind string `json:"kind,omitempty"`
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
// else (internal/dispatch/api/issue_advances.go).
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
	// registry holds no live or unresponsive record of.
	RouteNoHolder = "no_holder"
	// RouteUnknown is a route read while the listener gave no list to judge it by; it is never
	// read as live, nor as no_holder.
	RouteUnknown = "unknown"
)

// ClaimHolderUnknown is what an issue read says about the session holding its claim when it
// cannot judge: the listener gave it no list. It is this read's own answer and never a state the
// registry reports - those are the registry's own three, which a reader names through the
// listener client (envoy.StateLive, envoy.StateUnresponsive, envoy.StateGone).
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
type IssueClaimLiveness struct {
	HolderState *string    `json:"holder_state"`
	LastSeen    *time.Time `json:"last_seen"`
	TakeableAt  *time.Time `json:"takeable_at"`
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
// one that sent none); it is absent from a page (NearCopyChecksPage) and from every other row.
// SpecSHA256 is the spec's sha256 in hex on every row. Issue is the issue the create wrote, null
// for a refusal. Candidates are the candidates the gate read at or above NudgeScore, at most
// five, best score first, with each one's title as it then stood; RefuseScore and NudgeScore are
// the bars the build read them against, and BuildCommit is the legion commit it was built from,
// null for a build nothing stamped. ReadMS is how long the create waited on the gate's read, in
// milliseconds, from the gate's start until the read returned, its transaction's rollback
// included, and ReadStage the step the read was in when it answered or ended: connect (taking a
// pool connection and opening the read transaction), terms (picking the new text's rarest words),
// keys (reading the lexemes the project's issue keys give) or score (scoring the project's open
// issues, which every answered read ends in); a row whose reason is bound or failed says by them
// at which step its read was waiting. Both are null together on a row written before Dispatch
// recorded them.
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

// NearCopyChecksPage is GET /api/v1/near-copy-checks: one project's near-copy gate answers
// recorded within [From, To), oldest first, at most the page's limit. Project, From and To echo
// the query, From and To null when not given. NextAfter is the id to pass as ?after= for the
// next page, null when this page holds the last row the window selects.
type NearCopyChecksPage struct {
	Project   string          `json:"project"`
	From      *time.Time      `json:"from"`
	To        *time.Time      `json:"to"`
	Checks    []NearCopyCheck `json:"checks"`
	NextAfter *string         `json:"next_after"`
}

// IssueChild is a child item embedded in an issue detail response. The subtree counts
// include the child itself, every status (icebox included); done is `status = 'done'`.
// ActiveAt is the newest updated_at anywhere in the child's subtree. Needs and Claim are the
// child's own, each left out when it has none: Needs the sorted keys of the issues it waits on,
// the elements of Issue's blocked_by, and Claim the claim holding it, in Issue's shape.
// Blockers describes those issues in key order, or [] when there are none.
type IssueChild struct {
	Key           string         `json:"key"`
	Title         string         `json:"title"`
	Status        string         `json:"status"`
	SubtreeDone   int            `json:"subtree_done"`
	SubtreeTotal  int            `json:"subtree_total"`
	ActiveAt      time.Time      `json:"active_at"`
	ExternalLinks []ExternalLink `json:"external_links"`
	Needs         []string       `json:"needs,omitempty"`
	Blockers      []IssueBlocker `json:"blockers" nullable:"false"`
	Claim         *IssueClaim    `json:"claim,omitempty"`
}

// IssueBlocker is an issue that a child waits on, as it stood at the time of the read.
type IssueBlocker struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status"`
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

// HandoffSummary is one phase handoff without its body: what GET /api/v1/issues/{key}/handoffs
// lists, newest first, and what POST /api/v1/issues/{key}/handoffs/{phase} answers; GET
// /api/v2/issues/{key}/handoffs lists it as each row's handoff (api.handoffV2), and POST
// /api/v2/issues/{key}/handoffs answers it. Phase is a lowercase slug (Legion writes plan,
// implement, test and review), Version counts from 1 within the issue and phase, and Author is the
// session that wrote it. CheckStatesSerial is the serial of the issue's newest
// check.state_changed event (CheckStateChangedEventPayload.Serial) before a test handoff's
// handoff.recorded, where an earlier release stored one (handoffs.check_states_serial); a test
// handoff of this release waits for no check state and stores none (api.recordHandoff), so every
// handoff it writes omits it. StepSession is the session of the step the handoff reports, which the
// Legion daemon of the issue's own project names when it writes the handoff a step's completion
// carries as itself (api.handoffStepSession, handoffs.step_session); a handoff an agent writes of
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
// empty list or anything but a list of texts. The member's name is matched exactly, as the
// handoff's readers (agent-infra's issue-stages-fill.py) read it. The body is stored as text, which
// holds an escaped U+0000 (`\u0000`) as written, but the event is jsonb, which holds no U+0000, so
// each U+0000 a text decodes to rides the event as U+FFFD (text.StorableReplacement): the handoff
// still waits, and its write never fails on the event.
func HandoffWaitsFor(body string) []string {
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &object) != nil {
		return nil
	}
	var members []any
	if json.Unmarshal(object["waits_for"], &members) != nil || len(members) == 0 {
		return nil
	}
	waits := make([]string, 0, len(members))
	for _, member := range members {
		wait, ok := member.(string)
		if !ok {
			return nil
		}
		waits = append(waits, text.StorableReplacement(wait))
	}
	return waits
}
