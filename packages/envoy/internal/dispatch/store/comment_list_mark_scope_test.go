package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type scopeMark struct {
	issue, document, comment string
}

type scopeOwner struct {
	issue, document string
}

func scopeCommentID(n int) string {
	return fmt.Sprintf("10000000-0000-4000-8000-%012d", n)
}

func scopeDocumentID(n int) string {
	return fmt.Sprintf("20000000-0000-4000-8000-%012d", n)
}

func scopeIssueMark(issue string, n int) scopeMark {
	return scopeMark{issue: issue, comment: scopeCommentID(n)}
}

func scopeDocumentMark(document, n int) scopeMark {
	return scopeMark{document: scopeDocumentID(document), comment: scopeCommentID(n)}
}

func seedScopeMarkOwners(t *testing.T, database *Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('SCOPE', 'Scope marks', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('SCOPE-1', 'SCOPE', 1, 'First owner', '{"kind":"user","id":"alice"}', 'A'),
			('SCOPE-2', 'SCOPE', 2, 'Second owner', '{"kind":"user","id":"alice"}', 'B'),
			('SCOPE-3', 'SCOPE', 3, 'Unrelated owner', '{"kind":"user","id":"alice"}', 'C');
		insert into artifacts (id, project_key, slug, name, kind, created_by) values
			('20000000-0000-4000-8000-000000000001', 'SCOPE', 'first', 'first.md', 'doc', '{"kind":"user","id":"alice"}'),
			('20000000-0000-4000-8000-000000000002', 'SCOPE', 'second', 'second.md', 'doc', '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed scope owners: %v", err)
	}
}

func seedScopeMarkGraph(t *testing.T, database *Store) {
	t.Helper()
	seedScopeMarkOwners(t, database)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, artifact_id, author, body, reply_to, replies_to_block)
		select id::uuid, issue_key, artifact_id::uuid, '{"kind":"user","id":"alice"}'::jsonb,
		       'Scope fixture.', reply_to::uuid, replies_to_block
		from (values
			('10000000-0000-4000-8000-000000000001', 'SCOPE-2', null, '10000000-0000-4000-8000-000000000005', null),
			('10000000-0000-4000-8000-000000000002', null, '20000000-0000-4000-8000-000000000002', '10000000-0000-4000-8000-000000000001', null),
			('10000000-0000-4000-8000-000000000003', 'SCOPE-1', null, null, 'comment/10000000-0000-4000-8000-000000000002#b1'),
			('10000000-0000-4000-8000-000000000004', null, '20000000-0000-4000-8000-000000000001', '10000000-0000-4000-8000-000000000003', 'comment/10000000-0000-4000-8000-000000000001#b1'),
			('10000000-0000-4000-8000-000000000005', 'SCOPE-2', null, null, 'comment/10000000-0000-4000-8000-000000000004#b1'),
			('10000000-0000-4000-8000-000000000006', null, '20000000-0000-4000-8000-000000000001', '10000000-0000-4000-8000-000000000001', 'comment/10000000-0000-4000-8000-000000000001#b1'),
			('10000000-0000-4000-8000-000000000007', 'SCOPE-1', null, null, null),
			('10000000-0000-4000-8000-000000000008', 'SCOPE-2', null, '10000000-0000-4000-8000-000000000007', null),
			('10000000-0000-4000-8000-000000000009', null, '20000000-0000-4000-8000-000000000002', null, 'comment/10000000-0000-4000-8000-000000000008#b1'),
			('10000000-0000-4000-8000-000000000010', 'SCOPE-3', null, null, 'comment/not-a-uuid#b1')
		) as fixture(id, issue_key, artifact_id, reply_to, replies_to_block);
	`); err != nil {
		t.Fatalf("seed mixed-owner reply and quote graph: %v", err)
	}
}

func scopeCycleMarks() []scopeMark {
	return []scopeMark{
		scopeIssueMark("SCOPE-1", 3),
		scopeIssueMark("SCOPE-2", 1),
		scopeIssueMark("SCOPE-2", 5),
		scopeDocumentMark(1, 4),
		scopeDocumentMark(1, 6),
		scopeDocumentMark(2, 2),
	}
}

func scopeWatermarks(t *testing.T, database *Store) map[scopeOwner]int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select coalesce(issue_key, ''), coalesce(artifact_id::text, ''), seq
		from public.comment_watermarks`)
	if err != nil {
		t.Fatalf("read committed watermarks: %v", err)
	}
	defer rows.Close()
	marks := map[scopeOwner]int64{}
	for rows.Next() {
		var owner scopeOwner
		var seq int64
		if err := rows.Scan(&owner.issue, &owner.document, &seq); err != nil {
			t.Fatalf("read watermark: %v", err)
		}
		marks[owner] = seq
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read committed watermarks: %v", err)
	}
	return marks
}

