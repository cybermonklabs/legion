package storetest

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// asStatements is a tracer that is no pgx.BatchTracer, shown the statement a request pool's
// pipeline carries alone (store.RequestPipeline) as a pool with no viewer would have sent it: the
// statement's start when the pipeline starts, so the tracer holds or fails it before it is sent,
// and its end when its result is read, or at the pipeline's end when it is never read. A pipeline
// carrying a caller's batch of several statements, and every other batch, it is not shown, as pgx
// shows no batch to such a tracer. A caller's batch of one statement is shown as that statement
// sent alone: the round trip is the same one.
type asStatements struct {
	pgx.QueryTracer
}

// pipelinedStatement is the statement of a pipeline an asStatements tracer has been shown the start
// of, until it is shown its end.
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
// pgx.BatchTracer, which sees each pipeline as the batch it is, else shown each statement a request
// pool pipelines alone (asStatements). A tracer that is no BatchTracer implements no other pgx
// tracer interface in these tests, so the wrapper hides none.
func statementsOfPipelines(tracer pgx.QueryTracer) pgx.QueryTracer {
	if tracer == nil {
		return nil
	}
	if _, batches := tracer.(pgx.BatchTracer); batches {
		return tracer
	}
	return asStatements{QueryTracer: tracer}
}
