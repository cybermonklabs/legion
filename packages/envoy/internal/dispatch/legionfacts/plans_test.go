package legionfacts

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestReadClosedInReadsTheClosedFactsIndex: ReadClosedIn's statement, as it sends it (wideSelect
// and closedInWhere), reads one project's issues closed in a window through issue_facts_closed
// (migration 20261117100000) and never scans issue_facts, on an analyzed store of five projects of
// 4,000 stored facts each, nine in ten closed, one a day back over a year: enough rows that the
// planner prices a scan of the whole table above the index read. It is planned with the values
// and as the generic plan pgx's cached statement settles on, and its answer is the issues the
// seed closed in the window, written out from the seed's own rule.
func TestReadClosedInReadsTheClosedFactsIndex(t *testing.T) {
	ctx := t.Context()
	pool := factsDatabase(t)
	now := time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `
		insert into issue_facts (project_key, issue_key, opened_at, closed_at)
		select project, project || '-' || n, $1::timestamptz - make_interval(days => n % 365 + 10),
		       case when n % 10 <> 0 then $1::timestamptz - make_interval(days => n % 365) end
		from unnest(array['FA', 'FB', 'FC', 'FD', 'FE']) as project, generate_series(1, 4000) as n
		order by n % 365 desc, project
	`, now); err != nil {
		t.Fatalf("seed the facts: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze issue_facts`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	from := now.AddDate(0, 0, -28)
	closed, err := ReadClosedIn(ctx, pool, "FC", from, now, now)
	if err != nil {
		t.Fatalf("ReadClosedIn: %v", err)
	}
	// The seed closes FC-n n % 365 days before now where n % 10 is not 0, and the window holds
	// the closes from 28 days before now up to now, now itself left out.
	want := []string{}
	for n := 1; n <= 4000; n++ {
		if n%10 != 0 && n%365 >= 1 && n%365 <= 28 {
			want = append(want, fmt.Sprintf("FC-%d", n))
		}
	}
	got := []string{}
	for _, row := range closed {
		got = append(got, row.Issue)
	}
	if slices.Sort(got); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Errorf("ReadClosedIn answered %d issues of FC closed in 28 days, want the %d the seed closed there; it missed %v", len(got), len(want), absent(want, setOf(got)))
	}
	var raw []byte
	if err := pool.QueryRow(ctx, "explain (format json) "+wideSelect+closedInWhere, "FC", from, now).Scan(&raw); err != nil {
		t.Fatalf("explain ReadClosedIn: %v", err)
	}
	connection, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plan: %v", err)
	}
	defer connection.Release()
	generic := explaintest.GenericPlan(t, ctx, connection, "closed_in", wideSelect+closedInWhere, []string{"text", "timestamptz", "timestamptz"},
		[]string{"'FC'", "'" + from.Format(time.RFC3339) + "'", "'" + now.Format(time.RFC3339) + "'"})
	requireIndexReads(t, "ReadClosedIn", "issue_facts", "issue_facts_closed",
		map[string]json.RawMessage{"with the values": explaintest.OnePlan(t, raw), "under the generic plan": generic})
	t.Logf("ReadClosedIn answered %d issues of FC closed in 28 days", len(closed))
}

// setOf is keys as a set, which absent reads.
func setOf(keys []string) map[string]bool {
	set := make(map[string]bool, len(keys))
	for _, key := range keys {
		set[key] = true
	}
	return set
}

// requireIndexReads holds the plans of a read, with the values and under the generic plan, to
// reaching relation through index and never scanning it, and logs what each reads.
func requireIndexReads(t *testing.T, read, relation, index string, plans map[string]json.RawMessage) {
	t.Helper()
	for how, plan := range plans {
		if explaintest.SeqScansRelation(t, plan, relation) {
			t.Errorf("%s, %s scans %s sequentially; want %s:\n%s", how, read, relation, index, plan)
		}
		scans := explaintest.IndexScans(t, plan)
		if !slices.ContainsFunc(scans, func(scan explaintest.IndexScan) bool { return scan.Index == index }) {
			t.Errorf("%s, %s reads %v; want %s:\n%s", how, read, scans, index, plan)
		}
		t.Logf("%s, %s reads %v", how, read, scans)
	}
}

