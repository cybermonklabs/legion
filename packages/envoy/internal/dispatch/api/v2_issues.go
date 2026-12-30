package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var resultMissingRefusal = apicode.Refusal{Condition: apicode.ResultMissing, Code: apicode.ResultNotFound}

var stepMissingRefusal = apicode.Refusal{Condition: apicode.StepMissing, Code: apicode.StepNotFound}

const stepRecordText = "attempt its place among the issue's runs of the same task, step and kind from 1, rating and " +
	"rating_reason a retro's alone, experiment and variant the experiment a draw put the issue in and the " +
	"variant it drew there, start_commit, end_commit and fix_check the commits the run's task's head was at " +
	"when it started and when it ended and the block id of the CI check a fix run fixes, and repo and " +
	"pull_request the pull request the run worked on, its repository as owner/name and its number, each null " +
	"where the run holds none"

const stepEventText = "A closed issue takes a write too, and a write that sets a field appends one step.recorded, " +
	"carrying the record as this route answers it and changed, the fields that write set; a write that sets no " +
	"field appends none. The event is published on notifications.dispatch.record.<PROJECT>.<KEY>.step.recorded, " +
	"with issue_key and project in the event: no issue owns it, so no issue event list holds it and the write never " +
	"moves the issue's sequence. It is quiet and notifies nobody."

const planEventText = "A closed issue takes a write too, and a write that sets a field appends one plan.recorded, " +
	"carrying the plan as this route answers it and changed, the fields that write set. A write at the version the " +
	"plan holds that fills missing attesters or block identities sets version and tasks. A write that sets no " +
	"field, or one sent again, appends none. A task's fixes_defect names a defect report UUID recorded on the issue. " +
	"An optional cancellations array gives each removed task's id and reason. Repeating the same cancellation write for a plan version answers its first plan record. " +
	"A repeat with different input is 400 PLAN_INPUT. The event is published on " +
	"notifications.dispatch.record.<PROJECT>.<KEY>.plan.recorded, with issue_key and project in the event: no issue " +
	"owns it, so no issue event list holds it and the write never moves the issue's sequence. It is quiet and " +
	"notifies nobody."

var (
	parentLoopRefusal     = apicode.Refusal{Condition: apicode.ParentLoop, Code: apicode.ParentCycle}
	dependencyLoopRefusal = apicode.Refusal{Condition: apicode.DependencyLoop, Code: apicode.DependencyCycle}
)

var (
	priorityInvalidRefusal = apicode.Refusal{Condition: apicode.PriorityInvalid, Code: apicode.InvalidPriority}
	labelsInvalidRefusal   = apicode.Refusal{Condition: apicode.LabelsInvalid, Code: apicode.LabelsInput}
	issueRefInvalidRefusal = apicode.Refusal{Condition: apicode.IssueRefInvalid, Code: apicode.InvalidIssueRef}
)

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

func issueListRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return listRefusals(slices.Concat(envoyListenerRefusals(
		priorityInvalidRefusal, labelsInvalidRefusal, actingSessionMismatchRefusal,
		apicode.Refusal{Condition: apicode.AdvancesFilterInvalid, Code: apicode.InvalidAdvances},
		apicode.Refusal{Condition: apicode.ClosedWindowInverted, Code: apicode.InvalidClosedWindow},
	), continuationRefusals, more)...)
}

var continuationRefusals = []apicode.Refusal{
	{Condition: apicode.OffsetBesideContinuation, Code: apicode.PageTokenOffset},
	{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
	{Condition: apicode.ContinuationExpired, Code: apicode.PageTokenExpired},
	{Condition: apicode.ContinuationOfAnotherCaller, Code: apicode.PageTokenCaller},
	{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
}

var (
	claimHolderMovedRefusal   = apicode.Refusal{Condition: apicode.ClaimHolderMoved, Code: apicode.ClaimContended}
	issueHeldByAnotherRefusal = apicode.Refusal{Condition: apicode.IssueHeldByAnother, Code: apicode.IssueClaimed}
)

func claimCycleRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		undeclaredKeyRefusal, issueMissingRefusal, claimHolderMovedRefusal, issueHeldByAnotherRefusal,
		envoyUnreachableRefusal,
	}, more...)
}

// record writes (readResultRequest, checkResultInput.refusal, refuseMissingNegativeControl), with
func checkResultRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(documentRefusals([]apicode.Refusal{
		undeclaredKeyRefusal, issueMissingRefusal, gitHubReadFailedRefusal, resultInputInvalidRefusal,
		{Condition: apicode.ResultCountsContradict, Code: apicode.ResultContradicts},
		{Condition: apicode.CheckMissing, Code: apicode.UnknownCheck},
		{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		{Condition: apicode.CheckRefAmbiguous, Code: apicode.CheckAmbiguous},
		{Condition: apicode.ResultOfCICheck, Code: apicode.CheckProvedByCI},
		{Condition: apicode.ResultCommitUnheld, Code: apicode.ResultCommitUnknown},
		{Condition: apicode.ResultPassWithoutNegativeControl, Code: apicode.NegativeControlRequired},
	}...), more...)
}

