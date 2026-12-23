package api

import "net/http"

var _ = declareRoute(routeDecl{http.MethodGet, "/api/v1/positional", "", (*server).listUsers, nil, false, nil, routeShape{}, scopeProject}) // want `^\Qprobe: unknown declaration: a declaration whose literal does not name each of its fields\E`
