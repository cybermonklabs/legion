package api

import (
	"context"

	"errors"

	"net/http"
	"slices"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *server) getIssueV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	query := core.V2Query[apiissues.IssueReadV2Query](r)
	var shape core.ReadShape
	shape.List("exclude", query.Exclude)
	shape.List("include", query.Include)
	core.NoteReadShape(r.Context(), shape)
	wants := func(member string) bool { return slices.Contains(query.Include, member) }
	readsArtifacts := !slices.Contains(query.Exclude, "artifacts")
	artifacts := apiissues.IssueArtifactsUnread
	if readsArtifacts {
		artifacts = apiissues.IssueArtifactsWithHeads
	}
	parts, err := (&apiissues.Server{Server: s.Server}).ReadIssueParts(r.Context(), s.RequestReader(r), key, apiissues.IssueReadParts{
		Artifacts: artifacts, Progress: wants("progress"), Blocks: wants("blocks"), PlanNeeds: wants("plan_needs"),
		Children: wants("children"), CommentCount: wants("comment_count"), DesignGates: wants("design_gates"),
		ReferencedByCount: wants("referenced_by_count"), PullRequest: wants("pull_request"), ApprovalGate: wants("approval_gate"),
		ConversationNodes: wants("conversation_nodes"),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		s.WriteHandlerError(w, r, core.Errorf(apicode.IssueNotFound, "no issue %s", key))
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := apiissues.IssueReadV2{Issue: parts.Issue, PullRequest: parts.PullRequest, ConversationNodes: parts.ConversationNodes}
	if readsArtifacts {
		if answer.Artifacts, err = s.ArtifactRowsV2(r.Context(), r, parts.Artifacts, parts.Heads, core.ArtifactV2Include{}, asof.ElementsOf("/artifacts")); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if wants("blocks") {
		answer.Blocks = &parts.Blocks
		answer.PlanNeededBy = parts.PlanNeededBy
	}
	if wants("plan_needs") {
		answer.PlanNeeds = parts.PlanNeeds
	}
	if wants("comment_count") {
		answer.CommentCount = &parts.CommentCount
	}
	if wants("progress") {
		answer.Progress = &parts.Progress
	}
	if wants("children") {
		answer.Children = &parts.Children
	}
	if wants("design_gates") {
		answer.DesignGates = &parts.DesignGates
	}
	if wants("referenced_by_count") {
		answer.ReferencedByCount = &parts.ReferencedByCount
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
		reach := apiissues.IssueReachV2{}
		if parts.Issue.Route != nil || apiissues.IssueClaimSession(parts.Issue.Claim) != "" {
			roster := s.RouteRosterOrUnknown(r.Context())
			reach.IssueRouteReach = roster.Reach(parts.Issue.Route)
			reach.IssueClaimLiveness = roster.ClaimLiveness(parts.Issue.Claim, time.Now())
		}
		answer.Reach = &reach
	}
	if wants("legion") {
		state, err := s.ReadLegionIssue(r.Context(), key, &parts.Issue)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		answer.Legion = &state
		answer.StartWait = state.StartWait
		answer.StartHoldReason = state.StartHoldReason
	}
	if wants("blocker_evidence") {
		answer.BlockerEvidence, err = (&apiissues.Server{Server: s.Server}).ReadIssueBlockerEvidence(r.Context(), key, parts.Issue.LastSeq, parts.Issue.CreatedAt)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	if wants("approval_gate") {
		gate := parts.ApprovalGate()
		core.RegisterApprovalGateTrees(reader, gate)
		answer.ApprovalGate = &gate
	}
	if parts.Issue.Components.Mode == "none" {
		reader.TextOf(&answer.ComponentsReasonTree, parts.Issue.Components.Reason)
	}
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) openIssueAsksV2(ctx context.Context, r *http.Request, key, inDocument string) ([]displaymodel.AskV2, error) {
	open := asks.OfIssue(key, asks.StateOpen, nil)
	if inDocument != "" {
		open = asks.OpenInDocument(key, inDocument)
	}
	return s.askRoutes().RowsV2(ctx, s.RequestReader(r), open, texttrees.Wanted(r))
}

func (s *server) listIssueDecisionsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	query := core.V2Query[apiissues.IssueDecisionsV2Query](r)
	answer, _, err := texttrees.PrepareDisplayResponse(r.Context(), func(ctx context.Context, _ pmdoc.Schema) (apiissues.IssueDecisionsV2, error) {
		return s.issueDecisionsV2(r.WithContext(ctx), key, query)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) issueDecisionsV2(r *http.Request, key string, query apiissues.IssueDecisionsV2Query) (apiissues.IssueDecisionsV2, error) {
	ctx, issues := r.Context(), &apiissues.Server{Server: s.Server}
	spec, specFound, err := issues.IssueSpecDocument(ctx, key)
	if err != nil {
		return apiissues.IssueDecisionsV2{}, err
	}
	reader := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	readDecisions := issues.DecisionEntries
	if query.View != "" {
		readDecisions = issues.SpecMarkDecisions
	}
	entries, decisions, err := readDecisions(ctx, s.RequestReader(r), key, reader)
	if err != nil {
		return apiissues.IssueDecisionsV2{}, err
	}
	document, err := issues.StandingDecisionsDocument(ctx, key)
	if err != nil {
		return apiissues.IssueDecisionsV2{}, err
	}
	reader.Resolve()
	answer := apiissues.IssueDecisionsV2{Page: core.PageOf(decisions, query.PageQuery), Document: document}
	if slices.Contains(query.Include, "entries") {
		answer.Entries = &entries
	}
	if slices.Contains(query.Include, "open_questions") {
		questions := []displaymodel.AskV2{}
		if specFound {
			if questions, err = s.openIssueAsksV2(ctx, r, key, spec.ID); err != nil {
				return apiissues.IssueDecisionsV2{}, err
			}
		}
		answer.OpenQuestions = &questions
	}
	return answer, nil
}

const resultHeldSQL = `select exists (select 1 from check_results where id = $1)`
