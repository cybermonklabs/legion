package api

import "net/http"

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/idle", Handler: (*server).idle, Shape: routeShape{Request: idleInput{}}})