func requireScopePublished(t *testing.T, database *Store, before map[scopeOwner]int64, want []scopeMark) {
	t.Helper()
	after := scopeWatermarks(t, database)
	rows, err := database.Pool.Query(context.Background(), `
		select coalesce(issue_key, ''), coalesce(artifact_id::text, ''), comment_id::text, seq
		from public.comment_list_marks order by issue_key, artifact_id, comment_id`)
	if err != nil {
		t.Fatalf("read committed comment marks: %v", err)
	}
	defer rows.Close()
	var got []scopeMark
	for rows.Next() {
		var mark scopeMark
		var seq int64
		if err := rows.Scan(&mark.issue, &mark.document, &mark.comment, &seq); err != nil {
			t.Fatalf("read comment mark: %v", err)
		}
		owner := scopeOwner{mark.issue, mark.document}
		if seq > after[owner] {
			t.Errorf("mark %+v has seq %d past its committed watermark %d", mark, seq, after[owner])
		}
		if seq > before[owner] {
			got = append(got, mark)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read committed comment marks: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("committed marks past the preceding watermarks = %+v; want %+v", got, want)
	}
	changed := map[scopeOwner]bool{}
	for _, mark := range want {
		changed[scopeOwner{mark.issue, mark.document}] = true
	}
	for owner := range changed {
		if after[owner] <= before[owner] {
			t.Errorf("owner %+v watermark = %d, want past %d", owner, after[owner], before[owner])
		}
	}
	for owner, seq := range after {
		if !changed[owner] && seq != before[owner] {
			t.Errorf("unreached owner %+v watermark moved from %d to %d", owner, before[owner], seq)
		}
	}
}

func requireScopeCalls(t *testing.T, database *Store, seeds any, want []scopeMark) float64 {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		create temporary table scope_mark_calls (position bigint generated always as identity, issue_key text, artifact_id uuid, comment_id uuid) on commit drop;
		create or replace function public.comment_list_mark(mark_issue_key text, mark_artifact_id uuid, mark_comment_id uuid) returns void
		language plpgsql as $$
		begin
			insert into pg_temp.scope_mark_calls (issue_key, artifact_id, comment_id)
			values (mark_issue_key, mark_artifact_id, mark_comment_id);
		end $$;
	`); err != nil {
		t.Fatalf("install transactional mark-call recorder: %v", err)
	}
	if _, err := tx.Exec(ctx, `select public.comment_list_mark_scope($1::text[]::uuid[])`, seeds); err != nil {
		t.Fatalf("mark scope with recorded calls: %v", err)
	}
	// The first call's recorded calls, before any explained call clears the recorder.
	requireRecordedScopeCalls(t, ctx, tx, "the first call", want)
	// Three explained calls of one measurement, each after the recorder is cleared, all three in
	// this transaction, as measureScopeMarkBuffers takes them. Each call's own calls are read
	// before the next clears the recorder, so a fault in one call alone cannot hide behind the
	// calls of another. The reading is the first explained call, the call this check measured
	// before a measurement took three.
	return settledScopeBuffers(t, "scope read with local call recording", func() ([]float64, float64) {
		var calls []float64
		for index := range 3 {
			if _, err := tx.Exec(ctx, `delete from pg_temp.scope_mark_calls`); err != nil {
				t.Fatalf("clear the recorded scope calls: %v", err)
			}
			var raw []byte
			if err := tx.QueryRow(ctx, `explain (analyze, buffers, format json) select public.comment_list_mark_scope($1::text[]::uuid[])`, seeds).Scan(&raw); err != nil {
				t.Fatalf("explain the recursive scope read with local call recording: %v", err)
			}
			requireRecordedScopeCalls(t, ctx, tx, scopeExplainedCallNames[index], want)
			top := explaintest.Nodes(t, explaintest.OnePlan(t, raw))[0]
			calls = append(calls, top.SharedHitBlocks+top.SharedReadBlocks)
		}
		return calls, calls[0]
	})
}

// requireRecordedScopeCalls fails unless the calls the transaction's recorder holds, in call
// order, are want.
func requireRecordedScopeCalls(t *testing.T, ctx context.Context, tx pgx.Tx, which string, want []scopeMark) {
	t.Helper()
	rows, err := tx.Query(ctx, `select coalesce(issue_key, ''), coalesce(artifact_id::text, ''), comment_id::text from pg_temp.scope_mark_calls order by position`)
	if err != nil {
		t.Fatalf("read ordered mark calls: %v", err)
	}
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (scopeMark, error) {
		var mark scopeMark
		err := row.Scan(&mark.issue, &mark.document, &mark.comment)
		return mark, err
	})
	if err != nil {
		t.Fatalf("read ordered mark calls: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("comment_list_mark calls of %s = %+v; want %+v in (issue_key, artifact_id, id) order", which, got, want)
	}
}

func TestCommentListMarkScopeUsesEachReachedCommentsOwner(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, latestVersion)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedScopeMarkGraph(t, database)
	ctx := context.Background()
	for _, row := range []struct {
		name  string
		seeds any
		want  []scopeMark
	}{
		{name: "null seeds"},
		{name: "empty seeds", seeds: []string{}},
		{name: "missing seed", seeds: []string{scopeCommentID(99)}},
		{name: "null seed element", seeds: []*string{nil}},
		{name: "mixed cycle", seeds: []string{scopeCommentID(1)}, want: scopeCycleMarks()},
		{name: "duplicate seeds and paths", seeds: []string{scopeCommentID(4), scopeCommentID(1), scopeCommentID(1), scopeCommentID(99)}, want: scopeCycleMarks()},
		{name: "descendants but not ancestors", seeds: []string{scopeCommentID(8)}, want: []scopeMark{scopeIssueMark("SCOPE-2", 8), scopeDocumentMark(2, 9)}},
		{name: "document seed", seeds: []string{scopeCommentID(9)}, want: []scopeMark{scopeDocumentMark(2, 9)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := scopeWatermarks(t, database)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `select public.comment_list_mark_scope($1::text[]::uuid[])`, row.seeds); err != nil {
				t.Fatalf("mark scope: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit scope marks: %v", err)
			}
			requireScopePublished(t, database, before, row.want)
			requireScopeCalls(t, database, row.seeds, row.want)
		})
	}
}

func TestCommentListMarkScopeDeferredWritesUseFinalOwnersAndEdges(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, latestVersion)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedScopeMarkOwners(t, database)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body, reply_to, replies_to_block)
		select id::uuid, issue_key, '{"kind":"user","id":"alice"}'::jsonb, 'Deferred fixture.', reply_to::uuid, replies_to_block
		from (values
			('10000000-0000-4000-8000-000000000001', 'SCOPE-1', null, null),
			('10000000-0000-4000-8000-000000000002', 'SCOPE-2', '10000000-0000-4000-8000-000000000001', null),
			('10000000-0000-4000-8000-000000000003', 'SCOPE-1', '10000000-0000-4000-8000-000000000002', null),
			('10000000-0000-4000-8000-000000000004', 'SCOPE-2', null, 'comment/10000000-0000-4000-8000-000000000001#b1'),
			('10000000-0000-4000-8000-000000000005', 'SCOPE-3', '10000000-0000-4000-8000-000000000004', null),
			('10000000-0000-4000-8000-000000000006', 'SCOPE-3', null, null)
		) as fixture(id, issue_key, reply_to, replies_to_block);
	`); err != nil {
		t.Fatalf("seed deferred graph with real triggers: %v", err)
	}
	before := scopeWatermarks(t, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		`update comments set issue_key = 'SCOPE-1' where id = '10000000-0000-4000-8000-000000000002'`,
		`update comments set issue_key = null, artifact_id = '20000000-0000-4000-8000-000000000001' where id = '10000000-0000-4000-8000-000000000002'`,
		`update comments set replies_to_block = 'comment/10000000-0000-4000-8000-000000000006#b1' where id = '10000000-0000-4000-8000-000000000004'`,
		`update comments set replies_to_block = 'comment/10000000-0000-4000-8000-000000000003#b1' where id = '10000000-0000-4000-8000-000000000004'`,
		`select by_hand.follow_rows()`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("edit owner or edge before deferred marking: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit repeated owner and edge edits: %v", err)
	}
	requireScopePublished(t, database, before, []scopeMark{
		scopeIssueMark("SCOPE-1", 2),
		scopeIssueMark("SCOPE-1", 3),
		scopeIssueMark("SCOPE-2", 2),
		scopeIssueMark("SCOPE-2", 4),
		scopeIssueMark("SCOPE-3", 5),
		scopeDocumentMark(1, 2),
	})
}

