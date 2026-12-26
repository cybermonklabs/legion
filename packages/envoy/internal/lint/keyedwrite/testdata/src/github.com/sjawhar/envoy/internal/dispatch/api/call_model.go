package api

import (
	"context"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/call-model", Handler: (*server).callModel})

func (s *server) callModel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var tx pgx.Tx
	_ = store.AsOwnerIn(ctx, tx, "transaction", func(q store.Queryer) error {
		return q.Query(ctx, r.Header.Get("transaction-sql"))
	})
	_ = store.AsOwnerIn(ctx, s.pool, "pool read", func(q store.Queryer) error {
		return q.Query(ctx, "select id from notes")
	})
	_ = store.AsOwnerIn(ctx, s.pool, "pool write", func(q store.Queryer) error {
		return q.Query(ctx, "update notes set owner = 'changed'")
	})
	_ = store.AsOwnerIn(ctx, s.pool, "unknown pool SQL", func(q store.Queryer) error {
		return q.Query(ctx, r.Header.Get("pool-sql"))
	})
	_ = store.AsOwnerIn(ctx, tx, "reassigned callback", func(q store.Queryer) error {
		q = s.pool
		return q.Query(ctx, "update notes set replaced = true")
	})
	_ = capturedStatement(ctx, tx, r.Header.Get("transaction-sql"))
	_ = capturedStatement(ctx, s.pool, "select id from notes")
	_ = capturedStatement(ctx, s.pool, "delete from notes")
	_ = capturedStatement(ctx, s.pool, r.Header.Get("captured-sql"))
	_ = ownerStatement(ctx, tx, r.Header.Get("transaction-sql"))
	_ = ownerStatement(ctx, s.pool, "select id from notes")
	_ = ownerStatement(ctx, s.pool, "insert into notes (id) values (1)")
	_ = ownerStatement(ctx, s.pool, r.Header.Get("owner-sql"))
	_ = store.AsOwnerIn(ctx, tx, "transaction reader", func(q store.Queryer) error {
		return readModelRows(ctx, q, r.Header.Get("reader-sql"))
	})
	_ = store.AsOwnerIn(ctx, s.pool, "pool reader", func(q store.Queryer) error {
		return readModelRows(ctx, q, "truncate notes")
	})
	_ = s.pool.Query(ctx, modelReadSQL)
	_ = s.pool.Query(ctx, modelWriteSQL)
	_ = s.pool.Query(ctx, modelUnknownSQL)
	_ = s.pool.Query(ctx, modelWritingArmSQL)
	_ = store.BeginUntracked(ctx)
	_ = store.SendUntracked(ctx)
	_ = store.OnPool(ctx, func(q store.Queryer) error {
		return q.Query(ctx, "update notes set ordinary = true")
	})
	_ = s.pool.Query(ctx, modelRewrittenSQL)
	_ = replacedCapture(ctx, tx, s.pool)
	fragment := os.Getenv("fragment")
	_ = store.AsOwnerIn(ctx, s.pool, "pool read around a fragment", func(q store.Queryer) error {
		return q.Query(ctx, `select id from notes where (`+fragment+`)`)
	})
	_ = store.AsOwnerIn(ctx, s.pool, "pool write around a fragment", func(q store.Queryer) error {
		return q.Query(ctx, `delete from notes where (`+fragment+`)`)
	})
	_ = store.WriteAsOwner(ctx, s.pool)
}

func capturedStatement(ctx context.Context, q store.Queryer, statement string) error {
	return store.Run(ctx, func() error { return q.Query(ctx, statement) })
}

func replacedCapture(ctx context.Context, q, other store.Queryer) error {
	q = other
	return store.Run(ctx, func() error { return q.Query(ctx, "update notes set captured = true") })
}

func ownerStatement(ctx context.Context, q store.Queryer, statement string) error {
	return store.AsOwnerIn(ctx, q, "parameterized owner statement", func(owner store.Queryer) error {
		return owner.Query(ctx, statement)
	})
}

func readModelRows(ctx context.Context, q store.Queryer, statement string) error {
	return q.Query(ctx, statement)
}

var modelReadSQL, modelReadError = modelReadBuilder()
var modelWriteSQL, modelWriteError = modelWriteBuilder()
var modelUnknownSQL, modelUnknownError = modelUnknownBuilder()
var modelWritingArmSQL, modelWritingArmError = modelWritingArmBuilder()
var modelRewrittenSQL, modelRewrittenError = modelReadBuilder()

func rewriteModel(statement string) { modelRewrittenSQL = statement }

func modelReadBuilder() (string, error) {
	if os.Getenv("read-error") != "" {
		return "", nil
	}
	return "select id from notes", nil
}

func modelWriteBuilder() (string, error) { return "delete from notes", nil }

func modelUnknownBuilder() (string, error) {
	if os.Getenv("unknown-arm") != "" {
		return os.Getenv("unknown-sql"), nil
	}
	return "select id from notes", nil
}

func modelWritingArmBuilder() (string, error) {
	if os.Getenv("write-arm") != "" {
		return "update notes set built = true", nil
	}
	return "select id from notes", nil
}
