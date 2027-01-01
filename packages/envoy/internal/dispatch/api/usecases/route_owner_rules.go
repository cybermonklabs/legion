package usecases

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

func (*Server) JudgeOwnerRules(ctx context.Context, _ core.Queryer, _ core.RuleCaller, step *core.RuleStep, _ []byte) (conversations.LayerJudgement, error) {
	return conversations.LayerJudgement{Marked: requestkit.OwnerRulesOf(*step.Route)(ctx)}, nil
}
