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
// each statement, batch or copy (accesslog.TimingOf at its start, timedSpanOf at its end), two
// more for each acquire, which the pool traces, and three for each prepare (timedSpanOf, to
// leave one inside a statement's span to that span, then the two of a span of its own).
//
// pgx ends a statement where its caller is done with it: an Exec when it answers, a Query when its
// rows close, so the caller's reading and scanning of the rows is inside its time, a batch when its
// results close, and a copy when it ends. A statement pgx prepares first (its statement cache) is
// prepared inside that span, so that prepare is never counted on its own, while a transaction's
// begin and commit are statements of their own. A prepare made outside any statement's span, as
// the explicit Prepare of a pipeline at a cut is (cutTx.pipeline), is that statement's time too,
// from its send to its answer, though the statement itself runs later, in the batch: a prepare
// that answered adds its time and no call, since the batch counts the statement, and one that
// failed, after which the batch is never sent, adds its time and the statement's one call. A
// batch counts each of its queries once, though pgx ends a batch whose description failed early
// twice (pgx v5.13.0 conn.go:968-974, then its results' Close). A wait for a connection runs from
// the start of the pool's Acquire to the connection it hands over, so it takes in the time to
// open one when the pool opens one for it. The overwrite that argumentReleaser runs at a release
// runs on a context of its own and is counted nowhere, and so is the Deallocate that closes a
// pipeline's prepared statement after its batch: pgx traces a Deallocate to no tracer.
//
// Open installs it on the shared pool's configuration (withRequestTime), and every pool opened from
// a copy of that configuration has it too (Pool.separate, processes.Register). A test pool that
// storetest.Traced opens replaces the tracer, so its requests' lines count nothing.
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

// timedSpan is the context a request's statement, batch, copy, acquire or lone prepare runs under:
// the context it was started with, the request's Timing, when it started and how many statements it
// sends. It is one allocation, made only for a request's context, and its end finds it among the
// context's values (timedSpanOf).
type timedSpan struct {
	context.Context
	timing     *accesslog.Timing
	started    time.Time
	statements int
	// prepare marks a span TracePrepareStart opened, which its TracePrepareEnd alone ends.
	prepare bool
	ended   bool
}

type timedSpanKey struct{}

func (s *timedSpan) Value(key any) any {
	if key == (timedSpanKey{}) {
		return s
	}
	return s.Context.Value(key)
}

func startTimed(ctx context.Context, statements int) context.Context {
	if span := newTimedSpan(ctx, statements); span != nil {
		return span
	}
	return ctx
}

// newTimedSpan is a span of statements started now under ctx, nil where ctx carries no request's
// Timing.
func newTimedSpan(ctx context.Context, statements int) *timedSpan {
	timing := accesslog.TimingOf(ctx)
	if timing == nil {
		return nil
	}
	return &timedSpan{Context: ctx, timing: timing, started: time.Now(), statements: statements}
}

func timedSpanOf(ctx context.Context) *timedSpan {
	span, _ := ctx.Value(timedSpanKey{}).(*timedSpan)
	return span
}

func endStatements(ctx context.Context) {
	if span := timedSpanOf(ctx); span != nil {
		span.end(span.statements)
	}
}

// end adds the span's time and calls statements to its request's line, the first time it ends.
func (s *timedSpan) end(statements int) {
	if s.ended {
		return
	}
	s.ended = true
	s.timing.AddDatabase(time.Since(s.started), statements)
}

// TraceQueryStart implements pgx.QueryTracer: Query, QueryRow and Exec.
func (requestTimer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return startTimed(ctx, 1)
}

func (requestTimer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := 0
	if data.Batch != nil {
		statements = data.Batch.Len()
	}
	return startTimed(ctx, statements)
}

func (requestTimer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (requestTimer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	return startTimed(ctx, 1)
}

func (requestTimer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	endStatements(ctx)
}

// TracePrepareStart implements pgx.PrepareTracer. A prepare inside a statement's span is that
// statement's description, which its own span already times.
func (requestTimer) TracePrepareStart(ctx context.Context, _ *pgx.Conn, _ pgx.TracePrepareStartData) context.Context {
	if timedSpanOf(ctx) != nil {
		return ctx
	}
	if span := newTimedSpan(ctx, 0); span != nil {
		span.prepare = true
		return span
	}
	return ctx
}

func (requestTimer) TracePrepareEnd(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareEndData) {
	span := timedSpanOf(ctx)
	if span == nil || !span.prepare {
		return
	}
	calls := 0
	if data.Err != nil {
		calls = 1
	}
	span.end(calls)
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
