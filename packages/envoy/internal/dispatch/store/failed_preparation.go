package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
)

const preparationCleanupKeepsContextKey = "dispatch.preparation_cleanup_keeps_context"

type failedPreparationCloser struct{ others []pgx.PrepareTracer }

type preparationCleanup struct{ nameClosed bool }

type preparationCleanupKey struct{}

func withFailedPreparationCleanup(tracer pgx.QueryTracer) pgx.QueryTracer {
	composed := multitracer.New(tracer)
	composed.PrepareTracers = []pgx.PrepareTracer{failedPreparationCloser{others: composed.PrepareTracers}}
	return composed
}

func (c failedPreparationCloser) TracePrepareStart(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	cleanup, cleaning := ctx.Value(preparationCleanupKey{}).(*preparationCleanup)
	for _, other := range c.others {
		ctx = other.TracePrepareStart(ctx, conn, data)
	}
	if !cleaning {
		return ctx
	}
	cleanup.nameClosed = true
	ended, end := context.WithCancel(ctx)
	end()
	return ended
}

func (c failedPreparationCloser) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	for _, other := range c.others {
		other.TracePrepareEnd(ctx, conn, data)
	}
	failed, ok := errors.AsType[*pgconn.PrepareError](data.Err)
	if !ok || !failed.ParseComplete || conn.IsClosed() {
		return
	}
	cleanup := &preparationCleanup{}
	cleanupCtx := ctx
	if _, keepContext := conn.PgConn().CustomData()[preparationCleanupKeepsContextKey]; !keepContext {
		cleanupCtx = context.WithoutCancel(ctx)
	}
	bounded, cancel := context.WithTimeout(context.WithValue(cleanupCtx, preparationCleanupKey{}, cleanup), AbortedStatementBound)
	defer cancel()
	_, _ = conn.Prepare(bounded, "", ";")
	if !cleanup.nameClosed {
		closeTransportFirst(conn)
	}
}

func closeTransportFirst(conn *pgx.Conn) {
	if raw := rawHealthConn(conn.PgConn().Conn()); raw != nil {
		_ = raw.Close()
	}
	_ = conn.Close(context.Background())
}
