package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method:  http.MethodGet,
		Pattern: "/odd",
		Handler: s.listPeople,
		Query:   anyQuery, // want `^querykeys: a route declaration whose handler or parameters the rule cannot read: a Query holding a value of an interface type`
	}
})
