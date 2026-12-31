package api

import (
	"cmp"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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

const dependencyConflictText = "A write that meets other writes of the same parents or dependencies at each of its attempts " +
	"is 503 WRITE_CONFLICT with Retry-After: it changed nothing, so send the same request again. "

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

	dependencyTreesRefusal = apicode.Refusal{Condition: apicode.DependencyTreesPastBound, Code: apicode.DependencyCycle}
	graphMovedRefusal      = apicode.Refusal{Condition: apicode.DependencyGraphMoved, Code: apicode.WriteConflict}
)

var (
	issueRefInvalidRefusal = apicode.Refusal{Condition: apicode.IssueRefInvalid, Code: apicode.InvalidIssueRef}
)

func issueFieldRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		core.UndeclaredKeyRefusal, core.ValuePastBoundRefusal, core.AssigneeNotSignedInRefusal, core.PriorityInvalidRefusal,
		core.LabelsInvalidRefusal,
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

var (
	claimHolderMovedRefusal   = apicode.Refusal{Condition: apicode.ClaimHolderMoved, Code: apicode.ClaimContended}
	issueHeldByAnotherRefusal = apicode.Refusal{Condition: apicode.IssueHeldByAnother, Code: apicode.IssueClaimed}
)

func claimCycleRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		core.UndeclaredKeyRefusal, core.IssueMissingRefusal, claimHolderMovedRefusal, issueHeldByAnotherRefusal,
		core.EnvoyUnreachableRefusal, apicode.Refusal{Condition: apicode.IssueSequenceMoved, Code: apicode.IssueChanged},
	}, more...)
}

