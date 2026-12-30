//go:build testhooks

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

func observeViewedBatch(ctx context.Context, sql string) ([]*pgx.QueuedQuery, func(pgx.BatchResults) error) {
	observe := requestViewerObserverOf(ctx)
	if observe == nil {
		return nil, func(pgx.BatchResults) error { return nil }
	}
	return []*pgx.QueuedQuery{{SQL: requestViewerStateSQL}}, func(results pgx.BatchResults) error {
		state, err := scanRequestViewerState(results.QueryRow(), sql)
		if err != nil {
			return err
		}
		observe(ctx, state)
		return nil
	}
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

// KeyedTablesForTest lists the tables of RowSecurityClasses whose rows store protection keys. A partition's rows are
// its partitioned table's.
func KeyedTablesForTest() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(RowSecurityClasses)), func(name string) bool {
		table := RowSecurityClasses[name]
		return !table.installed() || table.TargetOnly
	})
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

const apartFromItemSQL = `
	with named (source, repo, number, head_sha, head_ref, read_via) as (
		select 'pull_request_heads', regexp_replace(lower(h.repo), '\.git$', ''), h.number, lower(h.head_sha), coalesce(h.head_ref, ''), regexp_replace(lower(coalesce(h.read_via, '')), '\.git$', '')
		from pull_request_heads h where h.head_sha <> ''
		union all
		select 'pull_request_former_heads', regexp_replace(lower(f.repo), '\.git$', ''), f.number, lower(f.head_sha), null, null from pull_request_former_heads f where f.head_sha <> ''
	), apart as (
		select format('the item of %s#%s holds no commit %s, which %s names', n.repo, n.number, n.head_sha, n.source) as said, n.repo, n.number from named n
		where n.repo <> '' and n.number > 0 and not exists (select from pull_request_item_heads i where i.repo = n.repo and i.number = n.number and i.head_sha = n.head_sha
			and i.head_ref = coalesce(n.head_ref, i.head_ref) and i.read_via = coalesce(n.read_via, i.read_via))
		union all
		select format('the item of %s#%s holds the claims %s, and its sources give %s', i.repo, i.number, held.claims, given.claims), i.repo, i.number from pull_request_items i
		cross join lateral pull_request_item_claims(i.repo, i.number) c
		cross join lateral (select concat_ws(' ', i.item_claim_issue_keys, i.item_claims_unread, i.item_own_claimed, i.item_words_unread) as claims) held
		cross join lateral (select concat_ws(' ', c.issue_keys, c.unread, c.own_claimed, c.words_unread) as claims) given
		where held.claims <> given.claims
	)
	select said from apart where not exists (select from pull_request_item_claim_marks m where m.repo = apart.repo and m.number = apart.number) order by said limit 5`

// ItemsApartFromTheirSourcesForTest describes at most five commits and claims that no item holds and that no mark owes it.
func (s *Store) ItemsApartFromTheirSourcesForTest(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, apartFromItemSQL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
