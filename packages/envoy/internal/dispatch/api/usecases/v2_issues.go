package usecases

import (
	"context"

	"errors"

	"net/http"
	"slices"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) getIssueV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	query := core.V2Query[apiissues.IssueReadV2Query](r)
	bound := apiissues.IssueReadReadBound
	if query.ReadsChecks() {
		bound = apiissues.CheckResultsReadBound
	}
	if !core.DeclareReadBoundAtCut(w, r, apiissues.IssueReadAtCutReadBound) {
		httpanswer.DeclareReadBound(w, bound)
	}
	if apiissues.RefuseIssueReadAtCut(w, r, query) {
		return
	}
	if err := query.RefuseCommit(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var shape core.ReadShape
	shape.List("exclude", query.Exclude)
	shape.List("include", query.Include)
	shape.Given("at", query.At != checkkit.NoCommitNamed)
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
		if answer.Artifacts, err = documentkit.Of(s.Server).ArtifactRowsV2(r.Context(), r, parts.Artifacts, parts.Heads, documentkit.ArtifactV2Include{}, asof.ElementsOf("/artifacts")); err != nil {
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
			roster := s.RouteRosterOrUnknown(r.Context(), []core.RouteAndClaim{{Route: parts.Issue.Route, Claim: parts.Issue.Claim}})
			reach.IssueRouteReach = roster.Reach(parts.Issue.Route)
			reach.IssueClaimLiveness = roster.ClaimLiveness(parts.Issue.Claim, time.Now())
		}
		answer.Reach = &reach
	}
	if wants("legion") {
		state, err := s.ReadLegionIssue(r.Context(), s.Deps.Store.Pool, key, &parts.Issue)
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
	if wants("check_in") || wants("check_in_reminders") {
		answer.CheckIn, answer.CheckInReminders, err = (&apiissues.Server{Server: s.Server}).IssueCheckInParts(r.Context(), key, wants("check_in"), wants("check_in_reminders"))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if wants("milestones") {
		milestones, err := (&apiissues.Server{Server: s.Server}).IssueMilestoneMembers(r.Context(), key)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		answer.Milestones = &milestones
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	if wants("approval_gate") {
		gate := parts.ApprovalGate()
		documentkit.RegisterApprovalGateTrees(reader, gate)
		answer.ApprovalGate = &gate
	}
	if parts.Issue.Components.Mode == "none" {
		reader.TextOf(&answer.ComponentsReasonTree, parts.Issue.Components.Reason)
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		if err := (&apiissues.Server{Server: s.Server}).IssueReadV2AtTheCut(r.Context(), &answer, texttrees.Wanted(r)); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	reader.Resolve()
	if query.ReadsChecks() {
		credential := s.RequestReader(r).Credential
		checks, err := checkkit.Of(s.Server).ReadChecks(r.Context(), checkkit.ChecksAsk{
			Issue: key, At: query.At, ReadOnly: credential != nil && credential.ReadOnly, Trees: texttrees.Wanted(r),
		})
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if wants("checks") {
			answer.Checks = new(checks.Lines(r.Context(), "/checks"))
		}
		if wants("check_heads") {
			answer.CheckHeads = new(checks.Heads(r.Context(), "/check_heads"))
		}
	}
	if wants("timeline") {
		httpanswer.DeclareReadBound(w, apiissues.IssueTimelineReadBound)
		if err := (&apiissues.Server{Server: s.Server}).ReadIssueTimeline(r, &answer); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) openIssueAsksV2(ctx context.Context, r *http.Request, key, inDocument string) ([]displaymodel.AskV2, error) {
	open := asks.OfIssue(key, asks.StateOpen, nil)
	if inDocument != "" {
		open = asks.OpenInDocument(key, inDocument)
	}
	rows, undecoded, err := apiasks.Of(s.Server).AskRoutes().RowsV2(ctx, s.RequestReader(r), open, texttrees.Wanted(r))
	apiissues.Of(s.Server).WarnOfUndecodedQuestions(key, undecoded)
	return rows, err
}

func (s *Server) listIssueDecisionsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	query := core.V2Query[apiissues.IssueDecisionsV2Query](r)
	spec, specFound, err := (&apiissues.Server{Server: s.Server}).IssueSpecDocument(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	owed, err := (&apiissues.Server{Server: s.Server}).DecisionsIndexOwed(r.Context(), s.RequestReader(r), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	readDecisions := (&apiissues.Server{Server: s.Server}).DecisionEntries
	if query.View != "" {
		readDecisions = (&apiissues.Server{Server: s.Server}).SpecMarkDecisions
	}
	entries, decisions, err := readDecisions(r.Context(), s.RequestReader(r), key, reader)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	document, err := (&apiissues.Server{Server: s.Server}).StandingDecisionsDocument(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader.Resolve()
	answer := apiissues.IssueDecisionsV2{Page: core.PageOf(decisions, query.PageQuery), Document: document, IndexOwed: owed}
	if slices.Contains(query.Include, "entries") {
		answer.Entries = &entries
	}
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
	routing.WriteJSON(w, http.StatusOK, answer)
}
