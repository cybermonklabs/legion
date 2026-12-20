package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "api/v1/unrooted", // want `^routefiles: GET api/v1/unrooted names no route file: the pattern "api/v1/unrooted" does not start with /$`
	Handler: (*server).serve,
})
