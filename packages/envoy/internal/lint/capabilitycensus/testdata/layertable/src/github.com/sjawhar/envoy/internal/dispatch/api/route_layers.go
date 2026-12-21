package api

import "net/http"

// routeLayer is one layer a route's handler runs inside: whether it applies to a route, the
// wrapper routeLayers puts around the handler, and the judge judgeStep runs in its place.
type routeLayer struct {
	applies func(*apiRoute) bool
	wrap    func(*server, apiRoute, http.HandlerFunc) http.HandlerFunc
	judge   func(*server, string) error
}

// routeLayerTable is every layer, outermost first. Its second row is not keyed, its third names
// no judge, its fourth names its judge by a variable, and its last row's wrap refuses what no judge
// decides.
var routeLayerTable = []routeLayer{
	{applies: everyRoute, wrap: (*server).wrapPlain, judge: (*server).judgesNothing},
	{everyRoute, (*server).wrapUnkeyed, (*server).judgesNothing},
	{applies: everyRoute, wrap: (*server).wrapNoJudge},
	{applies: everyRoute, wrap: (*server).wrapPlain, judge: judgeHeld},
	{applies: everyRoute, wrap: (*server).wrapNamedNext, judge: (*server).judgesNothing},
	{applies: everyRoute, wrap: (*server).wrapRelay, judge: (*server).judgesNothing},
	{applies: everyRoute, wrap: (*server).wrapTaken, judge: (*server).judgesNothing},
	{applies: everyRoute, wrap: (*server).wrapDirect, judge: (*server).judgesNothing},
	{applies: everyRoute, wrap: (*server).wrapShared, judge: (*server).judgesNothing},
	{applies: everyRoute, wrap: (*server).wrapUnjudged, judge: (*server).judgesNothing},
}

// judgeHeld holds a judge in a variable.
var judgeHeld = (*server).judgesNothing

// everyRoute applies a layer to every route.
func everyRoute(route *apiRoute) bool { return true }

// judgesNothing is the judge of a layer that refuses nothing.
func (s *server) judgesNothing(input string) error { return nil }
