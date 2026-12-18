package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// requestTimer is the pool tracer that adds what a request spends in the database to that
// request's access-log line (accesslog.Timing), so an operator can split a slow request's
// elapsed_ms: each statement's time from its send to its end, and how many statements it sent, as
// db_ms and db_calls, and each wait for a pooled connection as db_wait_ms. pgx hands it the
// context its caller passed, so a statement run on a request's context adds to that request's
// line, and one run on another context (the server's lifetime, a background worker's) adds
// nothing, allocates nothing and reads no clock, but costs two reads of its context's values for
// each statement, batch or copy (accesslog.TimingOf at its start, timedSpanOf at its end), and two
// more for each acquire, which the pool now traces.
//
// pgx ends a statement where its caller is done with it: an Exec when it answers, a Query when its
// rows close, so the caller's reading and scanning of the rows is inside its time, a batch when its
// results close, and a copy when it ends. A statement pgx prepares first (its statement cache) is
// prepared inside that span, so a prepare is never counted on its own, while a transaction's begin
// and commit are statements of their own. A batch counts each of its queries. A wait for a
// connection runs from the start of the pool's Acquire to the connection it hands over, so it
// takes in the time to open one when the pool opens one for it. The overwrite that
// argumentReleaser runs at a release runs on a context of its own and is counted nowhere.
//
// Open installs it on the shared pool's configuration (withRequestTime), and every pool opened from
// a copy of that configuration has it too (Pool.separate, processes.Register). A test pool that
// storetest.Traced opens replaces the tracer, so its requests' lines count nothing.
//
// It is also where a StatementRecorder keeps what a context sent (RecordStatements): each start
// hands the statement's text, a batch's queries or a copy's statement to the recorder its context
// carries, which costs a context without one a third read of its values and nothing more.
type requestTimer struct{}

// withRequestTime returns tracer with requestTimer ahead of it, so a request's statement is timed
// from before any other tracer's start: requestTimer alone when tracer is nil, otherwise both
// through pgx's multitracer.
func withRequestTime(tracer pgx.QueryTracer) pgx.QueryTracer {
	if tracer == nil {
		return requestTimer{}
	}
	return multitracer.New(requestTimer{}, tracer)
}

// timedSpan is the context a request's statement, batch, copy or acquire runs under: the context
// it was started with, the request's Timing, when it started and how many statements it sends. It
// is one allocation, made only for a request's context, and its end finds it among the context's
// values (timedSpanOf).
type timedSpan struct {
	context.Context
	timing     *accesslog.Timing
	started    time.Time
	statements int
}

type timedSpanKey struct{}

func (s *timedSpan) Value(key any) any {
	if key == (timedSpanKey{}) {
		return s
	}
	return s.Context.Value(key)
}

func startTimed(ctx context.Context, statements int) context.Context {
	timing := accesslog.TimingOf(ctx)
	if timing == nil {
		return ctx
	}
	return &timedSpan{Context: ctx, timing: timing, started: time.Now(), statements: statements}
}

func timedSpanOf(ctx context.Context) *timedSpan {
	span, _ := ctx.Value(timedSpanKey{}).(*timedSpan)
	return span
}

func endStatements(ctx context.Context) {
	if span := timedSpanOf(ctx); span != nil {
		span.timing.AddDatabase(time.Since(span.started), span.statements)
	}
}

// TraceQueryStart implements pgx.QueryTracer: Query, QueryRow and Exec.
func (requestTimer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if recorder := statementRecorderOf(ctx); recorder != nil {
		recorder.record(data.SQL)
	}
	return startTimed(ctx, 1)
}

func (requestTimer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := 0
	if data.Batch != nil {
		statements = data.Batch.Len()
		if recorder := statementRecorderOf(ctx); recorder != nil {
			recorder.recordBatch(data.Batch)
		}
	}
	return startTimed(ctx, statements)
}

func (requestTimer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (requestTimer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	if recorder := statementRecorderOf(ctx); recorder != nil {
		recorder.record(copyStatement(data.TableName, data.ColumnNames))
	}
	return startTimed(ctx, 1)
}

func (requestTimer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return startTimed(ctx, 0)
}

// TraceAcquireEnd implements pgxpool.AcquireTracer: a failed acquire's wait counts too.
func (requestTimer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	if span := timedSpanOf(ctx); span != nil {
		span.timing.AddPoolWait(time.Since(span.started))
	}
}