// TestTheOtherBuildsRowsReadReadsTheWrittenBuildIndex: the read of the rows another build wrote
// (otherBuildsRowsQuery), which every first page of the build a project's record names makes,
// reaches issue_facts through issue_facts_written_build (migration 20261117100000) and never scans
// the table, on an analyzed store of five projects of 4,000 stored rows each, every project
// recorded under the running build and three rows of one written by another, as a roll's last
// write leaves them.
func TestTheOtherBuildsRowsReadReadsTheWrittenBuildIndex(t *testing.T) {
	ctx := t.Context()
	pool := factsDatabase(t)
	const running = "legion-envoy-running"
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee)
		select project, project, 'alice' from unnest(array['FA', 'FB', 'FC', 'FD', 'FE']) as project;
		insert into issue_facts_computed (project_key, computed_at, computed_rows, computed_build)
		select project, now(), 4000, 'legion-envoy-running' from unnest(array['FA', 'FB', 'FC', 'FD', 'FE']) as project;
		insert into issue_facts (project_key, issue_key, opened_at, written_build)
		select project, project || '-' || n, now() - make_interval(days => n % 365),
		       case when project = 'FC' and n <= 3 then 'legion-envoy-older' else 'legion-envoy-running' end
		from unnest(array['FA', 'FB', 'FC', 'FD', 'FE']) as project, generate_series(1, 4000) as n;
	`); err != nil {
		t.Fatalf("seed the facts: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze issue_facts; analyze issue_facts_computed`); err != nil {
		t.Fatalf("seed the facts: %v", err)
	}
	other, err := otherBuildsRows(ctx, pool, running)
	if err != nil {
		t.Fatalf("otherBuildsRows: %v", err)
	}
	if want := []string{"FC-1", "FC-2", "FC-3"}; len(other) != 1 || !slices.Equal(other["FC"], want) {
		t.Errorf("the rows another build wrote are %v, want %v of FC alone", other, want)
	}
	var raw []byte
	if err := pool.QueryRow(ctx, "explain (format json) "+otherBuildsRowsQuery, running).Scan(&raw); err != nil {
		t.Fatalf("explain otherBuildsRows: %v", err)
	}
	// Only the plan with the values: the generic plan of `written_build < $1 or written_build >
	// $1` knows no value of $1, prices the two ranges as most of the table and scans it, and so
	// costs more than the custom plan, which Postgres's plan_cache_mode = auto then keeps for the
	// cached statement.
	requireIndexReads(t, "the read of the rows another build wrote", "issue_facts", "issue_facts_written_build",
		map[string]json.RawMessage{"with the values": explaintest.OnePlan(t, raw)})
	t.Logf("of 20,000 rows of five projects recorded under the running build, the read answered %v", other)
}

// TestTheOtherBuildsFilingsReadReadsTheWrittenBuildIndex: the read of the filings another build
// wrote (otherBuildsFilingsQuery), which the same pages make, reaches issue_filings through
// issue_filings_written_build (migration 20261117100007) and never scans the table, on an analyzed
// store of five projects of 4,000 filings each, every project recorded under the running build and
// three filings of one written by another.
func TestTheOtherBuildsFilingsReadReadsTheWrittenBuildIndex(t *testing.T) {
	ctx := t.Context()
	pool := factsDatabase(t)
	const running = "legion-envoy-running"
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee)
		select project, project, 'alice' from unnest(array['FA', 'FB', 'FC', 'FD', 'FE']) as project;
		insert into issue_facts_computed (project_key, computed_at, computed_rows, computed_build)
		select project, now(), 4000, 'legion-envoy-running' from unnest(array['FA', 'FB', 'FC', 'FD', 'FE']) as project;
		insert into issue_filings (issue_key, project_key, filed_at, filer_role, class, written_build)
		select project || '-' || n, project, now() - make_interval(hours => n), 'architect', 'out_of_tree',
		       case when project = 'FC' and n <= 3 then 'legion-envoy-older' else 'legion-envoy-running' end
		from unnest(array['FA', 'FB', 'FC', 'FD', 'FE']) as project, generate_series(1, 4000) as n;
	`); err != nil {
		t.Fatalf("seed the filings: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze issue_filings; analyze issue_facts_computed`); err != nil {
		t.Fatalf("seed the filings: %v", err)
	}
	other, err := otherBuildsFilings(ctx, pool, running)
	if err != nil {
		t.Fatalf("otherBuildsFilings: %v", err)
	}
	if want := []string{"FC-1", "FC-2", "FC-3"}; len(other) != 1 || !slices.Equal(other["FC"], want) {
		t.Errorf("the filings another build wrote are %v, want %v of FC alone", other, want)
	}
	var raw []byte
	if err := pool.QueryRow(ctx, "explain (format json) "+otherBuildsFilingsQuery, running).Scan(&raw); err != nil {
		t.Fatalf("explain otherBuildsFilings: %v", err)
	}
	// Only the plan with the values, for the reason the rows' read gives.
	requireIndexReads(t, "the read of the filings another build wrote", "issue_filings", "issue_filings_written_build",
		map[string]json.RawMessage{"with the values": explaintest.OnePlan(t, raw)})
	t.Logf("of 20,000 filings of five projects recorded under the running build, the read answered %v", other)
}

