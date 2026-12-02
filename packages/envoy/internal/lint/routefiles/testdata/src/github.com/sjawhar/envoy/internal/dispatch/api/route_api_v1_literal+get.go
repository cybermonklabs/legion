package api

var _ = declareRoute(routeDecl{
	Method:  "GET", // want `^routefiles: a route declaration whose route the rule cannot read: a Method that is no Method constant of net/http$`
	Pattern: "/api/v1/literal",
	Handler: (*server).serve,
})
