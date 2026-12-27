package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

type server struct{ pool *store.Pool }

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

type routeRow struct {
	Method  string
	Pattern string
	Handler http.HandlerFunc
}

func declareRoute(route routeDecl) routeDecl { return route }
func declareRow(func(*server) routeRow) bool { return true }

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/unlock", Handler: (*server).unlock})

func (s *server) unlock(w http.ResponseWriter, r *http.Request) {
	_, _ = advisorystore.Release().Try(r.Context(), s.pool)
	_, _ = advisorystore.Release().TryMethodExpr(r.Context(), s.pool)
	_, _ = advisorystore.Release().TryPoolDecoy(r.Context(), s.pool)
	advisorystore.Release().TryCallback(r.Context(), s.pool)
	_, _ = advisorystore.Release().TryLookalike(r.Context(), s.pool)
	advisorystore.Release().TryMethodCallback(r.Context(), s.pool)
	_ = advisorystore.Release().TryPassed(r.Context(), advisorystore.Passer{Pool: s.pool})
	_ = advisorystore.Release().TryPair(r.Context(), advisorystore.Pair{Pool: s.pool})
}