func growScopeUnrelatedComments(t *testing.T, exec func(context.Context, string, ...any) (pgconn.CommandTag, error), first, last int) {
	t.Helper()
	for start := first; start <= last; start += 128 {
		end := min(start+127, last)
		if _, err := exec(t.Context(), `
			insert into comments (id, issue_key, author, body, reply_to, replies_to_block)
			select ('30000000-0000-4000-8000-' || lpad(g::text, 12, '0'))::uuid, 'SCOPE-3',
			       '{"kind":"user","id":"alice"}'::jsonb, repeat('unrelated ', 100),
			       case when g % 2 = 0 then ('30000000-0000-4000-8000-' || lpad((g - 1)::text, 12, '0'))::uuid end,
			       case when g % 2 = 0 then 'comment/30000000-0000-4000-8000-' || lpad((g - 1)::text, 12, '0') || '#b1' end
			from generate_series($1::integer, $2::integer) g`, start, end); err != nil {
			t.Fatalf("grow unrelated comments from %d to %d: %v", start-1, end, err)
		}
	}
}

// scopeExplainedCallNames name the explained calls of one measurement in a failure.
var scopeExplainedCallNames = [3]string{"the first explained call", "the second explained call", "the third explained call"}

// scopeBufferSlack is how far apart the calls of one measurement may read and still be one
// reading of the same work. Clean calls of the local replay spread by at most 12 buffers
// (177/179/185, 189/201); the growth this test bounds is +64.
const scopeBufferSlack = 32

