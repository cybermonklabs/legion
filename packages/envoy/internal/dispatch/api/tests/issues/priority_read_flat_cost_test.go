//go:build !race && testhooks

package issues_test

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore/prioritytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func requireHeavyPrioritiesFixture(t *testing.T, what string) {
	t.Helper()
	if os.Getenv("DISPATCH_PRIORITIES_HEAVY") != "1" {
		t.Skipf("DISPATCH_PRIORITIES_HEAVY=1 is required for %s, which a build Job runs", what)
	}
}

const flatCostSmallGrowth = 400

// TestThePrioritiesReadCostDoesNotGrowWithTheIssues measures the shared buffers of the four route
// forms on the small fixture the read's writers are held on, then after adding 400 nonmember issues
// per issue. Bazel prepares both fixtures with the same seed and growth code used by a direct run.
func TestThePrioritiesReadCostDoesNotGrowWithTheIssues(t *testing.T) {
	t.Parallel()
	if os.Getenv("DISPATCH_FLAT_COST_BUILD_FINGERPRINT") != "" {
		buildFlatCostFixture(t)
		return
	}
	if storetest.WithoutOwableIndexes() {
		// The archived databases contain the current indexes. Open builds an index-free seed in this mode.
		t.Log("growing the flat-cost fixture without owable indexes")
	} else if os.Getenv("GO_TEST_RUN_FROM_BAZEL") == "1" || os.Getenv("DISPATCH_FLAT_COST_FINGERPRINT") != "" {
		readRestoredFlatCostFixture(t)
		return
	}
	handler, database := testserver.NewTestHandlerWithStore(t)
	seedSmallPriorityWriteFixture(t, handler, database)
	database = withJITOff(t, database)
	requireFlatCost(t, database, nil, func(smallIssues int) *store.Store {
		growFlatCostFixture(t, database, flatCostSmallGrowth*smallIssues)
		return database
	})
}

// TestThePrioritiesReadCostDoesNotGrowWithTheIssuesOfTheCorpus measures the same on the corpus of
// production's counts and on a second copy of it with nine extra issues per original issue.
func TestThePrioritiesReadCostDoesNotGrowWithTheIssuesOfTheCorpus(t *testing.T) {
	t.Parallel()
	requireHeavyPrioritiesFixture(t, "a fixture grown to ten times its issues")
	corpus := seedPrioritiesReadCorpus(t)
	t.Log(corpus.census)
	corpus.census.Hold(t)
	large := seedPrioritiesReadCorpus(t).database
	requireFlatCost(t, corpus.database, nil, func(smallIssues int) *store.Store {
		growFlatCostFixture(t, large, 9*smallIssues)
		return large
	})
}

// requireFlatCost reads small and then the fixture large supplies for the same small issue count.
// The large fixture must keep the same member pairs and answer bytes, with at most 10% growth in
// each form's shared buffers.
func requireFlatCost(t *testing.T, small *store.Store, readClock clock.Clock, largeFixture func(smallIssues int) *store.Store) {
	t.Helper()
	smallIssues, smallPairs := flatCostCensus(t, small)
	vacuumFlatCostFixture(t, small)
	before := readFlatCostState(t, small, readClock)
	large := largeFixture(smallIssues)
	for _, form := range readFlatCostState(t, large, readClock) {
		t.Logf("c-flat-cost: before-vacuum: form=%s buffers=%.1f", form.name, form.reading.total)
		logFlatCostHeapFetches(t, form, "before-vacuum")
	}
	vacuumFlatCostFixture(t, large)
	largeIssues, largePairs := flatCostCensus(t, large)
	t.Logf("c-flat-cost: census: small_issues=%d large_issues=%d small_pairs=%d large_pairs=%d", smallIssues, largeIssues, len(smallPairs), len(largePairs))
	if largeIssues < 10*smallIssues {
		t.Errorf("large fixture has %d issues, want at least %d", largeIssues, 10*smallIssues)
	}
	if !slices.Equal(smallPairs, largePairs) {
		t.Error("the large fixture does not hold exactly the small fixture's member pairs")
	}
	after := readFlatCostState(t, large, readClock)
	for i, form := range before {
		grown := after[i]
		logFlatCostHeapFetches(t, grown, "after-vacuum")
		ratio := grown.reading.total / form.reading.total
		t.Logf("c-flat-cost: reading: form=%s small=%.1f large=%.1f ratio=%.4f", form.name, form.reading.total, grown.reading.total, ratio)
		logFlatCostParts(t, form.name, form.reading.parts, grown.reading.parts)
		if !bytes.Equal(form.answer, grown.answer) {
			t.Errorf("%s answer bytes changed after adding nonmember issues: %s", form.name, apitest.BodyDifference(string(form.answer), string(grown.answer)))
		}
		if ratio > 1.10 {
			t.Errorf("%s shared buffers grew by %.2f%%, want at most 10%%", form.name, 100*(ratio-1))
		}
	}
}

