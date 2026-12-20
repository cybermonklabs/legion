package api

import "net/http"

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/people", Handler: (*server).listPeople, Shape: routeShape{Params: peopleQuery{}}})
