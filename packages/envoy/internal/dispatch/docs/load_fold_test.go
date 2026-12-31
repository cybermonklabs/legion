package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/goroutinetest"
)

func waitingForAFoldSlot(id uint64) (string, bool) {
	trace, live := goroutinetest.Trace(id)
	if !live {
		return trace, false
	}
	state, frames, _ := strings.Cut(trace, "\n")
	if !strings.Contains(state, " [select") {
		return trace, false
	}
	for _, frame := range strings.Split(frames, "\n") {
		if strings.HasPrefix(frame, "\t") || strings.HasPrefix(frame, "runtime.") {
			continue
		}
		return trace, strings.Contains(frame, ".(*PgVersioned).foldRead(")
	}
	return trace, false
}

type waitBounds struct {
	wait       *lockWaitBounds
	mu         sync.Mutex
	statements []boundedStatement
}

type boundedStatement struct {
	sql      string
	deadline time.Time
	left     time.Duration
	conn     *pgx.Conn
	settled  bool
}

func (w *waitBounds) record(ctx context.Context, conn *pgx.Conn, statements ...string) {
	deadline, bounded := ctx.Deadline()
	var left time.Duration
	if bounded {
		left = time.Until(deadline)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, sql := range statements {
		w.statements = append(w.statements, boundedStatement{sql: sql, deadline: deadline, left: left, conn: conn})
	}
}

func (w *waitBounds) settle(conn *pgx.Conn) {
	if conn.PgConn().TxStatus() != 'I' {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range w.statements {
		if w.statements[i].conn == conn {
			w.statements[i].settled = true
		}
	}
}

func (w *waitBounds) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	w.record(ctx, conn, data.SQL)
	return ctx
}

func (w *waitBounds) TraceQueryEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	w.settle(conn)
}

func (w *waitBounds) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := make([]string, 0, len(data.Batch.QueuedQueries))
	for _, queued := range data.Batch.QueuedQueries {
		statements = append(statements, queued.SQL)
	}
	w.record(ctx, conn, statements...)
	if w.wait != nil {
		return w.wait.TraceBatchStart(ctx, conn, data)
	}
	return ctx
}

func (*waitBounds) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (w *waitBounds) TraceBatchEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	w.settle(conn)
}

func (w *waitBounds) mark() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.statements)
}

func (w *waitBounds) earlyEnd(since int, notBefore time.Time) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, statement := range w.statements[since:] {
		sql := strings.Join(strings.Fields(statement.sql), " ")
		lower := strings.ToLower(sql)
		bounds := strings.Contains(lower, "lock_timeout") || strings.Contains(lower, "statement_timeout")
		ended := statement.settled && (strings.HasPrefix(lower, "set local ") || (strings.Contains(lower, "set_config(") && strings.HasSuffix(lower, ", true)")))
		restores := strings.HasPrefix(sql, store.RestoreStatementTimeout+", clock_timestamp(), ")
		if bounds && !liftAround[sql] && !restores && !ended {
			return fmt.Sprintf("set a session timeout (%q)", sql)
		}
		if !statement.deadline.IsZero() && (notBefore.IsZero() || statement.deadline.Before(notBefore)) {
			return fmt.Sprintf("ran a statement under a deadline %s away (%q)", statement.left.Round(time.Millisecond), sql)
		}
	}
	return ""
}

var liftAround = func() map[string]bool {
	around := map[string]bool{}
	for _, sql := range []string{
		store.SaveAndLiftStatementTimeout,
		store.SaveAndLiftStatementTimeout + ", clock_timestamp()",
		store.RestoreStatementTimeout,
	} {
		around[strings.Join(strings.Fields(sql), " ")] = true
	}
	return around
}()

func requireSessionTimeouts(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, what string, statement time.Duration) {
	t.Helper()
	var lock string
	var milliseconds int64
	if err := pool.QueryRow(context.Background(), `select current_setting('lock_timeout'), (select setting::bigint from pg_settings where name = 'statement_timeout')`).Scan(&lock, &milliseconds); err != nil {
		t.Fatalf("read the lock_timeout and statement_timeout of %s: %v", what, err)
	}
	if started := time.Duration(milliseconds) * time.Millisecond; lock != "0" || started != statement {
		t.Fatalf("%s starts with lock_timeout %s and statement_timeout %s, want lock_timeout off and statement_timeout %s", what, lock, started, statement)
	}
}

func idleInTransaction(t *testing.T, database *store.Store) int {
	t.Helper()
	var sessions int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pg_stat_activity
		where datname = current_database() and state = 'idle in transaction'
	`).Scan(&sessions); err != nil {
		t.Fatalf("count the sessions idle in a transaction: %v", err)
	}
	return sessions
}

type roomDecodes struct {
	mu     sync.Mutex
	states map[string][][]byte
}

func (d *roomDecodes) decoded(room string, state []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.states[room] = append(d.states[room], state)
}

func (d *roomDecodes) of(room string) [][]byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([][]byte(nil), d.states[room]...)
}

func wrapsDecodeError(err, want error) bool {
	if err == nil {
		return false
	}
	if err.Error() == want.Error() {
		return errors.Is(err, crdt.ErrInvalidUpdate) == errors.Is(want, crdt.ErrInvalidUpdate)
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		return wrapsDecodeError(wrapped.Unwrap(), want)
	case interface{ Unwrap() []error }:
		for _, each := range wrapped.Unwrap() {
			if wrapsDecodeError(each, want) {
				return true
			}
		}
	}
	return false
}
