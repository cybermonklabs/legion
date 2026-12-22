package api

// v2_issues.go is the issues of /api/v2 (R1 of dispatch://INFRA-4071/spec).
// A route runs the work its /api/v1 route runs,
// the patch's status-change
// form running POST /api/v1/issues/{key}/status-change's; a {session_id} keeps the answer /api/v1
// gives it (R7).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// resultMissingRefusal is the refusal of a result id no check result has
// (dispatch://INFRA-4071/spec R7).
var resultMissingRefusal = apicode.Refusal{Condition: apicode.ResultMissing, Code: apicode.ResultNotFound}

// stepMissingRefusal is the refusal of a step record id no record holds, under a write that does
// not name the run's identity and so cannot make one (dispatch://INFRA-4071/spec R7).
var stepMissingRefusal = apicode.Refusal{Condition: apicode.StepMissing, Code: apicode.StepNotFound}

// stepRecordText is what a step route's description says of the record it answers.
const stepRecordText = "attempt its place among the issue's runs of the same task, step and kind from 1, rating and " +
	"rating_reason a retro's alone, experiment and variant the experiment a draw put the issue in and the " +
	"variant it drew there, start_commit, end_commit and fix_check the commits the run's task's head was at " +
	"when it started and when it ended and the block id of the CI check a fix run fixes, and repo and " +
	"pull_request the pull request the run worked on, its repository as owner/name and its number, each null " +
	"where the run holds none"

// stepEventText is what every route that writes a step record says of the event that write
// appends, written once because the four rows that write one append the same event.
const stepEventText = "A closed issue takes a write too, and a write that sets a field appends one step.recorded, " +
	"carrying the record as this route answers it and changed, the fields that write set; a write that sets no " +
	"field appends none. The event is published on notifications.dispatch.record.<PROJECT>.<KEY>.step.recorded, " +
	"with issue_key and project in the event: no issue owns it, so no issue event list holds it and the write never " +
	"moves the issue's sequence. It is quiet and notifies nobody."

// planEventText is stepEventText for the two rows that write a plan, which append plan.recorded.
const planEventText = "A closed issue takes a write too, and a write that sets a field appends one plan.recorded, " +
	"carrying the plan as this route answers it and changed, the fields that write set; a write that sets no " +
	"field, one sent again or one at or below the version the plan holds, appends none. The event is published on " +
	"notifications.dispatch.record.<PROJECT>.<KEY>.plan.recorded, with issue_key and project in the event: no issue " +
	"owns it, so no issue event list holds it and the write never moves the issue's sequence. It is quiet and " +
	"notifies nobody."

// The refusals of a parent or blocked_by write that would make a loop, which /api/v2 answers with
// one code, 409 ISSUE_CYCLE, where /api/v1 answers PARENT_INPUT and DEPENDENCY_CYCLE (R7).
var (
	parentLoopRefusal     = apicode.Refusal{Condition: apicode.ParentLoop, Code: apicode.ParentCycle}
	dependencyLoopRefusal = apicode.Refusal{Condition: apicode.DependencyLoop, Code: apicode.DependencyCycle}
)

// The refusals of the members an issue's create and its patch both read (createIssueFrom,
// answerIssueWrite), and of the filters the lists of issues read (answerIssueListV2),
// and of an owner/repo#n reference of another shape (externalRef), which POST
// /api/v2/issues (external) and GET /api/v2/issues (ref=) read.
var (
	priorityInvalidRefusal = apicode.Refusal{Condition: apicode.PriorityInvalid, Code: apicode.InvalidPriority}
	labelsInvalidRefusal   = apicode.Refusal{Condition: apicode.LabelsInvalid, Code: apicode.LabelsInput}
	issueRefInvalidRefusal = apicode.Refusal{Condition: apicode.IssueRefInvalid, Code: apicode.InvalidIssueRef}
)

// issueFieldRefusals are the refusals of the members an issue's create and its patch both take,
// with more, the route's own, after them.
func issueFieldRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		undeclaredKeyRefusal, valuePastBoundRefusal, assigneeNotSignedInRefusal, priorityInvalidRefusal,
		labelsInvalidRefusal,
		{Condition: apicode.PriorityZeroWithoutP0Scope, Code: apicode.OAuthScopeRequired},
		{Condition: apicode.AdvancesInvalid, Code: apicode.AdvancesInput},
		{Condition: apicode.BlockedByInvalid, Code: apicode.BlockedByInput},
		{Condition: apicode.NeedsInvalid, Code: apicode.NeedsInput},
		{Condition: apicode.ComponentsInvalid, Code: apicode.ComponentsInput},
		{Condition: apicode.DueDateInvalid, Code: apicode.DueDateInput},
		{Condition: apicode.IssueInputInvalid, Code: apicode.InvalidIssue},
		{Condition: apicode.ParentInvalid, Code: apicode.ParentInput},
		{Condition: apicode.ParentChainTooDeep, Code: apicode.ParentTooDeep},
	}, more...)
}

// issueListRefusals are the refusals of the lists of issues (answerIssueListV2), those of their
// continuations among them (continuationRefusals), with more, the route's own, after them.
func issueListRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return listRefusals(slices.Concat(envoyListenerRefusals(
		priorityInvalidRefusal, labelsInvalidRefusal, actingSessionMismatchRefusal,
		apicode.Refusal{Condition: apicode.AdvancesFilterInvalid, Code: apicode.InvalidAdvances},
		apicode.Refusal{Condition: apicode.ClosedWindowInverted, Code: apicode.InvalidClosedWindow},
	), continuationRefusals, more)...)
}

// continuationRefusals are the refusals of the lists of issues' continuations
// (dispatch://INFRA-7641/spec R1), in the order a request is checked for them: an offset beside
// page_token or beside continuation=true, then a later page's token and the continuation it names.
var continuationRefusals = []apicode.Refusal{
	{Condition: apicode.OffsetBesideContinuation, Code: apicode.PageTokenOffset},
	{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
	{Condition: apicode.ContinuationExpired, Code: apicode.PageTokenExpired},
	{Condition: apicode.ContinuationOfAnotherCaller, Code: apicode.PageTokenCaller},
	{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
}

// The refusals of an issue's claim (claimCycle).
var (
	claimHolderMovedRefusal   = apicode.Refusal{Condition: apicode.ClaimHolderMoved, Code: apicode.ClaimContended}
	issueHeldByAnotherRefusal = apicode.Refusal{Condition: apicode.IssueHeldByAnother, Code: apicode.IssueClaimed}
)

// claimCycleRefusals are the refusals of the claim routes (claimCycle), with more, the route's
// own, after them.
func claimCycleRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		undeclaredKeyRefusal, issueMissingRefusal, claimHolderMovedRefusal, issueHeldByAnotherRefusal,
		envoyUnreachableRefusal,
	}, more...)
}

// checkResultRefusals are the refusals a result's record and its dry run both answer before the
// record writes (readResultRequest, checkResultInput.refusal, refuseMissingNegativeControl), with
// more, the route's own, after them, and those of a document the document service could not serve,
// since both read the check's attributes out of the live document (resolveCheck,
// checkBlockAttributes).
func checkResultRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(documentRefusals([]apicode.Refusal{
		undeclaredKeyRefusal, issueMissingRefusal, gitHubReadFailedRefusal, resultInputInvalidRefusal,
		{Condition: apicode.ResultCountsContradict, Code: apicode.ResultContradicts},
		{Condition: apicode.CheckMissing, Code: apicode.UnknownCheck},
		{Condition: apicode.CheckRefAmbiguous, Code: apicode.CheckAmbiguous},
		{Condition: apicode.ResultOfCICheck, Code: apicode.CheckProvedByCI},
		{Condition: apicode.ResultCommitUnheld, Code: apicode.ResultCommitUnknown},
		{Condition: apicode.ResultPassWithoutNegativeControl, Code: apicode.NegativeControlRequired},
	}...), more...)
}

// The refusals of a result's input, and of a step's, a rating's and a plan's write
// (writeIssueStep, putIssuePlanFrom).
var (
	resultInputInvalidRefusal = apicode.Refusal{Condition: apicode.ResultInputInvalid, Code: apicode.ResultInput}
	stepInputInvalidRefusal   = apicode.Refusal{Condition: apicode.StepInputInvalid, Code: apicode.StepInput}
	stepOfAnotherIssueRefusal = apicode.Refusal{Condition: apicode.StepOfAnotherIssue, Code: apicode.StepOtherIssue}
	stepWriterRefusal         = apicode.Refusal{Condition: apicode.StepWriterNotTheDaemon, Code: apicode.StepWriter}
)

// stepWriteRefusals are the refusals of the step write routes
// (requireIssueDaemon, writeIssueStep).
func stepWriteRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		undeclaredKeyRefusal, issueMissingRefusal, stepMissingRefusal, stepInputInvalidRefusal,
		stepOfAnotherIssueRefusal, stepWriterRefusal,
	}
}

// attestationWriteRefusals are the refusals of the attestation write (requireIssueDaemon,
// putIssueAttestation): a value outside its form under a step write's code, and its writer.
func attestationWriteRefusals() []apicode.Refusal {
	return []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, stepInputInvalidRefusal, stepWriterRefusal}
}

// issuePinnedAuthority is the authority of GET /api/v2/issues's pinned=true (authorities_v2.go):
// the pins are one person's, so reading them needs the person scope.
var issuePinnedAuthority = authorityRule{
	Where: authorityWhere{In: partQuery, Name: "pinned"}, Value: "true", Scopes: routeScopeSet{model.ScopePerson},
}

// The reasons a check that compared with nothing names on /api/v2 in place of /api/v1's one,
// model.ReasonNoPullRequestOrBranch (R10 of dispatch://INFRA-4071/spec): the check's issue
// resolves to a repository and holds no pull request, or it resolves to no repository at all.
// /api/v1 keeps the one reason for both, since the deployed `dispatch` command keys a record by it.
const (
	reasonNoPullRequest = "no_pull_request"
	reasonNoRepository  = "no_repository"
)