// scopeBufferMeasurements is how many measurements of three calls a reading takes before the
// test reports that it cannot read the function.
const scopeBufferMeasurements = 5

// settledMeasurement takes measurements of three calls until one measurement's calls agree
// within scopeBufferSlack, and returns that measurement's measured call: the one call this test
// reads a number from, not the least of the three. The least of the three would accept a reading
// that the measured call fails, as calls of 230, 230 and 260 agree within the slack while only
// 260 crosses a bound of 241.
//
// A call reads hundreds of catalog buffers more when its backend first takes in another session's
// catalog change: a VACUUM or ANALYZE of a table the call writes, or the reset of every cache
// that an overflow of the server's shared invalidation queue forces, as other tests' migrations
// on the same server do. Each reset's rebuild is paid by one call, so a reset makes the calls of
// a measurement disagree: a local replay of one induced reset read 1173, 767 and 189 where the
// same calls with no reset read 189, 189 and 189. A measurement whose calls disagree is taken
// again, because the disagreement says the reading would be of a rebuild and not of the function.
//
// A function that reads more in some calls alone disagrees in every measurement, so it is never
// taken as a reading: the caller fails with every call it read. Its controls are plant A of this
// change and TestCommentListMarkScopeSettledMeasurementsReadTheMeasuredCall.
func settledMeasurement(measure func() (calls []float64, measured float64), measurements int) (float64, [][]float64, bool) {
	var taken [][]float64
	for range measurements {
		calls, measured := measure()
		taken = append(taken, calls)
		if scopeCallsAgree(calls) {
			return measured, taken, true
		}
	}
	return 0, taken, false
}

func scopeCallsAgree(calls []float64) bool {
	return slices.Max(calls)-slices.Min(calls) <= scopeBufferSlack
}