var (
	resultInputInvalidRefusal = apicode.Refusal{Condition: apicode.ResultInputInvalid, Code: apicode.ResultInput}
	stepInputInvalidRefusal   = apicode.Refusal{Condition: apicode.StepInputInvalid, Code: apicode.StepInput}
	stepOfAnotherIssueRefusal = apicode.Refusal{Condition: apicode.StepOfAnotherIssue, Code: apicode.StepOtherIssue}
	stepWriterRefusal         = apicode.Refusal{Condition: apicode.StepWriterNotTheDaemon, Code: apicode.StepWriter}
)

func stepWriteRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		undeclaredKeyRefusal, issueMissingRefusal, stepMissingRefusal, stepInputInvalidRefusal,
		stepOfAnotherIssueRefusal, stepWriterRefusal,
	}
}

func attestationWriteRefusals() []apicode.Refusal {
	return []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, stepInputInvalidRefusal, stepWriterRefusal}
}

var issuePinnedAuthority = authorityRule{
	Where: authorityWhere{In: partQuery, Name: "pinned"}, Value: "true", Scopes: routeScopeSet{model.ScopePerson},
}

var issueUnreadAuthority = authorityRule{
	Where: authorityWhere{In: partQuery, Name: "unread"}, Value: "true", Scopes: routeScopeSet{model.ScopePerson},
}

const (
	reasonNoPullRequest = "no_pull_request"
	reasonNoRepository  = "no_repository"
)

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
	"the person scope; q is a case-insensitive literal substring of the issue key or title (up to 200 characters); "+
	"roots=true keeps the rows that read as roots to their reader: no parent, or one the reader may not see; "+
	"open_asks=true keeps open issues with an open ask; unread=true compares "+
	"the issue's last sequence with the caller's read mark and needs the person scope; claim=takeable keeps "+
	"issues whose claims are empty or can be taken from their current session, with the same listener refusals; "+
	"claim=unclaimed keeps only issues with no claim and needs no listener. "+
	"moved=true adds moved_at and moved_by to each issue standing in backlog or icebox, when it was "+
	"moved there and by whom. sort=status (the default) lists issues in lifecycle order of their status, then by rank, "+
	"creation time and key; sort=rank lists them in the one board order across every project: rank in byte order, "+
	"then creation time, then key in byte order. sort=-status and sort=-rank reverse every term of their order. "+
	"Each is one row: its own fields (%s), last_event_id (the id of the issue's newest event, null with none), "+
	"its route's reach (route_status, route_holder, "+
	"route_status_reason), closed_at, null while it is open, open_asks, how many open asks it has, and progress "+
	"{tasks, children}, tasks and children each null when it has none. To its reader a row's parent is null where "+
	"the reader may not see it, so the row reads as a root; blocked_by and needs list only the blockers the reader may "+
	"see; progress counts only the children it may see; resolved_priority is the priority the row resolves to "+
	"whatever project the issue it comes from, or any issue between, is in, which priority= reads alike, and "+
	"priority_from is null where the reader may not see the project of the issue it names; and advances lists no "+
	"entry inherited from, or through, an issue the reader may not see, which advances= and own= read alike (none "+
	"answers a row whose every entry is dropped so, and own=true counts a priority as carried from above only where "+
	"the reader may see the issue that states it and each issue between), while what a row takes from the issues "+
	"the reader may see below the first one it may not stays. include=steps adds steps and step_count to "+
	"each row: steps holds the issue's runs as GET /api/v2/issues/{key}/steps?limit=%d answers them, the first "+
	"%d in that route's order, [] for an issue no step ran on, and step_count counts every run of the issue, as "+
	"that route's total does. Where step_count is more than steps holds, read the rest from that route a page "+
	"of %d at a time: offset=%d&limit=%d, then offset=%d&limit=%d, and so on until step_count runs are read (a "+
	"page read without limit holds %d). The runs of the page's issues are read together. include=steps beside "+
	"changed_after is 400 INVALID_QUERY: a step write appends no event of its issue, so it does not move the "+
	"issue's last_event_id, and a changed_after poll would miss an issue whose steps alone changed; "+
	"GET /api/v2/issues/{key}/steps reads an issue's steps. "+
	"include=billing_owner_email adds the assignee's email or the project default for an unassigned issue. "+
	"The billing owner is null for private issues or when there is no assignee or default.",
	refs.IssueDepthCap, contracts.MaxIssuePageLimit, contracts.MaxIssuePageLimit, changedAfterExamined,
	issuePriorityFields, maxListLimit, maxListLimit, maxListLimit, maxListLimit, maxListLimit, 2*maxListLimit,
	maxListLimit, defaultListLimit)

const issueListTotalText = " total counting every readable issue the filters match (null under changed_after). This " +
	"route does not read at a past cut: it refuses an undeclared query key, as_of among them, with 400 " +
	"QUERY_KEY_UNKNOWN, and a read-only token that carries a cut with 403 " + contracts.DispatchAsOfTokenNotServed + "."

