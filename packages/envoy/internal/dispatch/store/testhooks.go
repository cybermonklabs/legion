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

const MeaningVectorsIndexLockKeyForTest = meaningVectorsIndexLockKey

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

// WithoutOwableIndexesEnv, set to 1 in a test process, has each template storetest builds drop
// every index of the store's owable set (Store.OwableIndexes) once it is built, under a name of its
// own, and has each database storetest hands out read once opened, failing its test where one of
// those indexes stands (CheckNoOwableIndexStandsForTest). Such a database is a deployment's while
// the background job still owes those indexes, on which the reads of their tables, and the
// migrations after them, must work as they do with the indexes built.
const WithoutOwableIndexesEnv = "DISPATCH_TEST_WITHOUT_OWABLE_INDEXES"

func (s *Store) standingOwableIndexes(ctx context.Context) (owable int, standing []pgx.Identifier, err error) {
	indexes, err := s.OwableIndexes()
	if err != nil {
		return 0, nil, fmt.Errorf("read the owable indexes: %w", err)
	}
	schemas, names := make([]string, len(indexes)), make([]string, len(indexes))
	for i, index := range indexes {
		schemas[i], names[i] = index.Schema, index.Index
	}
	rows, err := s.Pool.Query(ctx, `select n.nspname::text, c.relname::text
		from unnest($1::text[], $2::text[]) owable (schema, name)
		join pg_namespace n on n.nspname = owable.schema
		join pg_class c on c.relnamespace = n.oid and c.relname = owable.name and c.relkind in ('i', 'I')
		order by 1, 2`, schemas, names)
	if err == nil {
		standing, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (pgx.Identifier, error) {
			var schema, name string
			err := row.Scan(&schema, &name)
			return pgx.Identifier{schema, name}, err
		})
	}
	if err != nil {
		return 0, nil, fmt.Errorf("read which owable indexes stand: %w", err)
	}
	return len(indexes), standing, nil
}

// DropOwableIndexesForTest drops each index of the store's owable set that stands on its database
// (standingOwableIndexes) and no other index, and answers how many it dropped of how many the set
// holds.
func (s *Store) DropOwableIndexesForTest(ctx context.Context) (dropped, owable int, err error) {
	owable, standing, err := s.standingOwableIndexes(ctx)
	if err != nil {
		return 0, 0, err
	}
	if len(standing) > 0 {
		names := make([]string, len(standing))
		for i, index := range standing {
			names[i] = index.Sanitize()
		}
		if _, err := s.Pool.Exec(ctx, "drop index if exists "+strings.Join(names, ", ")); err != nil {
			return 0, owable, fmt.Errorf("drop the owable indexes: %w", err)
		}
	}
	return len(standing), owable, nil
}

// CheckNoOwableIndexStandsForTest answers an error naming, as schema.name, each index of the store's
// owable set that stands on its database (standingOwableIndexes), and nil where none does: the check
// of a test process under WithoutOwableIndexesEnv=1, which drops each such index from every template
// it builds (DropOwableIndexesForTest).
func (s *Store) CheckNoOwableIndexStandsForTest(ctx context.Context) error {
	_, standing, err := s.standingOwableIndexes(ctx)
	if err != nil || len(standing) == 0 {
		return err
	}
	names := make([]string, len(standing))
	for i, index := range standing {
		names[i] = strings.Join(index, ".")
	}
	return fmt.Errorf("the owable indexes %s stand on the database, though %s=1 drops each from every template", strings.Join(names, ", "), WithoutOwableIndexesEnv)
}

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

// SessionUseStatementsForTest returns what RecordSessionUse sends of a session that it knows: the limits of its
// transaction, the look for the session and the record. The session is the first argument of the last two.
func SessionUseStatementsForTest() (limit, known, record string) {
	return limitSessionUse, sessionKnown, recordSessionUse
}
