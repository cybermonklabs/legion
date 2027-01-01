package usecases

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	apidocuments "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/usecases/asking"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/approval-requests", func(s *core.Server, arg0 context.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: s}).judgeApprovalRequest(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/plan-reviews", func(s *core.Server, arg0 context.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: s}).judgePlanReview(arg0, arg1, arg2, arg3)
	})
)

func (s *Server) judgeApprovalRequest(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(apidocuments.ApprovalRequestInput)
	if _, err := documentkit.LoadLiveArtifactRowByID(ctx, q, step.Path.PathValue("id")); err != nil {
		return nil, err
	}
	summary, err := apidocuments.ApprovalSummaryOf(input.Summary)
	if err != nil {
		return nil, err
	}
	if _, err := issuekit.IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	artifact, err := apidocuments.Of(s.Server).LoadDocumentOfStep(ctx, q, step)
	if err != nil {
		return nil, err
	}
	if err := apidocuments.ApprovedDocumentRefusal(artifact); err != nil {
		return nil, err
	}
	if err := core.OpenOwnerRefusal(ctx, q, core.OwnerForArtifact(artifact), core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	documents, err := (&apidocuments.Server{Server: s.Server}).ApprovalRequestDocuments(ctx, q, artifact, input.IncludeVerification, core.ApiV2)
	if err != nil {
		return nil, err
	}
	if err := apidocuments.RefuseLongSummary(documents, summary); err != nil {
		return nil, err
	}
	if _, err := apidocuments.LoadArtifactHeads(ctx, q, []*model.Artifact{&artifact}); err != nil {
		return nil, err
	}
	settled, err := apidocuments.ApprovalRequestSettled(ctx, q, documents, artifact)
	if err != nil || settled {
		return nil, err
	}
	named := make([]string, len(documents))
	for index, document := range documents {
		named[index] = document.ArtifactID
	}
	open, err := asks.OpenRequestUnchecked(ctx, q, named...)
	if err != nil {
		return nil, err
	}
	judged := asking.RequestedOver(open, documents)
	if _, err := s.Deps.SpecForm.RefuseSpecForm(ctx, q, conversationkit.TermsUnheld(), judged, specform.ActRequest); err != nil {
		return nil, err
	}
	if open != nil {
		facts, err := asks.FactsUnchecked(ctx, q, open.ID)
		if err != nil {
			return nil, err
		}
		if err := asking.RefuseRenewing(*open, judged, summary, facts.Turn); err != nil {
			return nil, err
		}
		if facts.Turn == "human" && !step.MemberSent("summary") {
			return core.RuleAtCallOf(apicode.ApprovalWaitsOnHuman,
				"the approval request already waits on the human, and the call refuses a summary other than the one they are reading, which the check leaves out"), nil
		}
	}
	return requestkit.JudgeTaskSpecCitations(ctx, q, artifact)
}

func (s *Server) judgePlanReview(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(apidocuments.CreatePlanReviewInput)
	if _, err := issuekit.IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	artifact, err := apidocuments.Of(s.Server).LoadDocumentOfStep(ctx, q, step)
	if err != nil {
		return nil, err
	}
	if err := apidocuments.PlanReviewDocumentRefusal(artifact); err != nil {
		return nil, err
	}
	if err := core.OpenOwnerRefusal(ctx, q, core.OwnerForArtifact(artifact), core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	return nil, apidocuments.PlanReviewVersionRefusal(ctx, q, artifact.ID, input.Version)
}
