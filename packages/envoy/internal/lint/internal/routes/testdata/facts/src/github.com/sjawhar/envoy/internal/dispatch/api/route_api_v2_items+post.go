package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/items", Handler: s.createItemV2, OAuthScopes: routeScopeSet{"person"}}
})
