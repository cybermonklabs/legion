package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: goingCataloguePath, // allowed: a pattern a constant names, read through go/types
	Handler: (*server).serve,
})