type flatCostPair struct{ issue, priority string }

func flatCostCensus(t *testing.T, database *store.Store) (int, []flatCostPair) {
	t.Helper()
	raw := prioritytest.ReadRawRows(t, database.Pool)
	members := prioritytest.ExpectedMembers(raw)
	pairs := make([]flatCostPair, len(members))
	for i, member := range members {
		pairs[i] = flatCostPair{member.IssueKey, member.PriorityID}
	}
	slices.SortFunc(pairs, func(a, b flatCostPair) int {
		return cmp.Or(cmp.Compare(a.issue, b.issue), cmp.Compare(a.priority, b.priority))
	})
	return len(raw.Issues), pairs
}

// flatCostGrowth adds $1 nonmember issues to the first public project, nine days old, each fourth
// one the parent of the three after it, with each one's creation event, and answers each added key.
const flatCostGrowth = `
	with project as (
		select key, greatest(next_number, coalesce((
			select max(i.number) + 1 from issues i where i.project_key = p.key
		), 1)) as first_number
		from projects p where visibility = 'public' order by key collate "C" limit 1
	), reserve as (
		update projects p set next_number = project.first_number + $1::int
		from project where p.key = project.key returning p.key, project.first_number
	), extra as (
		select p.key as project, p.first_number + n as number,
			case when n % 4 <> 0 then p.key || '-' || (p.first_number + n - n % 4) end as parent,
			(array['todo', 'triage', 'backlog', 'icebox', 'done'])[n % 5 + 1] as status,
			now() - interval '9 days' as created_at
		from reserve p cross join generate_series(0, $1 - 1) n
	), added as (
		insert into issues (key, project_key, number, title, status, parent_key, created_by,
			created_at, updated_at, closed_at, rank, last_seq, last_event_at, last_event_at_seq)
		select project || '-' || number, project, number, 'Unrelated work item ' || number,
			status, parent, $2::jsonb, created_at, created_at,
			case when status = 'done' then created_at end,
			lpad(number::text, 8, '0') || '/' || md5(project || '-' || number), 1, created_at, 1
		from extra order by number
		returning key, project_key, number, title, status, parent_key, rank, created_at
	)
	insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
	select key, 1, 'issue.created', $2::jsonb, jsonb_build_object(
		'key', key, 'project', project_key, 'number', number, 'title', title, 'status', status,
		'parent', parent_key, 'rank', rank, 'last_seq', 1
	), false, created_at, created_at
	from added
	returning issue_key`

// flatCostBulkTriggers are the triggers of issues that growFlatCostFixture turns off for its insert
// and whose writes it makes once for all the added issues.
const flatCostBulkTriggers = `issues_issue_resolved_insert, issues_priority_members_insert, issues_embeddings_enqueue, search_coverage_issues_rows, search_upkeep_issues_insert`