// issueListText is what the descriptions of the lists of issues say of the filters, the order,
// the row and the bounds alike.
var issueListText = fmt.Sprintf("Only issues of projects the reader may see are listed or counted, and no row names or "+
	"counts an issue the reader may not see. ancestor=<key> keeps every issue below the named issue on its parent "+
	"chain that the reader reaches through issues it may see, up to %d links across projects, excluding the named "+
	"issue itself: the walk stops at the first issue the reader may not see and keeps neither it nor anything below "+
	"it there (a leaf, an unknown key or a key of an issue the reader may not see answers an empty page). key=<key>, repeatable, "+
	"keeps those issues alone, at most %d occurrences counted before deduplication (more is 400 INVALID_QUERY "+
	"naming %d); an unknown or unreadable key adds no item, and no key matching answers an empty page. "+
	"changed_after=<event id>, an integer of 0 or more, keeps the issues whose last_event_id is above it and not "+
	"above the commit-safe horizon, in the order of last_event_id, then key, in place of the lifecycle order; each "+
	"such read examines at most %d issues after the cursor in that order, each of a project the reader may see (a "+
	"project= the reader may not see is left out, and one naming only such projects answers no item, complete at the "+
	"horizon), whatever filters it combines, and answers "+
	"beside items changed_through, the caller's next cursor (the last item's last_event_id where the page filled, "+
	"else the largest last_event_id it examined, or the horizon where it examined every issue up to the horizon), "+
	"and changed_complete, true where it examined every issue up to the horizon; total is null, changed_after=0 "+
	"reads every issue that has an event, an offset other than 0 beside it is 400 INVALID_QUERY, and the largest "+
	"last_event_id of a page changed_after did not order is no cursor. "+
	"status=, repeatable, keeps the issues standing in any of those statuses (a "+
	"blank value names none, and a value is matched as written, so a status the lifecycle does not hold matches no "+
	"issue); parent=<key> an issue's children, where the reader may see that issue (a key of an issue it may not see "+
	"answers what a key of no issue answers); label=, repeatable, the issues carrying every label named; priority=, "+
	"repeatable, 0 to 3 or none, a value matching the priority each issue resolves to, its resolved_priority, so a "+
	"child with no priority of its own under a P0 issue is listed under 0, and none listing the issues that resolve "+
	"none; advances=, repeatable, a priority id, none for the work that advances no "+
	"live priority or any for the work that advances one, own or inherited, several a union; own=true keeps, of the "+
	"issues the advances values answer, those whose own row names a priority a value matches and no issue above them "+
	"carries it, so a child that only inherits a priority or restates one an issue above it carries is left out and "+
	"none keeps nothing, and without an advances value it filters nothing (advances=any&own=true over backlog and "+
	"icebox is the second fault of GET /api/v2/priorities); open=true the open "+
	"issues; updated_from and updated_to window updated_at, and closed_from and closed_to closed_at, RFC3339, each "+
	"from inclusive and to exclusive, so an open issue matches no closed window (a closed_to at or before closed_from "+
	"is 400 INVALID_CLOSED_WINDOW, an updated_to at or before updated_from 400 INVALID_QUERY); route_status=live, "+
	"holder_unresponsive, no_holder or unknown keeps the open issues whose route stands so (503 ENVOY_UNAVAILABLE or "+
	"ENVOY_REFILLING where the listener cannot judge a route); pinned=true the issues the caller pinned, which needs "+
	"the person scope; moved=true adds moved_at and moved_by to each issue standing in backlog or icebox, when it was "+
	"moved there and by whom. sort=status (the default) lists issues in lifecycle order of their status, then by rank, "+
	"creation time and key; sort=rank lists them in the one board order across every project: rank in byte order, "+
	"then creation time, then key in byte order. sort=-status and sort=-rank reverse every term of their order. "+
	"Each is one row: its own fields (%s), last_event_id (the id of the issue's newest event, null with none), "+
	"its route's reach (route_status, route_holder, "+
	"route_status_reason), closed_at, null while it is open, open_asks, how many open asks it has, and progress "+
	"{tasks, children}, tasks and children each null when it has none. To its reader a row's parent is null where "+
	"the reader may not see it, so the row reads as a root; blocked_by and needs list only the blockers the reader may "+
	"see; progress counts only the children it may see; resolved_priority and priority_from are null where the "+
	"priority comes from, or passes through, an issue the reader may not see, which priority= reads alike (none "+
	"answers such a row and no level does); and advances lists no entry inherited from, or through, such an issue, "+
	"which advances= and own= read alike (none answers a row whose every entry is dropped so, and own=true counts a "+
	"priority as carried from above only where the reader may see the issue that states it and each issue between), "+
	"while what a row takes from the issues the reader may see below the first one it may not stays. limit 1 to %d "+
	"(default %d) and "+
	"offset; total counting every readable issue the filters match (null under changed_after). "+
	"continuation=true on a first page keeps the keys of the whole filtered list in its order for 15 minutes and "+
	`answers Link: <...>; rel="next" where rows stay after the page; a first page without it, or one that holds `+
	`the whole list, keeps nothing and sends no rel="next". Each later page sent with the link's page_token reads `+
	"the next part of that kept list, each issue as it stands now, and answers "+
	`Link: <...>; rel="next" while rows stay after it; a later page may send another limit. `+
	`Follow the rel="next" link as it is and read no part of page_token. `+
	"An offset beside continuation=true or page_token, whatever its value, is 400 PAGE_TOKEN_OFFSET; a page_token "+
	"that does not decode, names no continuation, names another route or project path, or names a place outside "+
	"its list is 400 PAGE_TOKEN_INVALID; a token another filter set or moved option made is 400 PAGE_TOKEN_FILTERS; "+
	"a token another caller made is 400 PAGE_TOKEN_CALLER; and a token whose list expired 15 minutes after its "+
	"first page or holds an issue the caller may no longer read is 410 PAGE_TOKEN_EXPIRED, after which the reader "+
	"starts again from the first page. While a changed_after read has changed_complete false, its answer carries "+
	`Link: <...>; rel="next" with changed_after set to changed_through; continuation=true or page_token beside `+
	"changed_after is 400 INVALID_QUERY. A continued list keeps the order its first page's sort names; a later "+
	"page that sends another sort is 400 PAGE_TOKEN_FILTERS.",
	refs.IssueDepthCap, contracts.MaxIssuePageLimit, contracts.MaxIssuePageLimit, changedAfterExamined,
	issuePriorityFields, contracts.MaxIssuePageLimit, contracts.DefaultIssuePageLimit)

// issueClaimText is what the claim routes' descriptions say of their answer.
const issueClaimText = "The status does not move. Answers the issue with legion_managed_status beside it: true when " +
	"the issue carries the legion label in any case, or sits under one that does, which means the Legion daemon owns " +
	"the status and a status another writer sets is undone. 409 CLAIM_CONTENDED means the holder changed twice while " +
	"the request ran, so nothing was applied and nobody's liveness was checked: read the issue and retry."

var parentStatusConflictRefusal = apicode.Refusal{Condition: apicode.ParentStatusRuleBroken, Code: apicode.ParentStatusConflict}

var (
	v2IssueList     = listBounds{Default: contracts.DefaultIssuePageLimit, Max: contracts.MaxIssuePageLimit}
	v2IssueTimes    = []string{"updated_at", "closed_at"}
	v2ClaimRefusals = []routeAnswer{{Status: http.StatusConflict, Body: issueClaimedError{}}}
)

// issueContinuationV2 is the keys by which the lists of issues read one list across pages as its
// first page read it (dispatch://INFRA-7641/spec R1): continuation asks a first page to keep its
// whole filtered list, and page_token reads a later page of a kept list. They page the list rather
// than filter it, so the list's filter digest leaves both out (continuation.FilterDigest).
type issueContinuationV2 struct {
	// Continuation asks the first page to keep the keys of its whole filtered list for
	// continuation.Life and to link its next page (Link rel="next") where rows stay after it;
	// false reads as a request without it.
	Continuation bool `query:"continuation"`
	// PageToken reads a later page of a kept list: the opaque token of the rel="next" link the page
	// before it answered, which names the list and the place of the page's first row
	// (continuation.Token). Nil where the query names none.
	PageToken *string `query:"page_token"`
}

// issueFiltersV2 are the filters the lists of issues take, beside their page (pageQuery) and their
// continuation (issueContinuationV2): GET /api/v1/issues's, with each time window `<field>_from`
// and `<field>_to` (R1.5; the route map's D6).
type issueFiltersV2 struct {
	pageQuery
	issueContinuationV2
	// Sort is status, the default, or rank, the one board order across every project
	// (issuelist.SortRank); -status and -rank read each backwards.
	Sort   querySort `query:"sort" enum:"status,rank" default:"status"`
	Status []string  `query:"status"`
	Parent string    `query:"parent"`
	Label  []string  `query:"label"`
	// Priority lists issues whose resolved priority is one of these, 0-3: their own, else that of
	// the nearest issue above them that has one. `none` lists the issues that resolve none.
	Priority []string `query:"priority"`
	Advances []string `query:"advances"`
	// Own keeps, of the issues the Advances values answer, those whose own row names a matched
	// priority no issue above them carries, as GET /api/v1/issues's own=true does
	// (advancesOriginTerms); without an Advances value it filters nothing.
	Own bool `query:"own"`
	// RouteStatus keeps the open issues whose route stands so.
	RouteStatus string `query:"route_status" enum:"live,holder_unresponsive,no_holder,unknown"`
	Open        bool   `query:"open"`
	Moved       bool   `query:"moved"`
	// Pinned keeps the issues the caller pinned, which needs the person scope.
	Pinned bool `query:"pinned"`
	// UpdatedFrom and UpdatedTo window updated_at, ClosedFrom and ClosedTo closed_at, each from
	// inclusive and to exclusive.
	UpdatedFrom *time.Time `query:"updated_from"`
	UpdatedTo   *time.Time `query:"updated_to"`
	ClosedFrom  *time.Time `query:"closed_from"`
	ClosedTo    *time.Time `query:"closed_to"`
	// Ancestor keeps every issue below the named issue on its parent chain, to refs.IssueDepthCap
	// links, across projects, excluding the named issue itself.
	Ancestor *string `query:"ancestor"`
	// Key, repeated, keeps the issues named, at most contracts.MaxIssuePageLimit raw occurrences.
	Key []string `query:"key"`
	// ChangedAfter keeps the issues whose last_event_id is above this event id and not above the
	// commit-safe horizon, in the order of last_event_id, then key, each read examining at most
	// changedAfterExamined of them (answerChangedAfterIssueListV2).
	ChangedAfter *int64 `query:"changed_after" min:"0"`
}