const issueListContinuationText = " continuation=true on a first page keeps the keys of the whole filtered list in its order for 15 minutes and " +
	`answers Link: <...>; rel="next" where rows stay after the page; a first page without it, or one that holds ` +
	`the whole list, keeps nothing and sends no rel="next". Each later page sent with the link's page_token reads ` +
	"the next part of that kept list, each issue, with the members include= names, as it stands now, and answers " +
	`Link: <...>; rel="next" while rows stay after it; a later page may send another limit. ` +
	`Follow the rel="next" link as it is and read no part of page_token. ` +
	"An offset beside continuation=true or page_token, whatever its value, is 400 PAGE_TOKEN_OFFSET; a page_token " +
	"that does not decode, names no continuation, names another route or project path, or names a place outside " +
	"its list is 400 PAGE_TOKEN_INVALID; a token another filter set, moved or include made is 400 PAGE_TOKEN_FILTERS; " +
	"a token another caller made is 400 PAGE_TOKEN_CALLER; and a token whose list expired 15 minutes after its " +
	"first page, was first read with access to a project the caller may not read now, or holds an issue the caller " +
	"may no longer read is 410 PAGE_TOKEN_EXPIRED, after which the reader starts again from the first page. " +
	"While a changed_after read has changed_complete false, its answer carries " +
	`Link: <...>; rel="next" with changed_after set to changed_through; continuation=true or page_token beside ` +
	"changed_after is 400 INVALID_QUERY. A continued list keeps the order its first page's sort names; a later " +
	"page that sends another sort is 400 PAGE_TOKEN_FILTERS."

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

type issueContinuationV2 struct {
	Continuation bool    `query:"continuation"`
	PageToken    *string `query:"page_token"`
}

type issueFiltersV2 struct {
	pageQuery
	issueContinuationV2
	issuelist.BoardFilters
	Sort         QuerySort  `query:"sort" enum:"status,rank" default:"status"`
	Status       []string   `query:"status"`
	Parent       string     `query:"parent"`
	Label        []string   `query:"label"`
	Priority     []string   `query:"priority"`
	Advances     []string   `query:"advances"`
	Own          bool       `query:"own"`
	RouteStatus  string     `query:"route_status" enum:"live,holder_unresponsive,no_holder,unknown"`
	Open         bool       `query:"open"`
	Moved        bool       `query:"moved"`
	Pinned       bool       `query:"pinned"`
	UpdatedFrom  *time.Time `query:"updated_from"`
	UpdatedTo    *time.Time `query:"updated_to"`
	ClosedFrom   *time.Time `query:"closed_from"`
	ClosedTo     *time.Time `query:"closed_to"`
	Ancestor     *string    `query:"ancestor"`
	Key          []string   `query:"key"`
	ChangedAfter *int64     `query:"changed_after" min:"0"`
	Include      []string   `query:"include,comma" enum:"billing_owner_email,steps" renders:"steps"`
}

type issueListV2Query struct {
	issueFiltersV2
	Project []string `query:"project"`
	Ref     *string  `query:"ref"`
}

type projectIssuesV2Query struct {
	issueFiltersV2
}

type issueReadV2Query struct {
	Include []string `query:"include,comma" enum:"blocks,comment_count,open_asks,children,progress,design_gates,reach,referenced_by_count,legion,blocker_evidence,plan_needs"`
	Exclude []string `query:"exclude,comma" enum:"artifacts"`
}

type issueReadV2 struct {
	model.Issue
	Blocks               *[]string                `json:"blocks,omitempty"`
	PlanNeeds            *[]model.IssuePlanNeed   `json:"plan_needs,omitempty"`
	PlanNeededBy         *[]model.IssuePlanNeed   `json:"plan_needed_by,omitempty"`
	CommentCount         *int                     `json:"comment_count,omitempty"`
	Artifacts            []artifactV2             `json:"artifacts,omitzero"`
	Progress             *model.IssueProgress     `json:"progress,omitempty"`
	OpenAsks             *[]askV2                 `json:"open_asks,omitempty"`
	Children             *[]model.IssueChild      `json:"children,omitempty"`
	DesignGates          *[]issueDesignGate       `json:"design_gates,omitempty"`
	Reach                *issueReachV2            `json:"reach,omitempty"`
	ReferencedByCount    *int                     `json:"referenced_by_count,omitempty"`
	Legion               *legionIssueResponse     `json:"legion,omitempty"`
	StartWait            string                   `json:"start_wait,omitempty" enum:"daemon_not_configured,daemon_unreachable,dependency,capacity,approval,held,awaiting_daemon"`
	StartHoldReason      string                   `json:"start_hold_reason,omitempty"`
	BlockerEvidence      *issueBlockerEvidence    `json:"blocker_evidence,omitempty"`
	ComponentsReasonTree displaymodel.DisplayTree `json:"components_reason_tree,omitempty"`
}

type issueReachV2 struct {
	model.IssueRouteReach
	model.IssueClaimLiveness
}

