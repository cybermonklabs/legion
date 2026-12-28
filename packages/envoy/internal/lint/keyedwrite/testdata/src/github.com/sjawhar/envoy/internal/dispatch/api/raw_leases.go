package api

import (
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var rawLeases *store.RawLeasePool

func (s *server) postRawLease(w http.ResponseWriter, r *http.Request) {
	_ = rawLeases.Exec(r.Context(), "update raw_lease set written = true")
	_ = rawLeases.BeginTx(r.Context(), pgxpool.TxOptions{})
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/raw-lease", Handler: s.postRawLease, Versions: onlyV2}
})
