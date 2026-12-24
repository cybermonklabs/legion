package legionfacts

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

type timedStatement struct {
	SQL   string
	Args  []any
	Start time.Time
	End   time.Time
	Rows  int64
	Err   error
}

func (s timedStatement) Took() time.Duration {
	return s.End.Sub(s.Start)
}

type timedTracer struct {
	mu         sync.Mutex
	statements []timedStatement
}

func (r *timedTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	place := len(r.statements)
	r.statements = append(r.statements, timedStatement{SQL: data.SQL, Args: slices.Clone(data.Args), Start: time.Now()})
	r.mu.Unlock()
	return context.WithValue(ctx, r, place)
}

func (r *timedTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	place, marked := ctx.Value(r).(int)
	if !marked {
		return
	}
	ended := time.Now()
	r.mu.Lock()
	r.statements[place].End, r.statements[place].Rows, r.statements[place].Err = ended, data.CommandTag.RowsAffected(), data.Err
	r.mu.Unlock()
}

func (r *timedTracer) Statements() []timedStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.statements)
}