type patchIssueV2Input struct {
	updateIssueInput
	DesignGates     *[]issueDesignGateInput `json:"design_gates"`
	IncludeChildren *bool                   `json:"include_children,omitempty"`
	UnlinkChildren  *bool                   `json:"unlink_children,omitempty"`
	DryRun          *bool                   `json:"dry_run,omitempty"`
	IncludeParent   *bool                   `json:"include_parent,omitempty"`
}

func (body patchIssueV2Input) isStatusChange() bool {
	for _, option := range []*bool{body.IncludeChildren, body.UnlinkChildren, body.IncludeParent, body.DryRun} {
		if option != nil && *option {
			return true
		}
	}
	return false
}

func (s *server) patchIssueKeyedFor() func(*http.Request) (keyedRoute, bool) {
	statusChange := s.statusChangeKeyedRoute()
	admission := keyedRoute{replay: issueAdmissionReplay(s)}
	return func(r *http.Request) (keyedRoute, bool) {
		body := v2Body[patchIssueV2Input](r)
		switch {
		case body.isStatusChange():
			return statusChange, true
		case body.CheckAdmission:
			return admission, true
		default:
			return keyedRoute{}, false
		}
	}
}

func (body patchIssueV2Input) statusChangeInput() (statusChangeInput, error) {
	fields := body.updateIssueInput
	if body.DesignGates != nil || fields.Title != nil || fields.Rank != nil || fields.Labels != nil ||
		fields.LabelsAdd != nil || fields.Priority != nil || fields.Route != nil ||
		fields.Assignee != nil ||
		fields.waits.provided || fields.NeedsAdd != nil || fields.NeedsRemove != nil ||
		fields.Advances != nil || fields.AdvancesRevision != nil ||
		fields.Components != nil || fields.DueDate != nil || fields.RefuseOpenForeignChildren || fields.FoldedInto != nil || fields.FoldReason != nil {
		return statusChangeInput{}, errorf(apicode.StatusChangeInput, "send status-change options with status, expected_sequence and actor only; send other fields separately")
	}
	input := statusChangeInput{
		ExpectedSeq: fields.ExpectedSeq, Actor: fields.Actor,
		ExternalLinks: fields.ExternalLinks, Repo: fields.Repo, Parent: fields.Parent,
	}
	if fields.Status != nil {
		input.Status = *fields.Status
	}
	input.IncludeChildren = body.IncludeChildren != nil && *body.IncludeChildren
	input.UnlinkChildren = body.UnlinkChildren != nil && *body.UnlinkChildren
	input.DryRun = body.DryRun != nil && *body.DryRun
	return input, nil
}

type issueCollaboratorsV2Query struct {
	pageQuery
}

type collaboratorV2 struct {
	Kind      string              `json:"kind" enum:"user,session"`
	Login     string              `json:"login,omitempty"`
	SessionID string              `json:"session_id,omitempty"`
	Title     *string             `json:"title,omitempty"`
	Reasons   []string            `json:"reasons" enum:"assignee,claimed,posted,answered"`
	LastAt    *string             `json:"last_at"`
	Legion    *collaboratorLegion `json:"legion,omitempty"`
}

type issueCollaboratorsV2 struct {
	page[collaboratorV2]
	IssueKey       string `json:"issue_key"`
	LegionRegistry string `json:"legion_registry" enum:"ok,unavailable"`
}

type issueDecisionsV2Query struct {
	pageQuery
	Include []string `query:"include,comma" enum:"open_questions"`
}

type issueDecisionsV2 struct {
	page[displaymodel.Decision]
	Document      *string  `json:"document"`
	OpenQuestions *[]askV2 `json:"open_questions,omitempty"`
}

type keepDecisionStateInput struct {
	State      string `json:"state"`
	TextSHA256 string `json:"text_sha256" required:"true"`
}

type issueReferencesV2Query struct {
	pageQuery
	Relation string `query:"relation" enum:"members,links,linked_from" default:"members"`
}

type referenceRowV2 struct {
	model.ReferenceLink
	Artifact *artifactV2              `json:"artifact"`
	NameTree displaymodel.DisplayTree `json:"name_tree,omitempty"`
}

var referenceRowsV2Statement = `
	select ` + docs.ArtifactColumns + `, latest.number, latest.written_at, latest.size, ` + model.KeptVersionCount + `
	from artifacts` + docs.ArtifactDeletionJoin + `
	join lateral (
		select v.number, v.created_at as written_at, ` + versions.SizeOf("v") + ` as size
		from artifact_versions v where v.artifact_id = artifacts.id order by v.number desc limit 1
	) latest on true
	where artifacts.id = any($1::uuid[])`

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
		documents[artifact.ID] = newArtifactV2(ctx, artifact, head)
	}
	return documents, rows.Err()
}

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

type issueChecksV2Query struct {
	pageQuery
	At string `query:"at"`
}

type checkV2 struct {
	displaymodel.CheckBlock
	ComparedNothing string `json:"compared_nothing,omitempty" enum:"no_pull_request,no_repository,repository_unreadable,read_failed,not_merged,no_pull_request_on_branches"`
}

