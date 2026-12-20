package api

import "net/http"

// A test file's declaration, which the registries never hold.
var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/test-only", // allowed: a test file, which the rule does not read
	Handler: (*server).serve,
})
