package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/users", // allowed: the file its method and pattern name, which declares it alone
	Handler: (*server).serve,
})