// record writes (readResultRequest, checkResultInput.refusal, refuseMissingNegativeControl), with
func checkResultRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(core.DocumentRefusals([]apicode.Refusal{
		core.UndeclaredKeyRefusal, core.IssueMissingRefusal, core.GitHubReadFailedRefusal, resultInputInvalidRefusal,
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
		core.UndeclaredKeyRefusal, core.IssueMissingRefusal, stepMissingRefusal, stepInputInvalidRefusal,
		stepOfAnotherIssueRefusal, stepWriterRefusal,
	}
}

func attestationWriteRefusals() []apicode.Refusal {
	return []apicode.Refusal{core.UndeclaredKeyRefusal, core.IssueMissingRefusal, stepInputInvalidRefusal, stepWriterRefusal}
}

const (
	reasonNoPullRequest = "no_pull_request"
	reasonNoRepository  = "no_repository"
)

const issueClaimText = "The status does not move. Answers the issue with legion_managed_status beside it: true when " +
	"the issue carries the legion label in any case, or sits under one that does, which means the Legion daemon owns " +
	"the status and a status another writer sets is undone. 409 CLAIM_CONTENDED means the holder changed twice while " +
	"the request ran, so nothing was applied and nobody's liveness was checked: read the issue and retry."

var (
	v2ClaimRefusals = []core.RouteAnswer{{Status: http.StatusConflict, Body: core.IssueClaimedError{}}}
)

type issueListV2Query struct {
	core.IssueFiltersV2 `dispatch:"private"`
	Project             []string `query:"project"`
	Ref                 *string  `query:"ref"`
}

type projectIssuesV2Query struct {
	core.IssueFiltersV2 `dispatch:"private"`
}

type issueReadV2Query struct {
	Include []string `query:"include,comma" enum:"blocks,comment_count,open_asks,children,progress,design_gates,reach,referenced_by_count,legion,blocker_evidence,plan_needs"`
	Exclude []string `query:"exclude,comma" enum:"artifacts"`
}

type issueReadV2 struct {
	model.Issue
	Blocks               *[]string                 `json:"blocks,omitempty"`
	PlanNeeds            *[]model.IssuePlanNeed    `json:"plan_needs,omitempty"`
	PlanNeededBy         *[]model.IssuePlanNeed    `json:"plan_needed_by,omitempty"`
	CommentCount         *int                      `json:"comment_count,omitempty"`
	Artifacts            []core.ArtifactV2         `json:"artifacts,omitzero"`
	Progress             *model.IssueProgress      `json:"progress,omitempty"`
	OpenAsks             *[]displaymodel.AskV2     `json:"open_asks,omitempty"`
	Children             *[]model.IssueChild       `json:"children,omitempty"`
	DesignGates          *[]core.IssueDesignGate   `json:"design_gates,omitempty"`
	Reach                *issueReachV2             `json:"reach,omitempty"`
	ReferencedByCount    *int                      `json:"referenced_by_count,omitempty"`
	Legion               *core.LegionIssueResponse `json:"legion,omitempty"`
	StartWait            string                    `json:"start_wait,omitempty" enum:"daemon_not_configured,daemon_unreachable,dependency,capacity,approval,held,awaiting_daemon"`
	StartHoldReason      string                    `json:"start_hold_reason,omitempty"`
	BlockerEvidence      *issueBlockerEvidence     `json:"blocker_evidence,omitempty"`
	ComponentsReasonTree displaymodel.DisplayTree  `json:"components_reason_tree,omitempty"`
}

type issueReachV2 struct {
	model.IssueRouteReach
	model.IssueClaimLiveness
}

type patchIssueV2Input struct {
	core.UpdateIssueInput `dispatch:"private"`
	DesignGates           *[]issueDesignGateInput `json:"design_gates"`
	IncludeChildren       *bool                   `json:"include_children,omitempty"`
	UnlinkChildren        *bool                   `json:"unlink_children,omitempty"`
	DryRun                *bool                   `json:"dry_run,omitempty"`
	IncludeParent         *bool                   `json:"include_parent,omitempty"`
}

func (body patchIssueV2Input) isStatusChange() bool {
	for _, option := range []*bool{body.IncludeChildren, body.UnlinkChildren, body.IncludeParent, body.DryRun} {
		if option != nil && *option {
			return true
		}
	}
	return false
}

func (body patchIssueV2Input) designGates(warn func(string, ...string)) ([]core.IssueDesignGate, error) {
	if body.DesignGates == nil {
		return nil, nil
	}
	if body.FoldedInto != nil || body.FoldReason != nil {
		return nil, core.Errorf(apicode.InvalidIssue, "a fold cannot also write design_gates")
	}
	return designGatesOf(*body.DesignGates, warn)
}

func (s *server) patchIssueKeyedFor() func(*http.Request) (core.KeyedRoute, bool) {
	statusChange := s.statusChangeKeyedRoute()
	admission := core.KeyedRoute{Replay: issueAdmissionReplay(s)}
	return func(r *http.Request) (core.KeyedRoute, bool) {
		body := core.V2Body[patchIssueV2Input](r)
		switch {
		case body.isStatusChange():
			return statusChange, true
		case body.CheckAdmission:
			return admission, true
		default:
			return core.KeyedRoute{}, false
		}
	}
}

func (body patchIssueV2Input) statusChangeInput() (core.StatusChangeInput, error) {
	fields := body.UpdateIssueInput
	if body.DesignGates != nil || fields.Title != nil || fields.Rank != nil || fields.Labels != nil ||
		fields.LabelsAdd != nil || fields.Priority != nil || fields.Route != nil ||
		fields.Assignee != nil ||
		fields.Waits.Provided || fields.NeedsAdd != nil || fields.NeedsRemove != nil ||
		fields.Advances != nil || fields.AdvancesRevision != nil ||
		fields.Components != nil || fields.DueDate != nil || fields.RefuseOpenForeignChildren || fields.FoldedInto != nil || fields.FoldReason != nil {
		return core.StatusChangeInput{}, core.Errorf(apicode.StatusChangeInput, "send status-change options with status, expected_sequence and actor only; send other fields separately")
	}
	input := core.StatusChangeInput{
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
	core.PageQuery `dispatch:"private"`
}

type collaboratorV2 struct {
	Kind      string                   `json:"kind" enum:"user,session"`
	Login     string                   `json:"login,omitempty"`
	SessionID string                   `json:"session_id,omitempty"`
	Title     *string                  `json:"title,omitempty"`
	Reasons   []string                 `json:"reasons" enum:"assignee,claimed,posted,answered"`
	LastAt    *string                  `json:"last_at"`
	Legion    *core.CollaboratorLegion `json:"legion,omitempty"`
}

type issueCollaboratorsV2 struct {
	core.Page[collaboratorV2] `dispatch:"private"`
	IssueKey                  string `json:"issue_key"`
	LegionRegistry            string `json:"legion_registry" enum:"ok,unavailable"`
}

type issueDecisionsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Include        []string `query:"include,comma" enum:"open_questions"`
}

type issueDecisionsV2 struct {
	core.Page[displaymodel.Decision] `dispatch:"private"`
	Document                         *string               `json:"document"`
	OpenQuestions                    *[]displaymodel.AskV2 `json:"open_questions,omitempty"`
}

type keepDecisionStateInput struct {
	State      string `json:"state"`
	TextSHA256 string `json:"text_sha256" required:"true"`
}

type issueReferencesV2Query struct {
	core.PageQuery `dispatch:"private"`
	Relation       string `query:"relation" enum:"members,links,linked_from,linked_from_only" default:"members"`
}

type referenceRowV2 struct {
	model.ReferenceLink
	AlsoReferences bool                     `json:"also_references"`
	Artifact       *core.ArtifactV2         `json:"artifact"`
	NameTree       displaymodel.DisplayTree `json:"name_tree,omitempty"`
}

type issueReferenceCountsV2 struct {
	Links          int `json:"links"`
	LinkedFromOnly int `json:"linked_from_only"`
}

type listedReferenceV2 struct {
	link           model.ReferenceLink
	document       string
	alsoReferences bool
}

func referenceRowsV2Statement(named string) string {
	return `
	select ` + docs.ArtifactColumns + `, latest.number, latest.written_at, latest.size, ` + model.KeptVersionCount + `
	from artifacts` + docs.ArtifactDeletionJoin + `
	join lateral (
		select v.number, v.created_at as written_at, ` + versions.SizeOf("v") + ` as size
		from artifact_versions v where v.artifact_id = artifacts.id order by v.number desc limit 1
	) latest on true
	where ` + named
}

var (
	referenceRowsV2ByID     = referenceRowsV2Statement(`artifacts.id = any($1::uuid[])`)
	referenceRowsV2ByRefKey = referenceRowsV2Statement(`artifacts.ref_key = any($1)`)
)

func loadReferenceRowsV2(ctx context.Context, q core.Queryer, relation string, listed []string) (map[string]core.ArtifactV2, error) {
	documents := make(map[string]core.ArtifactV2, len(listed))
	if len(listed) == 0 {
		return documents, nil
	}
	statement := referenceRowsV2ByID
	if relation == "members" {
		statement = referenceRowsV2ByRefKey
	}
	rows, err := q.Query(ctx, statement, listed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var head core.ArtifactHead
		artifact, err := docs.ScanArtifact(rows, &head.Number, &head.WrittenAt, &head.Size, &head.Count)
		if err != nil {
			return nil, err
		}
		document := core.NewArtifactV2(ctx, artifact, head)
		documents[artifact.ID], documents[artifact.RefKey] = document, document
	}
	return documents, rows.Err()
}

func (s *server) issueReferenceRowsV2(ctx context.Context, who model.Actor, key, relation string) ([]listedReferenceV2, error) {
	closure, err := s.issueClosure(ctx, who, key)
	if err != nil {
		return nil, err
	}
	var listed []listedReferenceV2
	opposite := closure.LinkedFrom
	switch relation {
	case "links":
		for _, link := range closure.Links {
			row := listedReferenceV2{link: link}
			if link.Node.Kind == graphstore.KindArtifact {
				row.document = link.Node.ID
			}
			listed = append(listed, row)
		}
	case "linked_from", "linked_from_only":
		opposite = closure.Links
		links := closure.LinkedFrom
		if relation == "linked_from_only" {
			links, _ = incomingReferenceDisclosure(closure, len(links), 0)
		}
		for _, link := range links {
			listed = append(listed, listedReferenceV2{link: link})
		}
	default:
		for _, member := range closure.Members {
			listed = append(listed, listedReferenceV2{link: closure.MemberLinks[member.RefKey], document: member.RefKey})
		}
		slices.SortStableFunc(listed, func(left, right listedReferenceV2) int {
			return cmp.Or(strings.Compare(left.link.Node.Kind, right.link.Node.Kind), strings.Compare(left.link.Node.ID, right.link.Node.ID))
		})
	}
	linkedBack := make(map[string]bool, len(opposite))
	for _, link := range opposite {
		linkedBack[referenceDisclosureKey(link.Node)] = true
	}
	for index := range listed {
		listed[index].alsoReferences = linkedBack[referenceDisclosureKey(listed[index].link.Node)]
	}
	return listed, nil
}

func referenceRowsV2(ctx context.Context, q core.Queryer, relation string, listed []listedReferenceV2, trees bool) ([]referenceRowV2, error) {
	rows := make([]referenceRowV2, len(listed))
	var named []string
	for index, reference := range listed {
		rows[index].ReferenceLink, rows[index].AlsoReferences = reference.link, reference.alsoReferences
		if reference.document != "" {
			named = append(named, reference.document)
		}
	}
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		for index := range rows {
			reader.TextIn(core.GraphTextMode(rows[index].Node), &rows[index].NameTree, rows[index].Name)
		}
	})
	documents, err := loadReferenceRowsV2(ctx, q, relation, named)
	if err != nil {
		return nil, err
	}
	for index, reference := range listed {
		if reference.document == "" {
			continue
		}
		document, ok := documents[reference.document]
		if !ok {
			return nil, fmt.Errorf("reference target %q disappeared while loading closure", reference.document)
		}
		rows[index].Artifact = &document
	}
	return rows, nil
}

