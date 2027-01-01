package usecases

import (
	"context"
	apiMoveContext "context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	apichecks "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/checks"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
)

var (
	_ = core.DeclareCapabilityJudge("PUT /api/v2/results/{id}/state", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return apichecks.Of((&Server{Server: apiMoveServer}).Server).JudgeResultRetraction(arg0, arg1, arg2, arg3)
	})

	_ = core.DeclareCapabilityJudge("POST /api/v2/projects", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeProjectCreate(arg0, arg1, arg2, arg3)
	})

	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/handoffs", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeIssueHandoff(arg0, arg1, arg2, arg3)
	}, apiaccess.JudgeReadsTargets)
)

func (s *Server) judgeProjectCreate(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(apiaccess.CreateProjectInput)
	writer, err := issuekit.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	input = input.Trimmed()
	if err := apiaccess.ProjectKeyRefusal(input.Key); err != nil {
		return nil, err
	}
	if step.MemberSent("name") {
		if err := apiaccess.ProjectNameRefusal(input.Name); err != nil {
			return nil, err
		}
	}
	candidate, err := apiaccess.ProjectDefaultAssigneeCandidate(writer.Actor, input.DefaultAssignee)
	if err != nil {
		return nil, err
	}
	return nil, apiaccess.ProjectCreateRefusal(access.ProjectRefusal(ctx, q, access.NewProject{Key: input.Key, DefaultAssignee: candidate}))
}

func (s *Server) judgeIssueHandoff(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	if err := s.stepTargetsReadable(ctx, q, caller, step); err != nil {
		return nil, err
	}
	input := step.Decoded.Body.(apiissues.CreateHandoffV2Input)
	if err := apiissues.HandoffPhaseRefusal(input.Phase); err != nil {
		return nil, err
	}
	author, err := core.SessionActorOf(ctx, q, caller.Actor, input.Actor)
	if err != nil {
		return nil, err
	}
	key := step.Path.PathValue("key")
	if _, err := apiissues.HandoffStepSession(caller.Actor, key, author, input.StepSession); err != nil {
		return nil, err
	}
	if step.MemberSent("body") {
		if _, err := apiissues.HandoffBodyText(input.Body); err != nil {
			return nil, err
		}
	}
	return nil, core.OpenOwnerRefusal(ctx, q, core.IssueOwner(key), core.RefusedWhenClosed)
}