func settledScopeBuffersInStep(t *testing.T, small, large *Store) (before, after float64) {
	t.Helper()
	measureSmall, measureLarge := scopeMarkMeasurement(t, small), scopeMarkMeasurement(t, large)
	var taken [][2][]float64
	for range scopeBufferMeasurements {
		smallCalls, before := measureSmall()
		largeCalls, after := measureLarge()
		taken = append(taken, [2][]float64{smallCalls, largeCalls})
		if scopeCallsAgree(smallCalls) && scopeCallsAgree(largeCalls) {
			t.Logf("production scope function: the measurement in step that agreed read %v among few and %v among many unrelated comments, after %d that did not", smallCalls, largeCalls, len(taken)-1)
			return before, after
		}
	}
	t.Fatalf("the production scope function read %v in %d measurements in step, three calls among few and three among many unrelated comments, and in none did both agree within %d shared buffers", taken, scopeBufferMeasurements, scopeBufferSlack)
	return 0, 0
}

// settledScopeBuffers is settledMeasurement with this test's slack and count, which fails the
// test when no measurement's calls agree.
func settledScopeBuffers(t testing.TB, what string, measure func() (calls []float64, measured float64)) float64 {
	t.Helper()
	measured, taken, settled := settledMeasurement(measure, scopeBufferMeasurements)
	if !settled {
		t.Fatalf("%s read %v in %d measurements of three calls, and no measurement's calls agreed within %d shared buffers; want one measurement of calls that agree, so the reading is of the function and not of a catalog cache rebuild", what, taken, scopeBufferMeasurements, scopeBufferSlack)
	}
	t.Logf("%s: three calls of the measurement that agreed %v, and the measured call read %.0f", what, taken[len(taken)-1], measured)
	return measured
}

// measureScopeMarkBuffers counts the shared buffers one call of the production scope function
// reads once its connection's caches hold what the call needs: the committed call of a
// measurement whose three calls agree (settledScopeBuffers), after a warm-up. The three calls run
// the same statement with the same seeds on one connection over the same rows, as the first two
// roll back, so a function whose reads grow with unrelated comments reads them in each call. The
// last call commits, so its marks are published and read back (requireScopePublished), and it is
// the call this test reads its number from, as it was before a measurement took three.
func measureScopeMarkBuffers(t *testing.T, database *Store) float64 {
	t.Helper()
	return settledScopeBuffers(t, "production scope function", scopeMarkMeasurement(t, database))
}

func scopeMarkMeasurement(t *testing.T, database *Store) func() ([]float64, float64) {
	t.Helper()
	ctx := context.Background()
	connection := connectForTest(t, ctx, database)
	seeds := []string{scopeCommentID(1)}
	const statement = `select public.comment_list_mark_scope($1::text[]::uuid[])`
	explaintest.AnalyzedPlanUnder(t, ctx, connection, statement, nil, seeds)
	return func() ([]float64, float64) {
		t.Helper()
		var calls []float64
		for range 2 {
			top := explaintest.Nodes(t, explaintest.AnalyzedPlanUnder(t, ctx, connection, statement, nil, seeds))[0]
			calls = append(calls, top.SharedHitBlocks+top.SharedReadBlocks)
		}
		before := scopeWatermarks(t, database)
		tx, err := connection.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+statement, seeds).Scan(&raw); err != nil {
			t.Fatalf("explain the production scope function: %v", err)
		}
		top := explaintest.Nodes(t, explaintest.OnePlan(t, raw))[0]
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the measured scope marks: %v", err)
		}
		requireScopePublished(t, database, before, scopeCycleMarks())
		committed := top.SharedHitBlocks + top.SharedReadBlocks
		return append(calls, committed), committed
	}
}

func TestCommentListMarkScopeBufferObservationsRejectMissingMeasurements(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		before, after float64
		present       bool
	}{
		{name: "positive measurements", before: 1, after: 1, present: true},
		{name: "positive measurements at growth bound", before: 1, after: 65, present: true},
		{name: "missing before", after: 1},
		{name: "missing after", before: 1},
		{name: "missing both"},
		{name: "negative before", before: -1, after: 1},
		{name: "negative after", before: 1, after: -1},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireScopeBufferGrowth(t, row.name, row.before, row.after)
			if row.present {
				requireScopeBufferObservations(t, row.name, row.before, row.after)
				return
			}
			explaintest.RequireControlFails(t, "scope buffer observations", row.name,
				"positive buffer measurements from missing ones", nil,
				func(tb testing.TB) {
					requireScopeBufferObservations(tb, row.name, row.before, row.after)
				})
		})
	}
}

