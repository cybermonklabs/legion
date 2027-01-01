package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

type layerJudge func(s *server, ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (requestkit.LayerJudgement, error)
