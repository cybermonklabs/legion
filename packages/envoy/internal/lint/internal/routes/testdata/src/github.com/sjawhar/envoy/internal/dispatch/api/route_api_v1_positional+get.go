package api

import "net/http"

var _ = declareRoute(routeDecl{http.MethodGet, "/api/v1/positional", "", (*server).listUsers, false, nil, routeShape{}, writingRoute{}}) // want `^\Qprobe: unknown declaration: a declaration whose literal does not name each of its fields\E`