// TestTheBoardsReadReadsItsRowsByKeyAndByRootAlone: the Legion board's two reads of the facts
// answer, joined (Join), the rows of the keys they are given, of every issue of the trees they are
// given and of every open issue of the project, and no other row: ReadOpen the open rows alone,
// whatever the board shows, and ReadShownClosed the closed rows of the keys and the trees alone.
// Every arm of their statements (boardSelect with openWhere and with shownClosedWhere), three that
// share no row keyed on closed_at, reaches issue_facts through an index keyed by its own
// condition: issue_facts_closed (migration 20261117100000) for the open rows, under closed_at IS
// NULL and testing no list on them; issue_facts_root (the same migration) for the closed rows of
// the trees; and the primary key for the closed rows of the keys; never a scan of the table nor a
// read of the project's whole range filtered after it (dispatch://INFRA-2916, k23 and round 15's
// cost design). The open read's statement reads no closed row, and the closed read's no open one.
//
// The store has the shape at which the planner prices a scan of the whole table no dearer than the
// open rows' index range: FC's 12,000 rows are most of it, beside four projects of 500, one row in
// three of each is open, as 4,272 of INFRA's 13,103 were on the build farm, the rows stand in trees
// of ten, and each row's bars has the shape a row Legion wrote holds, so a page holds four rows as
// INFRA's pages hold four or five. It is analyzed. With sequential scans on, the open arm's plan
// here is a Seq Scan of issue_facts with the values, whether the board names cards or none, so the
// plans below hold the reads' transaction (readByIndex) to what keeps that arm on its index. The
// board of FC names 34 cards, 24 of them in the 12 trees it shows and 10 whose stored root is
// another, and a key no row holds; a board that names no card answers the open rows alone.
//
// Every plan is taken in readByIndex's transaction, the one each read runs its statement in, and
// under no setting of the test's own: with the values, as an EXPLAIN that binds them plans the
// statement, for both boards; and as the generic plan the reads run (BoardReadSettings), which
// knows no value of the lists.
func TestTheBoardsReadReadsItsRowsByKeyAndByRootAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := factsDatabase(t)
	if _, err := pool.Exec(ctx, `
		insert into issue_facts (project_key, issue_key, opened_at, closed_at, root_key, tree_depth, bars)
		select project, project || '-' || n, now() - make_interval(days => n % 365 + 1),
		       case when n % 3 <> 0 then now() - make_interval(days => n % 365) end,
		       project || '-' || ((n - 1) / 10 * 10 + 1), case when n % 10 = 1 then 0 else 1 end, shape.bars
		from unnest(array['FA', 'FB', 'FC', 'FD', 'FE']) as project, generate_series(1, 12000) as n,
		     (select jsonb_object_agg(role, jsonb_build_object('hours', 0, 'holds_hours', false, 'segments',
		             jsonb_build_object('idle', 0, 'ci_wait', 0, 'in_a_turn', 0, 'waiting_on_person', 0, 'waiting_on_children', 0)))
		      from unnest(array['architect', 'planner', 'implementer', 'tester', 'reviewer', 'merger', 'no_role']) as role) as shape (bars)
		where n <= case when project = 'FC' then 12000 else 500 end
		order by n, project;
	`); err != nil {
		t.Fatalf("seed the facts: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze issue_facts`); err != nil {
		t.Fatalf("seed the facts: %v", err)
	}
	var roots, keys []string
	// want is every row the two reads answer joined, open the open rows alone, and shown the closed
	// rows of the trees and the keys: a row of FC is open where its number is a multiple of three.
	want, open, shown := map[string]bool{}, map[string]bool{}, map[string]bool{}
	show := func(n int) {
		want[fmt.Sprintf("FC-%d", n)] = true
		if n%3 != 0 {
			shown[fmt.Sprintf("FC-%d", n)] = true
		}
	}
	for tree := range 12 {
		root := 10*tree*3 + 1
		roots = append(roots, fmt.Sprintf("FC-%d", root))
		for n := root; n < root+10; n++ {
			show(n)
		}
		keys = append(keys, fmt.Sprintf("FC-%d", root+tree%10), fmt.Sprintf("FC-%d", root+(tree+5)%10))
	}
	for n := 2001; n <= 2010; n++ {
		keys = append(keys, fmt.Sprintf("FC-%d", n))
		show(n)
	}
	keys = append(keys, "FC-99999")
	for n := 3; n <= 12000; n += 3 {
		want[fmt.Sprintf("FC-%d", n)], open[fmt.Sprintf("FC-%d", n)] = true, true
	}
	at := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	openRows, _, err := ReadOpen(ctx, pool, "FC", at)
	if err != nil {
		t.Fatalf("ReadOpen: %v", err)
	}
	if got, wanted := slices.Sorted(maps.Keys(openRows)), slices.Sorted(maps.Keys(open)); !slices.Equal(got, wanted) {
		t.Errorf("ReadOpen answered %d rows, want the %d open rows; it answered %v and missed %v",
			len(got), len(wanted), absent(got, open), absent(wanted, openRows))
	}
	closedRows, _, err := ReadShownClosed(ctx, pool, "FC", keys, roots, at)
	if err != nil {
		t.Fatalf("ReadShownClosed: %v", err)
	}
	if got, wanted := slices.Sorted(maps.Keys(closedRows)), slices.Sorted(maps.Keys(shown)); !slices.Equal(got, wanted) {
		t.Errorf("ReadShownClosed answered %d rows, want the %d closed rows of the keys and the trees; it answered %v and missed %v",
			len(got), len(wanted), absent(got, shown), absent(wanted, closedRows))
	}
	openCount, closedCount := len(openRows), len(closedRows)
	rows := Join(openRows, closedRows)
	if got, wanted := slices.Sorted(maps.Keys(rows)), slices.Sorted(maps.Keys(want)); !slices.Equal(got, wanted) {
		t.Errorf("the two reads joined answer %d rows, want the %d of the keys, the trees and the open rows; they answered %v and missed %v",
			len(got), len(wanted), absent(got, want), absent(wanted, rows))
	}
	bare, _, err := ReadShownClosed(ctx, pool, "FC", nil, nil, at)
	if err != nil {
		t.Fatalf("ReadShownClosed with no card: %v", err)
	}
	if len(bare) != 0 {
		t.Errorf("ReadShownClosed with no card answered %d rows, want none", len(bare))
	}

	keyedBy := map[string][]struct{ index, cond string }{
		"open":   {{"issue_facts_closed", "closed_at IS NULL"}},
		"closed": {{"issue_facts_pkey", "issue_key"}, {"issue_facts_root", "root_key"}},
	}
	judge := func(tb testing.TB, read, how string, plan json.RawMessage) []explaintest.IndexScan {
		tb.Helper()
		if explaintest.SeqScansRelation(tb, plan, "issue_facts") {
			tb.Errorf("%s, the board's %s read scans issue_facts sequentially:\n%s", how, read, plan)
		}
		if unkeyed := explaintest.ScansWithoutIndexCond(tb, plan); len(unkeyed) > 0 {
			tb.Errorf("%s, the board's %s read reads %v under no index condition:\n%s", how, read, unkeyed, plan)
		}
		scans := explaintest.IndexScans(tb, plan)
		for _, scan := range scans {
			if !slices.ContainsFunc(keyedBy[read], func(keyed struct{ index, cond string }) bool {
				return scan.Index == keyed.index && strings.Contains(scan.Cond, keyed.cond)
			}) {
				tb.Errorf("%s, the board's %s read reads %s under %q; want each arm through its own index under its own condition, %v:\n%s", how, read, scan, scan.Cond, keyedBy[read], plan)
			}
		}
		for _, keyed := range keyedBy[read] {
			if !slices.ContainsFunc(scans, func(scan explaintest.IndexScan) bool { return scan.Index == keyed.index }) {
				tb.Errorf("%s, the board's %s read reads %v; want %s under %s:\n%s", how, read, scans, keyed.index, keyed.cond, plan)
			}
		}
		filters := openRowFilters(tb, plan)
		switch {
		case read == "closed" && len(filters) > 0:
			tb.Errorf("%s, the board's read of the closed rows reads the open rows through issue_facts_closed:\n%s", how, plan)
		case read == "open" && len(filters) == 0:
			tb.Errorf("%s, the board's read of the open rows reads no open row through issue_facts_closed under closed_at IS NULL:\n%s", how, plan)
		case read == "open":
			if tested := slices.IndexFunc(filters, listTest.MatchString); tested >= 0 {
				tb.Errorf("%s, the board's read of the open rows tests a list on each of them (filter %q):\n%s", how, filters[tested], plan)
			}
		}
		return scans
	}
	openStatement, closedStatement := boardSelect+openWhere, boardSelect+shownClosedWhere
	plans := map[string]map[string]json.RawMessage{"open": {}, "closed": {}}
	var lines []string
	if err := readByIndex(ctx, pool, func(tx pgx.Tx) error {
		explain := func(statement string, args ...any) (json.RawMessage, error) {
			var raw []byte
			if err := tx.QueryRow(ctx, "explain (analyze, format json) "+statement, args...).Scan(&raw); err != nil {
				return nil, err
			}
			return explaintest.OnePlan(t, raw), nil
		}
		var err error
		if plans["open"]["with the board's values"], err = explain(openStatement, "FC"); err != nil {
			return fmt.Errorf("explain the board's read of the open rows: %w", err)
		}
		if plans["closed"]["with the board's values"], err = explain(closedStatement, "FC", keys, roots); err != nil {
			return fmt.Errorf("explain the board's read of the closed rows: %w", err)
		}
		if plans["closed"]["with no card"], err = explain(closedStatement, "FC", []string{}, []string{}); err != nil {
			return fmt.Errorf("explain the board's read of the closed rows with no card: %w", err)
		}
		text, err := tx.Query(ctx, "explain (analyze, buffers) "+openStatement, "FC")
		if err != nil {
			return fmt.Errorf("explain the board's read of the open rows as text: %w", err)
		}
		if lines, err = pgx.CollectRows(text, pgx.RowTo[string]); err != nil {
			return fmt.Errorf("explain the board's read of the open rows as text: %w", err)
		}
		// The generic plans, in this transaction, so under readByIndex's settings and no setting
		// of the test's own: GenericPlan prepares each statement and explains its EXECUTE under
		// the generic plan, which BoardReadSettings forces for the reads too.
		plans["open"]["under the generic plan"] = explaintest.GenericPlan(t, ctx, tx, "board_open_facts", openStatement,
			[]string{"text"}, []string{"'FC'"})
		plans["closed"]["under the generic plan"] = explaintest.GenericPlan(t, ctx, tx, "board_closed_facts", closedStatement,
			[]string{"text", "text[]", "text[]"}, []string{"'FC'", "array['FC-1']", "array['FC-1']"})
		return nil
	}); err != nil {
		t.Fatalf("take the board's plans as its reads run them: %v", err)
	}
	judged := map[string]map[string][]explaintest.IndexScan{"open": {}, "closed": {}}
	for _, read := range []string{"open", "closed"} {
		for how, plan := range plans[read] {
			judged[read][how] = judge(t, read, how, plan)
		}
	}
	// The control: the open read's statement planned with the board's values and the planner's
	// own settings, outside readByIndex. The store's shape plans it as a scan of the table, so
	// the judgement above fails without the reads' settings and is no judgement that cannot fail.
	control := explaintest.AnalyzedPlanUnder(t, ctx, pool, openStatement, nil, "FC")
	explaintest.RequireControlFails(t, "the board's read of the open rows planned with sequential scans on", "the control",
		"a read the board's settings keep on its index from one they do not", control,
		func(tb testing.TB) { judge(tb, "open", "with sequential scans on", control) })
	t.Logf("of 14,000 rows of five projects, 4,000 of FC's 12,000 open, the reads joined answered %d of FC for %d keys and %d trees (%d open, %d closed), and %d closed for no card; the open read through %v, the closed read through %v; the open read's plan:\n%s",
		len(rows), len(keys), len(roots), openCount, closedCount, len(bare), judged["open"], judged["closed"], strings.Join(lines, "\n"))
}