// issueListV2Query is GET /api/v2/issues's query.
type issueListV2Query struct {
	issueFiltersV2
	// Project keeps the issues of these projects; none is every project.
	Project []string `query:"project"`
	// Ref keeps the issues an issue reference names (issueRefKeys), which GET
	// /api/v1/issues/resolve answered the one key of.
	Ref *string `query:"ref"`
}

// projectIssuesV2Query is GET /api/v2/projects/{key}/issues's query.
type projectIssuesV2Query struct {
	issueFiltersV2
}

// issueReadV2Query is GET /api/v2/issues/{key}'s query.
type issueReadV2Query struct {
	Include []string `query:"include,comma" enum:"blocks,comment_count,open_asks,children,progress,design_gates,reach,referenced_by_count,legion"`
	// Exclude leaves out a member the read answers unasked: artifacts, whose statements the read
	// then does not run, so exclude=artifacts with no include reads the issue's row alone, but for
	// the one read every query of this route makes: a request that asks for display trees
	// (Dispatch-Trees: 1), of an issue whose components attachment gives a reason for touching
	// none, also reads that reason's stored display tree (getIssueV2).
	Exclude []string `query:"exclude,comma" enum:"artifacts"`
}

// issueReadV2 is GET /api/v2/issues/{key}'s answer (the route map's J3): the issue's own fields,
// its artifacts as a /api/v2 read of artifacts answers them unless exclude= names them,
// and each member include= names.
// It is a type of its own, so no /api/v1 shape's tags
// change (dispatch://INFRA-4071/spec R3).
type issueReadV2 struct {
	model.Issue
	// Blocks is the keys of the issues whose blocked_by names this one, sorted, [] when none, with
	// include=blocks: the issue_links rows blocked_by reads, read by their target
	// (issueBlocksStatement). It comes before the lists below, so a reader that keeps only the start
	// of a long read still has it.
	Blocks *[]string `json:"blocks,omitempty"`
	// CommentCount is how many comments GET /api/v2/issues/{key}/comments lists with no artifact=,
	// with include=comment_count (issueCommentCountStatement). It comes before the lists below, as
	// Blocks does.
	CommentCount *int `json:"comment_count,omitempty"`
	// Artifacts are the issue's artifacts, [] when it holds none. Only exclude=artifacts leaves
	// them out, which omitzero makes optional in the document: every other read writes the member,
	// since artifactRowsV2 answers a list that is never nil.
	Artifacts []artifactV2 `json:"artifacts,omitzero"`
	// Progress is the spec's task-list items and the direct children, with include=progress.
	Progress *model.IssueProgress `json:"progress,omitempty"`
	// OpenAsks are the issue's open asks, oldest first, with include=open_asks.
	OpenAsks *[]askV2 `json:"open_asks,omitempty"`
	// Children are the issue's direct children, with include=children.
	Children *[]model.IssueChild `json:"children,omitempty"`
	// DesignGates are the documents its design-gate steps record, with include=design_gates.
	DesignGates *[]issueDesignGate `json:"design_gates,omitempty"`
	// Reach is where its route reaches and the state of its claim's session, with include=reach.
	Reach *issueReachV2 `json:"reach,omitempty"`
	// ReferencedByCount is how many references to the issue stand, with include=referenced_by_count.
	ReferencedByCount *int `json:"referenced_by_count,omitempty"`
	// Legion is the issue's Legion state, with include=legion: the body GET
	// /api/v1/issues/{key}/legion answers and a legion_issue live view carries (readLegionIssue),
	// so its runs_revision is the one that view moves on.
	Legion *legionIssueResponse `json:"legion,omitempty"`
	// StartWait names what holds a Todo child that has not been observed starting, with include=legion.
	// It depends on this issue read's status, not only on the daemon state in the Legion live view.
	StartWait string `json:"start_wait,omitempty" enum:"daemon_not_configured,daemon_unreachable,dependency,capacity,approval,held,awaiting_daemon"`
	// StartHoldReason is the daemon's reason word for a held Todo child, if the daemon reported one.
	StartHoldReason string `json:"start_hold_reason,omitempty"`
	// ComponentsReasonTree is the tree of the reason the issue's attachment gives for touching no
	// component (Components.Reason, of mode `none`), for a caller that sent Dispatch-Trees: 1, as
	// GET /api/v1/issues/{key} answers it (issueDetail).
	ComponentsReasonTree displaymodel.DisplayTree `json:"components_reason_tree,omitempty"`
}

// issueReachV2 is what the Envoy listener says of an issue (include=reach): where its route reaches
// now, and what state the session holding its claim is in, each member null where there is none
// or the listener did not answer.
type issueReachV2 struct {
	model.IssueRouteReach
	model.IssueClaimLiveness
}

// patchIssueV2Input is PATCH /api/v2/issues/{key}'s body: updateIssueInput's members, and the
// issue's design gates, which PUT /api/v1/issues/{key}/design-gates wrote (the route map's J16).
type patchIssueV2Input struct {
	updateIssueInput
	// DesignGates is the whole set of the documents the issue's design-gate steps record, [] for
	// none; absent leaves the set as it stands. Each entry is the one PUT
	// /api/v1/issues/{key}/design-gates takes, holds left out or null stored as null.
	DesignGates *[]issueDesignGateInput `json:"design_gates"`
	// A status option or dry_run set to true selects the multi-issue status-change form. One set
	// to false asks for nothing, as issueStatusOptionsOf (packages/contracts/src/dispatch-tools.ts)
	// reads the options: with none true, the plain PATCH runs on updateIssueInput,
	// so a false one is taken as absent.
	IncludeChildren *bool `json:"include_children,omitempty"`
	UnlinkChildren  *bool `json:"unlink_children,omitempty"`
	DryRun          *bool `json:"dry_run,omitempty"`
	// Keep the resuming route for a key an earlier server may already hold. This field
	// selects that route but does not enter its status-change plan.
	IncludeParent *bool `json:"include_parent,omitempty"`
}

func (body patchIssueV2Input) isStatusChange() bool {
	for _, option := range []*bool{body.IncludeChildren, body.UnlinkChildren, body.IncludeParent, body.DryRun} {
		if option != nil && *option {
			return true
		}
	}
	return false
}

func (s *server) patchIssueKeyedRoute(r *http.Request) (keyedRoute, bool) {
	if !v2Body[patchIssueV2Input](r).isStatusChange() {
		return keyedRoute{}, false
	}
	return s.statusChangeKeyedRoute(), true
}

// statusChangeInput rejects other PATCH fields before any step runs; they would otherwise
// disappear from a write whose plan governs status and parent moves alone.
func (body patchIssueV2Input) statusChangeInput() (statusChangeInput, error) {
	fields := body.updateIssueInput
	if body.DesignGates != nil || fields.Title != nil || fields.Rank != nil || fields.Labels != nil ||
		fields.LabelsAdd != nil || fields.Priority != nil || fields.Route != nil ||
		fields.ExternalLinks != nil || fields.Assignee != nil || fields.Parent != nil ||
		fields.waits.provided || fields.NeedsAdd != nil || fields.NeedsRemove != nil ||
		fields.Advances != nil || fields.AdvancesRevision != nil ||
		fields.Components != nil || fields.Repo != nil || fields.DueDate != nil || fields.RefuseOpenForeignChildren {
		return statusChangeInput{}, errorf(apicode.StatusChangeInput, "send status-change options with status, expected_sequence and actor only; send other fields separately")
	}
	input := statusChangeInput{ExpectedSeq: fields.ExpectedSeq, Actor: fields.Actor}
	if fields.Status != nil {
		input.Status = *fields.Status
	}
	input.IncludeChildren = body.IncludeChildren != nil && *body.IncludeChildren
	input.UnlinkChildren = body.UnlinkChildren != nil && *body.UnlinkChildren
	input.DryRun = body.DryRun != nil && *body.DryRun
	return input, nil
}

// issueCollaboratorsV2Query is GET /api/v2/issues/{key}/collaborators's query: one page.
type issueCollaboratorsV2Query struct {
	pageQuery
}

// collaboratorV2 is one row of GET /api/v2/issues/{key}/collaborators: a person (kind user) or an
// agent session (kind session), each with the members of its kind, as GET /api/v1's people and
// agents list them apart.
type collaboratorV2 struct {
	Kind string `json:"kind" enum:"user,session"`
	// Login is a person's canonical login.
	Login string `json:"login,omitempty"`
	// SessionID is a session's id, and Title the newest title the session stamped on what it wrote.
	SessionID string   `json:"session_id,omitempty"`
	Title     *string  `json:"title,omitempty"`
	Reasons   []string `json:"reasons" enum:"assignee,claimed,posted,answered"`
	// LastAt is the newest event that made them a collaborator; null for an assignee who did
	// nothing else on the issue, and for a session that holds or held a role of the issue and
	// wrote no such event on it.
	LastAt *string `json:"last_at"`
	// Legion is the role of the issue a session holds or held, as the issue's role holders record
	// it (collaboratorLegion).
	Legion *collaboratorLegion `json:"legion,omitempty"`
}

// issueCollaboratorsV2 is GET /api/v2/issues/{key}/collaborators's answer: one envelope of people
// and sessions, the issue and legion_registry beside it (issueCollaborators.LegionRegistry).
type issueCollaboratorsV2 struct {
	page[collaboratorV2]
	IssueKey       string `json:"issue_key"`
	LegionRegistry string `json:"legion_registry" enum:"ok,unavailable"`
}

// issueDecisionsV2Query is GET /api/v2/issues/{key}/decisions's query.
type issueDecisionsV2Query struct {
	pageQuery
	Include []string `query:"include,comma" enum:"open_questions"`
}

// issueDecisionsV2 is GET /api/v2/issues/{key}/decisions's answer: the envelope of decisions, the
// address of the issue's decisions document beside it while one an earlier release stored still
// stands, and the spec's open questions with include=open_questions.
type issueDecisionsV2 struct {
	page[displaymodel.Decision]
	Document      *string  `json:"document"`
	OpenQuestions *[]askV2 `json:"open_questions,omitempty"`
}

// keepDecisionStateInput is the kept arm of PUT /api/v2/issues/{key}/decisions/{block_id}/state:
// the decision's text_sha256 as the caller read it.
type keepDecisionStateInput struct {
	State      string `json:"state"`
	TextSHA256 string `json:"text_sha256" required:"true"`
}

// issueReferencesV2Query is GET /api/v2/issues/{key}/references's query: which list of the
// issue's references read the page is of, and the page. It takes no versions= as /api/v1's does,
// since a row carries no versions.
type issueReferencesV2Query struct {
	pageQuery
	// Relation is the list the page is of: members, the rows of links whose node is a document,
	// links or linked_from.
	Relation string `query:"relation" enum:"members,links,linked_from" default:"members"`
}

