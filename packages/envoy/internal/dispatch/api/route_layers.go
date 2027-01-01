package api

import (
	"context"

	"net/http"
	"slices"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type layerJudge func(s *server, ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (requestkit.LayerJudgement, error)

type routeCall struct {
	route  *core.ApiRoute
	path   string
	values core.StepPath
	body   []byte
}

func routeMountedAt(routes []core.ApiRoute, method, pattern string) *core.ApiRoute {
	for index := range routes {
		if routes[index].Method == method && routes[index].Pattern == pattern {
			return &routes[index]
		}
	}
	panic("api: no mounted route " + method + " " + pattern)
}

// layersAdmit says whether every layer in front of the handler of call lets caller through. It
// writes nothing and does not run the handler.
func (s *server) layersAdmit(ctx context.Context, q core.Queryer, r *http.Request, caller core.RuleCaller, call routeCall, layers []routeLayer) (bool, error) {
	step := &core.RuleStep{Route: call.route, Path: call.values, SentPath: call.path}
	for _, layer := range slices.Backward(layers) {
		if !layer.applies(*call.route) {
			continue
		}
		judged, err := layer.judge(s, ctx, q, caller, step, call.body)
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

func (s *server) judgeSight(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (requestkit.LayerJudgement, error) {
	route := *step.Route
	if !apiaccess.SightHoldsNoRow(route.Sight) {
		ctx = core.WithHeldViewer(ctx, caller.Viewer)
	}
	if !apiaccess.HoldsEveryCaller(route) && caller.Project.Tied() {
		apiaccess.HoldListedProject(ctx, caller.Actor.Credential, caller.Viewer, caller.Project.Key())
		return requestkit.LayerJudgement{Marked: ctx}, nil
	}
	if route.IDs != nil && route.IDs.Kind == "comment" {
		if err := s.OwnerlessRefusal(ctx, q, step.Path.PathValue("id")); err != nil {
			return requestkit.LayerJudgement{Refusal: err}, nil
		}
	}
	if err := apiaccess.SightClassRefusal(route, caller.Viewer); err != nil {
		return requestkit.LayerJudgement{Refusal: err}, nil
	}
	if !requestkit.SightReadsPathRow(route.Sight) || (&apiaccess.Server{Server: s.Server}).HeldByTheHiddenTargetCheck(route) || apiaccess.BrowserRefusedLater(route, caller.Human) {
		return requestkit.LayerJudgement{Marked: ctx}, nil
	}
	if (&apiaccess.Server{Server: s.Server}).SightPassesUnread(route, step.Path.PathValue("key"), caller.Actor, caller.Human, caller.Viewer, true) {
		return requestkit.LayerJudgement{Marked: ctx}, nil
	}
	refusal, err := apiaccess.SightRowRefusal(ctx, q, route, step.Path, caller.Actor, caller.Viewer)
	return requestkit.LayerJudgement{Marked: ctx, Undecided: refusal != nil}, err
}
