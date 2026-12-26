package api

import (
	"context"
	"net/http"
)

func (s *server) selectionStatements(ctx context.Context, first, second string) {
	_ = s.pool.Exec(ctx, first)
	_ = s.pool.Exec(ctx, second)
}

func (s *server) postSelection(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s.selectionStatements(ctx, "update selection_guard set written = true", "select 1")
	_ = s.pool.Exec
	_ = s.pool.Exec(ctx, "select 1")
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/selection-guard", Handler: s.postSelection, Versions: onlyV2}
})
