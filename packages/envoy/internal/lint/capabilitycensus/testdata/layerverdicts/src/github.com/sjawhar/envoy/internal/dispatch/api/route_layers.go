package api

import (
	"context"
	"net/http"
)

// routeLayer is one layer a route's handler runs inside: whether it applies to a route, the
// wrapper routeLayers puts around the handler, and the judge judgeStep runs in its place, which
// judges a step.
type routeLayer struct {
	applies func(*apiRoute) bool
	wrap    func(*server, apiRoute, http.HandlerFunc) http.HandlerFunc
	judge   func(*server, *ruleStep) (layerJudgement, error)
}

// ruleStep is one step as a judge reads it: its route and its input.
type ruleStep struct {
	route *apiRoute
	input string
}

// layerJudgement is what a row's judge answers of a step: the zero value where its layer lets the
// step through, a mark the layers after it read (marked), a target read only inside the handler
// (unreadInHandler), which lets the step go on too, or the one way the layer stops the step.
type layerJudgement struct {
	refusal         error
	inputRefusal    error
	unreadable      bool
	unreadInHandler bool
	atCall          *ruleAtCall
	marked          context.Context
}

// routeLayerTable is every layer, outermost first: one that refuses nothing.
var routeLayerTable = []routeLayer{
	{applies: everyRoute, wrap: (*server).wrapPlain, judge: (*server).judgesNothing},
}

// everyRoute applies a layer to every route.
func everyRoute(route *apiRoute) bool { return true }

// wrapPlain wraps a handler in nothing.
func (s *server) wrapPlain(route apiRoute, next http.HandlerFunc) http.HandlerFunc { return next }

// judgesNothing is the judge of a layer that refuses nothing.
func (s *server) judgesNothing(step *ruleStep) (layerJudgement, error) { return layerJudgement{}, nil }
