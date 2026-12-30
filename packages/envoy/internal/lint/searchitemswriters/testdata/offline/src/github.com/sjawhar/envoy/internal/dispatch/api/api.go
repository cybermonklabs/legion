package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type server struct{ tx store.Tx }

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

func declareRoute(route routeDecl) routeDecl { return route }

type routeRow struct {
	Method  string
	Pattern string
	Handler http.HandlerFunc
}

func declareRow(row func(*server) routeRow) bool { return true }

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/offline-copy", Handler: (*server).copy})

func (s *server) copy(w http.ResponseWriter, r *http.Request) {
	_ = store.OfflineCopy(r.Context(), s.tx)
}