// referenceRowV2 is one row of an issue's references read as GET /api/v2/issues/{key}/references
// answers it: the row /api/v1 answers in links or linked_from (model.ReferenceLink), with
// Artifact, the document's row (artifactV2, in place of /api/v1's member with its versions,
// dispatch://INFRA-4071/spec R3), on a row of members and on a row of links whose node is a
// document, and null on every other row. NameTree is the tree of the row's name for a caller that
// sent Dispatch-Trees: 1, read where it stands as /api/v1's row reads it (referenceLinkReads).
type referenceRowV2 struct {
	model.ReferenceLink
	Artifact *artifactV2              `json:"artifact"`
	NameTree displaymodel.DisplayTree `json:"name_tree,omitempty"`
}

// referenceRowsV2Statement reads the documents whose id is in $1 as rows, each with its newest
// version's number, time and size (versions.SizeOf) and the count of its versions, in one
// statement that answers no version but the newest: each document's newest version is read over
// the (artifact_id, number) index of artifact_versions, and its count is the one it keeps
// (model.KeptVersionCount). A document with no version is absent, as it is from
// GET /api/v1/issues/{key}/references (loadArtifactsByRefKey).
var referenceRowsV2Statement = `
	select ` + docs.ArtifactColumns + `, latest.number, latest.written_at, latest.size, ` + model.KeptVersionCount + `
	from artifacts` + docs.ArtifactDeletionJoin + `
	join lateral (
		select v.number, v.created_at as written_at, ` + versions.SizeOf("v") + ` as size
		from artifact_versions v where v.artifact_id = artifacts.id order by v.number desc limit 1
	) latest on true
	where artifacts.id = any($1::uuid[])`

// loadReferenceRowsV2 reads the documents ids name as referenceRowsV2Statement does, keyed by id.
func loadReferenceRowsV2(ctx context.Context, q queryer, ids []string) (map[string]artifactV2, error) {
	documents := make(map[string]artifactV2, len(ids))
	if len(ids) == 0 {
		return documents, nil
	}
	rows, err := q.Query(ctx, referenceRowsV2Statement, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var head artifactHead
		artifact, err := docs.ScanArtifact(rows, &head.number, &head.writtenAt, &head.size, &head.count)
		if err != nil {
			return nil, err
		}
		documents[artifact.ID] = newArtifactV2(artifact, head)
	}
	return documents, rows.Err()
}

// issueReferenceRowsV2 is the list relation names of the references read of the issue key names,
// as GET /api/v2/issues/{key}/references pages it: the read one hop in each direction GET
// /api/v1/issues/{key}/references makes (issueReferenceMembers), under the same bound
// (issueClosure), its links or its linked_from, or members, the rows of links whose node is a
// document, which are the documents /api/v1 answers as members. Each list is in the order of the
// node's kind, then its id. The route has answered a key no issue carries 404 before this runs
// (requireIssueV2).
func (s *server) issueReferenceRowsV2(ctx context.Context, who model.Actor, key, relation string) ([]model.ReferenceLink, error) {
	closure, err := s.issueClosure(ctx, who, key)
	if err != nil {
		return nil, err
	}
	switch relation {
	case "links":
		return closure.Links, nil
	case "linked_from":
		return closure.LinkedFrom, nil
	}
	members := make([]model.ReferenceLink, 0, len(closure.Members))
	for _, link := range closure.Links {
		if link.Node.Kind == "artifact" {
			members = append(members, link)
		}
	}
	return members, nil
}