// listTest matches a condition that tests a value against a list, `= ANY (…)` or `<> ALL (…)`.
var listTest = regexp.MustCompile(`\b(ANY|ALL) \(`)

// openRowFilters is the filter of each node of plan that reads the open rows of issue_facts: an
// index scan of issue_facts_closed keyed by closed_at IS NULL, whose own filter tests each row it
// reads, or a bitmap heap scan whose bitmap is one, which holds the filter itself.
func openRowFilters(t testing.TB, plan json.RawMessage) []string {
	t.Helper()
	open := func(node explaintest.Node) bool {
		return node.Index == "issue_facts_closed" && strings.Contains(node.IndexCond, "closed_at IS NULL")
	}
	var filters []string
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Type != "Bitmap Index Scan" && open(node) {
			filters = append(filters, node.Filter)
		}
	}
	for _, scan := range explaintest.BitmapHeapScans(t, plan, "issue_facts") {
		if slices.ContainsFunc(scan.BitmapIndexScans, open) {
			filters = append(filters, scan.Scan.Filter)
		}
	}
	return filters
}

// absent is the keys of keys that set does not hold, at most ten of them, for a failure to name.
func absent[V any](keys []string, set map[string]V) []string {
	var missing []string
	for _, key := range keys {
		if _, held := set[key]; !held && len(missing) < 10 {
			missing = append(missing, key)
		}
	}
	return missing
}

