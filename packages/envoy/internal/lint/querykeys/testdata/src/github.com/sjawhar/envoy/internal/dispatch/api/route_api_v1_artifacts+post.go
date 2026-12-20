package api

import "net/http"

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/artifacts", Handler: (*server).uploadV1, Shape: routeShape{Request: uploadInput{}, Multipart: true}})
