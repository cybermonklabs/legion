package api

import "net/http"

// routeLayer is one layer a route's handler runs inside: whether it applies to a route, the
// wrapper routeLayers puts around the handler, and the judge judgeStep runs in its place.
type routeLayer struct {
	applies func(*apiRoute) bool
	wrap    func(*server, apiRoute, http.HandlerFunc) http.HandlerFunc
	judge   func(*server, string) error
}

// routeLayerTable is every layer, outermost first: routeLayers wraps from its end, and judgeStep
// runs each applying row's judge in its order. Its sixth row's applies is a literal.
//
// corpus: layers/applies-literal
var routeLayerTable = []routeLayer{
	{applies: everyRoute, wrap: (*server).wrapAdmitted, judge: (*server).judgeAdmittedLayer},
	{applies: everyRoute, wrap: (*server).wrapRefusal, judge: (*server).judgeWrapperRefusal},
	{applies: everyRoute, wrap: (*server).wrapMissed, judge: (*server).judgesNothing},
	{applies: everyRoute, wrap: (*server).wrapSwappedA, judge: (*server).judgeSwappedB},
	{applies: everyRoute, wrap: (*server).wrapSwappedB, judge: (*server).judgeSwappedA},
	{applies: func(route *apiRoute) bool { return route.Handler != nil }, wrap: (*server).wrapAppliesLiteral, judge: (*server).judgeAppliesLiteral},
	{applies: everyRoute, wrap: (*server).wrapNextReassigned, judge: (*server).judgesNothing},
	{applies: everyRoute, wrap: (*server).adaptFallback, judge: (*server).judgesNothing},
}

// everyRoute applies a layer to every route.
func everyRoute(route *apiRoute) bool { return true }

// judgesNothing is the judge of a layer that refuses nothing.
func (s *server) judgesNothing(input string) error { return nil }