// flatCostEnqueue writes the rows of apitest.EnqueueIssueEmbeddings for the issues that $1 names,
// in the order of their numbers. issues_embeddings_enqueue writes them in that order, one insert at
// a time, so the issue_item marks that the rows' statement trigger writes get the identities that
// they get there.
const flatCostEnqueue = `with enqueued as (
		insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
		select 'issue', i.key, text.snapshot, encode(sha256(convert_to(text.snapshot, 'UTF8')), 'hex'), i.project_key
		from issues i
		cross join lateral (select issue_embedding_text(i.title, issue_embedding_spec(i.key)) as snapshot) text
		where i.key = any($1::text[])
		order by i.number
		returning 1
	)
	select pg_notify('dispatch_embeddings', '') where exists (select from enqueued)`

// growFlatCostFixture adds extra issues (flatCostGrowth) to the test's own database in one
// transaction, with the triggers of flatCostBulkTriggers off. Then it writes what those triggers
// would write, as writeChangedAfterIssues does:
//   - The embeddings rows come from one statement (flatCostEnqueue). Its own statement trigger
//     writes the search coverage of each added issue once. Through the triggers, the embeddings
//     statement of each issue and search_coverage_issues_rows write it twice.
//   - The transaction runs with enable_presorted_aggregate off. search_upkeep_embedding_rows lists
//     a statement's keys with array_agg beside an array_agg(distinct ...) of their slots, and with
//     the presort on, the planner orders that list by slot. With it off, the list keeps the order
//     of the rows, which is the order of the issues' numbers, as in the one-row statements of
//     issues_embeddings_enqueue. So each issue_item mark gets the identity it gets there.
//   - The two calls of search_upkeep_issues_insert's function for an insert come after the
//     embeddings rows, as that statement trigger comes after the row triggers.
//   - issue_resolved and priority_members come from the functions that the two deferred triggers
//     call for an insert, with the same arguments, each called once with every added key.
//
// TestTheBulkFlatCostGrowthWritesWhatItsTriggersWrite holds its rows to those of the triggers
// (growFlatCostFixturePerRow).
func growFlatCostFixture(t *testing.T, database *store.Store, extra int) {
	t.Helper()
	growFlatCost(t, database, extra, false)
}

// growFlatCostFixturePerRow adds the issues of growFlatCostFixture through every trigger of issues,
// as a writer of production does.
func growFlatCostFixturePerRow(t *testing.T, database *store.Store, extra int) {
	t.Helper()
	growFlatCost(t, database, extra, true)
}