func requireScopeBufferObservations(t testing.TB, name string, before, after float64) {
	t.Helper()
	if before <= 0 || after <= 0 {
		t.Errorf("%s counted %.0f shared buffers before growth and %.0f after; want positive measurements for both", name, before, after)
	}
}

func requireScopeBufferGrowth(t testing.TB, name string, before, after float64) {
	t.Helper()
	const slack = 64
	if after > before+slack {
		t.Errorf("%s shared hit+read buffers grew from %.0f to %.0f with the same six reached comments; want at most %.0f (+%d)", name, before, after, before+slack, slack)
	}
}

// TestCommentListMarkScopeSettledMeasurementsReadTheMeasuredCall checks the rule that turns three
// calls into a reading, with measurements a server cannot be made to produce on demand: calls
// that straddle the growth bound, a catalog reset in one call, and calls that never agree.
func TestCommentListMarkScopeSettledMeasurementsReadTheMeasuredCall(t *testing.T) {
	t.Parallel()
	const before = 177
	for _, row := range []struct {
		name            string
		groups          [][]float64
		measured        float64
		settles         bool
		crossesTheBound bool
	}{
		{name: "three calls that agree read their measured call", groups: [][]float64{{189, 189, 189}}, measured: 189, settles: true},
		{name: "the measured call crosses the bound while the three agree", groups: [][]float64{{230, 230, 260}}, measured: 260, settles: true, crossesTheBound: true},
		{name: "a reset in one call is measured again", groups: [][]float64{{1173, 767, 189}, {189, 189, 189}}, measured: 189, settles: true},
		{name: "calls that never agree are no reading", groups: [][]float64{{410, 178, 383}, {172, 404, 178}, {379, 178, 384}, {173, 383, 178}, {378, 178, 383}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			group := 0
			measured, taken, settled := settledMeasurement(func() ([]float64, float64) {
				calls := row.groups[min(group, len(row.groups)-1)]
				group++
				return calls, calls[len(calls)-1]
			}, scopeBufferMeasurements)
			if settled != row.settles {
				t.Fatalf("%s settled %v in %d measurements %v; want settled %v", row.name, settled, len(taken), taken, row.settles)
			}
			if !settled {
				if len(taken) != scopeBufferMeasurements {
					t.Errorf("%s took %d measurements before it gave up; want %d", row.name, len(taken), scopeBufferMeasurements)
				}
				return
			}
			if measured != row.measured {
				t.Errorf("%s read %.0f from the measurement that agreed; want %.0f, its measured call", row.name, measured, row.measured)
			}
			if len(taken) != len(row.groups) {
				t.Errorf("%s took %d measurements; want %d", row.name, len(taken), len(row.groups))
			}
			if !row.crossesTheBound {
				requireScopeBufferGrowth(t, row.name, before, measured)
				return
			}
			explaintest.RequireControlFails(t, "the mark-scope growth bound", row.name,
				"a measured call above the bound among calls whose least is under it", nil,
				func(tb testing.TB) { requireScopeBufferGrowth(tb, row.name, before, measured) })
			// The least of the same three calls passes the bound. That is why the reading is the
			// measured call: 230 - 177 is under +64 where 260 - 177 is not.
			requireScopeBufferGrowth(t, row.name+", the least of the three calls", before, slices.Min(row.groups[0]))
		})
	}
}

func scopeCasePhase(t *testing.T, rows int, phase string, started time.Time) {
	t.Helper()
	t.Logf("scope-case-phase rows=%d phase=%s ns=%d", rows, phase, time.Since(started).Nanoseconds())
}

func scopePhaseTimer(t *testing.T, rows int) func(string) {
	started := time.Now()
	return func(phase string) {
		t.Helper()
		scopeCasePhase(t, rows, phase, started)
		started = time.Now()
	}
}