type issueChecksV2 struct {
	page[checkV2]
	Issue                  string `json:"issue"`
	VerificationArtifactID string `json:"verification_artifact_id"`
}

type issueSubscribersV2Query struct {
	pageQuery
}

type issueStepsV2Query struct {
	pageQuery
}

type issueStepTasksV2Query struct {
	pageQuery
}

type retractResultStateInput struct {
	State  string       `json:"state"`
	Reason string       `json:"reason" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

func (s *server) listIssuesV2(w http.ResponseWriter, r *http.Request) {
	caller, human, ok := s.admittedCaller(w, r)
	if !ok {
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
	viewer, err := s.viewerAt(r.Context(), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.answerIssueListV2(w, r, viewer, projects, query.Ref, query.issueFiltersV2, requestKeyLogin(caller, human))
}

func (s *server) listProjectIssuesV2(w http.ResponseWriter, r *http.Request) {
	caller, human, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	viewer, err := s.viewerAt(r.Context(), caller)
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

func (s *server) issueListLoginV2(w http.ResponseWriter, r *http.Request, filters issueFiltersV2) (login string, ok bool) {
	if !filters.Pinned && !filters.Unread {
		return "", true
	}
	actor, ok := s.actingPersonWithCredential(w, r)
	return actor.ID, ok
}

func (s *server) answerIssueListV2(w http.ResponseWriter, r *http.Request, viewer model.Viewer, projects []string, ref *string, filters issueFiltersV2, owner string) {
	if filters.PageToken != nil {
		if _, ok := s.issueListLoginV2(w, r, filters); !ok {
			return
		}
		if advances, noAdvances, anyAdvances, err := parseAdvancesFilter(filters.Advances); err == nil {
			accesslog.NoteAdvancesForm(r.Context(), len(advances), noAdvances || anyAdvances)
		}
		s.answerLaterIssueListV2(w, r, viewer, filters, owner)
		return
	}
	steps := slices.Contains(filters.Include, "steps")
	var refKeys []string
	if ref != nil && !steps {
		named, err := s.issueRefKeys(r.Context(), *ref)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		refKeys, ref = slices.DeleteFunc(named, func(key string) bool { return !viewerReads(viewer, legionProjectOf(key)) }), nil
	} else if ref != nil {
		if err := validateIssueRef(*ref); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	billingOwner := slices.Contains(filters.Include, "billing_owner_email")
	q, fits := filters.Text()
	if !fits {
		writeError(w, r, apicode.InvalidQuery, "q must be at most 200 characters")
		return
	}
	login, ok := s.issueListLoginV2(w, r, filters)
	if !ok {
		return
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
	if filters.ChangedAfter != nil && steps {
		writeError(w, r, apicode.InvalidQuery, "changed_after tracks issue events; step writes do not move it, so include=steps cannot be polled with changed_after; read GET /api/v2/issues/{key}/steps")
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
	routeStatus := filters.RouteStatus
	takeable := filters.Claim == "takeable"
	unclaimed := filters.Claim == "unclaimed"
	var claimRoster *routeRoster
	var blockingClaimHolders []string
	if takeable {
		roster, ok := s.boardClaimRoster(w, r)
		if !ok {
			return
		}
		claimRoster = &roster
		blockingClaimHolders = roster.blockingClaimHolders(time.Now())
	}
	var unreadLogin *string
	if filters.Unread {
		unreadLogin = &login
	}
	board := q != "" || filters.OpenAsks || filters.Unread || filters.Roots || takeable || unclaimed
	open := filters.Open || routeStatus != ""
	statuses := parseStatusFilter(filters.Status)
	parent := strings.TrimSpace(filters.Parent)
	viewerArg := access.VisibilityArgument(viewer)

	filterSet := v2IssueFilterSet{HidesRows: viewerHidesRows(r.Context())}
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
		keySet = append([]string{}, dedupeTrimmedKeys(filters.Key)...)
	case refKeys != nil:
		filterSet.Key = true
		keySet = refKeys
	case ref != nil:
		filterSet.Key = true
	}
	filterSet.ChangedAfter = filters.ChangedAfter != nil
	if !steps && filterSet.Key && len(keySet) == 0 && !filterSet.ChangedAfter {
		WriteJSON(w, http.StatusOK, newIssueListPageV2(nil, 0, filters.pageQuery))
		return
	}
	noProjectSeen := false
	if filterSet.ChangedAfter && len(projects) > 0 && !viewer.All {
		projects = slices.DeleteFunc(projects, func(project string) bool { return !slices.Contains(viewer.Sees, project) })
		noProjectSeen = len(projects) == 0
	}
	if filters.Continuation {
		if noAdvances && anyAdvances && !filters.Own {
			advances, noAdvances, anyAdvances = []string{}, false, false
		}
		if unsetPriority && namesEveryPriorityLevel(priorities) {
			priorities, unsetPriority = []int16{}, false
		}
	}
	common := []any{
		projects, statuses, parent,
		store.MicrosecondCeiling(filters.UpdatedFrom), labels, open,
		priorities, unsetPriority,
		store.MicrosecondCeiling(filters.ClosedFrom), store.MicrosecondCeiling(filters.ClosedTo),
		advances, noAdvances, anyAdvances,
		filters.Moved, filters.Own, labelsFrom, labelsTo,
		store.MicrosecondCeiling(filters.UpdatedTo),
		viewerArg,
		q, filters.OpenAsks, unreadLogin, filters.Roots, blockingClaimHolders, unclaimed,
	}
	namesAdvances := len(advances) > 0 || noAdvances || anyAdvances
	namesPriority := len(priorities) > 0 || unsetPriority
	boardIndex := board && !filters.OpenAsks && !order.rank()
	index := (!board || boardIndex) && !filters.Pinned && !open && parent == "" && len(labels) == 0 && !namesPriority && !namesAdvances &&
		filters.UpdatedFrom == nil && filters.UpdatedTo == nil && filters.ClosedFrom == nil && filters.ClosedTo == nil
	plainPage := !filters.Pinned && routeStatus == ""
	read := v2IssueListRead{
		filters: filterSet, order: order, common: common,
		anchor: anchor, keys: keySet, ref: ref, projects: projects, statuses: statuses, viewer: viewerArg,
		moved: filters.Moved, pinned: filters.Pinned, login: login,
		routeStatus: routeStatus, page: filters.pageQuery, noProjectSeen: noProjectSeen,
		known: claimRoster, steps: steps, billingOwner: billingOwner,
	}
	switch {
	case filterSet.ChangedAfter:
		s.answerChangedAfterIssueListV2(w, r, read, *filters.ChangedAfter)
		return
	case filters.Continuation:
		read.continued = v2IssueListTextKey{filters: filterSet, order: order, pinned: filters.Pinned, routes: routeStatus != "", continued: true}
		if filterSet.hasFilter() {
			read.continued.terms = v2IssueFilterTerms{Priority: namesPriority, Advances: namesAdvances}
			read.continued.filters.HidesRows = filterSet.HidesRows && namesPriority
		} else {
			read.continued.filters = v2IssueFilterSet{ProjectScan: len(projects) == 1}
			read.continued.index = index && !board
			read.continued.stored = namesPriority || namesAdvances
			read.continued.drops = namesPriority && s.prioritySideDrops(r.Context(), priorities, unsetPriority)
		}
		s.answerContinuedIssueListV2(w, r, read, newIssueContinuationRow(r, owner, viewer.Sees))
		return
	case filterSet.hasFilter():
		s.answerFilteredIssueListV2(w, r, read)
		return
	}
	stored := plainPage && (namesAdvances || namesPriority)
	drops := stored && namesPriority && s.prioritySideDrops(r.Context(), priorities, unsetPriority)
	if !steps && len(projects) == 0 && !viewer.All && len(viewer.Sees) == 1 {
		projects = slices.Clone(viewer.Sees)
		common[0] = projects
	}
	walkCounted := index && (q != "" || filters.Roots)
	counted := plainPage && parent == "" && (walkCounted || !index && q == "") && (stored || !namesPriority && !namesAdvances) && order == v2OrderStatus
	plain := v2PlainRead{
		texts: v2IssueListTextKey{
			filters: v2IssueFilterSet{ProjectScan: len(projects) == 1, HidesRows: filterSet.HidesRows && !index && !stored}, order: order, pinned: filters.Pinned, index: index, board: index && board,
			stored: stored, drops: drops, counted: counted, everyProject: order.rank() && !filters.Pinned && len(projects) == 0,
		},
		common: common, projects: projects, statuses: statuses, viewer: viewerArg,
		login: login, moved: filters.Moved, routeStatus: routeStatus, page: filters.pageQuery,
		listed: claimRoster, steps: steps, billingOwner: billingOwner,
	}
	if plain.texts.board {
		plain.board = []any{filters.Roots, blockingClaimHolders, unclaimed, unreadLogin, q}
	}
	if !filters.Pinned && routeStatus != "" {
		var roster routeRoster
		var rosterErr error
		if claimRoster != nil {
			roster = *claimRoster
		} else {
			roster, rosterErr = s.readListingRoster(r.Context(), routeStatus)
		}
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

func (s *server) createIssueV2(w http.ResponseWriter, r *http.Request) {
	s.createIssueFrom(w, r, v2Body[createIssueInput](r), nil)
}

func (s *server) getIssueV2(w http.ResponseWriter, r *http.Request) {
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
		artifacts: artifacts, progress: wants("progress"), blocks: wants("blocks"), planNeeds: wants("plan_needs"),
		children: wants("children"), commentCount: wants("comment_count"), designGates: wants("design_gates"),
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
		answer.PlanNeededBy = parts.planNeededBy
	}
	if wants("plan_needs") {
		answer.PlanNeeds = parts.planNeeds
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
	if wants("blocker_evidence") {
		answer.BlockerEvidence, err = s.readIssueBlockerEvidence(r.Context(), key, parts.issue.LastSeq, parts.issue.CreatedAt)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if viewerHidesRows(r.Context()) {
			keys := make([]string, 0, len(answer.BlockerEvidence.Dependents))
			for _, dependent := range answer.BlockerEvidence.Dependents {
				keys = append(keys, dependent.Key)
			}
			hidden, err := hiddenIssueKeys(r.Context(), s.deps.Store.Pool, keys)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			answer.BlockerEvidence.Dependents = slices.DeleteFunc(answer.BlockerEvidence.Dependents, func(dependent issueBlockerDependent) bool {
				return hidden[dependent.Key]
			})
		}
	}
	if parts.issue.Components.Mode == "none" {
		reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
		reader.textOf(&answer.ComponentsReasonTree, parts.issue.Components.Reason)
		reader.resolve()
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) openIssueAsksV2(ctx context.Context, r *http.Request, key, inDocument string) ([]askV2, error) {
	who := s.requestReader(r)
	read := askV2Read{order: "a.created_at, a.id", scopeFor: &who}
	read.where("a.issue_key = " + read.argument(key))
	read.where(askStateCondition("open", false))
	if inDocument != "" {
		read.where("a.block_artifact_id = " + read.argument(inDocument) + "::uuid")
	}
	rows, err := s.askV2Rows(ctx, s.deps.Store.Pool, read, nil)
	if err != nil {
		return nil, err
	}
	if err := s.completeAsksV2(ctx, r, who, rows, false); err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *server) patchIssueV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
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
		if body.FoldedInto != nil || body.FoldReason != nil {
			s.writeHandlerError(w, r, errorf(apicode.InvalidIssue, "a fold cannot also write design_gates"))
			return
		}
		valid, err := validDesignGates(r, *body.DesignGates)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		gates = valid
	}
	s.answerIssueWrite(w, r, issueWriteCall{fields: body.updateIssueInput, gates: gates})
}

func (s *server) releaseIssueClaimV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	if !human {
		var err error
		if actor, err = s.bearerSessionActor(r, actor, v2Body[actorInput](r).Actor); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	s.releaseIssueClaimAs(w, r, actor)
}

func (s *server) claimIssueV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.claimIssueAs(w, r, v2Body[claimIssueInput](r))
}

func (s *server) listIssueCollaboratorsV2(w http.ResponseWriter, r *http.Request) {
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

func (s *server) getIssueCoverageV2(w http.ResponseWriter, r *http.Request) {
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

func (s *server) listIssueDecisionsV2(w http.ResponseWriter, r *http.Request) {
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

func (s *server) listIssueReferencesV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[issueReferencesV2Query](r)
	var shape readShape
	shape.page(query.pageQuery)
	shape.members = append(shape.members, readShapeMember{"offset", strconv.Itoa(query.Offset)},
		readShapeMember{"relation", query.Relation})
	noteReadShape(r.Context(), shape)
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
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

func (s *server) listIssueChecksV2(w http.ResponseWriter, r *http.Request) {
	credential, ok := s.admittedCredential(w, r)
	if !ok {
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
	read, reader, err := s.readIssueChecks(r.Context(), key, query.At, credential.ReadOnly, nil, trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees.resolve()
	checks := make([]checkV2, len(read.Checks))
	for index, check := range read.Checks {
		checks[index] = checkV2{CheckBlock: check, ComparedNothing: comparedNothingV2(r.Context(), reader, check)}
	}
	WriteJSON(w, http.StatusOK, issueChecksV2{
		page: pageOf(checks, query.pageQuery), Issue: read.Issue, VerificationArtifactID: read.VerificationArtifactID,
	})
}

func comparedNothingV2(ctx context.Context, reader *comparisonReader, check displaymodel.CheckBlock) string {
	if check.ComparedNothing != model.ReasonNoPullRequestOrBranch {
		return check.ComparedNothing
	}
	if repo, answered := reader.repositoryOf(ctx, check.IssueKey); answered && repo == nil {
		return reasonNoRepository
	}
	return reasonNoPullRequest
}

func (s *server) recordIssueResultV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.recordCheckResultFrom(w, r, resultWrite{checkResultInput: v2Body[checkResultInput](r)})
}

func (s *server) dryRunIssueResultV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.dryRunCheckResultFrom(w, r, resultWrite{checkResultInput: v2Body[checkResultInput](r)})
}

func (s *server) listIssueSubscribersV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	project, ok := s.requireSeenIssue(w, r, key)
	if !ok {
		return
	}
	subscribers, ok := s.ownerSubscribers(w, r, issueOwner(key), issueSubscriberBases(project, key)...)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(subscribers, v2Query[issueSubscribersV2Query](r).pageQuery))
}

func (s *server) unsubscribeIssueSessionV2(w http.ResponseWriter, r *http.Request) {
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
		project, ok = s.seenIssueProject(w, r, key)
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

func missingResultV2(id string) error {
	return errorf(apicode.ResultNotFound, "no check result has the id %s", id)
}

func (s *server) requireResultV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.requireReadV2(w, r, id, missingResultV2(id), projectPathResult)
}

func (s *server) putResultStateV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.requireResultV2(w, r, id) {
		return
	}
	body := v2Body[retractResultStateInput](r)
	actor, ok := s.requireActor(w, r, body.Actor)
	if !ok {
		return
	}
	body.Reason = strings.TrimSpace(pmdoc.LineFeeds(body.Reason))
	if body.Reason == "" {
		writeError(w, r, apicode.RetractionInput,
			"reason says why the result is wrong, and the retraction keeps it for every later reader")
		return
	}
	unchanged := func(standing model.CheckResultRetracted) bool {
		present := body
		present.Reason = pmdoc.LineFeeds(standing.Reason)
		return putChangesNothing(body, present, setBy(actorIdentity(standing.Actor)), actorIdentity(actor))
	}
	if _, ok := s.retractCheckResultAs(w, r, actor, id, body.Reason, unchanged); !ok {
		return
	}
	result, err := scanCheckResult(s.deps.Store.Pool.QueryRow(r.Context(), checkResultSelect+` where id = $1`, id))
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

func (s *server) readIssueStepTasksV2(w http.ResponseWriter, r *http.Request) (tasks []model.StepTask, ok bool) {
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return nil, false
	}
	read, err := s.readIssueSteps(r.Context(), key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	return read.Tasks, true
}

func (s *server) listIssueStepsV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[issueStepsV2Query](r)
	var shape readShape
	shape.page(query.pageQuery)
	noteReadShape(r.Context(), shape)
	tasks, ok := s.readIssueStepTasksV2(w, r)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(stepRecordsOf(tasks), query.pageQuery))
}

func (s *server) listIssueStepTasksV2(w http.ResponseWriter, r *http.Request) {
	tasks, ok := s.readIssueStepTasksV2(w, r)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(tasks, v2Query[issueStepTasksV2Query](r).pageQuery))
}

func (s *server) putIssueStepV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[stepWriteInput](r)
	s.putIssueStepFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		held := body
		held.stepRecordInput = stepHeld(body.stepRecordInput, stored)
		if body.StartOrdinal != nil {
			held.StartOrdinal = stored.StartOrdinal
		}
		return putChangesNothing(body, held, noSetterRecorded, "")
	})
}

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

func heldText(member *string, value string) *string {
	if member == nil || *member == "" {
		return member
	}
	return &value
}

func (s *server) putIssueStepRatingV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[stepRatingInput](r)
	body.RatingReason = lineFeedsOf(body.RatingReason)
	s.putIssueStepRatingFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		return putChangesNothing(body, ratingHeld(body, stored), noSetterRecorded, "")
	})
}

func ratingHeld(sent stepRatingInput, stored workflowstore.StepRead) stepRatingInput {
	held := sent
	held.stepRecordInput = stepHeld(sent.stepRecordInput, stored)
	held.Rating, held.RatingReason = nil, nil
	if stored.Rating != nil {
		reason := lineending.ToLF(stored.Rating.Reason)
		held.Rating, held.RatingReason = &stored.Rating.Rating, &reason
	}
	return held
}

func (s *server) putIssueStepExperimentV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[stepExperimentInput](r)
	s.putIssueStepExperimentFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		return putChangesNothing(body, experimentHeld(body, stored), noSetterRecorded, "")
	})
}

func experimentHeld(sent stepExperimentInput, stored workflowstore.StepRead) stepExperimentInput {
	held := sent
	held.stepRecordInput = stepHeld(sent.stepRecordInput, stored)
	held.Experiment, held.Variant = nil, nil
	if stored.Experiment != nil {
		held.Experiment, held.Variant = &stored.Experiment.Experiment, &stored.Experiment.Variant
	}
	return held
}

func commitsHeld(sent stepCommitsInput, stored workflowstore.StepRead) stepCommitsInput {
	held := sent
	held.stepIdentityInput = identityHeld(sent.stepIdentityInput, stored)
	held.StartCommit = heldText(sent.StartCommit, stored.StartCommit)
	held.EndCommit = heldText(sent.EndCommit, stored.EndCommit)
	held.FixCheck = heldText(sent.FixCheck, stored.FixCheck)
	return held
}

func (s *server) putIssuePlanV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[planRecordInput](r)
	s.putIssuePlanFrom(w, r, body, func(stored workflowstore.Plan) bool {
		if stored.Document != nil && stored.TaskForm() && slices.ContainsFunc(stored.Tasks, func(task workflowstore.PlanTask) bool {
			return task.Text == ""
		}) {
			return false
		}
		return putChangesNothing(body, planHeld(body, stored), noSetterRecorded, "")
	})
}

func planHeld(sent planRecordInput, stored workflowstore.Plan) planRecordInput {
	held := sent
	if sent.Generation != nil {
		held.Generation = &stored.Generation
	}
	if sent.Source != nil {
		held.Source = &stored.Source
	}
	if sent.PlanGroup != "" {
		held.PlanGroup = stored.Group
	}
	if sent.ProductionCheckRole != nil {
		held.ProductionCheckRole = &stored.ProductionCheckRole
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
			held.Tasks[index] = planTaskInputOf(task)
		}
	}
	return held
}