func growFlatCost(t *testing.T, database *store.Store, extra int, perRow bool) {
	t.Helper()
	toggle := func(change string) string {
		triggers := strings.Split(flatCostBulkTriggers, ", ")
		for i, trigger := range triggers {
			triggers[i] = change + " trigger " + trigger
		}
		return "alter table issues " + strings.Join(triggers, ", ")
	}
	started := time.Now()
	var keys []string
	if err := storetest.WithoutStatementTimeout(t.Context(), database.Pool, func(tx pgx.Tx) error {
		exec := func(statement string, arguments ...any) error {
			if _, err := tx.Exec(t.Context(), statement, arguments...); err != nil {
				return fmt.Errorf("%.60s: %w", strings.TrimSpace(statement), err)
			}
			return nil
		}
		if !perRow {
			if err := exec(`set local enable_presorted_aggregate = off`); err != nil {
				return err
			}
			if err := exec(toggle("disable")); err != nil {
				return err
			}
		}
		rows, err := tx.Query(t.Context(), flatCostGrowth, extra, apitest.SeededWriter)
		if err != nil {
			return err
		}
		if keys, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || perRow {
			return err
		}
		for _, step := range []struct {
			statement string
			keys      bool
		}{
			{`alter table embeddings disable trigger search_coverage_embeddings_insert`, false},
			{flatCostEnqueue, true},
			{`alter table embeddings enable trigger search_coverage_embeddings_insert`, false},
			{`select public.search_upkeep_touch_issues($1::text[]) where (select marking from public.search_upkeep_state where id)`, true},
			{`select public.search_upkeep_emit_issue_text($1::text[]) where (select marking from public.search_upkeep_state where id)`, true},
			{`set constraints all immediate`, false},
			{toggle("enable"), false},
			{`select public.issue_resolved_recompute($1::text[], false)`, true},
			{`select public.priority_members_recompute($1::text[], null, true)`, true},
		} {
			var arguments []any
			if step.keys {
				arguments = []any{keys}
			}
			if err := exec(step.statement, arguments...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("add the unrelated issues and their creation events: %v", err)
	}
	if len(keys) != extra {
		t.Fatalf("added %d unrelated creation events, want %d", len(keys), extra)
	}
	t.Logf("c-flat-cost: grow: issues=%d per_row=%t seconds=%.2f", extra, perRow, time.Since(started).Seconds())
}

const flatCostEquivalenceGrowth = 400

// TestTheBulkFlatCostGrowthWritesWhatItsTriggersWrite grows two databases by
// flatCostEquivalenceGrowth issues through every trigger of issues (growFlatCostFixturePerRow), and a
// third through growFlatCostFixture. Each database starts from one template with one public project,
// and its now() stands at one instant. The test holds the third database to the first. Each table
// that the catalog lists must hold as many rows in both. The md5 of its sorted rows must match over
// each column except those whose sorted values differ between the two per-row databases. Those are
// the columns that a write fills from its own transaction, and the test logs them.
func TestTheBulkFlatCostGrowthWritesWhatItsTriggersWrite(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC().Truncate(time.Second)
	grown := func(grow func(*testing.T, *store.Store, int)) *store.Store {
		database := storetest.ClockAt(t, storetest.Open(t), at)
		apitest.SeedExec(t, database, "a public project", `insert into projects (key, name, default_assignee) values ('FLAT', 'Flat cost', 'alice')`)
		grow(t, database, flatCostEquivalenceGrowth)
		return database
	}
	perRow, again, bulk := grown(growFlatCostFixturePerRow), grown(growFlatCostFixturePerRow), grown(growFlatCostFixture)
	tables := flatCostCatalog(t, perRow)
	for _, database := range []*store.Store{again, bulk} {
		if other := flatCostCatalog(t, database); !slices.EqualFunc(tables, other, func(a, b flatCostTable) bool {
			return a.name == b.name && slices.Equal(a.columns, b.columns)
		}) {
			t.Fatalf("the databases' catalogs list different tables or columns")
		}
	}
	first, second, third := flatCostColumnDigests(t, perRow, tables), flatCostColumnDigests(t, again, tables), flatCostColumnDigests(t, bulk, tables)
	var written []string
	kept := make([][]string, len(tables))
	for i, table := range tables {
		if first[i].rows != second[i].rows {
			t.Errorf("the per-row growth left %d rows in %s once and %d once", first[i].rows, table.name, second[i].rows)
		}
		for j, column := range table.columns {
			if first[i].columns[j] != second[i].columns[j] {
				written = append(written, table.name+"."+column)
				continue
			}
			kept[i] = append(kept[i], column)
		}
	}
	t.Logf("c-flat-cost-equivalence: write-time columns: %s", strings.Join(written, " "))
	firstRows, secondRows, thirdRows := flatCostRowDigests(t, perRow, tables, kept), flatCostRowDigests(t, again, tables, kept), flatCostRowDigests(t, bulk, tables, kept)
	held := 0
	for i, table := range tables {
		if firstRows[i] != secondRows[i] {
			t.Errorf("the per-row growth left rows in %s that differ outside its write-time columns", table.name)
		}
		if third[i].rows != first[i].rows || thirdRows[i] != firstRows[i] {
			var differing []string
			for j, column := range table.columns {
				if slices.Contains(kept[i], column) && third[i].columns[j] != first[i].columns[j] {
					differing = append(differing, column)
				}
			}
			t.Errorf("%s: the bulk growth left %d rows and the per-row growth %d, and the md5 of their sorted rows over %d columns differs; the columns whose sorted values differ: %v",
				table.name, third[i].rows, first[i].rows, len(kept[i]), differing)
		}
		if first[i].rows > 0 {
			held++
		}
	}
	t.Logf("c-flat-cost-equivalence: tables=%d holding_rows=%d write_time_columns=%d", len(tables), held, len(written))
	for _, wanted := range []string{"public.issues", "public.events", "public.issue_resolved", "public.embeddings", "public.search_coverage_*", "public.search_upkeep_*"} {
		name, family := strings.CutSuffix(wanted, "*")
		seen := false
		for i, table := range tables {
			named := table.name == name || family && strings.HasPrefix(table.name, name)
			seen = seen || named && first[i].rows > 0 && len(kept[i]) > 0
		}
		if !seen {
			t.Fatalf("no table %s holds a row of the per-row growth outside its write-time columns, so the comparison could not see a difference there", wanted)
		}
	}
}

type flatCostTable struct {
	name    string
	columns []string
}

// flatCostCatalog lists each table of database outside the system schemas, by its quoted name,
// with its quoted columns in their order.
func flatCostCatalog(t *testing.T, database *store.Store) []flatCostTable {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select format('%I.%I', n.nspname, c.relname), array_agg(format('%I', a.attname) order by a.attnum)
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relkind = 'r' and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname !~ '^pg_'
		group by n.nspname, c.relname
		order by 1`)
	if err != nil {
		t.Fatalf("list the tables of the catalog: %v", err)
	}
	tables, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (flatCostTable, error) {
		var table flatCostTable
		return table, row.Scan(&table.name, &table.columns)
	})
	if err != nil {
		t.Fatalf("list the tables of the catalog: %v", err)
	}
	if len(tables) == 0 {
		t.Fatalf("the catalog lists no table, so the comparison could not see anything")
	}
	return tables
}

type flatCostDigest struct {
	rows    int64
	columns []string
}

// flatCostColumnDigests reads, for each table, its row count and the md5 of each column's sorted
// values.
func flatCostColumnDigests(t *testing.T, database *store.Store, tables []flatCostTable) []flatCostDigest {
	t.Helper()
	out := make([]flatCostDigest, len(tables))
	batch := &pgx.Batch{}
	for i, table := range tables {
		sorted := make([]string, len(table.columns))
		for j, column := range table.columns {
			value := "quote_nullable(" + column + "::text)"
			sorted[j] = "coalesce(md5(string_agg(" + value + ", chr(10) order by " + value + ")), '')"
		}
		batch.Queue(`select count(*), array[` + strings.Join(sorted, ", ") + `]::text[] from ` + table.name).QueryRow(func(row pgx.Row) error {
			return row.Scan(&out[i].rows, &out[i].columns)
		})
	}
	if err := database.Pool.SendBatch(t.Context(), batch).Close(); err != nil {
		t.Fatalf("read the md5 of each column's sorted values: %v", err)
	}
	return out
}

// flatCostRowDigests reads, for each table, the md5 of its sorted rows over the columns of kept.
func flatCostRowDigests(t *testing.T, database *store.Store, tables []flatCostTable, kept [][]string) []string {
	t.Helper()
	out := make([]string, len(tables))
	batch := &pgx.Batch{}
	for i, table := range tables {
		if len(kept[i]) == 0 {
			continue
		}
		values := make([]string, len(kept[i]))
		for j, column := range kept[i] {
			values[j] = "quote_nullable(" + column + "::text)"
		}
		batch.Queue(`select coalesce(md5(string_agg(r, chr(10) order by r)), '') from (select concat_ws(',', ` + strings.Join(values, ", ") + `) as r from ` + table.name + `) s`).QueryRow(func(row pgx.Row) error {
			return row.Scan(&out[i])
		})
	}
	if err := database.Pool.SendBatch(t.Context(), batch).Close(); err != nil {
		t.Fatalf("read the md5 of each table's sorted rows: %v", err)
	}
	return out
}

func vacuumFlatCostFixture(t *testing.T, database *store.Store) {
	t.Helper()
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `vacuum (analyze) issues, events, asks, priority_tuples, priority_nodes, priority_members`); err != nil {
		t.Fatalf("vacuum the tables the priorities read: %v", err)
	}
}

type flatCostForm struct {
	name    string
	answer  []byte
	reading flatCostReading
}

func readFlatCostState(t *testing.T, database *store.Store, readClock clock.Clock) []flatCostForm {
	t.Helper()
	served := newPrioritiesReadServerOnClock(t, database, prioritiesReadPlans[0], readClock)
	out := make([]flatCostForm, len(prioritytest.RouteForms))
	for i, form := range prioritytest.RouteForms {
		warm, request := served.warmUncounted(t, form.Target)
		stored := storedPrioritiesText(form.Summary)
		if !slices.ContainsFunc(request.own, func(s prioritiesReadStatement) bool { return s.Sql == stored }) {
			t.Fatalf("%s sends no statement over the stored membership and its fields", form.Name)
		}
		answer := warm.Body.Bytes()
		reading := measureFlatCostReads(t, served, func() []prioritiesReadStatement {
			response, sent, _ := served.counted(t, form.Target)
			if !bytes.Equal(answer, response.Body.Bytes()) {
				t.Fatalf("%s answer changed between warm and measured reads: %s", form.Name, apitest.BodyDifference(string(answer), response.Body.String()))
			}
			return prioritiesReadStatements(sent)
		})
		out[i] = flatCostForm{name: form.Name, answer: answer, reading: reading}
	}
	return out
}

type flatCostReading struct {
	total float64
	parts map[string]float64
	scans []prioritiesIndexOnlyScan
}

func measureFlatCostReads(t *testing.T, served prioritiesReadServer, read func() []prioritiesReadStatement) flatCostReading {
	t.Helper()
	const runs = 20
	var totals [runs]float64
	var scans []prioritiesIndexOnlyScan
	parts := make(map[string][]float64)
	for run := range totals {
		for i, statement := range read() {
			plan := served.explain(t, statement)
			if run == 0 {
				scans = append(scans, plan.indexOnlyScans...)
			}
			name := fmt.Sprintf("%d %s", i+1, statement.name)
			add := func(part string, buffers float64) {
				if parts[part] == nil {
					parts[part] = make([]float64, runs)
				}
				parts[part][run] += buffers
			}
			totals[run] += plan.buffers()
			add(name, plan.buffers())
			for j, part := range plan.parts {
				add(fmt.Sprintf("%s / %d %s", name, j+1, part.name), part.buffers)
			}
		}
	}
	medians := make(map[string]float64, len(parts))
	for part, buffers := range parts {
		medians[part] = flatCostMedian(buffers)
	}
	return flatCostReading{total: flatCostMedian(totals[:]), parts: medians, scans: scans}
}

func flatCostMedian(buffers []float64) float64 {
	slices.Sort(buffers)
	mid := len(buffers) / 2
	return (buffers[mid-1] + buffers[mid]) / 2
}

func logFlatCostHeapFetches(t *testing.T, form flatCostForm, state string) {
	t.Helper()
	for _, scan := range form.reading.scans {
		t.Logf("c-flat-cost: heap-fetches: form=%s state=%s part=%q index=%s heap_fetches=%d",
			form.name, state, scan.part, scan.index, scan.heapFetches)
	}
}

func logFlatCostParts(t *testing.T, form string, small, large map[string]float64) {
	t.Helper()
	parts := maps.Clone(small)
	maps.Copy(parts, large)
	for _, part := range slices.Sorted(maps.Keys(parts)) {
		t.Logf("c-flat-cost: part: form=%s part=%q small=%.1f large=%.1f", form, part, small[part], large[part])
	}
}
