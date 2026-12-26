package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// postSession begins transactions of the shared pool on contexts of several origins.
func (s *server) postSession(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	commit(s.pool.Begin(context.Background()))
	commit(s.pool.Begin(ctx))
	commit(s.pool.Begin(store.WithFenceStep(ctx, nil)))
	commit(s.pool.Begin(store.WithFenceStep(ctx, store.FenceStepOf(context.Background()))))
	commit(s.pool.Begin(store.WithFenceStep(context.Background(), legion.TransactionStep("p"))))
	commit(s.pool.Begin(s.docs.Derive(ctx)))
	commit(s.pool.Begin(s.docs.Detach()))
	_ = s.docs.Apply(context.Background())
	_ = s.docs.Save(ctx)
	_ = pgx.BeginFunc(context.Background(), s.pool, func(tx pgx.Tx) error { return tx.Exec(ctx, "insert into sessions (id) values ($1)") })
	_ = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return tx.Exec(ctx, "insert into sessions (id) values ($1)") })
	_ = pgx.BeginTxFunc(context.Background(), s.pool, pgx.TxOptions{}, func(tx pgx.Tx) error { return tx.Exec(ctx, "insert into sessions (id) values ($1)") })
	s.ensureSearchTermStats()
	s.refreshStats(context.Background())
	commit((*store.Pool).Begin(s.pool, context.Background()))
	commit((*store.Pool).Begin(s.pool, ctx))
	s.docs.RefuseAppend()
}

func commit(tx pgx.Tx, err error) {
	if err == nil {
		_ = tx.Commit(context.Background())
	}
}

// ensureSearchTermStats refreshes on the server's lifetime, which fencewrite.Allowed names it
// for.
func (s *server) ensureSearchTermStats() {
	s.refreshStats(s.lifetime)
	s.refreshTerms(s.lifetime)
	regressionAllowedOrigin[func(regressionContextCarrier)](s, context.Background())
	regressionFields.only = context.Background()
	regressionFields.only = context.WithValue(regressionFields.only, regressionFieldKey{}, 1)
	regressionFields.only = context.WithValue(regressionFields.only, regressionFieldKey{}, 2)
	regressionFields.mixed = context.Background()
	regressionFields.mixed = context.WithValue(regressionFields.mixed, regressionFieldKey{}, 1)
	regressionFields.mixed = context.WithValue(regressionFields.mixed, regressionFieldKey{}, 2)
}

// refreshStats is handed a context made in an allowed function and one made in another.
func (s *server) refreshStats(ctx context.Context) {
	commit(s.pool.Begin(ctx))
}

// refreshTerms is handed only the context the allowed function makes.
func (s *server) refreshTerms(ctx context.Context) {
	commit(s.pool.Begin(ctx))
}

func regressionWriteMixedField() {
	regressionFields.mixed = context.Background()
}
