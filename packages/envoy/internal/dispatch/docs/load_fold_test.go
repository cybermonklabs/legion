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
	"github.com/reearth/ygo/persistence"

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
		if bounds && !liftAround[sql] && !ended {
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
		store.LiftDefaultStatementTimeout,
		store.LiftDefaultStatementTimeout + ", clock_timestamp()",
		store.SaveStatementTimeout,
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

func TestAReadOfAStoredDocumentStopsAtTheFirstStepAfterItsEnd(t *testing.T) {
	t.Parallel()
	rows := rewrittenRows(t)
	guarded := makeGuardedHistory(t, false)
	folded := func(updates updateSource) func(context.Context) error {
		return func(ctx context.Context) error {
			_, _, misread, err := fold(ctx, updates, maxUpdateItems)
			return errors.Join(misread, err)
		}
	}
	for _, read := range []struct {
		name  string
		steps int
		run   func(context.Context) error
	}{
		{"the fold of its buffered rows", 2*len(rows) + 2, folded(memoryUpdates(rows))},
		{"the fold of its streamed rows", 2*len(rows) + 2, folded(storedUpdates(&storedOrderReplayTx{updates: rows}, "room", persistence.Version(len(rows)), nil))},
		{"the document of its only row", 3, func(ctx context.Context) error {
			_, err := documentThrough(ctx, nil, "room", 1, memoryUpdates(rows[:1]), maxUpdateItems)
			return err
		}},
		{"the document of an edit", len(rows) + 1, func(ctx context.Context) error {
			_, err := editDocument(ctx, memoryUpdates(rows), crdt.NewClientID(), maxUpdateItems)
			return err
		}},
		{"the state with its guarded part", 2, func(ctx context.Context) error {
			_, err := stateWithGuarded(ctx, guarded.base, guarded.update, maxUpdateItems)
			return err
		}},
		{"the restoring of its guarded part", 1, func(ctx context.Context) error {
			cuts := &guardedCuts{parts: map[int64][]byte{2: guarded.update}}
			return cuts.restore(ctx, copyPageDocument(t, guarded.base, 73))
		}},
		{"the merge of its deleted items", 3, func(ctx context.Context) error {
			state, readBack, misread, err := fold(context.Background(), memoryUpdates(rows), maxUpdateItems)
			if err := errors.Join(misread, err); err != nil {
				return err
			}
			_, err = NewPgVersioned(nil).mergeDeleted(ctx, state, readBack)
			return err
		}},
	} {
		whole := &askedContext{Context: context.Background()}
		if err := read.run(whole); err != nil || whole.asked < read.steps {
			t.Errorf("%s asked %d times whether its read had ended, and answered %v, want at least once for each of its %d steps, and no error", read.name, whole.asked, err, read.steps)
		}
		for ends := 1; ends <= whole.asked; ends++ {
			ended := &askedContext{Context: context.Background(), ends: ends}
			if err := read.run(ended); !errors.Is(err, context.DeadlineExceeded) || ended.asked != ends {
				t.Errorf("%s, in a read that ended by its question %d of %d, answered %v after %d questions, want the end of the read at once", read.name, ends, whole.asked, err, ended.asked)
			}
		}
	}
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