// referenceRowsV2 is the page's rows of the list relation names, each a document of links
// carrying its row (loadReferenceRowsV2): every row of members, and a row of links whose node is
// a document. A document of links the read named and whose row is gone since is the server's
// fault: /api/v2 answers it 500, as /api/v1 does. With trees, each row's name carries its tree,
// read where it stands as newIssueReferencesRead reads /api/v1's.
func referenceRowsV2(ctx context.Context, q queryer, relation string, links []model.ReferenceLink, trees bool) ([]referenceRowV2, error) {
	rows := make([]referenceRowV2, len(links))
	var documentRows []int
	var ids []string
	for index, link := range links {
		rows[index].ReferenceLink = link
		if relation != "linked_from" && link.Node.Kind == "artifact" {
			documentRows = append(documentRows, index)
			ids = append(ids, link.Node.ID)
		}
	}
	shapeBuilt(trees, func(reader *displayTreeReader) {
		for index := range rows {
			reader.textIn(graphTextMode(rows[index].Node), &rows[index].NameTree, rows[index].Name)
		}
	})
	documents, err := loadReferenceRowsV2(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	for _, index := range documentRows {
		document, ok := documents[rows[index].Node.ID]
		if !ok {
			return nil, fmt.Errorf("reference target %q disappeared while loading closure", rows[index].Node.ID)
		}
		rows[index].Artifact = &document
	}
	return rows, nil
}

// issueChecksV2Query is GET /api/v2/issues/{key}/checks's query.
type issueChecksV2Query struct {
	pageQuery
	// At compares every check with this one commit.
	At string `query:"at"`
}

// checkV2 is one check as GET /api/v2/issues/{key}/checks answers it: displaymodel.CheckBlock, its
// compared_nothing naming which of the kinds of nothing stopped a check that compared with
// nothing because there was nothing to compare with (R10 of dispatch://INFRA-4071/spec), where
// /api/v1 names one reason for both. It is a type of its own, so no /api/v1 shape's tags change
// (R3).
type checkV2 struct {
	displaymodel.CheckBlock
	ComparedNothing string `json:"compared_nothing,omitempty" enum:"no_pull_request,no_repository,repository_unreadable,read_failed,not_merged,no_pull_request_on_branches,not_yet_due"`
}

// issueChecksV2 is GET /api/v2/issues/{key}/checks's answer: the envelope of checks, the issue and
// its Verification document beside it.
type issueChecksV2 struct {
	page[checkV2]
	Issue                  string `json:"issue"`
	VerificationArtifactID string `json:"verification_artifact_id"`
}

// issueSubscribersV2Query is GET /api/v2/issues/{key}/subscribers's query: one page.
type issueSubscribersV2Query struct {
	pageQuery
}

// issueStepsV2Query is GET /api/v2/issues/{key}/steps's query: one page.
type issueStepsV2Query struct {
	pageQuery
}

// issueStepTasksV2Query is GET /api/v2/issues/{key}/step-tasks's query: one page.
type issueStepTasksV2Query struct {
	pageQuery
}

// retractResultStateInput is the retracted arm of PUT /api/v2/results/{id}/state: the reason the
// result is wrong.
type retractResultStateInput struct {
	State  string       `json:"state"`
	Reason string       `json:"reason" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

// listIssuesV2 answers GET /api/v2/issues: one page of readable issues across the projects named
// (or every readable project), intersected with ref=, key= and ancestor= where given. The refusals
// of its continuation keys come before ref= is resolved (issueListContinuationRefused), and a later
// page (page_token) resolves no ref=: it reads the keys its first page kept, whose filters, ref=
// among them, the continuation's digest binds, and a resolution's refusal would come before the
// token's own refusals, which dispatch://INFRA-7641/spec orders first.
func (s *server) listIssuesV2(w http.ResponseWriter, r *http.Request) {
	caller, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	query := v2Query[issueListV2Query](r)
	if issueListContinuationRefused(w, r, query.issueFiltersV2) {
		return
	}
	projects := make([]string, 0, len(query.Project))
	for _, project := range query.Project {
		projects = append(projects, strings.TrimSpace(project))
	}
	var refKeys []string
	if query.Ref != nil && query.PageToken == nil {
		named, err := s.issueRefKeys(r.Context(), *query.Ref)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		refKeys = named
	}
	viewer, err := access.Resolve(r.Context(), s.deps.Store.Pool, caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.answerIssueListV2(w, r, viewer, projects, refKeys, query.issueFiltersV2, requestKeyLogin(caller, human))
}

// listProjectIssuesV2 answers GET /api/v2/projects/{key}/issues: the rows GET
// /api/v2/issues?project={key} answers for the same filters, answering 404 PROJECT_NOT_FOUND when
// the project does not exist or the reader may not see it, before the refusals of its continuation
// keys (issueListContinuationRefused).
func (s *server) listProjectIssuesV2(w http.ResponseWriter, r *http.Request) {
	caller, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	viewer, err := access.Resolve(r.Context(), s.deps.Store.Pool, caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if !viewer.All && !slices.Contains(viewer.Sees, key) {
		s.writeHandlerError(w, r, errProjectNotFound())
		return
	}
	filters := v2Query[projectIssuesV2Query](r).issueFiltersV2
	if issueListContinuationRefused(w, r, filters) {
		return
	}
	s.answerIssueListV2(w, r, viewer, []string{key}, nil, filters, requestKeyLogin(caller, human))
}

// answerIssueListV2 answers one page of the readable issues of projects — every project viewer sees
// where projects names none — that filters keep, intersected with refKeys (ref=), filters.Key
// (key=) and filters.Ancestor (ancestor=), and under filters.ChangedAfter the cursor page of the
// issues changed after it (answerChangedAfterIssueListV2). A first page with continuation=true
// keeps the whole list for owner, the caller's key owner (answerContinuedIssueListV2), and a
// request with page_token reads a later page of a kept list (answerLaterIssueListV2), never an
// offset page, once the filters' own values passed the checks every list makes of them. The caller
// has already been authenticated and resolved to viewer once per request.
func (s *server) answerIssueListV2(w http.ResponseWriter, r *http.Request, viewer model.Viewer, projects, refKeys []string, filters issueFiltersV2, owner string) {
	login := ""
	if filters.Pinned {
		actor, ok := s.actingPerson(w, r)
		if !ok {
			return
		}
		login = actor.ID
	}
	if err := checkV2KeyBound(filters.Key); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if filters.ChangedAfter != nil && filters.Offset != 0 {
		writeError(w, r, apicode.InvalidQuery, "changed_after reads a cursor page, which takes no offset: read the next page from the page's changed_through")
		return
	}
	order := v2OrderOf(filters.Sort)
	if filters.ChangedAfter != nil && order != v2OrderStatus {
		writeError(w, r, apicode.InvalidQuery, "changed_after reads its page in the order of last_event_id, which takes no other sort")
		return
	}
	warnOfALoneCR(r, "label", filters.Label...)
	labels, err := normalizeLabels(filters.Label, labelFilterLimit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	for index, label := range labels {
		labels[index] = labelKey(label)
	}
	labelsFrom, labelsTo := labelFoldMap(labels)
	// Each window is judged as the caller wrote it, before rounding, as GET /api/v1/issues judges
	// its closed window (store.MicrosecondCeiling).
	if filters.UpdatedFrom != nil && filters.UpdatedTo != nil && !filters.UpdatedFrom.Before(*filters.UpdatedTo) {
		writeError(w, r, apicode.InvalidQuery, "updated_from must be before updated_to")
		return
	}
	if filters.ClosedFrom != nil && filters.ClosedTo != nil && !filters.ClosedFrom.Before(*filters.ClosedTo) {
		writeError(w, r, apicode.InvalidClosedWindow, "closed_from must be before closed_to")
		return
	}
	priorities, unsetPriority, err := parsePriorityFilter(filters.Priority)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	advances, noAdvances, anyAdvances, err := parseAdvancesFilter(filters.Advances)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	accesslog.NoteAdvancesForm(r.Context(), len(advances), noAdvances || anyAdvances)
	if filters.PageToken != nil {
		// A later page reads the keys its first page kept, not the list: no filter runs again,
		// and the continuation's digest binds each of them.
		s.answerLaterIssueListV2(w, r, viewer, filters, owner)
		return
	}
	// A route matters only while there is work to reach, so route_status reads open issues
	// alone, as GET /api/v1/issues reads them.
	routeStatus := filters.RouteStatus
	open := filters.Open || routeStatus != ""
	statuses := parseStatusFilter(filters.Status)
	parent := strings.TrimSpace(filters.Parent)
	viewerArg := access.VisibilityArgument(viewer)

	var filterSet v2IssueFilterSet
	anchor := ""
	if filters.Ancestor != nil {
		filterSet.Ancestor = true
		anchor = strings.TrimSpace(*filters.Ancestor)
	}
	var keySet []string
	switch {
	case filters.Key != nil && refKeys != nil:
		filterSet.Key = true
		keySet = intersectKeySlices(dedupeTrimmedKeys(filters.Key), refKeys)
	case filters.Key != nil:
		filterSet.Key = true
		keySet = dedupeTrimmedKeys(filters.Key)
	case refKeys != nil:
		filterSet.Key = true
		keySet = refKeys
	}
	filterSet.ChangedAfter = filters.ChangedAfter != nil
	if filterSet.Key && len(keySet) == 0 && !filterSet.ChangedAfter {
		WriteJSON(w, http.StatusOK, newIssueListPageV2(nil, 0, filters.pageQuery))
		return
	}
	// A changed_after read examines the changes of the projects it scans one by one, so a named
	// project its reader may not see is left out before the scan rather than walked and passed over
	// entry by entry; a read that names only such projects scans none (noProjectSeen).
	noProjectSeen := false
	if filterSet.ChangedAfter && len(projects) > 0 && !viewer.All {
		projects = slices.DeleteFunc(projects, func(project string) bool { return !slices.Contains(viewer.Sees, project) })
		noProjectSeen = len(projects) == 0
	}
	// In the key statement of a first page with continuation=true, a union that keeps every issue
	// the reader may read is no filter: advances=none with advances=any (without own=true), and
	// priority= of every level with none. Read as none, the key statement takes the form of a list
	// with no such filter, the index form where nothing else filters, rather than test each issue
	// against the stored or walked membership of every issue. A list read without continuation=true
	// tests each issue against the union's terms.
	if filters.Continuation {
		if noAdvances && anyAdvances && !filters.Own {
			advances, noAdvances, anyAdvances = []string{}, false, false
		}
		if unsetPriority && namesEveryPriorityLevel(priorities) {
			priorities, unsetPriority = []int16{}, false
		}
	}
	// Every text of the list but a plain index text binds these first ($1 to $19): the filters'
	// parameters (issuePlainFiltersV2), then the reader's visibility (issueListAccessFilterV2).
	common := []any{
		projects, statuses, parent,
		store.MicrosecondCeiling(filters.UpdatedFrom), labels, open,
		priorities, unsetPriority,
		store.MicrosecondCeiling(filters.ClosedFrom), store.MicrosecondCeiling(filters.ClosedTo),
		advances, noAdvances, anyAdvances,
		filters.Moved, filters.Own, labelsFrom, labelsTo,
		store.MicrosecondCeiling(filters.UpdatedTo),
		viewerArg,
	}
	// A request whose only filters are project= and status=, pinning nothing, reads its keys (and,
	// without continuation, its count) through the columns the list's order indexes hold alone
	// (issuePlainIndexListingV2Query, issuePlainIndexContinuedV2Query).
	namesAdvances := len(advances) > 0 || noAdvances || anyAdvances
	namesPriority := len(priorities) > 0 || unsetPriority
	index := !filters.Pinned && !open && parent == "" && len(labels) == 0 && !namesPriority && !namesAdvances &&
		filters.UpdatedFrom == nil && filters.UpdatedTo == nil && filters.ClosedFrom == nil && filters.ClosedTo == nil
	plainPage := !filters.Pinned && routeStatus == ""
	read := v2IssueListRead{
		filters: filterSet, order: order, common: common,
		anchor: anchor, keys: keySet, projects: projects, statuses: statuses, viewer: viewerArg,
		moved: filters.Moved, pinned: filters.Pinned, login: login,
		routeStatus: routeStatus, page: filters.pageQuery, noProjectSeen: noProjectSeen,
	}
	switch {
	case filterSet.ChangedAfter:
		s.answerChangedAfterIssueListV2(w, r, read, *filters.ChangedAfter)
		return
	case filters.Continuation:
		unfiltered := !filterSet.hasFilter()
		keyFilters := filterSet
		if unfiltered {
			keyFilters.ProjectScan = len(projects) == 1
		}
		var stored, drops bool
		if unfiltered && plainPage && !index {
			stored, drops = s.plainListStored(r.Context(), priorities, unsetPriority, namesAdvances)
		}
		switch {
		case unfiltered && plainPage && index:
			read.continued = v2IssueListTextKey{filters: keyFilters, order: order, continued: true, index: true}
		case stored:
			read.continued = v2IssueListTextKey{filters: keyFilters, order: order, continued: true, stored: true, drops: drops}
		default:
			read.continued = v2IssueListTextKey{
				filters: keyFilters, order: order, pinned: filters.Pinned, routes: routeStatus != "", continued: true,
				terms: v2IssueFilterTermsOf(!unfiltered, namesPriority, namesAdvances, filters.Own),
			}
		}
		s.answerContinuedIssueListV2(w, r, read, owner)
		return
	case filterSet.hasFilter():
		s.answerFilteredIssueListV2(w, r, read)
		return
	}
	var stored, drops bool
	if plainPage {
		stored, drops = s.plainListStored(r.Context(), priorities, unsetPriority, namesAdvances)
	}
	// A plain read that names no project, by a reader who sees one project alone, names that project
	// (viewer.Sees): its equality reads issues_project_list_order, or issues_project_rank_order, as
	// one range in the page's order, where the read of every project tested the access clause, which
	// no index serves, on each issue (a reader of one small project read all 163,710 issues of the
	// ten-times corpus for one of them). It answers the same issues. A reader of several projects
	// keeps the read of every project, which reads the order's index across every project and skips
	// the issues of the projects it may not see: the projects named as `= any` arm leave the page
	// no index in its order, so each page sorted every issue of those projects.
	if len(projects) == 0 && !viewer.All && len(viewer.Sees) == 1 {
		projects = slices.Clone(viewer.Sees)
		common[0] = projects
	}
	// A page whose filters test only the issue's own columns (open, the windows, label), or that
	// reads the stored membership, counts its issues beside its page in one pass over them: a stored
	// page's count in a statement of its own would walk the reader's chain a second time.
	counted := plainPage && !index && parent == "" && (stored || !namesPriority && !namesAdvances) && order == v2OrderStatus
	plain := v2PlainRead{
		texts: v2IssueListTextKey{
			filters: v2IssueFilterSet{ProjectScan: len(projects) == 1}, order: order, pinned: filters.Pinned, index: index,
			stored: stored, drops: drops, counted: counted, everyProject: order.rank() && !filters.Pinned && len(projects) == 0,
		},
		common: common, projects: projects, statuses: statuses, viewer: viewerArg,
		login: login, moved: filters.Moved, routeStatus: routeStatus, page: filters.pageQuery,
	}
	// An unpinned route_status page reads the roster once, before its statements, and is cut in SQL
	// against it where it judges: in the one board order it reads that order's index to its limit,
	// and in the status order its one read of keys and routes answers only the issues the roster
	// keeps. Where the roster cannot judge, the page reads and judges every candidate by that same
	// read (answerPlainRouteStatusListV2), so a client that left while it waited is answered as the
	// wait ended.
	if !filters.Pinned && routeStatus != "" {
		roster, rosterErr := s.readListingRoster(r.Context(), routeStatus)
		plain.fetched, plain.fetchErr = &roster, rosterErr
		if listingRosterJudges(roster, rosterErr, routeStatus) {
			argument, err := routeStatusArgumentOf(roster, routeStatus)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			plain.texts.routed, plain.listed, plain.roster = true, &roster, argument
			if order.rank() {
				plain.routeStatus = ""
			}
		}
	}
	s.answerPlainIssueListV2(w, r, plain)
}

// plainListStored answers whether a read of the plain list, unpinned and without route_status,
// whose priority= names priorities and, where unsetPriority, none, and that names advances= where
// namesAdvances, reads priority= and advances= from priority_members and issue_resolved (stored):
// it does once the fill of each filter it names reads done (issueChainFilterTermsV2Stored), as
// GET /api/v1/issues reads the stored membership (listingSource). drops is whether it then tests
// priority= against the smaller side of the stored rows, priority_drop (prioritySideDrops). Its
// page reads so, and so does its first page's key statement with continuation=true, whose filter
// terms are the list's own (dispatch://INFRA-7641/spec, "The first page's statements"). The fill
// checks and prioritySideDrops read the database, so only a read of the plain list calls it.
func (s *server) plainListStored(ctx context.Context, priorities []int16, unsetPriority, namesAdvances bool) (stored, drops bool) {
	namesPriority := len(priorities) > 0 || unsetPriority
	stored = (namesAdvances || namesPriority) &&
		(!namesAdvances || s.priorityMembersFilled(ctx)) && (!namesPriority || s.issueResolvedFilled(ctx))
	return stored, stored && namesPriority && s.prioritySideDrops(ctx, priorities, unsetPriority)
}

// createIssueV2 answers POST /api/v2/issues: the create POST /api/v1/issues makes
// (createIssueFrom).
func (s *server) createIssueV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.createIssueFrom(w, r, v2Body[createIssueInput](r), nil)
}

// getIssueV2 answers GET /api/v2/issues/{key}: the issue's row, read as GET /api/v1/issues/{key}
// reads it (readIssueParts) but with its progress, which counts the issue's children, only where
// include= names progress, its artifacts unless exclude= names them, and each member include=
// names, each read only where it is answered. exclude=artifacts with no include reads the row
// alone, in one round trip of the row's statement and its external links', but for the one read
// every query of this route makes: a request that asks for display trees (Dispatch-Trees: 1), of
// an issue whose components attachment gives a reason for touching none
// (Components.Mode == "none"), also reads that reason's stored display tree
// (components_reason_tree, readDisplayTrees). Its access line names its exclude= and include=
// members (readShape), so the boot read, exclude=artifacts alone, is told apart from the other
// reads of the route.
func (s *server) getIssueV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	query := v2Query[issueReadV2Query](r)
	var shape readShape
	shape.list("exclude", query.Exclude)
	shape.list("include", query.Include)
	noteReadShape(r.Context(), shape)
	wants := func(member string) bool { return slices.Contains(query.Include, member) }
	readsArtifacts := !slices.Contains(query.Exclude, "artifacts")
	artifacts := issueArtifactsUnread
	if readsArtifacts {
		artifacts = issueArtifactsWithHeads
	}
	parts, err := s.readIssueParts(r.Context(), s.requestReader(r), key, issueReadParts{
		artifacts: artifacts, progress: wants("progress"), blocks: wants("blocks"), children: wants("children"),
		commentCount: wants("comment_count"), designGates: wants("design_gates"),
		referencedByCount: wants("referenced_by_count"),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		s.writeHandlerError(w, r, errorf(apicode.IssueNotFound, "no issue %s", key))
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := issueReadV2{Issue: parts.issue}
	if readsArtifacts {
		if answer.Artifacts, err = s.artifactRowsV2(r.Context(), r, parts.artifacts, parts.heads, artifactV2Include{}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if wants("blocks") {
		answer.Blocks = &parts.blocks
	}
	if wants("comment_count") {
		answer.CommentCount = &parts.commentCount
	}
	if wants("progress") {
		answer.Progress = &parts.progress
	}
	if wants("children") {
		answer.Children = &parts.children
	}
	if wants("design_gates") {
		answer.DesignGates = &parts.designGates
	}
	if wants("referenced_by_count") {
		answer.ReferencedByCount = &parts.referencedByCount
	}
	if wants("open_asks") {
		asks, err := s.openIssueAsksV2(r.Context(), r, key, "")
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		answer.OpenAsks = &asks
	}
	if wants("reach") {
		// One roster read serves both, as GET /api/v1/issues/{key} reads it, and an issue with
		// neither a route nor a session's claim costs no listener call.
		reach := issueReachV2{}
		if parts.issue.Route != nil || issueClaimSession(parts.issue.Claim) != "" {
			roster := s.routeRosterOrUnknown(r.Context())
			reach.IssueRouteReach = roster.reach(parts.issue.Route)
			reach.IssueClaimLiveness = roster.claimLiveness(parts.issue.Claim, time.Now())
		}
		answer.Reach = &reach
	}
	if wants("legion") {
		state, err := s.readLegionIssue(r.Context(), key, &parts.issue)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		answer.Legion = &state
		answer.StartWait = state.startWait
		answer.StartHoldReason = state.startHoldReason
	}
	if parts.issue.Components.Mode == "none" {
		reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
		reader.textOf(&answer.ComponentsReasonTree, parts.issue.Components.Reason)
		reader.resolve()
	}
	WriteJSON(w, http.StatusOK, answer)
}

// openIssueAsksV2 is every open ask of the issue key, oldest first, each as a /api/v2 read of
// asks answers it (askV2), those whose block is in the document inDocument alone where it is not
// "".
func (s *server) openIssueAsksV2(ctx context.Context, r *http.Request, key, inDocument string) ([]askV2, error) {
	read := askV2Read{order: "a.created_at, a.id"}
	read.where("a.issue_key = " + read.argument(key))
	read.where(askStateCondition("open", false))
	if inDocument != "" {
		read.where("a.block_artifact_id = " + read.argument(inDocument) + "::uuid")
	}
	rows, err := s.askV2Rows(ctx, s.deps.Store.Pool, read, nil)
	if err != nil {
		return nil, err
	}
	if err := s.completeAsksV2(ctx, r, s.requestReader(r), rows, false, false); err != nil {
		return nil, err
	}
	return rows, nil
}

// patchIssueV2 answers PATCH /api/v2/issues/{key}: the write PATCH /api/v1/issues/{key} makes
// (answerIssueWrite), with the design gates PUT /api/v1/issues/{key}/design-gates wrote stored in
// the same transaction where the body names them; a body setting a status option or dry_run to
// true makes the status change POST /api/v1/issues/{key}/status-change makes
// (changeIssueStatusFrom) instead.
func (s *server) patchIssueV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[patchIssueV2Input](r)
	if body.isStatusChange() {
		input, err := body.statusChangeInput()
		if err != nil {
			s.writeStatusChangeRefusal(w, r, err, nil)
			return
		}
		s.changeIssueStatusFrom(w, r, input)
		return
	}
	var gates []issueDesignGate
	if body.DesignGates != nil {
		valid, err := validDesignGates(r, *body.DesignGates)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		gates = valid
	}
	s.answerIssueWrite(w, r, issueWriteCall{fields: body.updateIssueInput, gates: gates})
}

// releaseIssueClaimV2 answers DELETE /api/v2/issues/{key}/claim: the release DELETE
// /api/v1/issues/{key}/claim makes (releaseIssueClaimAs), a bearer naming its session in actor.
func (s *server) releaseIssueClaimV2(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	if !human {
		if actor, err = bearerSessionActor(r, actor, v2Body[actorInput](r).Actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	s.releaseIssueClaimAs(w, r, actor)
}

// claimIssueV2 answers PUT /api/v2/issues/{key}/claim: the claim POST /api/v1/issues/{key}/claim
// makes (claimIssueAs), which keeps the holder's own claim as it stands.
func (s *server) claimIssueV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.claimIssueAs(w, r, v2Body[claimIssueInput](r))
}

// listIssueCollaboratorsV2 answers GET /api/v2/issues/{key}/collaborators: one page of the people
// and the sessions GET /api/v1/issues/{key}/collaborators reads (issueCollaboratorsOf), the people
// first.
func (s *server) listIssueCollaboratorsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	collaborators, err := s.issueCollaboratorsOf(r.Context(), key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows := make([]collaboratorV2, 0, len(collaborators.People)+len(collaborators.Agents))
	for _, person := range collaborators.People {
		rows = append(rows, collaboratorV2{Kind: person.Kind, Login: person.Login, Reasons: person.Reasons, LastAt: person.LastAt})
	}
	for _, agent := range collaborators.Agents {
		rows = append(rows, collaboratorV2{
			Kind: agent.Kind, SessionID: agent.SessionID, Title: agent.Title, Reasons: agent.Reasons, LastAt: agent.LastAt,
			Legion: agent.Legion,
		})
	}
	WriteJSON(w, http.StatusOK, issueCollaboratorsV2{
		page:           pageOf(rows, v2Query[issueCollaboratorsV2Query](r).pageQuery),
		IssueKey:       key,
		LegionRegistry: collaborators.LegionRegistry,
	})
}

// getIssueCoverageV2 answers GET /api/v2/issues/{key}/coverage: the report GET
// /api/v1/issues/{key}/coverage answers (issueCoverage), each requirement's text_tree with
// Dispatch-Trees: 1 as there.
func (s *server) getIssueCoverageV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	trees := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	coverage, err := s.issueCoverage(r.Context(), s.deps.Store.Pool, s.requestReader(r), key, trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees.resolve()
	WriteJSON(w, http.StatusOK, coverage)
}

// listIssueDecisionsV2 answers GET /api/v2/issues/{key}/decisions: one page of the decisions GET
// /api/v1/issues/{key}/decisions answers in its decisions member, read from the store
// (decisionEntries), its document member beside them (standingDecisionsDocument), and with
// include=open_questions the spec's open asks as ask rows. The page is of displaymodel.Decision, which
// the /api/v1 read keeps for one release (compat-objects): that read's removal of it leaves this
// route its reader.
func (s *server) listIssueDecisionsV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	query := v2Query[issueDecisionsV2Query](r)
	spec, specFound, err := s.issueSpecDocument(r.Context(), key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	_, decisions, err := s.decisionEntries(r.Context(), s.requestReader(r), key, reader)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	document, err := s.standingDecisionsDocument(r.Context(), key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader.resolve()
	answer := issueDecisionsV2{page: pageOf(decisions, query.pageQuery), Document: document}
	if slices.Contains(query.Include, "open_questions") {
		questions := []askV2{}
		if specFound {
			if questions, err = s.openIssueAsksV2(r.Context(), r, key, spec.ID); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		answer.OpenQuestions = &questions
	}
	WriteJSON(w, http.StatusOK, answer)
}

// putDecisionStateV2 answers PUT /api/v2/issues/{key}/decisions/{block_id}/state: the keep POST
// /api/v1/artifacts/{id}/blocks/{block_id}/keep records (writeDecisionKeep), of the decision at
// that block of one of the issue's documents (issueDecisionOf), once the no-op rule of
// dispatch://INFRA-4071/spec R8 has found the body is a change: a keep of the same text_sha256 by
// the person who kept it answers the keep as it stands and writes nothing (putChangesNothing).
// A document its delete marked is refused 410 ARTIFACT_DELETED (artifactDeletedError), as the
// /api/v1 keep refuses it by its id.
func (s *server) putDecisionStateV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	key, blockID := r.PathValue("key"), r.PathValue("block_id")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	body := v2Body[keepDecisionStateInput](r)
	if body.TextSHA256 == "" {
		writeError(w, r, apicode.InvalidKeep, "text_sha256 is the text_sha256 the decision was read at")
		return
	}
	document, decision, onNode, err := s.issueDecisionOf(r.Context(), actor, key, blockID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if refusal := artifactDeletedError(document); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	if decision.TextSHA256 != body.TextSHA256 {
		writeError(w, r, apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now")
		return
	}
	if kept := decision.Kept; kept != nil {
		present := body
		present.TextSHA256 = kept.TextSHA256
		keeper := setBy(actorIdentity(model.Actor{Kind: "user", ID: kept.KeptBy}))
		if putChangesNothing(body, present, keeper, actorIdentity(actor)) {
			WriteJSON(w, http.StatusOK, *kept)
			return
		}
	}
	keep, err := s.writeDecisionKeep(r.Context(), actor, document, decision, onNode)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, keep)
}

// issueReferencesV2ETag is the validator of one page of an issue's /api/v2 references: the page
// whole, as its JSON encoding, under lines naming the version and the relation, so no validator
// one version or one list gave matches another's answer. A row carries its node's name, last change
// and parent, and a document's newest version, and another node's new link to the issue adds a
// row: none of that moves the issue's own last_seq, so the page is hashed whole.
func issueReferencesV2ETag(relation string, answer page[referenceRowV2]) (string, error) {
	encoded, err := json.Marshal(answer)
	if err != nil {
		return "", fmt.Errorf("hash the %s page of an issue's references: %w", relation, err)
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\nrelation=%s\n", relation)
	_, _ = hash.Write(encoded)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`, nil
}

// listIssueReferencesV2 answers GET /api/v2/issues/{key}/references: one page of the list the
// relation names of the read GET /api/v1/issues/{key}/references makes (issueReferenceRowsV2),
// each document of links carrying its row (referenceRowsV2), under a validator of its own.
func (s *server) listIssueReferencesV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	query := v2Query[issueReferencesV2Query](r)
	links, err := s.issueReferenceRowsV2(r.Context(), s.requestReader(r), key, query.Relation)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	listed := pageOf(links, query.pageQuery)
	rows, err := referenceRowsV2(r.Context(), s.deps.Store.Pool, query.Relation, listed.Items, wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := page[referenceRowV2]{Items: rows, Total: listed.Total, Limit: listed.Limit, Offset: listed.Offset}
	etag, err := issueReferencesV2ETag(query.Relation, answer)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if answerNotModified(w, r, etag) {
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// listIssueChecksV2 answers GET /api/v2/issues/{key}/checks: one page of the checks GET
// /api/v1/issues/{key}/results reads (readIssueChecks), each check that compared with nothing for
// want of anything to compare with naming which of the cases stopped it
// (comparedNothingV2), and no result answering /api/v1's compatibility currency.
func (s *server) listIssueChecksV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	query := v2Query[issueChecksV2Query](r)
	if query.At != noCommitNamed && !commitid.Valid(query.At) {
		writeError(w, r, apicode.InvalidQuery, "at must be a commit of "+commitid.Words)
		return
	}
	trees := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	read, reader, _, err := s.readIssueChecks(r.Context(), key, query.At, nil, trees, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// Each check's tree is filled in the row the read registered it in, so the rows are copied
	// into the page's shape only once it is.
	trees.resolve()
	checks := make([]checkV2, len(read.Checks))
	for index, check := range read.Checks {
		checks[index] = checkV2{CheckBlock: check, ComparedNothing: comparedNothingV2(r.Context(), reader, check)}
	}
	WriteJSON(w, http.StatusOK, issueChecksV2{
		page: pageOf(checks, query.pageQuery), Issue: read.Issue, VerificationArtifactID: read.VerificationArtifactID,
	})
}

// comparedNothingV2 is the reason /api/v2 names for a check that compared with nothing: the one
// the read named, but for model.ReasonNoPullRequestOrBranch, which /api/v2 parts into
// reasonNoRepository, the check's issue resolving to no repository, and reasonNoPullRequest, an
// issue that resolves to one and holds no pull request. Which it is the reader that compared the
// check already holds (comparisonReader.repositoryOf, read once per issue), so the parting reads
// nothing more.
func comparedNothingV2(ctx context.Context, reader *comparisonReader, check displaymodel.CheckBlock) string {
	if check.ComparedNothing != model.ReasonNoPullRequestOrBranch {
		return check.ComparedNothing
	}
	if repo, answered := reader.repositoryOf(ctx, check.IssueKey); answered && repo == nil {
		return reasonNoRepository
	}
	return reasonNoPullRequest
}

// recordIssueResultV2 answers POST /api/v2/issues/{key}/results: the record POST
// /api/v1/issues/{key}/results makes (recordCheckResultFrom).
func (s *server) recordIssueResultV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.recordCheckResultFrom(w, r, v2Body[checkResultInput](r))
}

// dryRunIssueResultV2 answers POST /api/v2/issues/{key}/results/dry-run: the dry run POST
// /api/v1/issues/{key}/results/dry-run makes (dryRunCheckResultFrom).
func (s *server) dryRunIssueResultV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.dryRunCheckResultFrom(w, r, v2Body[checkResultInput](r))
}

// listIssueSubscribersV2 answers GET /api/v2/issues/{key}/subscribers: one page of the sessions GET
// /api/v1/issues/{key}/subscribers lists (subscribersOf), the issue held first to exist and to be of
// a project the caller sees (requireSeenIssue).
func (s *server) listIssueSubscribersV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	project, ok := s.requireSeenIssue(w, r, key)
	if !ok {
		return
	}
	subscribers, ok := s.subscribersOf(w, r, issueSubscriberBases(project, key)...)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(subscribers, v2Query[issueSubscribersV2Query](r).pageQuery))
}