// TestTheStoredFilingsReadKeepsItsIndexesUnderAGenericPlan: the read of a project's stored filings
// whose filed issue or filer's issue a pass recomputes (storedFilingsOfQuery) reaches issue_filings
// through its primary key and through issue_filings_filer (migration 20261117100007) under the
// generic plan pgx's cached statement settles on, which knows no value of the keys, and never
// scans the table: 6,000 filings of two projects, two in three by a phase worker, are analyzed
// first, and the plan is taken with the planner's settings as filingsToCompute runs it. The keys
// it answers are the ones the seed's own rule gives.
func TestTheStoredFilingsReadKeepsItsIndexesUnderAGenericPlan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := factsDatabase(t)
	// This fixture is read directly from issue_filings. It never reads the change outbox,
	// so do not enqueue a notification for each synthetic filing.
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('FILE', 'Filings', 'alice'), ('FOTH', 'Other', 'alice');
		alter table issue_filings disable trigger issue_filings_changed;
		insert into issue_filings (issue_key, project_key, filed_at, filer_role, filer_issue, class)
		select project || '-' || n, project, now() - make_interval(hours => n),
		       case when n % 3 = 0 then 'controller' else 'architect' end,
		       case when n % 3 = 0 then '' else project || '-' || (n / 10 + 1) end,
		       case when n % 3 = 0 then 'by_the_controller' else 'in_tree_at_design' end
		from unnest(array['FILE', 'FOTH']) as project, generate_series(1, 3000) as n;
		alter table issue_filings enable trigger issue_filings_changed;
	`); err != nil {
		t.Fatalf("seed the filings: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze issue_filings`); err != nil {
		t.Fatalf("seed the filings: %v", err)
	}
	keys, err := filingsToCompute(ctx, pool, "FILE", []string{"FILE-7"}, nil)
	if err != nil {
		t.Fatalf("filingsToCompute: %v", err)
	}
	// FILE-7 is filed itself, and a phase worker's filing names FILE-7 as its filer's issue where
	// n / 10 + 1 is 7 and n % 3 is not 0: n of 61, 62, 64, 65, 67 and 68.
	if want := []string{"FILE-61", "FILE-62", "FILE-64", "FILE-65", "FILE-67", "FILE-68", "FILE-7"}; !slices.Equal(keys, want) {
		t.Errorf("the filings to compute for FILE-7 are %v, want %v", keys, want)
	}
	connection, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plan: %v", err)
	}
	defer connection.Release()
	plan := explaintest.GenericPlan(t, ctx, connection, "stored_filings_of", storedFilingsOfQuery,
		[]string{"text", "text[]"}, []string{"'FILE'", "array['FILE-7']"})
	if explaintest.SeqScansRelation(t, plan, "issue_filings") {
		t.Fatalf("the generic plan of the stored filings read scans issue_filings:\n%s", plan)
	}
	scans := explaintest.IndexScans(t, plan)
	if !slices.ContainsFunc(scans, func(scan explaintest.IndexScan) bool { return scan.Index == "issue_filings_filer" }) {
		t.Fatalf("the generic plan of the stored filings read reads %v; want issue_filings_filer:\n%s", scans, plan)
	}
	t.Logf("FILE-7 is the filed or the filer's issue of %d filings (%v); the generic plan reads %v", len(keys), keys, scans)
}