type issueChecksV2Query struct {
	core.PageQuery `dispatch:"private"`
	At             string `query:"at"`
}

type checkV2 struct {
	displaymodel.CheckBlock
	ComparedNothing string `json:"compared_nothing,omitempty" enum:"no_pull_request,no_repository,repository_unreadable,read_failed,not_merged,no_pull_request_on_branches"`
}

type issueChecksV2 struct {
	core.Page[checkV2]     `dispatch:"private"`
	Issue                  string `json:"issue"`
	VerificationArtifactID string `json:"verification_artifact_id"`
}

type issueSubscribersV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type issueStepsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type issueStepTasksV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type retractResultStateInput struct {
	State  string       `json:"state"`
	Reason string       `json:"reason" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

func (s *server) listIssuesV2(w http.ResponseWriter, r *http.Request) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[issueListV2Query](r)
	if issueListContinuationRefused(w, r, query.IssueFiltersV2) {
		return
	}
	projects := make([]string, 0, len(query.Project))
	for _, project := range query.Project {
		projects = append(projects, strings.TrimSpace(project))
	}
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.AnswerIssueListV2(w, r, viewer, projects, query.Ref, query.IssueFiltersV2, requestKeyLogin(caller, human))
}

func (s *server) listProjectIssuesV2(w http.ResponseWriter, r *http.Request) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if !viewer.All && !slices.Contains(viewer.Sees, key) {
		s.WriteHandlerError(w, r, core.ErrProjectNotFound())
		return
	}
	filters := core.V2Query[projectIssuesV2Query](r).IssueFiltersV2
	if issueListContinuationRefused(w, r, filters) {
		return
	}
	s.AnswerIssueListV2(w, r, viewer, []string{key}, nil, filters, requestKeyLogin(caller, human))
}

func (s *server) createIssueV2(w http.ResponseWriter, r *http.Request) {
	s.CreateIssueFrom(w, r, core.V2Body[core.CreateIssueInput](r), nil)
}

func (s *server) getIssueV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	query := core.V2Query[issueReadV2Query](r)
	var shape core.ReadShape
	shape.List("exclude", query.Exclude)
	shape.List("include", query.Include)
	core.NoteReadShape(r.Context(), shape)
	wants := func(member string) bool { return slices.Contains(query.Include, member) }
	readsArtifacts := !slices.Contains(query.Exclude, "artifacts")
	artifacts := issueArtifactsUnread
	if readsArtifacts {
		artifacts = issueArtifactsWithHeads
	}
	parts, err := s.readIssueParts(r.Context(), s.RequestReader(r), key, issueReadParts{
		artifacts: artifacts, progress: wants("progress"), blocks: wants("blocks"), planNeeds: wants("plan_needs"),
		children: wants("children"), commentCount: wants("comment_count"), designGates: wants("design_gates"),
		referencedByCount: wants("referenced_by_count"),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		s.WriteHandlerError(w, r, core.Errorf(apicode.IssueNotFound, "no issue %s", key))
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := issueReadV2{Issue: parts.issue}
	if readsArtifacts {
		if answer.Artifacts, err = s.ArtifactRowsV2(r.Context(), r, parts.artifacts, parts.heads, core.ArtifactV2Include{}); err != nil {
			s.WriteHandlerError(w, r, err)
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
			s.WriteHandlerError(w, r, err)
			return
		}
		answer.OpenAsks = &asks
	}
	if wants("reach") {
		reach := issueReachV2{}
		if parts.issue.Route != nil || issueClaimSession(parts.issue.Claim) != "" {
			roster := s.RouteRosterOrUnknown(r.Context())
			reach.IssueRouteReach = roster.Reach(parts.issue.Route)
			reach.IssueClaimLiveness = roster.ClaimLiveness(parts.issue.Claim, time.Now())
		}
		answer.Reach = &reach
	}
	if wants("legion") {
		state, err := s.ReadLegionIssue(r.Context(), key, &parts.issue)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		answer.Legion = &state
		answer.StartWait = state.StartWait
		answer.StartHoldReason = state.StartHoldReason
	}
	if wants("blocker_evidence") {
		answer.BlockerEvidence, err = s.readIssueBlockerEvidence(r.Context(), key, parts.issue.LastSeq, parts.issue.CreatedAt)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if parts.issue.Components.Mode == "none" {
		reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
		reader.TextOf(&answer.ComponentsReasonTree, parts.issue.Components.Reason)
		reader.Resolve()
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) openIssueAsksV2(ctx context.Context, r *http.Request, key, inDocument string) ([]displaymodel.AskV2, error) {
	open := asks.OfIssue(key, asks.StateOpen, nil)
	if inDocument != "" {
		open = asks.OpenInDocument(key, inDocument)
	}
	return s.askRoutes().RowsV2(ctx, s.RequestReader(r), open, texttrees.Wanted(r))
}

func (s *server) patchIssueV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[patchIssueV2Input](r)
	if body.isStatusChange() {
		input, err := body.statusChangeInput()
		if err != nil {
			s.writeStatusChangeRefusal(w, r, err, nil)
			return
		}
		s.changeIssueStatusFrom(w, r, input)
		return
	}
	gates, err := body.designGates(apiform.LoneCRWarner(r.Context()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.answerIssueWrite(w, r, core.IssueWriteCall{Fields: body.UpdateIssueInput, Gates: gates})
}

func (s *server) releaseIssueClaimV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	if !human {
		var err error
		if actor, err = s.BearerSessionActor(r, actor, core.V2Body[core.ActorInput](r).Actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.releaseIssueClaimAs(w, r, actor)
}

func (s *server) claimIssueV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.claimIssueAs(w, r, core.V2Body[claimIssueInput](r))
}

func (s *server) listIssueCollaboratorsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	collaborators, err := s.issueCollaboratorsOf(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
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
	core.WriteJSON(w, http.StatusOK, issueCollaboratorsV2{
		Page:           core.PageOf(rows, core.V2Query[issueCollaboratorsV2Query](r).PageQuery),
		IssueKey:       key,
		LegionRegistry: collaborators.LegionRegistry,
	})
}

func (s *server) getIssueCoverageV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	trees := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	coverage, err := s.IssueCoverage(r.Context(), s.Deps.Store.Pool, s.RequestReader(r), key, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees.Resolve()
	core.WriteJSON(w, http.StatusOK, coverage)
}

func (s *server) listIssueDecisionsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	query := core.V2Query[issueDecisionsV2Query](r)
	spec, specFound, err := s.issueSpecDocument(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	_, decisions, err := s.decisionEntries(r.Context(), s.RequestReader(r), key, reader)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	document, err := s.standingDecisionsDocument(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader.Resolve()
	answer := issueDecisionsV2{Page: core.PageOf(decisions, query.PageQuery), Document: document}
	if slices.Contains(query.Include, "open_questions") {
		questions := []displaymodel.AskV2{}
		if specFound {
			if questions, err = s.openIssueAsksV2(r.Context(), r, key, spec.ID); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		answer.OpenQuestions = &questions
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) putDecisionStateV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	key, blockID := r.PathValue("key"), r.PathValue("block_id")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	body := core.V2Body[keepDecisionStateInput](r)
	if body.TextSHA256 == "" {
		core.WriteError(w, r, apicode.InvalidKeep, "text_sha256 is the text_sha256 the decision was read at")
		return
	}
	document, decision, onNode, err := s.issueDecisionOf(r.Context(), actor, key, blockID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if refusal := core.ArtifactDeletedError(document); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	if decision.TextSHA256 != body.TextSHA256 {
		core.WriteError(w, r, apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now")
		return
	}
	if kept := decision.Kept; kept != nil {
		present := body
		present.TextSHA256 = kept.TextSHA256
		keeper := apiform.SetBy(apiform.IdentityOf(model.Actor{Kind: "user", ID: kept.KeptBy}))
		if apiform.ChangesNothing(body, present, keeper, apiform.IdentityOf(actor)) {
			core.WriteJSON(w, http.StatusOK, *kept)
			return
		}
	}
	keep, err := s.WriteDecisionKeep(r.Context(), actor, document, decision, onNode)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, keep)
}

func issueReferencesV2ETag(relation string, answer core.Page[referenceRowV2]) (string, error) {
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
	query := core.V2Query[issueReferencesV2Query](r)
	var shape core.ReadShape
	shape.Page(query.PageQuery)
	shape.Members = append(shape.Members, core.ReadShapeMember{Name: "offset", Value: strconv.Itoa(query.Offset)},
		core.ReadShapeMember{Name: "relation", Value: query.Relation})
	core.NoteReadShape(r.Context(), shape)
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	references, err := s.issueReferenceRowsV2(r.Context(), s.RequestReader(r), key, query.Relation)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	listed := core.PageOf(references, query.PageQuery)
	rows, err := referenceRowsV2(r.Context(), s.Deps.Store.Pool, query.Relation, listed.Items, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := core.Page[referenceRowV2]{Items: rows, Total: listed.Total, Limit: listed.Limit, Offset: listed.Offset}
	etag, err := issueReferencesV2ETag(query.Relation, answer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if core.AnswerNotModified(w, r, etag) {
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) getIssueReferenceCountsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	closure, err := s.issueClosure(r.Context(), s.RequestReader(r), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	_, linkedFromOnly := incomingReferenceDisclosure(closure, 0, 0)
	core.WriteJSON(w, http.StatusOK, issueReferenceCountsV2{Links: len(closure.Links), LinkedFromOnly: linkedFromOnly})
}

func (s *server) listIssueChecksV2(w http.ResponseWriter, r *http.Request) {
	credential, ok := s.AdmittedCredential(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	query := core.V2Query[issueChecksV2Query](r)
	if query.At != core.NoCommitNamed && !commitid.Valid(query.At) {
		core.WriteError(w, r, apicode.InvalidQuery, "at must be a commit of "+commitid.Words)
		return
	}
	trees := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	read, reader, err := s.ReadIssueChecksView(r.Context(), key, query.At, credential.ReadOnly, nil, trees, core.ResultsView{QueueWriters: true})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees.Resolve()
	checks := make([]checkV2, len(read.Checks))
	for index, check := range read.Checks {
		checks[index] = checkV2{CheckBlock: check, ComparedNothing: comparedNothingV2(r.Context(), reader, check)}
	}
	core.WriteJSON(w, http.StatusOK, issueChecksV2{
		Page: core.PageOf(checks, query.PageQuery), Issue: read.Issue, VerificationArtifactID: read.VerificationArtifactID,
	})
}

func comparedNothingV2(ctx context.Context, reader *core.ComparisonReader, check displaymodel.CheckBlock) string {
	if check.ComparedNothing != model.ReasonNoPullRequestOrBranch {
		return check.ComparedNothing
	}
	if repo, answered := reader.RepositoryOf(ctx, check.IssueKey); answered && repo == nil {
		return reasonNoRepository
	}
	return reasonNoPullRequest
}

func (s *server) recordIssueResultV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.recordCheckResultFrom(w, r, core.ResultWrite{CheckResultInput: core.V2Body[core.CheckResultInput](r)})
}

func (s *server) dryRunIssueResultV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	s.dryRunCheckResultFrom(w, r, core.ResultWrite{CheckResultInput: core.V2Body[core.CheckResultInput](r)})
}

func (s *server) listIssueSubscribersV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	project, ok := s.RequireSeenIssue(w, r, key)
	if !ok {
		return
	}
	subscribers, ok := s.ownerSubscribers(w, r, core.IssueOwner(key), issueSubjects(project, key)...)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(subscribers, core.V2Query[issueSubscribersV2Query](r).PageQuery))
}

func (s *server) unsubscribeIssueSessionV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	person, ok := s.removesAsPerson(w, r)
	if !ok {
		return
	}
	var project string
	if person {
		project, ok = s.SubscriberIssueProject(w, r, key)
		if ok && project == "" {
			s.WriteHandlerError(w, r, core.Errorf(apicode.IssueNotFound, "no issue %s", key))
			return
		}
	} else {
		project, ok = s.seenIssueProject(w, r, key)
	}
	if !ok {
		return
	}
	actor, ok := s.SubscriptionRemover(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	s.UnsubscribeSession(w, r, actor, core.IssueOwner(key), issueSubjects(project, key)...)
}

const resultHeldSQL = `select exists (select 1 from check_results where id = $1)`

func (s *server) putResultStateV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.RequireResultV2(w, r, id) {
		return
	}
	body := core.V2Body[retractResultStateInput](r)
	actor, ok := s.RequireActor(w, r, body.Actor)
	if !ok {
		return
	}
	body.Reason = retractionReason(body.Reason)
	if err := retractionReasonRefusal(body.Reason); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, ok := s.retractCheckResultAs(w, r, actor, id, body.Reason, retractionUnchangedBy(body, actor)); !ok {
		return
	}
	result, err := core.ScanCheckResult(s.Deps.Store.Pool.QueryRow(r.Context(), core.CheckResultSelect+` where id = $1`, id))
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the retracted result %s: %w", id, err))
		return
	}
	retraction, err := standingRetraction(r.Context(), s.Deps.Store.Pool, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	result.Retracted = &retraction
	core.WriteJSON(w, http.StatusOK, result)
}

func (s *server) readIssueStepTasksV2(w http.ResponseWriter, r *http.Request) (tasks []model.StepTask, ok bool) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return nil, false
	}
	read, err := s.ReadIssueSteps(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return nil, false
	}
	return read.Tasks, true
}

func (s *server) listIssueStepsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[issueStepsV2Query](r)
	var shape core.ReadShape
	shape.Page(query.PageQuery)
	core.NoteReadShape(r.Context(), shape)
	tasks, ok := s.readIssueStepTasksV2(w, r)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(core.StepRecordsOf(tasks), query.PageQuery))
}

func (s *server) listIssueStepTasksV2(w http.ResponseWriter, r *http.Request) {
	tasks, ok := s.readIssueStepTasksV2(w, r)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(tasks, core.V2Query[issueStepTasksV2Query](r).PageQuery))
}

func (s *server) putIssueStepV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[stepWriteInput](r)
	s.putIssueStepFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		held := body
		held.stepRecordInput = stepHeld(body.stepRecordInput, stored)
		if body.StartOrdinal != nil {
			held.StartOrdinal = stored.StartOrdinal
		}
		return apiform.ChangesNothing(body, held, apiform.NoSetterRecorded, "")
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
	if core.Deref(sent.Repo) != "" || sent.PullRequest != nil {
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
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[stepRatingInput](r)
	body.RatingReason = core.LineFeedsOf(body.RatingReason)
	s.putIssueStepRatingFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		return apiform.ChangesNothing(body, ratingHeld(body, stored), apiform.NoSetterRecorded, "")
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
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[stepExperimentInput](r)
	s.putIssueStepExperimentFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		return apiform.ChangesNothing(body, experimentHeld(body, stored), apiform.NoSetterRecorded, "")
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
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[core.PlanRecordInput](r)
	s.putIssuePlanFrom(w, r, body, func(stored workflowstore.Plan) bool {
		if stored.Document != nil && stored.TaskForm() && slices.ContainsFunc(stored.Tasks, func(task workflowstore.PlanTask) bool {
			return task.Text == ""
		}) {
			return false
		}
		return apiform.ChangesNothing(body, core.PlanHeld(body, stored), apiform.NoSetterRecorded, "")
	})
}