// unsubscribeIssueSessionV2 answers DELETE /api/v2/issues/{key}/subscribers/{session_id}: the
// removal DELETE /api/v1/issues/{key}/subscribers/{session_id} makes (unsubscribeSession), the
// issue held first to exist for a caller that removes as a person (subscriberIssueProject), and
// to exist and be of a project the caller sees for every other caller (requireSeenIssue), by the
// writer subscriptionRemover resolves from the body the decoder read, a
// body the request may leave out. The caller is resolved once, for each step.
func (s *server) unsubscribeIssueSessionV2(w http.ResponseWriter, r *http.Request) {
	r = s.withResolvedCaller(r)
	key := r.PathValue("key")
	person, ok := s.removesAsPerson(w, r)
	if !ok {
		return
	}
	var project string
	if person {
		project, ok = s.subscriberIssueProject(w, r, key)
		if ok && project == "" {
			s.writeHandlerError(w, r, errorf(apicode.IssueNotFound, "no issue %s", key))
			return
		}
	} else {
		project, ok = s.requireSeenIssue(w, r, key)
	}
	if !ok {
		return
	}
	actor, ok := s.subscriptionRemover(w, r, v2Body[actorInput](r).Actor)
	if !ok {
		return
	}
	s.unsubscribeSession(w, r, actor, issueOwner(key), issueSubscriberBases(project, key)...)
}

