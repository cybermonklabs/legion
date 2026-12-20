package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// recordSpecCheckResult writes a result through the transaction the shared pool opens, which it
// passes as a specresults.RowQueryer.
func (s *server) recordSpecCheckResult(w http.ResponseWriter, r *http.Request) {
	var tx pgx.Tx
	_ = specresults.Insert(r.Context(), tx, "r-1")
}
