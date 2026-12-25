// Package pgtrace traces Postgres round trips that pgx sends around its QueryTracer.
package pgtrace

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Untraced runs send on conn while notifying conn's configured QueryTracer as a query with text
// sql. pgx v5 sends Conn.Ping and Conn.DeallocateAll directly through pgconn without invoking
// QueryTracer; routing them through Untraced lets a tracer such as Dispatch's statement timer
// observe them under the caller's frame. When conn or its tracer is nil, Untraced calls send
// directly.
func Untraced(ctx context.Context, conn *pgx.Conn, sql string, send func(context.Context) error) error {
	var tracer pgx.QueryTracer
	if conn != nil {
		if config := conn.Config(); config != nil {
			tracer = config.Tracer
		}
	}
	if tracer == nil {
		return send(ctx)
	}
	return trace(ctx, tracer, conn, sql, send)
}

type connectTracerKey struct{}

// WithConnectTracer attaches the current connection attempt's tracer before pgconn runs its
// AfterConnect hook. The tracer must accept a nil *pgx.Conn, which does not exist in that hook.
func WithConnectTracer(ctx context.Context, tracer pgx.QueryTracer) context.Context {
	return context.WithValue(ctx, connectTracerKey{}, tracer)
}

// UntracedConnect traces a pgconn AfterConnect statement through WithConnectTracer's tracer.
// It calls send directly when no connection tracer was attached.
func UntracedConnect(ctx context.Context, sql string, send func(context.Context) error) error {
	tracer, _ := ctx.Value(connectTracerKey{}).(pgx.QueryTracer)
	if tracer == nil {
		return send(ctx)
	}
	return trace(ctx, tracer, nil, sql, send)
}

func trace(ctx context.Context, tracer pgx.QueryTracer, conn *pgx.Conn, sql string, send func(context.Context) error) error {
	ctx = tracer.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: sql})
	err := send(ctx)
	tracer.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{Err: err})
	return err
}