// requireResultV2 answers whether the check result id names exists, and where it does not writes
// 404 RESULT_NOT_FOUND (requireHeldV2).
func (s *server) requireResultV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.requireHeldV2(w, r, id, "check result", `select exists (select 1 from check_results where id = $1)`,
		errorf(apicode.ResultNotFound, "no check result has the id %s", id))
}

// putResultStateV2 answers PUT /api/v2/results/{id}/state: the retraction POST
// /api/v1/results/{id}/retract records (retractCheckResultAs), answered as the result with its
// retraction rather than the retraction alone (the route map's row 173). A retraction already
// standing by the caller, with the same reason, answers the result and writes nothing
// (dispatch://INFRA-4071/spec R8, putChangesNothing); every other retraction of a retracted result
// stays 409 RESULT_RETRACTED.
func (s *server) putResultStateV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	id := r.PathValue("id")
	if !s.requireResultV2(w, r, id) {
		return
	}
	body := v2Body[retractResultStateInput](r)
	actor, ok := s.requireActor(w, r, body.Actor)
	if !ok {
		return
	}
	// The reason is stored with line feeds alone (pmdoc.LineFeeds), as every text a write stores
	// is, read so before it is trimmed, as POST /api/v1/results/{id}/retract reads it.
	body.Reason = strings.TrimSpace(pmdoc.LineFeeds(body.Reason))
	if body.Reason == "" {
		writeError(w, r, apicode.RetractionInput,
			"reason says why the result is wrong, and the retraction keeps it for every later reader")
		return
	}
	unchanged := func(standing model.CheckResultRetracted) bool {
		// The standing reason is compared with line feeds alone too, as every reader of it reads
		// it, so a reason an earlier write stored with its carriage returns is still the reason
		// sent again.
		present := body
		present.Reason = pmdoc.LineFeeds(standing.Reason)
		return putChangesNothing(body, present, setBy(actorIdentity(standing.Actor)), actorIdentity(actor))
	}
	if _, ok := s.retractCheckResultAs(w, r, actor, id, body.Reason, unchanged); !ok {
		return
	}
	result, err := scanCheckResult(s.deps.Store.Pool.QueryRow(r.Context(),
		`select `+checkResultColumns+` from check_results where id = $1`, id))
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the retracted result %s: %w", id, err))
		return
	}
	retraction, err := standingRetraction(r.Context(), s.deps.Store.Pool, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	result.Retracted = &retraction
	WriteJSON(w, http.StatusOK, result)
}

// readIssueStepTasksV2 is the read GET /api/v2/issues/{key}/steps and GET
// /api/v2/issues/{key}/step-tasks page: the tasks GET /api/v1/issues/{key}/steps answers
// (issueStepTasks), the caller authenticated and the issue held to exist first. ok is false once
// it has answered the request with a refusal or an error.
func (s *server) readIssueStepTasksV2(w http.ResponseWriter, r *http.Request) (tasks []model.StepTask, ok bool) {
	if !s.requireAuthenticated(w, r) {
		return nil, false
	}
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return nil, false
	}
	steps, err := workflowstore.IssueSteps(r.Context(), s.deps.Store.Pool, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	plans, err := workflowstore.IssuesPlans(r.Context(), s.deps.Store.Pool, []string{key})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	return issueStepTasks(key, plans[key].Versions, steps).Tasks, true
}

