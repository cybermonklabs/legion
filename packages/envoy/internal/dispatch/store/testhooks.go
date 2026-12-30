//go:build testhooks

package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
)

const LargeArgumentBytesForTest = largeArgumentBytes

// TestHooksListener returns the test-hook fan-out's own connection, as Dedicated does. It is no row
// of the pool table, so ListenerConnections counts what production holds.
func (p *Pool) TestHooksListener(ctx context.Context) (*pgx.Conn, error) {
	return p.Dedicated(ctx, p.applicationName("dispatch-test-hooks"))
}

func CountedArgumentBytesForTest(arg any) int {
	counted, _ := knownArgumentBytes(arg, 0)
	return counted
}

func (s *Store) SetLockingDeadlineForTest(d clock.Deadline) { s.locking.Deadline = d }

func (s *Store) SetClockForTest(c clock.Clock) { s.locking.Clock = c }

func RetiredIndexRebuildsForTest() []string {
	statements := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		statements[i] = "create index concurrently if not exists " + pgx.Identifier{index.name}.Sanitize() + " on " + index.qualifiedTable() + " " + index.build
	}
	return statements
}

func (s *Store) SetLockingRetryBudgetForTest(budget time.Duration) { s.locking.RetryBudget = budget }

// ConnForTest is the connection that tx runs on, which a transaction of a Pool refuses to hand out.
// What a test sends there reaches no record of the transaction.
func ConnForTest(tx pgx.Tx) *pgx.Conn { return pgxConnOf(tx) }

// PgxPoolForTest is the pool behind s, for a test that compares the one a tracer names.
func (s SeparatePool) PgxPoolForTest() *pgxpool.Pool { return s.pool }

// SetTurnLimitsForTest sets the limits of the writers that wait for their turn on p, before its first write.
func (p *Pool) SetTurnLimitsForTest(limits TurnLimits) {
	p.turns.mu.Lock()
	defer p.turns.mu.Unlock()
	p.turns.limits = limits
}

// WritersInMemoryForTest is how many writers of p wait for their turn with no connection.
func (p *Pool) WritersInMemoryForTest() int {
	p.turns.mu.Lock()
	defer p.turns.mu.Unlock()
	waiting := map[*turn]bool{}
	for _, turns := range p.turns.byLock {
		for _, writer := range turns {
			if writer.state == turnWaiting {
				waiting[writer] = true
			}
		}
	}
	return len(waiting)
}

// WatchOwnerLocksForTest reports each transaction of this process that waits for an owner's lock
// without the owner's turn (Pool.BeginInTurn), each that waits for an advisory lock while its
// opening runs, and each that BeginInTurn opens. The last call's report is the one in force.
func WatchOwnerLocksForTest(report func(TurnSighting)) {
	watchedTurns.Store(&turnWatch{report: report})
}

// RequestViewerStateForTest is what the database held for one request operation: the role it ran
// as and the viewer its settings carried. SQL is the caller's statement, or a transaction's begin.
type RequestViewerStateForTest struct {
	SQL    string
	Role   string
	Viewer Viewer
}

type requestViewerObserverKey struct{}

// WithRequestViewerObserverForTest returns ctx under which each request statement and transaction
// reports the database state it runs with to observe. A batched statement is sent with the read of
// that state, so observe records and cannot stop it.
func WithRequestViewerObserverForTest(ctx context.Context, observe func(context.Context, RequestViewerStateForTest)) context.Context {
	return context.WithValue(ctx, requestViewerObserverKey{}, observe)
}

const requestViewerStateSQL = `select current_user::text, coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}'::text[]), coalesce(dispatch_viewer_person(), ''), ` +
	`coalesce(dispatch_viewer_session(), ''), coalesce(dispatch_viewer_project(), ''), dispatch_viewer_open()`

var observerStatements = []string{requestViewerStateSQL}

func requestViewerObserverOf(ctx context.Context) func(context.Context, RequestViewerStateForTest) {
	observe, _ := ctx.Value(requestViewerObserverKey{}).(func(context.Context, RequestViewerStateForTest))
	return observe
}

func scanRequestViewerState(row pgx.Row, sql string) (RequestViewerStateForTest, error) {
	state := RequestViewerStateForTest{SQL: sql}
	if err := row.Scan(&state.Role, &state.Viewer.Sees, &state.Viewer.Person, &state.Viewer.Session, &state.Viewer.HeldTo, &state.Viewer.Open); err != nil {
		return RequestViewerStateForTest{}, fmt.Errorf("store: read the request viewer state: %w", err)
	}
	return state, nil
}

func observeRequestViewer(ctx context.Context, q Queryer, sql string) error {
	observe := requestViewerObserverOf(ctx)
	if observe == nil {
		return nil
	}
	state, err := scanRequestViewerState(q.QueryRow(ctx, requestViewerStateSQL), sql)
	if err != nil {
		return err
	}
	observe(ctx, state)
	return nil
}

func observeViewedBatch(ctx context.Context, sql string) []*pgx.QueuedQuery {
	observe := requestViewerObserverOf(ctx)
	if observe == nil {
		return nil
	}
	return []*pgx.QueuedQuery{{SQL: requestViewerStateSQL, Fn: func(results pgx.BatchResults) error {
		state, err := scanRequestViewerState(results.QueryRow(), sql)
		if err != nil {
			return err
		}
		observe(ctx, state)
		return nil
	}}}
}

// CutClosedViewerForTest splits the begin of a request's snapshot into the caller's begin and what
// the request pool sends with it: the request role, with a viewer that sees nothing until the
// snapshot's own grants replace it. It reports whether begin holds that second part. PostgreSQL
// answers such a begin twice, once for each part.
func CutClosedViewerForTest(begin string) (string, bool) {
	closed := BeginOptions{}.begins(&viewerSettings{PreparedViewer: closedViewer, form: asRequestRole}).BeginQuery
	return strings.CutSuffix(begin, strings.TrimPrefix(closed, "begin"))
}

// InstallsRequestViewerForTest reports whether sql is a statement that puts a viewer in a caller's
// transaction, as the request pool and SetViewer do, or that gives the transaction to the owner or
// back to the request role.
func InstallsRequestViewerForTest(sql string) bool {
	return sql == settingsSQL[asRequestRole] || sql == settingsSQL[asOwnerForTest] || sql == switchToOwnerSQL || sql == switchBackSQL
}

// AcquireAllIdleForTest returns the request pool's idle connections for a timing test's inspection
// of the statements prepared on the connections its requests used. It returns nil for a system
// pool, whose ordinary AcquireAllIdle already permits that inspection.
func (p *Pool) AcquireAllIdleForTest(ctx context.Context) []*pgxpool.Conn {
	if p.request == nil {
		return nil
	}
	idle := p.pool.AcquireAllIdle(ctx)
	for _, conn := range idle {
		lend(conn)
	}
	return idle
}
