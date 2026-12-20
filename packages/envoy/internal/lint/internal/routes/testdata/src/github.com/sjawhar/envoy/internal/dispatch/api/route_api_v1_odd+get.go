package api

var _ = declareRoute(routeDecl{ // want `^\Qprobe:  ""  unread=Method unread=Pattern unread=Handler unread=OAuthScopes unread=Shape unread=TestHook in route_api_v1_odd+get.go | \E$`
	Method:      "GET",       // want `^\Qprobe: unknown Method: a Method that is no Method constant of net/http\E$`
	Pattern:     patternOf(), // want `^\Qprobe: unknown Pattern: a Pattern that is neither a string literal nor a string constant\E$`
	Handler:     listAll,     // want `^\Qprobe: unknown Handler: a Handler that is no method of package api\E`
	TestHook:    hookVar,     // want `^\Qprobe: unknown TestHook: a TestHook that is no constant\E$`
	OAuthScopes: scopesFor(), // want `^\Qprobe: unknown OAuthScopes: OAuthScopes that are neither\E`
	Shape:       shapeFor(),  // want `^\Qprobe: unknown Shape: a Shape that is no routeShape literal\E`
})
