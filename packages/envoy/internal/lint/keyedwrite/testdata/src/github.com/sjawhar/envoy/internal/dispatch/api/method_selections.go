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

func carrierRead(ctx context.Context, callback func(context.Context, string, string)) {
	callback(ctx, "select 1", "select 1")
}

func carrierForward(ctx context.Context, callback func(context.Context, string, string)) {
	carrierRead(ctx, callback)
}

func carrierWrite(ctx context.Context, callback func(context.Context, string, string)) {
	callback(ctx, "update carrier_callback set written = true", "select 1")
}

func carrierStatement() (context.Context, string) {
	return context.Background(), "update carrier_tuple set written = true"
}

func (s *server) postCarrierCalls(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	carrierRead(ctx, s.selectionStatements)
	carrierForward(ctx, s.selectionStatements)
	carrierWrite(ctx, s.selectionStatements)
	_ = s.pool.Exec(carrierStatement())
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/carrier-calls", Handler: s.postCarrierCalls, Versions: onlyV2}
})

func carrierTuple(callback func(context.Context, string) error) {
	_ = callback(carrierStatement())
}

func (s *server) postTupleCarrier(w http.ResponseWriter, r *http.Request) {
	carrierTuple(s.tupleStatement)
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/tuple-carrier", Handler: s.postTupleCarrier, Versions: onlyV2}
})

func (s *server) tupleStatement(ctx context.Context, statement string) error {
	return s.pool.Exec(ctx, statement)
}
