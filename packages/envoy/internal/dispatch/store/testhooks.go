package store

import (
<<<<<<< 751a8d44d2c92120fe3b6b5c56a91d61b63e6a4c
	"context"
	"fmt"
=======
	"strings"
>>>>>>> dcd66947dc63d07e8d9160b54effda00c6102b0c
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

// StagingLookupForTest is the lookup of a batch by its first members, as the file of merge_bot_member_keys gives it.
func StagingLookupForTest() (string, error) {
	file, err := migrationFiles.ReadFile("migrations/20261225193811_merge_bot_member_keys.up.sql")
	if err != nil {
		return "", err
	}
	var statement strings.Builder
	for line := range strings.Lines(string(file)) {
		if text, given := strings.CutPrefix(line, "--   "); given {
			statement.WriteString(text)
		}
	}
	return statement.String(), nil
}

func (s *Store) SetLockingRetryBudgetForTest(budget time.Duration) { s.locking.RetryBudget = budget }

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

// AcquireAllIdleForTest returns the request pool's idle connections for a timing test's inspection
// of the statements prepared on the connections its requests used. It returns nil for a system
// pool, whose ordinary AcquireAllIdle already permits that inspection.
func (p *Pool) AcquireAllIdleForTest(ctx context.Context) []*pgxpool.Conn {
	if p.request == nil {
		return nil
	}
	return p.pool.AcquireAllIdle(ctx)
}
