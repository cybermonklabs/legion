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

// apartFromItemSQL finds each commit and claim that a source of a pull request stores now and its item does not hold. A mark
// says that a settlement still owes it. A row about the pull request takes its keys from the item alone, so beside such a gap
// it holds just what a fresh stamp gives it, and holds it wrongly.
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
