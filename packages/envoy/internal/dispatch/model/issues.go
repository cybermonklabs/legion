package model

import (
	"fmt"
	"regexp"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
)

// ExternalLink connects a native issue to an external tracker item.
type ExternalLink struct {
	URL  string `json:"url"`
	Kind string `json:"kind,omitempty"`
}

// IssueComponents is an issue's effective component attachment, resolved on
// read: the nearest ancestor of the issue's own project with its own
// attachment (either mode) decides, and InheritedFrom names it when that
// ancestor is not the issue itself. Mode "inherit" with no InheritedFrom means
// no issue of its project on the parent chain chose — the issue is unassigned.
// IDs is the effective set of live component ids; Unknown the effective member
// ids a re-import has since retired (kept, never dropped). Reason is set for
// mode "none".
type IssueComponents struct {
	Mode          string   `json:"mode"`
	IDs           []string `json:"ids"`
	Unknown       []string `json:"unknown"`
	Reason        *string  `json:"reason"`
	InheritedFrom *string  `json:"inherited_from"`
}

// IssueEligibility records whether any blocked_by target still holds the issue.
// A response that did not read eligibility omits both fields.
type IssueEligibility struct {
	Eligible      *bool    `json:"eligible,omitempty"`
	UnmetBlockers []string `json:"unmet_blockers,omitzero"`
}

func NewIssueEligibility(unmet []string) IssueEligibility {
	if unmet == nil {
		unmet = []string{}
	}
	eligible := len(unmet) == 0
	return IssueEligibility{Eligible: &eligible, UnmetBlockers: unmet}
}

// Issue is the complete native issue record.
type Issue struct {
	Key              string   `json:"key"`
	Project          string   `json:"project"`
	Number           int      `json:"number"`
	Title            string   `json:"title"`
	Status           string   `json:"status" closedset:"issue_status"`
	Priority         *int     `json:"priority"`
	ResolvedPriority *int     `json:"resolved_priority"`
	PriorityFrom     *string  `json:"priority_from"`
	Rank             string   `json:"rank"`
	Labels           []string `json:"labels"`
	Parent           *string  `json:"parent"`
	BlockedBy        []string `json:"blocked_by"`
	Needs            []string `json:"needs"`
	IssueEligibility
	Advances               []IssueAdvance  `json:"advances"`
	AdvancesRevision       int64           `json:"advances_revision"`
	Assignee               *string         `json:"assignee"`
	Claim                  *IssueClaim     `json:"claim"`
	Components             IssueComponents `json:"components"`
	ExternalLinks          []ExternalLink  `json:"external_links"`
	Route                  *string         `json:"route"`
	Repo                   *string         `json:"repo"`
	ResolvedRepo           *string         `json:"resolved_repo"`
	DueDate                *string         `json:"due_date"`
	CreatedBy              *Actor          `json:"created_by"`
	CreatedAt              time.Time       `json:"created_at"`
	UpdatedAt              time.Time       `json:"updated_at"`
	ClosedAt               *time.Time      `json:"closed_at"`
	CancelledCloseSeq      int64           `json:"cancelled_close_seq,omitempty"`
	PrimaryArtifactID      string          `json:"primary_artifact_id"`
	VerificationArtifactID string          `json:"verification_artifact_id"`
	PlanArtifactID         string          `json:"plan_artifact_id"`
	// kept for one release: compat-objects
	DecisionsArtifactID string `json:"decisions_artifact_id"`
	LastSeq             int    `json:"last_seq"`
	RankRevision        *int64 `json:"rank_revision,omitempty"`
}

// Route status reasons: why a route reads RouteUnknown.
const (
	// RouteReasonRefilling is a listener that answered its refilling 503: its copy of the agent
	// list cannot be served yet, so a missing row there says nothing about the route.
	RouteReasonRefilling = "refilling"
	// RouteReasonUnreachable is a listener that is not configured, did not answer in time, or
	// failed in any other way.
	RouteReasonUnreachable = "unreachable"
)

// IssueRouteReach is whether an issue's route reaches anyone: resolved on read from the one stored
// copy of the listener's session list every server process judges by, at most 5 s old, never
// stored on the issue and never part of an event payload, which is why it sits beside Issue in a
// read response rather than in it. Every field is null for an issue with no route; RouteHolder
// names the session when RouteStatus is RouteLive or RouteHolderUnresponsive - the route reaches
// that session either way - and RouteStatusReason says why only when RouteStatus is RouteUnknown.
// To a reader who may not see that session or the project of the role, RouteStatus is RouteNoHolder.
type IssueRouteReach struct {
	RouteStatus       *string `json:"route_status"`
	RouteHolder       *string `json:"route_holder"`
	RouteStatusReason *string `json:"route_status_reason"`
}

