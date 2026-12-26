package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type transactionQueryer interface {
	store.Queryer
	Commit(context.Context) error
}

func capturedTransactionWrite(ctx context.Context, q store.Queryer) {
	runCapturedWrite(func() {
		_ = q.QueryRow(ctx, "with changed as (update notes set seen = true returning id) select id from changed")
	})
}

func capturedPoolWrite(ctx context.Context, q store.Queryer) {
	runCapturedWrite(func() {
		_ = q.QueryRow(ctx, "with changed as (update notes set seen = true returning id) select id from changed")
	})
}

func reassignedCapture(ctx context.Context, q store.Queryer, pool *store.Pool) {
	q = pool
	runCapturedWrite(func() {
		_ = q.QueryRow(ctx, "update notes set seen = true")
	})
}

func addressedCapture(ctx context.Context, q store.Queryer) {
	_ = &q
	runCapturedWrite(func() {
		_ = q.QueryRow(ctx, "delete from notes")
	})
}

func runCapturedWrite(work func()) {
	work()
}

func (s *server) capturedReceiverControls(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var tx transactionQueryer
	capturedTransactionWrite(ctx, tx)
	capturedPoolWrite(ctx, s.pool)
	reassignedCapture(ctx, tx, s.pool)
	addressedCapture(ctx, tx)
	storedCapture(ctx, tx)
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/captured-receiver-controls", Handler: (*server).capturedReceiverControls})

func storedCapture(ctx context.Context, q store.Queryer) {
	work := func() {
		_ = q.QueryRow(ctx, "update notes set seen = true")
	}
	work()
}
