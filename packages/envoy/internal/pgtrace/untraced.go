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
	ctx = tracer.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: sql})
	err := send(ctx)
	tracer.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{Err: err})
	return err
}