// IssueEventPayload is the wire payload of every `issue.*` event: the issue's own fields, flat,
// plus what the write moved in the reference graph. A new issue's spec text is indexed in the
// creating transaction, so `issue.created` names the nodes that body cited.
//
// issue.created, issue.updated and issue.closed also say what the write changed, read in its own
// transaction: Changed names each field whose value the write moved, as api's IssueChangedFields
// names them (for issue.created every field the new issue holds a value in), Ancestors the
// issue's parent chain, parent first up to the root ([] for a root), and ThreadLogins, only when
// the status or the assignee moved, whose Inbox rows the write can move (issuekit's queueChange): for
// a close or a reopen every login with a Replies row on one of the issue's open asks, read by the
// event's own insert, after the ask writes the transaction queued before it
// (events.IssueLoginsOf), for an assignee move the assignee the issue was taken from and the
// one it was given to, for the two together the sorted union of both, and for any other status
// move []. Each is absent from an event written before them.
//
// An issue.updated whose Changed names only resolved_priority, priority_from or both is the quiet
// event of J3 (dispatch://INFRA-5793): a write of an issue's own priority or of its parent that
// moves what the issue passes down appends one on each issue under it that takes its priority
// from it (api's queueInheritedPriorityEvents). events.Quiet answers true for it, and no other
// issue.updated names only those two fields.
//
// Forced is on an `issue.created` alone, and only when the create went in with `force` and the
// near-copy refusal would have stopped it: Past names the issues that refusal named, and is the
// empty list when the check did not answer. A forced create the refusal would not have stopped
// carries no Forced at all, so the three states are told apart (dispatch://INFRA-1160/spec#b-r3).
//
// NoTitle marks a payload read from a stored one whose title is absent or null, and
// NoResolvedPriority one that names no resolved_priority at all: null is an issue with none.
type IssueEventPayload struct {
	Issue
	NoTitle            bool `json:"-"`
	NoResolvedPriority bool `json:"-"`
	ReferenceChangesPayload
	Changed                  []string                `json:"changed,omitzero"`
	Reason                   *string                 `json:"reason,omitempty"`
	Ancestors                []string                `json:"ancestors,omitzero"`
	ThreadLogins             []string                `json:"thread_logins,omitzero"`
	Forced                   *ForcedCreate           `json:"forced,omitempty"`
	P0Role                   string                  `json:"p0_role,omitempty"`
	StatusRights             *bool                   `json:"status_rights,omitempty"`
	StatusRole               string                  `json:"status_role,omitempty"`
	LegionLabelChange        string                  `json:"legion_label_change,omitempty" enum:"added,removed"`
	WriteID                  string                  `json:"write_id,omitempty"`
	AcceptancePreviousStatus string                  `json:"acceptance_previous_status,omitempty"`
	ClosedByPerson           bool                    `json:"closed_by_person,omitempty"`
	Cause                    *IssueEventCause        `json:"cause,omitempty"`
	OpeningGitHubReference   *OpeningGitHubReference `json:"opening_github_reference,omitempty"`
	Close                    *IssueCloseMark         `json:"close,omitempty"`
	FinalClosedAt            bool                    `json:"-"`
}

// OpeningGitHubReference records the native import's original repository, number and verified kind.
type OpeningGitHubReference = report.OpeningGitHubReference

const (
	IssueCloseVerified = "verified"
	IssueCloseOrdinary = "ordinary"
	// IssueCloseCancelled identifies a reasoned close without verified delivery.
	IssueCloseCancelled = "cancelled"
)

type IssueCloseMark struct {
	Disposition              string                          `json:"disposition"`
	RequestID                *string                         `json:"request_id"`
	Actor                    Actor                           `json:"actor"`
	FoldedInto               string                          `json:"folded_into,omitempty"`
	Reason                   string                          `json:"reason,omitempty"`
	ExpectedSeq              int64                           `json:"expected_sequence,omitempty"`
	ProductionResultsPending bool                            `json:"production_results_pending,omitempty" dispatch:"private"`
	ProductionChecks         map[string]CloseProductionCheck `json:"production_checks,omitempty" dispatch:"private"`
}

type CloseProductionCheck struct {
	Artifact string `json:"artifact"`
	Version  int    `json:"version"`
	Repo     string `json:"repo"`
	Program  string `json:"program"`
	Deploy   int64  `json:"deploy"`
	Commit   string `json:"commit,omitempty"`
}

