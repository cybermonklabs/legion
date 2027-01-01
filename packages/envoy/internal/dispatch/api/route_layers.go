package api

import (
	"context"

	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type layerJudge func(s *server, ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (requestkit.LayerJudgement, error)

func routeMountedAt(routes []core.ApiRoute, method, pattern string) *core.ApiRoute {
	for index := range routes {
		if routes[index].Method == method && routes[index].Pattern == pattern {
			return &routes[index]
		}
	}
	panic("api: no mounted route " + method + " " + pattern)
}

// layersAdmit says whether every layer in front of the handler of step's route lets caller through. It
// writes nothing and does not run the handler.
func (s *server) layersAdmit(ctx context.Context, q core.Queryer, r *http.Request, caller core.RuleCaller, step *core.RuleStep, body []byte, layers []routeLayer) (bool, error) {
	for _, layer := range slices.Backward(layers) {
		if !layer.applies(*step.Route) {
			continue
		}
		judged, err := layer.judge(s, ctx, q, caller, step, body)
		switch {
		case err != nil:
			return false, err
		case judged.Refusal != nil:
			if requestkit.Of(s.Server).HandlerRefusalOf(r, judged.Refusal).Status >= http.StatusInternalServerError {
				return false, judged.Refusal
			}
			return false, nil
		case judged.Undecided:
			return false, nil
		case judged.Marked != nil:
			ctx = judged.Marked
		}
	}
	return true, nil
}
