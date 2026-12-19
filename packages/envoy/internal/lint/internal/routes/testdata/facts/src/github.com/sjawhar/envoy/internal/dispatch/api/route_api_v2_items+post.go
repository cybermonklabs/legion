package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/items", Caller: callerRule{Kind: 1}, Handler: s.createItemV2}
})