// TestTheChangedPullRequestsReadProbesThePrimaryKey: the read of the issues a page's changed pull
// requests are stored under (changedPullRequestsQuery) probes delivery_pull_requests_pkey on both
// its columns, the repository and the number, with the values and under the generic plan, on an
// analyzed store of 20,000 pull requests in four repositories. A join on the number cast to text
// keys the probe on the repository alone and reads every pull request of it.
func TestTheChangedPullRequestsReadProbesThePrimaryKey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := factsDatabase(t)
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('FC', 'FC', 'alice');
		insert into issues (key, project_key, number, title, status, rank, created_by)
		values ('FC-1', 'FC', 1, 'A merged issue', 'done', '00000001', '{"kind":"user","id":"alice"}');
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key)
		select 'acme/' || repo, n, 'A pull request', 'https://example.test/' || repo || '/' || n, 'alice', now(),
		       case when repo = 'b' and n = 7 then 'FC-1' end
		from unnest(array['a', 'b', 'c', 'd']) as repo, generate_series(1, 5000) as n;
	`); err != nil {
		t.Fatalf("seed the pull requests: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze delivery_pull_requests; analyze issues`); err != nil {
		t.Fatalf("seed the pull requests: %v", err)
	}
	repos, numbers := []string{"acme/b", "acme/c"}, []int32{7, 8}
	rows, err := pool.Query(ctx, changedPullRequestsQuery, repos, numbers)
	if err != nil {
		t.Fatalf("read the changed pull requests' issues: %v", err)
	}
	answered := []string{}
	var project, issue string
	if _, err := pgx.ForEachRow(rows, []any{&project, &issue}, func() error {
		answered = append(answered, project+" "+issue)
		return nil
	}); err != nil {
		t.Fatalf("read the changed pull requests' issues: %v", err)
	}
	if want := []string{"FC FC-1"}; !slices.Equal(answered, want) {
		t.Errorf("the changed pull requests acme/b#7 and acme/c#8 are stored under %v, want %v", answered, want)
	}
	var raw []byte
	if err := pool.QueryRow(ctx, "explain (format json) "+changedPullRequestsQuery, repos, numbers).Scan(&raw); err != nil {
		t.Fatalf("explain the changed pull requests' read: %v", err)
	}
	connection, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plan: %v", err)
	}
	defer connection.Release()
	generic := explaintest.GenericPlan(t, ctx, connection, "changed_pull_requests", changedPullRequestsQuery,
		[]string{"text[]", "integer[]"}, []string{"array['acme/b', 'acme/c']", "array[7, 8]"})
	for how, plan := range map[string]json.RawMessage{"with the values": explaintest.OnePlan(t, raw), "under the generic plan": generic} {
		if explaintest.SeqScansRelation(t, plan, "delivery_pull_requests") {
			t.Errorf("%s, the changed pull requests' read scans delivery_pull_requests:\n%s", how, plan)
		}
		scans := explaintest.IndexScans(t, plan)
		if !slices.ContainsFunc(scans, func(scan explaintest.IndexScan) bool {
			return scan.Index == "delivery_pull_requests_pkey" && strings.Contains(scan.Cond, "repo") && strings.Contains(scan.Cond, "number")
		}) {
			t.Errorf("%s, the changed pull requests' read reads %v; want delivery_pull_requests_pkey keyed on the repository and the number:\n%s", how, scans, plan)
		}
		t.Logf("%s, the changed pull requests' read answered %v through %v", how, answered, scans)
	}
}

