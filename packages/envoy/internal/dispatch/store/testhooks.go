package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
)

const LargeArgumentBytesForTest = largeArgumentBytes

func CountedArgumentBytesForTest(arg any) int {
	counted, _ := knownArgumentBytes(arg, 0)
	return counted
}

func (s *Store) SetLockingDeadlineForTest(d clock.Deadline) { s.locking.Deadline = d }

func RetiredIndexRebuildsForTest() []string {
	statements := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		statements[i] = "create index concurrently if not exists " + pgx.Identifier{index.name}.Sanitize() + " on " + index.qualifiedTable() + " " + index.build
	}
	return statements
}

func (s *Store) SetLockingRetryBudgetForTest(budget time.Duration) { s.locking.RetryBudget = budget }

// RequestViewerStateForTest is the database role and viewer for one request operation.
// Queryer borrows the observed transaction only during observe; queries and their rows must finish
// before observe returns. It is nil for batched statements, whose connection is still busy.
type RequestViewerStateForTest struct {
	SQL     string
	Role    string
	Viewer  Viewer
	Queryer Queryer
}

type requestViewerObserverKey struct{}

// WithRequestViewerObserverForTest reports the database state of each request statement and transaction.
// A batched statement is sent with the state read, so observe records and cannot stop it.
func WithRequestViewerObserverForTest(ctx context.Context, observe func(context.Context, RequestViewerStateForTest)) context.Context {
	return context.WithValue(ctx, requestViewerObserverKey{}, observe)
}

const requestViewerStateSQL = `select current_user::text, coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}'::text[]), coalesce(dispatch_viewer_person(), ''), ` +
	`coalesce(dispatch_viewer_session(), ''), coalesce(dispatch_viewer_project(), ''), dispatch_viewer_open()`

func requestViewerObserverOf(ctx context.Context) func(context.Context, RequestViewerStateForTest) {
	observe, _ := ctx.Value(requestViewerObserverKey{}).(func(context.Context, RequestViewerStateForTest))
	return observe
}

func scanRequestViewerState(row pgx.Row, sql string) (RequestViewerStateForTest, error) {
	state := RequestViewerStateForTest{SQL: sql}
	if err := row.Scan(&state.Role, &state.Viewer.Sees, &state.Viewer.Person, &state.Viewer.Session, &state.Viewer.HeldTo, &state.Viewer.Open); err != nil {
		return RequestViewerStateForTest{}, fmt.Errorf("store: read the request viewer state: %w", err)
	}
	if sees := state.Viewer.Sees; len(sees) != 0 && sees[0] == EveryProjectTarget {
		state.Viewer.EveryProject, state.Viewer.Sees = true, sees[1:]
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
	state.Queryer = q
	observe(ctx, state)
	return nil
}

// AcquireAllIdleForTest permits inspection of a request pool's prepared statements without exposing a production raw handle.
func (p *Pool) AcquireAllIdleForTest(ctx context.Context) []*pgxpool.Conn {
	if p.request == nil {
		return nil
	}
	return p.pool.AcquireAllIdle(ctx)
}

// SendRequestStatementForTest runs sql with args on q from a production file of package store,
// so the request index check sees it as a statement that the server sent.
func SendRequestStatementForTest(ctx context.Context, q Queryer, sql string, args ...any) error {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}
