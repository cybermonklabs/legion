package api

import "net/http"

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/comments", Handler: (*server).comment, Shape: routeShape{Request: commentInput{}}})
