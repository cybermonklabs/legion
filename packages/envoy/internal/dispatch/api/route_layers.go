package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type layerJudge func(s *server, ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (conversations.LayerJudgement, error)
