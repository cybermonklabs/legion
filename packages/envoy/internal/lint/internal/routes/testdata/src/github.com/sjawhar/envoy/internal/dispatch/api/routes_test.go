package api

import "net/http"

// A test file's declaration, which the reader does not read: the server's registry holds the
// routes of its non-test files alone.
var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/test-only", Handler: (*server).listUsers})
