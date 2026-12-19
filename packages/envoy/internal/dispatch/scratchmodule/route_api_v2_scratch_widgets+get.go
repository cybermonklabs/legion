package scratchmodule

import "net/http"

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v2/scratch/gadgets", Handler: readsTheRawQuery})
