package api

import "net/http"

// patterned is a pattern a variable holds, which the rule cannot read.
var patterned = "/api/v1/patterned"

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: patterned, // want `^routefiles: a route declaration whose route the rule cannot read: a Pattern that is neither a string literal nor a string constant$`
	Handler: (*server).serve,
})