// TestTheLostMergesReadProbesTheMergedFactsIndex: the read of the stored rows a pull request's
// change left with a merge no pull request backs (lostMergesQuery), which every page of changes
// holding a pull request's makes, reaches issue_facts through issue_facts_merged (migration
// 20261117100000), a probe a merge, and the pull requests through an index keyed on the stored
// row it probes for: delivery_pull_requests_issue by its issue (migration 20261130131125) or
// delivery_pull_requests_merged_at by its merge (migration 0080), whichever the planner prices
// lower. It scans neither table, with the values and under the generic plan pgx's cached
// statement settles on, each with the planner's settings as the pass runs it. The store holds
// five projects of 4,000 stored rows each, nine in ten merged, each merge one pull request's,
// analyzed. Of the two merges read, one is still its issue's pull request's and the other's pull
// request names no issue any more, and the read answers that one alone.
func TestTheLostMergesReadProbesTheMergedFactsIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := factsDatabase(t)
	now := time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `
		insert into issue_facts (project_key, issue_key, opened_at, closed_at, merged_at)
		select project, project || '-' || n, $1::timestamptz - make_interval(hours => n + 10),
		       case when n % 10 <> 0 then $1::timestamptz - make_interval(hours => n) end,
		       case when n % 10 <> 0 then $1::timestamptz - make_interval(mins => n * 7 + rank::int) end
		from unnest(array['FA', 'FB', 'FC', 'FD', 'FE']) with ordinality as given (project, rank),
		     generate_series(1, 4000) as n
	`, now); err != nil {
		t.Fatalf("seed the facts: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('FC', 'FC', 'alice');
		insert into issues (key, project_key, number, title, status, rank, created_by)
		values ('FC-1', 'FC', 1, 'A merged issue', 'done', '00000001', '{"kind":"user","id":"alice"}');
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key)
		select 'acme/' || lower(project_key), split_part(issue_key, '-', 2)::int, 'A pull request',
		       'https://example.test/' || issue_key, 'alice', merged_at,
		       case when issue_key = 'FC-1' then issue_key end
		from issue_facts where merged_at is not null;
	`); err != nil {
		t.Fatalf("seed the pull requests: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze issue_facts; analyze delivery_pull_requests`); err != nil {
		t.Fatalf("seed the pull requests: %v", err)
	}
	var merges []time.Time
	if err := pool.QueryRow(ctx, `
		select array_agg(merged_at order by issue_key) from issue_facts where issue_key in ('FC-1', 'FC-2')
	`).Scan(&merges); err != nil {
		t.Fatalf("read the merges of FC-1 and FC-2: %v", err)
	}
	left, err := lostMerges(ctx, pool, merges)
	if err != nil {
		t.Fatalf("lostMerges: %v", err)
	}
	if want := []touch{{project: "FC", issue: "FC-2"}}; !slices.Equal(left, want) {
		t.Errorf("the rows left with a merge no pull request backs are %v, want %v: FC-1's pull request is still its own", left, want)
	}

	var raw []byte
	if err := pool.QueryRow(ctx, "explain (format json) "+lostMergesQuery, merges).Scan(&raw); err != nil {
		t.Fatalf("explain lostMerges: %v", err)
	}
	valued := explaintest.OnePlan(t, raw)
	connection, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plan: %v", err)
	}
	defer connection.Release()
	literal := fmt.Sprintf("array['%s', '%s']::timestamptz[]", merges[0].Format(time.RFC3339Nano), merges[1].Format(time.RFC3339Nano))
	generic := explaintest.GenericPlan(t, ctx, connection, "lost_merges", lostMergesQuery, []string{"timestamptz[]"}, []string{literal})
	for how, plan := range map[string]json.RawMessage{"with the values": valued, "under the generic plan": generic} {
		for _, relation := range []string{"issue_facts", "delivery_pull_requests"} {
			if explaintest.SeqScansRelation(t, plan, relation) {
				t.Errorf("%s, the lost merges read scans %s sequentially:\n%s", how, relation, plan)
			}
		}
		scans := explaintest.IndexScans(t, plan)
		if !slices.ContainsFunc(scans, func(scan explaintest.IndexScan) bool { return scan.Index == "issue_facts_merged" }) {
			t.Errorf("%s, the lost merges read reads %v; want issue_facts_merged:\n%s", how, scans, plan)
		}
		if !slices.ContainsFunc(scans, func(scan explaintest.IndexScan) bool {
			return scan.Index == "delivery_pull_requests_issue" && strings.Contains(scan.Cond, "issue_key") ||
				scan.Index == "delivery_pull_requests_merged_at" && strings.Contains(scan.Cond, "merged_at")
		}) {
			t.Errorf("%s, the lost merges read reads %v; want delivery_pull_requests_issue keyed on the issue or delivery_pull_requests_merged_at keyed on the merge:\n%s", how, scans, plan)
		}
		t.Logf("%s, of 20,000 stored rows of five projects and 18,000 merged pull requests, the read of two merges answered %v through %v", how, left, scans)
	}
}