// listIssueStepsV2 answers GET /api/v2/issues/{key}/steps: one page of the runs GET
// /api/v1/issues/{key}/steps lists (readIssueStepTasksV2), task after task in its order. Its access
// line names its page size (readShape).
func (s *server) listIssueStepsV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[issueStepsV2Query](r)
	var shape readShape
	shape.page(query.pageQuery)
	noteReadShape(r.Context(), shape)
	tasks, ok := s.readIssueStepTasksV2(w, r)
	if !ok {
		return
	}
	runs := 0
	for _, task := range tasks {
		runs += len(task.Steps)
	}
	records := make([]model.StepRecord, 0, runs)
	for _, task := range tasks {
		records = append(records, task.Steps...)
	}
	WriteJSON(w, http.StatusOK, pageOf(records, query.pageQuery))
}

// listIssueStepTasksV2 answers GET /api/v2/issues/{key}/step-tasks: one page of the tasks GET
// /api/v1/issues/{key}/steps answers (readIssueStepTasksV2), each with its needs, its planned
// steps and its runs, in its order.
func (s *server) listIssueStepTasksV2(w http.ResponseWriter, r *http.Request) {
	tasks, ok := s.readIssueStepTasksV2(w, r)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(tasks, v2Query[issueStepTasksV2Query](r).pageQuery))
}

// putIssueStepV2 answers PUT /api/v2/issues/{key}/steps/{id}: the write PUT
// /api/v1/issues/{key}/steps/{id} makes (putIssueStepFrom), the issue held to exist first, once the
// no-op rule of dispatch://INFRA-4071/spec R8 has found the body is a change; a write that names no
// identity to an id no record has is 404 STEP_NOT_FOUND (R7).
// A body every member of which
// the record holds as sent answers the record and writes nothing (noSetterRecorded).
func (s *server) putIssueStepV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[stepWriteInput](r)
	s.putIssueStepFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		held := body
		held.stepRecordInput = stepHeld(body.stepRecordInput, stored)
		return putChangesNothing(body, held, noSetterRecorded, "")
	})
}

// stepHeld is the record stored in the body's own type, for the members sent states alone: a
// member sent leaves out, or sends null or "", states nothing (stepRecordInput), and stands as
// sent, and so does its actor, which is no field of the record. answers sent, [] included, stands
// as the record's answers, null where the record holds none, since [] states a run whose agent
// made no call. A body that states either half of the pull request stands as the record's pair,
// both null where the record holds none, since the two are one value (stepRecordInput.write). The
// step write's end_commit is no member of the shared body: its no-op rule asks only of the daemon's
// write, which takes no end_commit (putIssueStepFrom), so it stands as sent there, and a person's
// write never takes the rule (writeIssueStep).
func stepHeld(sent stepRecordInput, stored workflowstore.StepRead) stepRecordInput {
	held := sent
	held.stepIdentityInput = identityHeld(sent.stepIdentityInput, stored)
	held.Session = heldText(sent.Session, stored.Session)
	held.Model = heldText(sent.Model, stored.Model)
	held.SetModel = heldText(sent.SetModel, stored.SetModel)
	held.Profile = heldText(sent.Profile, stored.Profile)
	held.Result = heldText(sent.Result, stored.Result)
	held.Report = heldText(sent.Report, stored.Report)
	if sent.StartedAt != nil {
		held.StartedAt = stored.StartedAt
	}
	if sent.EndedAt != nil {
		held.EndedAt = stored.EndedAt
	}
	if sent.ReturnedTo != nil {
		held.ReturnedTo = stored.ReturnedTo
	}
	if sent.Answers != nil {
		held.Answers = nil
		if stored.Answers != nil {
			answers := make([]stepAnswerInput, len(*stored.Answers))
			for index, answer := range *stored.Answers {
				answers[index] = stepAnswerInput(answer)
			}
			held.Answers = &answers
		}
	}
	if deref(sent.Repo) != "" || sent.PullRequest != nil {
		held.Repo, held.PullRequest = nil, nil
		if stored.PullRequest != nil {
			held.Repo, held.PullRequest = &stored.PullRequest.Repo, &stored.PullRequest.Number
		}
	}
	return held
}

// identityHeld is the run's identity stored, in the type every step body names it in, for the
// members sent states alone (stepHeld, commitsHeld): a member sent leaves out, or sends null or
// "", states nothing and stands as sent, and so does its actor, which is no field of the record.
func identityHeld(sent stepIdentityInput, stored workflowstore.StepRead) stepIdentityInput {
	held := sent
	held.Task = heldText(sent.Task, stored.Task)
	held.Kind = heldText(sent.Kind, stored.Kind)
	held.Role = heldText(sent.Role, stored.Role)
	held.Type = heldText(sent.Type, stored.Type)
	held.Agent = heldText(sent.Agent, stored.Agent)
	if sent.Step != nil {
		held.Step = &stored.Place
	}
	if sent.Generation != nil {
		held.Generation = &stored.Generation
	}
	return held
}

// heldText is a text member of a step body as the record stored holds it (identityHeld, stepHeld,
// commitsHeld): a member the body leaves out, or sends null or "", states nothing and stands as
// sent, and any other stands as value, the record's.
func heldText(member *string, value string) *string {
	if member == nil || *member == "" {
		return member
	}
	return &value
}

// putIssueStepRatingV2 answers PUT /api/v2/issues/{key}/steps/{id}/rating: the write PUT
// /api/v1/issues/{key}/steps/{id}/rating makes (putIssueStepRatingFrom), the issue held to exist
// first, once the no-op rule of dispatch://INFRA-4071/spec R8 has found the body is a change; a
// write that names no identity to an id no record has is 404 STEP_NOT_FOUND (R7), as the step
// write's is (putIssueStepV2).
func (s *server) putIssueStepRatingV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[stepRatingInput](r)
	// The reason is compared as the write stores it, with line feeds alone
	// (putIssueStepRatingFrom), with the record's reason read the same way (ratingHeld).
	body.RatingReason = lineFeedsOf(body.RatingReason)
	s.putIssueStepRatingFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		return putChangesNothing(body, ratingHeld(body, stored), noSetterRecorded, "")
	})
}

// ratingHeld is the record stored in the rating body's own type, as stepHeld writes a step body:
// the run's fields as stepHeld holds them, and the rating and its reason, which the body always
// sends, as the record holds them, none where it holds no rating. The reason is read with line
// feeds alone (pmdoc.LineFeeds), as the write stores it, so a reason an earlier write stored with
// its carriage returns is still the reason sent again.
func ratingHeld(sent stepRatingInput, stored workflowstore.StepRead) stepRatingInput {
	held := sent
	held.stepRecordInput = stepHeld(sent.stepRecordInput, stored)
	held.Rating, held.RatingReason = nil, nil
	if stored.Rating != nil {
		reason := pmdoc.LineFeeds(stored.Rating.Reason)
		held.Rating, held.RatingReason = &stored.Rating.Rating, &reason
	}
	return held
}

// putIssueStepExperimentV2 answers PUT /api/v2/issues/{key}/steps/{id}/experiment: the write PUT
// /api/v1/issues/{key}/steps/{id}/experiment makes (putIssueStepExperimentFrom), the issue held to
// exist first, once the no-op rule of dispatch://INFRA-4071/spec R8 has found the body is a
// change; a write that names no identity to an id no record has is 404 STEP_NOT_FOUND (R7), as the
// step write's is (putIssueStepV2).
func (s *server) putIssueStepExperimentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[stepExperimentInput](r)
	s.putIssueStepExperimentFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		return putChangesNothing(body, experimentHeld(body, stored), noSetterRecorded, "")
	})
}

// experimentHeld is the record stored in the experiment body's own type, as stepHeld writes a step
// body: the run's fields as stepHeld holds them, and the experiment and its variant, which the body
// always sends, as the record holds them, none where it holds no experiment.
func experimentHeld(sent stepExperimentInput, stored workflowstore.StepRead) stepExperimentInput {
	held := sent
	held.stepRecordInput = stepHeld(sent.stepRecordInput, stored)
	held.Experiment, held.Variant = nil, nil
	if stored.Experiment != nil {
		held.Experiment, held.Variant = &stored.Experiment.Experiment, &stored.Experiment.Variant
	}
	return held
}

// commitsHeld is the record stored in the commits body's own type, as stepHeld writes a step body,
// for the no-op rule of the commits row at both its paths (putIssueStepCommits): the run's
// identity as identityHeld holds it, and each of the commits and the fix_check sent states as the
// record holds it.
func commitsHeld(sent stepCommitsInput, stored workflowstore.StepRead) stepCommitsInput {
	held := sent
	held.stepIdentityInput = identityHeld(sent.stepIdentityInput, stored)
	held.StartCommit = heldText(sent.StartCommit, stored.StartCommit)
	held.EndCommit = heldText(sent.EndCommit, stored.EndCommit)
	held.FixCheck = heldText(sent.FixCheck, stored.FixCheck)
	return held
}

// putIssuePlanV2 answers PUT /api/v2/issues/{key}/plans/{id}: the write PUT
// /api/v1/issues/{key}/plans/{id} makes (putIssuePlanFrom), the issue held to exist first, once the
// no-op rule of dispatch://INFRA-4071/spec R8 has found the body is a change.
// A body every
// member of which the plan holds as sent answers the plan and writes nothing (noSetterRecorded).
func (s *server) putIssuePlanV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[planRecordInput](r)
	s.putIssuePlanFrom(w, r, body, func(stored workflowstore.Plan) bool {
		return putChangesNothing(body, planHeld(body, stored), noSetterRecorded, "")
	})
}

// planHeld is the plan stored in the body's own type, for the members sent states alone: a
// document half the body leaves out, or sends null, "" or 0, states nothing
// (planRecordInput.document) and stands as sent, and so does its actor, which is no field of the
// plan.
func planHeld(sent planRecordInput, stored workflowstore.Plan) planRecordInput {
	held := sent
	if sent.Generation != nil {
		held.Generation = &stored.Generation
	}
	if sent.Source != nil {
		held.Source = &stored.Source
	}
	var document workflowstore.PlanDocument
	if stored.Document != nil {
		document = *stored.Document
	}
	if sent.ArtifactID != nil && *sent.ArtifactID != "" {
		held.ArtifactID = &document.ArtifactID
	}
	if sent.Version != nil && *sent.Version != 0 {
		held.Version = &document.Version
	}
	if sent.Tasks != nil {
		held.Tasks = make([]planTaskInput, len(stored.Tasks))
		for index, task := range stored.Tasks {
			held.Tasks[index] = planTaskInput(task)
		}
	}
	return held
}