func scopeDatabaseAmong(t *testing.T, unrelated int) *Store {
	t.Helper()
	started := time.Now()
	defer func() { scopeCasePhase(t, unrelated, "fixture-total", started) }()
	mark := scopePhaseTimer(t, unrelated)
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	mark("open-copy")
	reader, err := connectForTest(t, ctx, database).BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("take the snapshot that keeps replaced rows readable: %v", err)
	}
	mark("snapshot")
	facts.LoadHandWrittenRows(t, database.Pool)
	mark("handwritten-facts")
	seedScopeMarkGraph(t, database)
	mark("scope-graph")
	if _, err := database.Pool.Exec(ctx, `alter table comments set (autovacuum_enabled = off, toast.autovacuum_enabled = off)`); err != nil {
		t.Fatal(err)
	}
	mark("disable-autovacuum")
	config := database.Pool.Config().ConnConfig
	config.RuntimeParams[searchWriteStampsSetting] = "off"
	config.RuntimeParams["track_functions"] = "pl"
	config.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
	seed, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("connect to seed unrelated comments: %v", err)
	}
	defer seed.Close(ctx)
	mark("seed-connect")
	growScopeUnrelatedComments(t, seed.Exec, 1, unrelated)
	mark("grow-unrelated")
	var planning string
	if err := seed.QueryRow(ctx, `show plan_cache_mode`).Scan(&planning); err != nil {
		t.Fatalf("read the scope seed connection's planning mode: %v", err)
	}
	if planning != "force_generic_plan" {
		t.Fatalf("scope seed connection has plan_cache_mode %q, want force_generic_plan", planning)
	}
	t.Logf("scope-seed-plan rows=%d mode=%s", unrelated, planning)
	if _, err := seed.Exec(ctx, `select pg_catalog.pg_stat_force_next_flush()`); err != nil {
		t.Fatalf("flush seed function statistics: %v", err)
	}
	var stats string
	if err := seed.QueryRow(ctx, `select coalesce(jsonb_agg(to_jsonb(f) order by f.self_time desc), '[]'::jsonb)::text
		from pg_catalog.pg_stat_user_functions f where f.schemaname = 'public' and f.calls > 0`).Scan(&stats); err != nil {
		t.Fatalf("read seed function statistics: %v", err)
	}
	t.Logf("scope-seed-functions rows=%d stats=%s", unrelated, stats)
	return database
}

// TestCommentListMarkScopeBuffersIgnoreUnrelatedComments: the scope function reads as much among many
// unrelated comments as among few. Each comment and each mark replaces rows, and PostgreSQL keeps a
// replaced row while an older transaction of the server may read it. So each database has a reader of
// its own that is older than all its rows and stays open. Without it, a transaction of another test
// could keep the replaced rows of one database and not those of the other.
func TestCommentListMarkScopeBuffersIgnoreUnrelatedComments(t *testing.T) {
	t.Parallel()
	bodyStarted := time.Now()
	var cleanupStarted time.Time
	t.Cleanup(func() { scopeCasePhase(t, 0, "cleanup", cleanupStarted) })
	defer func() {
		scopeCasePhase(t, 0, "body", bodyStarted)
		cleanupStarted = time.Now()
	}()
	mark := scopePhaseTimer(t, 0)
	small, large := scopeDatabaseAmong(t, 1024), scopeDatabaseAmong(t, 8192)
	mark("fixtures")
	before, after := settledScopeBuffersInStep(t, small, large)
	mark("production-read")
	requireScopeBufferObservations(t, "production scope function", before, after)
	requireScopeBufferGrowth(t, "production scope function", before, after)
	seeds := []string{scopeCommentID(1)}
	beforeRead, afterRead := requireScopeCalls(t, small, seeds, scopeCycleMarks()), requireScopeCalls(t, large, seeds, scopeCycleMarks())
	mark("recorded-reads")
	requireScopeBufferObservations(t, "scope read with local call recording", beforeRead, afterRead)
	requireScopeBufferGrowth(t, "scope read with local call recording", beforeRead, afterRead)
	t.Logf("same six reached comments; 1024 and 8192 unrelated comments, each in its own database; production shared hit+read buffers %.0f and %.0f; scope read with local recorder %.0f and %.0f; each growth bound +64", before, after, beforeRead, afterRead)
}
