package api

import "net/http"

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/users", Handler: (*server).listUsers})
