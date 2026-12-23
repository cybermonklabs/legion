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

// Took is how long the statement ran, from its start to its end on the client: what a timing of a
// read reads of it.
func (s timedStatement) Took() time.Duration {
	return s.End.Sub(s.Start)
}

type timedTracer struct {
	mu         sync.Mutex
	statements []timedStatement
}

// TraceQueryStart records the statement and the moment it started, and marks its context with its
// place, which pgx hands back to TraceQueryEnd for the same statement.
func (r *timedTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	place := len(r.statements)
	r.statements = append(r.statements, timedStatement{SQL: data.SQL, Args: slices.Clone(data.Args), Start: time.Now()})
	r.mu.Unlock()
	return context.WithValue(ctx, r, place)
}

// TraceQueryEnd records the moment the statement at the place its context carries ended, the rows
// its command tag counts, and its error. The key is the tracer itself, so a context another
// tracer marked names no place here.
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

// Statements is every statement r has recorded, in the order they started.
func (r *timedTracer) Statements() []timedStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.statements)
}