// IssueEventCauseRank is the kind of the cause of an issue.updated that a board move between
// equal neighbours appended on an issue of their run.
const IssueEventCauseRank = "rank"

// IssueEventCauseStatus is the kind of the cause of an event of an issue that a state write of
// another issue moved. The event's Reason was given on that other issue, so a reader who may not
// see it gets neither.
const IssueEventCauseStatus = "status"

// NormalizeIssueDependencies derives both response spellings from the stored blocked_by list.
// An issue with no stored dependencies answers two empty arrays, never null.
func NormalizeIssueDependencies(blockedBy, needs *[]string) {
	if *blockedBy == nil {
		*blockedBy = []string{}
	}
	*needs = *blockedBy
}

// WithOwnerLastSeq is the payload carrying seq as the issue's last_seq. An issue event's payload
// holds the issue row as the event leaves it, and the event's own sequence is what that row's
// last_seq becomes when it is appended, so the append derives both from one expression
// (events.Broker.QueueAppend) and no writer counts the events queued before its own.
func (p IssueEventPayload) WithOwnerLastSeq(seq int) any {
	p.LastSeq = seq
	return p
}

// WithRankRevision records the rank revision from the issue row at event insertion, as the
// issue's own rank_revision (Issue.RankRevision): the payload names it once.
func (p IssueEventPayload) WithRankRevision(revision *int64) any {
	p.Issue.RankRevision = revision
	return p
}

// WithOwnerClosedAt is the payload carrying closedAt as the issue's closed_at. A close stamps the
// row's closed_at again after it read the row back (issuekit's queueChange), so the append of its
// issue.closed takes closed_at from the row, as it takes last_seq (events.Broker.QueueAppend), and
// the payload records the stamp that the row keeps.
func (p IssueEventPayload) WithOwnerClosedAt(closedAt *time.Time) any {
	p.ClosedAt = closedAt
	return p
}

// TakesOwnerClosedAt marks a supplemental closed snapshot that must use the row's final stamp.
func (p IssueEventPayload) TakesOwnerClosedAt() bool { return p.FinalClosedAt }

func (p IssueEventPayload) WithEligibility(unmet []string) any {
	p.IssueEligibility = NewIssueEligibility(unmet)
	return p
}

const IssueEligibilityChangedEventType = "issue.eligibility_changed"

type IssueEligibilityChangedEventPayload struct {
	Key string `json:"key"`
	IssueEligibility
}

func (p IssueEligibilityChangedEventPayload) WithEligibility(unmet []string) any {
	p.IssueEligibility = NewIssueEligibility(unmet)
	return p
}

// Route is a validated issue delivery route.
type Route struct {
	Kind string
	ID   string
}

// IssueStatusTriage is the status every issue is created in: nobody has decided yet whether the
// work is wanted. It is named because a write's advice reads it (api.computeWriteAdvice resolves
// who owns the status only there), and one spelling is better than two.
const IssueStatusTriage = contracts.IssueStatusTriage

// IssueStatuses is the canonical Legion issue lifecycle.
var IssueStatuses = contracts.IssueStatuses()

// IsIssueStatus reports whether status belongs to the Legion lifecycle.
func IsIssueStatus(status string) bool {
	return contracts.IsIssueStatus(status)
}

// RoleRoutePattern and SessionRoutePattern are the two forms of an issue's delivery route, each
// with its name or id as the one group. ParseRoute compiles them, and SQL reads them with
// `substring(route from <pattern>)`. The database's trigger issues_route_parses holds a copy of both,
// so a change here needs a migration that changes the trigger too.
const (
	RoleRoutePattern    = `^role:([a-z0-9-]+)$`
	SessionRoutePattern = `^session:([A-Za-z0-9_-]+)$`
)

var (
	roleRoutePattern    = regexp.MustCompile(RoleRoutePattern)
	sessionRoutePattern = regexp.MustCompile(SessionRoutePattern)
)

// ParseRoute validates and decomposes one supported issue delivery route.
func ParseRoute(s string) (Route, error) {
	if match := roleRoutePattern.FindStringSubmatch(s); match != nil {
		return Route{Kind: "role", ID: match[1]}, nil
	}
	if match := sessionRoutePattern.FindStringSubmatch(s); match != nil {
		return Route{Kind: "session", ID: match[1]}, nil
	}
	return Route{}, fmt.Errorf("invalid route %q", s)
}
