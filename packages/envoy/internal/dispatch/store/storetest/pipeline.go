package storetest

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// asStatements shows a tracer that is no pgx.BatchTracer the statement a request pool's pipeline
// carries alone (store.RequestPipeline), as a pool with no viewer would have sent it: its start as
// the pipeline starts, so the tracer can hold or fail it before it is sent, and its end when its
// result is read or the pipeline ends. A caller's batch of one statement shows as that statement,
// the same round trip; any other batch shows nothing, as pgx shows none to such a tracer.
type asStatements struct {
	pgx.QueryTracer
}

// pipelinedStatement is the statement an asStatements tracer was shown the start of.
type pipelinedStatement struct {
	sql   string
	ended bool
}

type pipelinedStatementKey struct{}

func (s asStatements) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	queued, pipelined := store.RequestPipeline(data.Batch)
	if !pipelined || len(queued) != 1 {
		return ctx
	}
	ctx = s.QueryTracer.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: queued[0].SQL, Args: queued[0].Arguments})
	return context.WithValue(ctx, pipelinedStatementKey{}, &pipelinedStatement{sql: queued[0].SQL})
}

func (s asStatements) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	statement, _ := ctx.Value(pipelinedStatementKey{}).(*pipelinedStatement)
	if statement == nil || statement.ended || data.SQL != statement.sql {
		return
	}
	statement.ended = true
	s.QueryTracer.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{CommandTag: data.CommandTag, Err: data.Err})
}

func (s asStatements) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	statement, _ := ctx.Value(pipelinedStatementKey{}).(*pipelinedStatement)
	if statement == nil || statement.ended {
		return
	}
	statement.ended = true
	s.QueryTracer.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{Err: data.Err})
}

// statementsOfPipelines is tracer as a test's pool installs it (reopenedPool): itself where it is a
// pgx.BatchTracer, else wrapped in asStatements. No tracer of these tests that is no BatchTracer
// implements another pgx tracer interface, so the wrapper hides none.
func statementsOfPipelines(tracer pgx.QueryTracer) pgx.QueryTracer {
	if tracer == nil {
		return nil
	}
	if _, batches := tracer.(pgx.BatchTracer); batches {
		return tracer
	}
	return asStatements{QueryTracer: tracer}
}
