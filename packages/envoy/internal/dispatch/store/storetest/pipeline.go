package storetest

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

// RequestPipeline is the statements batch's caller queued, and whether batch is a request pool's
// pipeline: the one round trip a request pool sends each statement of Query, QueryRow and Exec,
// and each batch of SendBatch, under a viewer as (store's viewer.go), its begin, the viewer's
// settings and its commit around the caller's statements. A tracer handed such a batch
// (pgx.TraceBatchStartData) reads the caller's statements here, as main sent them: one statement
// alone, or the caller's batch. A batch of any other sender answers its own statements and false.
func RequestPipeline(batch *pgx.Batch) ([]*pgx.QueuedQuery, bool) {
	queued := batch.QueuedQueries
	if len(queued) < 4 || queued[0].SQL != "begin" || !ViewerSettingsStatement(queued[1].SQL) ||
		queued[len(queued)-1].SQL != "commit" {
		return queued, false
	}
	return queued[2 : len(queued)-1], true
}

// ViewerSettingsStatement reports whether sql sets a viewer's settings (plan D2): a request pool's
// settings statement, which a pipeline carries (RequestPipeline), or the begin of a transaction it
// opens under a viewer, which carries them in the same round trip.
func ViewerSettingsStatement(sql string) bool {
	return strings.Contains(sql, "set_config('dispatch.viewer_sees'")
}

// asStatements is a tracer that is no pgx.BatchTracer, shown the statement a request pool's
// pipeline carries alone (RequestPipeline) as main sent it: the statement's start when the
// pipeline starts, so the tracer holds or fails it before it is sent, and its end when its result
// is read, or at the pipeline's end when it is never read. A pipeline carrying a caller's batch of
// several statements, and every other batch, it is not shown, as pgx shows no batch to such a
// tracer. A caller's batch of one statement is shown as that statement sent alone: the round trip
// is the same one.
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
	queued, pipelined := RequestPipeline(data.Batch)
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