// TestEachDeletionOfStaleFactsReadsItsListOnce: each deletion of the stored rows and filings a
// pass computed none for (deleteStaleRows' staleRowsStatement, deleteStaleProjectRows'
// staleProjectRowsStatement and deleteStaleFilings' staleFilingsStatement, each as the delete and
// as a Yielded write's stamp) reads the list of computed keys it is given once, with the pass's
// values and under the generic plan a statement pgx caches can settle on after its fifth run, as
// explaintest.RequireStatementReadsListOnce holds it to: no SubPlan runs the list, no nested loop
// runs it again for each row of its other side, and the deletion filters by it as a SetOp Except
// or a hash or merge anti-join. Written as `not (issue_key = any($n))`, each stored row was
// compared with the whole list, which a generic plan cannot hash, so a whole pass of a project of
// INFRA's 13,000 issues compared each of its rows with up to 13,000 keys. The project here is past
// work_mem: 80,000 issues, each with a stored row and a filing, analyzed, and each statement is
// explained in a transaction of its own, as the pass's write (writePass) runs it, with the keys a
// pass sends that computed every issue but one.
func TestEachDeletionOfStaleFactsReadsItsListOnce(t *testing.T) {
	ctx := t.Context()
	opened := time.Now()
	pool := factsDatabase(t)
	t.Logf("the database opened in %s", time.Since(opened).Round(time.Millisecond))
	const issues, build = 80000, "legion-envoy-running"
	// The database's open, the seed's parts and each deletion log their elapsed time, so a CI run
	// shows what the test's time goes to. Each table is written with its own triggers off, inside
	// the one transaction of its statement, so no other session sees them off. The issues' triggers
	// fill each issue's search vector and title lexemes, queue its search terms, search item and
	// embedding, and recount its search coverage, and in a new database, whose tables no analyze has
	// read, each firing's work grew with the issues written before it, so 80,000 of them took most
	// of the test's time. The rows' and the filings' triggers log each write in the change log's
	// outbox. No statement here reads what any of them writes, and the deletions below run with every
	// trigger on, as a pass's write does.
	seeded := time.Now()
	var parts []string
	for _, part := range []struct{ name, statement string }{
		{"the project and its issues", `
			alter table issues disable trigger user;
			insert into projects (key, name, default_assignee) values ('PL', 'Plans', 'alice');
			insert into issues (key, project_key, number, title, status, rank, created_by)
			select 'PL-' || n, 'PL', n, 'An issue', 'triage', lpad(n::text, 8, '0'), '{"kind":"user","id":"alice"}'
			from generate_series(1, 80000) as n;
			alter table issues enable trigger user`},
		{"the rows", `
			alter table issue_facts disable trigger user;
			insert into issue_facts (project_key, issue_key, opened_at, written_build)
			select 'PL', 'PL-' || n, now() - make_interval(hours => n), 'legion-envoy-running' from generate_series(1, 80000) as n;
			alter table issue_facts enable trigger user`},
		{"the filings", `
			alter table issue_filings disable trigger user;
			insert into issue_filings (issue_key, project_key, filed_at, filer_role, class, written_build)
			select 'PL-' || n, 'PL', now() - make_interval(hours => n), 'architect', 'out_of_tree', 'legion-envoy-running'
			from generate_series(1, 80000) as n;
			alter table issue_filings enable trigger user`},
		{"the analyze", `analyze issues; analyze issue_facts; analyze issue_filings`},
	} {
		started := time.Now()
		// Each part runs with statement_timeout off; the deletions under test keep the
		// role's default.
		if err := storetest.WithoutStatementTimeout(ctx, pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, part.statement)
			return err
		}); err != nil {
			t.Fatalf("seed the project's issues, rows and filings (%s): %v", part.name, err)
		}
		parts = append(parts, fmt.Sprintf("%s %s", part.name, time.Since(started).Round(time.Millisecond)))
	}
	t.Logf("the seed took %s: %s", time.Since(seeded).Round(time.Millisecond), strings.Join(parts, ", "))
	keys := make([]string, issues)
	for n := range keys {
		keys[n] = fmt.Sprintf("PL-%d", n+1)
	}
	// A pass that stated every issue and computed every one but PL-1.
	computed := keys[1:]
	filings := make([]Filing, len(computed))
	for n, key := range computed {
		filings[n].Key = key
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the deletions: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	started := time.Now()
	stated, err := deleteStaleRows(ctx, tx, ProjectWrite{Project: "PL", Stated: keys}, computed)
	if err != nil {
		t.Fatalf("deleteStaleRows: %v", err)
	}
	t.Logf("deleteStaleRows took %s", time.Since(started).Round(time.Millisecond))
	started = time.Now()
	whole, err := deleteStaleProjectRows(ctx, tx, ProjectWrite{Project: "PL", Whole: true}, computed)
	if err != nil {
		t.Fatalf("deleteStaleProjectRows: %v", err)
	}
	t.Logf("deleteStaleProjectRows took %s", time.Since(started).Round(time.Millisecond))
	started = time.Now()
	if err := deleteStaleFilings(ctx, tx, FilingsWrite{Project: "PL", Filings: filings, Whole: true}); err != nil {
		t.Fatalf("deleteStaleFilings: %v", err)
	}
	t.Logf("deleteStaleFilings took %s", time.Since(started).Round(time.Millisecond))
	var left int
	if err := tx.QueryRow(ctx, `select count(*) from issue_filings where project_key = 'PL'`).Scan(&left); err != nil {
		t.Fatalf("count the filings left: %v", err)
	}
	_ = tx.Rollback(ctx)
	if !slices.Equal(stated, []string{"PL-1"}) || len(whole) != 0 || left != issues-1 {
		t.Errorf("the deletions took %v of the stated keys, then %v of the project, and left %d filings; want PL-1, none (it went already) and %d",
			stated, whole, left, issues-1)
	}

	for _, deletion := range []struct {
		name                 string
		statement            string
		arguments            []any
		parameters, literals []string
	}{
		{"staleRowsStatement", staleRowsStatement(false), []any{"PL", keys, computed},
			[]string{"text", "text[]", "text[]"}, []string{"'PL'", "array['PL-1']", "array['PL-1']"}},
		{"staleRowsStatement, the stamp", staleRowsStatement(true), []any{"PL", keys, computed, build},
			[]string{"text", "text[]", "text[]", "text"}, []string{"'PL'", "array['PL-1']", "array['PL-1']", "'" + build + "'"}},
		{"staleProjectRowsStatement", staleProjectRowsStatement(false), []any{"PL", computed},
			[]string{"text", "text[]"}, []string{"'PL'", "array['PL-1']"}},
		{"staleProjectRowsStatement, the stamp", staleProjectRowsStatement(true), []any{"PL", computed, build},
			[]string{"text", "text[]", "text"}, []string{"'PL'", "array['PL-1']", "'" + build + "'"}},
		{"staleFilingsStatement of a whole read", staleFilingsStatement(false, false), []any{"PL", computed},
			[]string{"text", "text[]"}, []string{"'PL'", "array['PL-1']"}},
		{"staleFilingsStatement of a whole read, the stamp", staleFilingsStatement(false, true), []any{"PL", computed, build},
			[]string{"text", "text[]", "text"}, []string{"'PL'", "array['PL-1']", "'" + build + "'"}},
		{"staleFilingsStatement of the stated issues", staleFilingsStatement(true, false), []any{"PL", computed, keys},
			[]string{"text", "text[]", "text[]"}, []string{"'PL'", "array['PL-1']", "array['PL-1']"}},
		{"staleFilingsStatement of the stated issues, the stamp", staleFilingsStatement(true, true), []any{"PL", computed, keys, build},
			[]string{"text", "text[]", "text[]", "text"}, []string{"'PL'", "array['PL-1']", "array['PL-1']", "'" + build + "'"}},
	} {
		t.Run(deletion.name, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin %s's transaction: %v", deletion.name, err)
			}
			defer tx.Rollback(ctx)
			explaintest.RequireStatementReadsListOnce(t, ctx, tx, deletion.name, deletion.statement, deletion.arguments,
				deletion.parameters, deletion.literals)
		})
	}
}
