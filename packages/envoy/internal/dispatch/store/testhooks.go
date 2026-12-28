package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
)

const LargeArgumentBytesForTest = largeArgumentBytes

var statementTracer pgx.QueryTracer

// TraceStatementsForTest gives tracer every statement of each store that is opened after this call, of the pools beside it
// too. A test process calls it once, before it runs the server.
func TraceStatementsForTest(tracer pgx.QueryTracer) { statementTracer = tracer }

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

// KeyedTablesForTest lists the tables of RowSecurityClasses whose rows store protection keys. A partition's rows are
// its partitioned table's.
func KeyedTablesForTest() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(RowSecurityClasses)), func(name string) bool {
		table := RowSecurityClasses[name]
		return !table.installed() || table.TargetOnly
	})
}

// EventKeyFunctionsForTest names the functions that give a request the ids of the events its policy admits.
func EventKeyFunctionsForTest() []string {
	names := make([]string, len(eventKeyReads))
	for index, read := range eventKeyReads {
		names[index] = read.function
	}
	return names
}

// MisKeyedRowsForTest describes the rows of tables that hold other keys than their sources give them, or no complete
// key: how many a table has, and at most five of them with the keys that their sources give.
func (s *Store) MisKeyedRowsForTest(ctx context.Context, tables ...string) ([]string, error) {
	var found []string
	var batch pgx.Batch
	for _, table := range tables {
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
		if err != nil {
			return nil, err
		}
		if metadata.ExpectedKeys == "" || metadata.Complete == "" || len(metadata.Columns) == 0 {
			return nil, fmt.Errorf("the metadata of %s names no key, or no rule for one", table)
		}
		columns := make([]string, len(metadata.Columns))
		for index, column := range metadata.Columns {
			columns[index] = column.Name
		}
		relation := pgx.Identifier{"public", table}.Sanitize()
		batch.Queue(`select count(*) over (), (`+metadata.Complete+`) is true, (
				select jsonb_object_agg(held.key, held.value)::text from jsonb_each(to_jsonb(t)) held
				where held.key = any($1::text[]) or held.key in (
					select a.attname::text from pg_index i join pg_attribute a on a.attrelid = i.indrelid and a.attnum = any(i.indkey)
					where i.indrelid = '`+relation+`'::regclass and i.indisprimary)
			), coalesce((select to_jsonb(k)::text from (`+metadata.ExpectedKeys+`) k), 'no keys')
			from `+relation+` t where `+rowSecurityExpectedKeyDifferenceSQL(metadata)+` or (`+metadata.Complete+`) is not true limit 5`, columns).Query(func(rows pgx.Rows) error {
			var total int
			var complete bool
			var held, given string
			var shown []string
			if _, err := pgx.ForEachRow(rows, []any{&total, &complete, &held, &given}, func() error {
				shown = append(shown, fmt.Sprintf("%s (complete=%t), where its sources give %s", held, complete, given))
				return nil
			}); err != nil {
				return fmt.Errorf("check the keys of %s: %w", table, err)
			}
			if total != 0 {
				found = append(found, fmt.Sprintf("%s holds %d rows with other keys than their sources give them, or without a complete key: %s", table, total, strings.Join(shown, "; ")))
			}
			return nil
		})
	}
	if err := s.Pool.SendBatch(ctx, &batch).Close(); err != nil {
		return nil, err
	}
	return found, nil
}

func rowSecurityExpectedKeyDifferenceSQL(metadata RowSecurityMetadata) string {
	stored := make([]string, len(metadata.Columns))
	expected := make([]string, len(metadata.Columns))
	for index, column := range metadata.Columns {
		stored[index] = "t." + pgx.Identifier{column.Name}.Sanitize()
		expected[index] = "k." + pgx.Identifier{"key_" + column.Name}.Sanitize()
	}
	return "row(" + strings.Join(stored, ", ") + ") is distinct from (select row(" + strings.Join(expected, ", ") + ") from (" + metadata.ExpectedKeys + ") k)"
}

// WithoutInsertStepForTest is the statement that makes the inserts of a table pass no keys on, as a control.
func WithoutInsertStepForTest(table string) string {
	return `create or replace trigger zz_row_security_propagate after update on public.` + table + ` for each row
		execute function public.` + table + `_row_security_propagate()`
}

// RequestViewerStateForTest is what the database held for one request operation: the role it ran
// as and the viewer its settings carried. SQL is the caller's statement, or a transaction's begin.
type RequestViewerStateForTest struct {
	SQL     string
	Role    string
	Viewer  Viewer
	Queryer Queryer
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
	state.Queryer = q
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
