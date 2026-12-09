package refs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The checks of two definitions over one database and of distribution hold R8's "two builds of
// two definitions that run at once each keep their own rows, and neither takes a mark that the
// other still needs", and decision 12's distribution: a raw mark leaves the shared inbox for the
// queue of every registered definition in one statement, each definition takes and deletes only
// its own rows of its queue, registration and distribution take turns on one lock, a definition no
// process was seen of for seven days is retired with its rows and fills again when a process of it
// returns, and while a definition with no worker is retained, no pass of a live definition reads
// the raw marks and the issue marks it keeps (requireBacklinkReadsBounded).

// definitionRows is how many rows definition holds in each table that keys its rows by a
// definition, by table: its row of backlink_count_definitions, and its rows of each table of the
// count with a definition_id column (its stored counts, its issue marks, its queue of raw marks and
// its report rows), each such table found in the catalog.
func definitionRows(t *testing.T, q store.Queryer, definition string) map[string]int {
	t.Helper()
	ctx := context.Background()
	tables, err := q.Query(ctx, `
		select c.relname::text from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind = 'r' and (c.relname like 'backlink\_%' or c.relname like 'issue\_backlink\_%')
		and exists (select 1 from pg_catalog.pg_attribute a where a.attrelid = c.oid and a.attname = 'definition_id' and not a.attisdropped)
		order by c.relname
	`)
	if err != nil {
		t.Fatalf("read the tables that key rows by a definition: %v", err)
	}
	names, err := pgx.CollectRows(tables, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the tables that key rows by a definition: %v", err)
	}
	rows := map[string]int{}
	count := func(table, column string) {
		var n int
		if err := q.QueryRow(ctx, `select count(*) from `+pgx.Identifier{"public", table}.Sanitize()+` where `+column+` = $1`, definition).Scan(&n); err != nil {
			t.Fatalf("count %s's rows of %s: %v", table, definition, err)
		}
		rows[table] = n
	}
	count("backlink_count_definitions", "id")
	for _, table := range names {
		count(table, "definition_id")
	}
	return rows
}

// definitionMarkRows is how many rows definition holds of raw mark mark beside the raw marks,
// read through q: its rows of each table whose name begins backlink_mark_ and that has both a
// definition_id and a mark_id column, its queue of the raw marks it has not taken, each such table
// found in the catalog.
func definitionMarkRows(t *testing.T, q store.Queryer, definition string, mark int64) int {
	t.Helper()
	ctx := context.Background()
	tables, err := q.Query(ctx, `
		select c.relname::text from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind = 'r' and c.relname like 'backlink\_mark\_%'
		and exists (select 1 from pg_catalog.pg_attribute a where a.attrelid = c.oid and a.attname = 'definition_id' and not a.attisdropped)
		and exists (select 1 from pg_catalog.pg_attribute a where a.attrelid = c.oid and a.attname = 'mark_id' and not a.attisdropped)
		order by c.relname
	`)
	if err != nil {
		t.Fatalf("read the tables beside the raw marks: %v", err)
	}
	names, err := pgx.CollectRows(tables, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the tables beside the raw marks: %v", err)
	}
	if len(names) == 0 {
		t.Fatal("the catalog holds no table beside the raw marks that keys a row by a definition and a raw mark")
	}
	total := 0
	for _, table := range names {
		var n int
		if err := q.QueryRow(ctx, `select count(*) from `+pgx.Identifier{"public", table}.Sanitize()+` where definition_id = $1 and mark_id = $2`, definition, mark).Scan(&n); err != nil {
			t.Fatalf("count %s's rows of definition %s and raw mark %d: %v", table, definition, mark, err)
		}
		total += n
	}
	return total
}

// filledBacklinkWorker is a worker of the definition named name over database, filled and settled.
func filledBacklinkWorker(t *testing.T, database *store.Store, name string) *BacklinkWorker {
	t.Helper()
	worker := newBacklinkWorker(t, database, name)
	fillToTheEnd(t, worker)
	settleBacklinks(t, database, worker)
	return worker
}

// departBacklinkDefinition dates definition's last sight three days back: a definition an
// earlier build's process held, which no worker passes for and which retirement keeps four days
// more (backlinkRetireAfter).
func departBacklinkDefinition(t *testing.T, database *store.Store, definition string) {
	t.Helper()
	if tag, err := database.Pool.Exec(context.Background(), `
		update backlink_count_definitions set seen_at = now() - interval '3 days' where id = $1
	`, definition); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("date the last sight of definition %s three days back: %v (%d rows)", definition, err, tag.RowsAffected())
	}
}

// departedBacklinkDefinition registers the definition named name over database and dates its last
// sight three days back (departBacklinkDefinition), and answers its id.
func departedBacklinkDefinition(t *testing.T, database *store.Store, name string) string {
	t.Helper()
	definition := registerBacklinkTestDefinition(t, database, backlinkTestBuild(name)).ID
	departBacklinkDefinition(t, database, definition)
	return definition
}

// backlinkBoundMargin is how many more rows of the mark tables and the issue marks the reads that
// requireBacklinkReadsBounded measures may read with raw marks and issue marks retained for a
// departed definition than with none. A live definition's reads read its own pending rows and the
// inbox's raw marks no distribution has moved yet, and at each measurement its worker is settled
// and nothing writes, so reads bounded by their own work read as many rows with 2,000 marks of
// each retained as with none. The margin leaves room for a few rows whatever the number retained,
// a tenth of the smallest number measured, while a read that scans the retained marks reads at
// least 100 more in each statement that scans them.
const backlinkBoundMargin = 10

// backlinkMarkTablesReadSQL is how many rows the database's backends have read from each table
// whose name begins backlink_mark, the raw marks and the tables beside them, by a sequential scan
// or fetched through an index, as the statistics hold them.
const backlinkMarkTablesReadSQL = `
	select coalesce(sum(seq_tup_read + coalesce(idx_tup_fetch, 0)), 0)::bigint
	from pg_catalog.pg_stat_user_tables where schemaname = 'public' and relname like 'backlink\_mark%'`

// backlinkOwedTablesReadSQL is backlinkMarkTablesReadSQL with the issue marks too, so it counts the
// rows read from every table that holds what a definition owes.
const backlinkOwedTablesReadSQL = `
	select coalesce(sum(seq_tup_read + coalesce(idx_tup_fetch, 0)), 0)::bigint
	from pg_catalog.pg_stat_user_tables
	where schemaname = 'public' and (relname like 'backlink\_mark%' or relname = 'backlink_issue_marks')`

// backlinkOneConnection is a pool of one connection over database, closed when the check ends:
// the passes a check measures run on it, so the statistics its measurements flush are theirs.
func backlinkOneConnection(t *testing.T, database *store.Store) *store.Pool {
	t.Helper()
	config, err := store.PoolConfig(database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("read the test database's connection string: %v", err)
	}
	config.MaxConns, config.MinConns = 1, 1
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool of one connection: %v", err)
	}
	t.Cleanup(pool.Close)
	return store.NewPool(pool)
}

// backlinkMarkTablesRead is backlinkTablesRead of backlinkMarkTablesReadSQL.
func backlinkMarkTablesRead(t *testing.T, database *store.Store, single *store.Pool) int64 {
	t.Helper()
	return backlinkTablesRead(t, database, single, backlinkMarkTablesReadSQL)
}

// backlinkOwedTablesRead is backlinkTablesRead of backlinkOwedTablesReadSQL.
func backlinkOwedTablesRead(t *testing.T, database *store.Store, single *store.Pool) int64 {
	t.Helper()
	return backlinkTablesRead(t, database, single, backlinkOwedTablesReadSQL)
}

// backlinkTablesRead reads query, a sum of the rows read that pg_stat_user_tables holds, once every
// idle connection of database's pool and single's one connection has flushed the statistics it
// holds: a backend flushes its own counters and no other's, and pg_stat_force_next_flush() makes
// it flush them as it next goes idle, before it answers.
func backlinkTablesRead(t *testing.T, database *store.Store, single *store.Pool, query string) int64 {
	t.Helper()
	ctx := context.Background()
	for _, conn := range database.Pool.AcquireAllIdle(ctx) {
		_, err := conn.Exec(ctx, `select pg_stat_force_next_flush()`)
		conn.Release()
		if err != nil {
			t.Fatalf("flush a connection's statistics: %v", err)
		}
	}
	if _, err := single.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
		t.Fatalf("flush the measured connection's statistics: %v", err)
	}
	var read int64
	if err := single.QueryRow(ctx, query).Scan(&read); err != nil {
		t.Fatalf("read the mark tables' statistics: %v", err)
	}
	return read
}

// requireBacklinkReadsBounded holds the reads of live's definition to its own pending work while
// departed, a registered definition no worker counts for, retains raw marks and issue marks. With
// live settled, it measures on single the rows of the mark tables and of the issue marks that one
// idle take pass, one idle pass (its distribution, its take and its list of the issues it owes),
// one count of issue, one report (its own statements of the queue and of the issue marks, and the
// fixed query, backlink_queue_age.sql) and one sweep probe of issue read: first as the database
// stands, then at a step with 100 and at one with 2,000 of each retained for departed. Each step
// writes two batches of that many raw marks naming issue, each moved into every definition's
// queue. departed takes the first into issue marks it never counts, as a process of it that
// stopped after its take leaves them, and with it the raw marks of the step before; it keeps the
// second in its queue. live then takes both batches into its issue marks and counts them: each
// table's statistics are taken while live holds its share of it, the queue's before live's take
// and the issue marks' before its count, and with autovacuum off on both tables until the
// measurements end no later analyze replaces them. Each measurement is made twice, with single's
// plan_cache_mode at force_custom_plan and then at force_generic_plan, and each mode is held to a
// first measurement of its own: a custom plan reads the statistics with each statement's values,
// and a generic plan reads them with none, as a prepared statement Postgres plans once runs in
// production. A measurement with marks retained that reads more than backlinkBoundMargin rows past
// its mode's first fails t, and so does a measurement after which single's enable_seqscan is not
// what it was before it: the functions the reads run in set it for their call alone. Each table's
// autovacuum setting and single's plan_cache_mode are put back at the end.
func requireBacklinkReadsBounded(t *testing.T, database *store.Store, single *store.Pool, live *BacklinkWorker, departed, issue string) {
	t.Helper()
	ctx := context.Background()
	var restore []string
	for _, table := range []string{"backlink_mark_queue", "backlink_issue_marks"} {
		name := pgx.Identifier{"public", table}.Sanitize()
		var enabled *bool
		if err := database.Pool.QueryRow(ctx, `
			select (select o.option_value::boolean from pg_catalog.pg_options_to_table(c.reloptions) o where o.option_name = 'autovacuum_enabled')
			from pg_catalog.pg_class c where c.oid = $1::regclass
		`, name).Scan(&enabled); err != nil {
			t.Fatalf("read the autovacuum setting of %s: %v", table, err)
		}
		back := `alter table ` + name + ` reset (autovacuum_enabled)`
		if enabled != nil {
			back = fmt.Sprintf(`alter table %s set (autovacuum_enabled = %t)`, name, *enabled)
		}
		restore = append(restore, back)
		if _, err := database.Pool.Exec(ctx, `alter table `+name+` set (autovacuum_enabled = false)`); err != nil {
			t.Fatalf("turn autovacuum off on %s: %v", table, err)
		}
	}
	var planCacheMode string
	if err := single.QueryRow(ctx, `select pg_catalog.current_setting('plan_cache_mode')`).Scan(&planCacheMode); err != nil {
		t.Fatalf("read plan_cache_mode on the measured connection: %v", err)
	}
	retainer := &BacklinkWorker{Pool: database.Pool, Definition: departed, Process: live.Process, Logger: live.Logger}
	measured := &BacklinkWorker{Pool: single, Definition: live.Definition, Process: live.Process, Logger: live.Logger, build: live.build}
	reporter := NewBacklinkReporter(newBacklinkIdentity(single, live.Process, live.Logger, live.builtBy()), nil, live.Logger)
	seqScans := func() string {
		t.Helper()
		var setting string
		if err := single.QueryRow(ctx, `select pg_catalog.current_setting('enable_seqscan')`).Scan(&setting); err != nil {
			t.Fatalf("read enable_seqscan on the measured connection: %v", err)
		}
		return setting
	}
	read := func(mode string) int64 {
		t.Helper()
		if _, err := single.Exec(ctx, `select pg_catalog.set_config('plan_cache_mode', $1, false)`, mode); err != nil {
			t.Fatalf("set plan_cache_mode to %s on the measured connection: %v", mode, err)
		}
		seqScansBefore := seqScans()
		before := backlinkOwedTablesRead(t, database, single)
		if taken, err := measured.take(ctx); err != nil || len(taken) != 0 {
			t.Fatalf("under plan_cache_mode %s, the idle take pass of definition %s took the raw marks %v: %v", mode, live.Definition, taken, err)
		}
		if pass, err := measured.Pass(ctx); err != nil || pass != (BacklinkPass{}) {
			t.Fatalf("under plan_cache_mode %s, the idle pass of definition %s did %+v, want nothing: %v", mode, live.Definition, pass, err)
		}
		if counted, err := measured.count(ctx, issue); err != nil || !counted {
			t.Fatalf("under plan_cache_mode %s, the count of %s under definition %s answered counted %t, want it counted: %v", mode, issue, live.Definition, counted, err)
		}
		if _, err := reporter.recordOnce(ctx, live.Definition); err != nil {
			t.Fatalf("under plan_cache_mode %s, the report of definition %s: %v", mode, live.Definition, err)
		}
		if _, _, err := measured.sweepIssue(ctx, issue); err != nil {
			t.Fatalf("under plan_cache_mode %s, the sweep of %s under definition %s: %v", mode, issue, live.Definition, err)
		}
		work := backlinkOwedTablesRead(t, database, single) - before
		if after := seqScans(); after != seqScansBefore {
			t.Errorf("under plan_cache_mode %s, the measured connection's enable_seqscan was %s before the reads of definition %s and is %s after them, want it as it was: each function that turns it off does so for its call alone",
				mode, seqScansBefore, live.Definition, after)
		}
		return work
	}
	// mark writes n raw marks naming issue and moves them into every definition's queue.
	mark := func(n int) {
		t.Helper()
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			execFixture(t, tx, fmt.Sprintf("mark %s %d times", issue, n),
				`select backlink_mark_issues(array[$1]::text[], 'check') from generate_series(1, $2::int)`, issue, n)
		})
		for {
			moved, err := live.distribute(ctx)
			if err != nil {
				t.Fatalf("distribute the raw marks naming %s: %v", issue, err)
			}
			if moved == 0 {
				return
			}
		}
	}
	analyze := func(table string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `analyze `+pgx.Identifier{"public", table}.Sanitize()); err != nil {
			t.Fatalf("take the statistics of %s while definition %s holds its share: %v", table, live.Definition, err)
		}
	}
	modes := []string{"force_custom_plan", "force_generic_plan"}
	settleBacklinks(t, database, live)
	none := make(map[string]int64, len(modes))
	for _, mode := range modes {
		none[mode] = read(mode)
	}
	for _, retained := range []int{100, 2000} {
		mark(retained)
		takeBacklinks(t, retainer)
		mark(retained)
		analyze("backlink_mark_queue")
		takeBacklinks(t, live)
		analyze("backlink_issue_marks")
		settleBacklinks(t, database, live)
		untaken, issueMarks := backlinkOwed(t, database.Pool, departed)
		if untaken < int64(retained) {
			t.Fatalf("definition %s, which no worker counts for, owes %d raw marks, want at least the %d definition %s took", departed, untaken, retained, live.Definition)
		}
		if issueMarks < int64(retained) {
			t.Fatalf("definition %s, which no worker counts for, owes %d issue marks, want at least the %d raw marks it took and never counted", departed, issueMarks, retained)
		}
		for _, mode := range modes {
			if work := read(mode); work > none[mode]+backlinkBoundMargin {
				t.Errorf("under plan_cache_mode %s, with %d raw marks and %d issue marks retained for definition %s, definition %s's idle take pass, its idle pass, its count of %s, its report and its sweep probe of %s read %d rows of the mark tables and the issue marks, and %d with none retained: want at most %d more, whatever is retained",
					mode, untaken, issueMarks, departed, live.Definition, issue, issue, work, none[mode], backlinkBoundMargin)
			}
		}
	}
	if _, err := single.Exec(ctx, `select pg_catalog.set_config('plan_cache_mode', $1, false)`, planCacheMode); err != nil {
		t.Fatalf("put plan_cache_mode back to %s on the measured connection: %v", planCacheMode, err)
	}
	for _, statement := range restore {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// TestADepartedDefinitionIsNotRescannedByTheCurrentWorker holds the live definition's reads to its
// own pending work while a departed definition is retained: A, filled and settled, was last seen
// three days ago and has no worker that counts, and B, filled beside it, is live. With 100 and
// then 2,000 raw marks retained for A, and as many issue marks A took of earlier ones and never
// counted, B's idle reads of the queue and of its issue marks read no more rows of the mark tables
// and the issue marks than with none (requireBacklinkReadsBounded), while A's own take, stopped
// before its commit, reads a whole batch of its backlog. Each table's statistics are taken while B
// still holds its share of it, and B's reads are held under a custom and a generic plan alike. A
// write into ACME-4 then costs B's pass the rows of that one raw mark: B stores Q, owes nothing and
// reports nothing waiting, the raw mark has left the inbox, and A owes it beside its backlog. A
// process of A that returns within the seven days counts that backlog and its issue marks, its
// fill not run again, and A stores Q.
func TestADepartedDefinitionIsNotRescannedByTheCurrentWorker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	departed := filledBacklinkWorker(t, database, "definition-departed")
	live := filledBacklinkWorker(t, database, "definition-live")
	departBacklinkDefinition(t, database, departed.Definition)
	single := backlinkOneConnection(t, database)
	requireBacklinkReadsBounded(t, database, single, live, departed.Definition, "ACME-4")

	backlog, _ := backlinkOwed(t, database.Pool, departed.Definition)
	stopped := &BacklinkWorker{Pool: single, Definition: departed.Definition, Process: departed.Process, Logger: departed.Logger, build: departed.build,
		at: func(_ context.Context, point backlinkPoint, _ pgx.Tx, _ string) error {
			if point == backlinkTakeAfterMarkRead {
				return errBacklinkStopped
			}
			return nil
		}}
	before := backlinkMarkTablesRead(t, database, single)
	if _, err := stopped.take(ctx); !errors.Is(err, errBacklinkStopped) {
		t.Fatalf("A's take, stopped once it read its raw marks, answered %v, want the stop", err)
	}
	if read := backlinkMarkTablesRead(t, database, single) - before; read < backlinkTakeBatch {
		t.Errorf("A's take of its backlog of %d raw marks read %d rows of the mark tables, want at least its batch of %d", backlog, read, backlinkTakeBatch)
	}
	if after, _ := backlinkOwed(t, database.Pool, departed.Definition); after != backlog {
		t.Errorf("A's take stopped before its commit left A owing %d raw marks, want its backlog of %d", after, backlog)
	}

	_, filled := fillTimes(t, database, departed.Definition)
	mark := lastMark(t, database.Pool)
	public := baseBacklinkCount(t, database.Pool, "ACME-4", nil)
	citeFromTheComment(t, database, seed, "ACME-4")
	requireBacklinkQChanged(t, database, "ACME-4", nil, public)
	measured := &BacklinkWorker{Pool: single, Definition: live.Definition, Process: live.Process, Logger: live.Logger, build: live.build}
	before = backlinkMarkTablesRead(t, database, single)
	pass, err := measured.Pass(ctx)
	if err != nil {
		t.Fatalf("B's pass over the write: %v", err)
	}
	if read := backlinkMarkTablesRead(t, database, single) - before; pass.Taken != 1 || read > backlinkBoundMargin {
		t.Errorf("B's pass over the write took %d raw marks and read %d rows of the mark tables with A owing %d, want the write's one and at most %d rows",
			pass.Taken, read, backlog, backlinkBoundMargin)
	}
	settleBacklinks(t, database, live)
	requireBacklinkCountsAreQ(t, database, live.Definition, backlinkReaders)
	if marks := markIDsAbove(t, database.Pool, mark); len(marks) != 0 {
		t.Errorf("once B passed, the write's raw mark is still in the inbox: %v", marks)
	}
	if untaken, _ := backlinkOwed(t, database.Pool, departed.Definition); untaken != backlog+1 {
		t.Errorf("once B passed, A owes %d raw marks, want its backlog of %d and the write's", untaken, backlog)
	}
	reporter := NewBacklinkReporter(newBacklinkIdentity(database.Pool, live.Process, live.Logger, live.builtBy()), nil, live.Logger)
	queue, err := reporter.recordOnce(ctx, live.Definition)
	if err != nil {
		t.Fatalf("B's report: %v", err)
	}
	if queue.workerAge != 0 || queue.queryAge != 0 || queue.issueMarks != 0 || queue.marksUntaken != 0 {
		t.Errorf("with B settled and A owing %d raw marks, B's report holds the ages %d and %d ms, %d issue marks and %d raw marks untaken, want nothing waiting",
			backlog+1, queue.workerAge, queue.queryAge, queue.issueMarks, queue.marksUntaken)
	}

	registerBacklinkTestDefinition(t, database, backlinkTestBuild("definition-departed"))
	settleBacklinks(t, database, departed)
	if _, ended := fillTimes(t, database, departed.Definition); !ended.Equal(filled) {
		t.Errorf("A's return moved its fill's end from %s to %s, want its backlog counted and no fill again", filled, ended)
	}
	requireBacklinkCountsAreQ(t, database, departed.Definition, backlinkReaders)
}

// TestTwoDefinitionsKeepTheirOwnRowsAndMarks holds two live definitions over one database apart,
// beside a departed one: A fills and settles while B, registered beside it, has done nothing, and
// B still owes every raw mark A's passes moved; then each keeps its own stored counts, a write's
// raw mark is moved into both queues, A's passes delete none of B's rows and acknowledge none of
// B's issue marks, B's passes delete its own, and each definition's stored counts are Q. While the
// departed definition retains raw marks and issue marks, A's reads stay its own, with each table's
// statistics taken while A still holds its share of it, under a custom and a generic plan alike
// (requireBacklinkReadsBounded).
func TestTwoDefinitionsKeepTheirOwnRowsAndMarks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	departed := departedBacklinkDefinition(t, database, "definition-departed")
	a := newBacklinkWorker(t, database, "definition-a")
	b := newBacklinkWorker(t, database, "definition-b")
	fillToTheEnd(t, a)
	settleBacklinks(t, database, a)
	requireBacklinkReadsBounded(t, database, backlinkOneConnection(t, database), a, departed, "ACME-4")
	if untaken, _ := backlinkOwed(t, database.Pool, b.Definition); untaken == 0 {
		t.Error("A's passes left B none of the raw marks it has not taken")
	}
	if rows := definitionRows(t, database.Pool, b.Definition); rows["issue_backlink_counts"] != 0 {
		t.Errorf("B holds stored counts it never counted: %v", rows)
	}
	fillToTheEnd(t, b)
	settleBacklinks(t, database, a, b)
	requireBacklinkCountsAreQ(t, database, a.Definition, backlinkReaders)
	requireBacklinkCountsAreQ(t, database, b.Definition, backlinkReaders)

	mark := lastMark(t, database.Pool)
	before := storedBacklinkParts(t, database.Pool, "ACME-4", b.Definition)
	citeFromTheComment(t, database, seed, "ACME-4")
	written := markIDsAbove(t, database.Pool, mark)
	if len(written) != 1 {
		t.Fatalf("the write left the raw marks %v, want one", written)
	}
	settleBacklinks(t, database, a)
	if untaken, _ := backlinkOwed(t, database.Pool, b.Definition); untaken != 1 {
		t.Errorf("once A settled, B owes %d raw marks it has not taken, want the write's one", untaken)
	}
	if rows := definitionMarkRows(t, database.Pool, b.Definition, written[0]); rows != 1 {
		t.Errorf("once A settled, B holds %d rows of the write's raw mark, want the one A's passes left it", rows)
	}
	takeBacklinks(t, b)
	if _, issueMarks := backlinkOwed(t, database.Pool, b.Definition); issueMarks == 0 {
		t.Fatal("B's take made no issue mark of the write")
	}
	if _, err := a.Pass(ctx); err != nil {
		t.Fatalf("A's pass: %v", err)
	}
	if _, issueMarks := backlinkOwed(t, database.Pool, b.Definition); issueMarks == 0 {
		t.Error("A's pass acknowledged B's issue mark")
	}
	if after := storedBacklinkParts(t, database.Pool, "ACME-4", b.Definition); !maps.Equal(after, before) {
		t.Errorf("A's pass changed B's stored parts of ACME-4 from %v to %v", before, after)
	}
	settleBacklinks(t, database, b)
	if marks := markIDsAbove(t, database.Pool, mark); len(marks) != 0 {
		t.Errorf("once both took the write's raw mark it is still in the inbox: %v", marks)
	}
	if rows := definitionMarkRows(t, database.Pool, b.Definition, written[0]); rows != 0 {
		t.Errorf("once B settled, it still holds %d rows of the write's raw mark", rows)
	}
	requireBacklinkCountsAreQ(t, database, a.Definition, backlinkReaders)
	requireBacklinkCountsAreQ(t, database, b.Definition, backlinkReaders)
}

// TestStoredCountAnsweredWithTheWorkerStopped holds R8's "a read with the option answers a stored
// count of the reading build's definition whatever the worker's state": once the process of this
// build has filled its definition, its worker stops, and a write moves ACME-4's Q with its mark
// owed; the stored read still answers the stored count, for every reader.
func TestStoredCountAnsweredWithTheWorkerStopped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	process := newBacklinkProcess(t, database, "backlink-stopped", thisBacklinkBuild())
	process.fill(t, database)
	definition := process.current(t)
	stored := map[string]StoredBacklinkCount{}
	for _, reader := range backlinkReaders {
		read, err := ReadStoredBacklinkCount(ctx, database.Pool, "ACME-4", definition.ID, reader)
		if err != nil || !read.Stored {
			t.Fatalf("the stored read of ACME-4 for %+v before the write answers %s, %v", reader, storedReadText(read), err)
		}
		stored[fmt.Sprintf("%+v", reader)] = read
	}
	before := baseBacklinkCount(t, database.Pool, "ACME-4", nil)
	citeFromTheComment(t, database, seed, "ACME-4")
	requireBacklinkQChanged(t, database, "ACME-4", nil, before)
	if untaken, _ := backlinkOwed(t, database.Pool, definition.ID); untaken == 0 {
		t.Fatal("the write left no mark owed")
	}
	for _, reader := range backlinkReaders {
		read, err := ReadStoredBacklinkCount(ctx, database.Pool, "ACME-4", definition.ID, reader)
		if err != nil {
			t.Fatal(err)
		}
		if want := stored[fmt.Sprintf("%+v", reader)]; read != want {
			t.Errorf("with the worker stopped the stored read of ACME-4 for %+v answers %s, want the stored count it answered before, %d", reader, storedReadText(read), want.Count)
		}
	}
}

// TestALateLowerMarkIDIsCounted holds the take to rows present and no cursor, beside a departed
// definition: a write whose mark has the lower id commits only after a later write's mark was
// moved into every queue and taken by both live definitions; the next distribution moves the early
// mark into every queue too, the departed definition's among them, each live definition takes it
// and counts it, and both hold Q. While the departed definition retains the marks B takes, B's
// reads stay its own (requireBacklinkReadsBounded).
func TestALateLowerMarkIDIsCounted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	departed := departedBacklinkDefinition(t, database, "definition-departed")
	a := filledBacklinkWorker(t, database, "definition-a")
	b := filledBacklinkWorker(t, database, "definition-b")
	settleBacklinks(t, database, a, b)
	requireBacklinkReadsBounded(t, database, backlinkOneConnection(t, database), b, departed, "ACME-4")
	settleBacklinks(t, database, a, b)
	retained, _ := backlinkOwed(t, database.Pool, departed)
	early, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the early write: %v", err)
	}
	defer early.Rollback(ctx)
	execFixture(t, early, "cite ACME-4 in the early write", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-4', 'mentions')`, seed.comment)
	earlyMark := lastMark(t, early)
	citeFromTheComment(t, database, seed, "ACME-5")
	laterMark := lastMark(t, database.Pool)
	if earlyMark >= laterMark {
		t.Fatalf("the early write's mark %d is not below the later write's %d", earlyMark, laterMark)
	}
	settleBacklinks(t, database, a, b)
	if marks := markIDsAbove(t, database.Pool, earlyMark); len(marks) != 0 {
		t.Fatalf("once both definitions settled the marks %v above the early one are still in the inbox, want the later one moved into the queues", marks)
	}
	if err := early.Commit(ctx); err != nil {
		t.Fatalf("commit the early write: %v", err)
	}
	for _, worker := range []*BacklinkWorker{a, b} {
		if untaken, _ := backlinkOwed(t, database.Pool, worker.Definition); untaken != 1 {
			t.Errorf("after the early write's commit %s has %d raw marks it has not taken, want the early write's one", worker.Definition, untaken)
		}
	}
	settleBacklinks(t, database, a, b)
	if marks := markIDsAbove(t, database.Pool, earlyMark-1); len(marks) != 0 {
		t.Errorf("once both definitions settled after the early write's commit, the raw marks %v are still in the inbox", marks)
	}
	if untaken, _ := backlinkOwed(t, database.Pool, departed); untaken != retained+2 {
		t.Errorf("the departed definition owes %d raw marks, want the %d it retained before and the two writes'", untaken, retained)
	}
	requireBacklinkCountsAreQ(t, database, a.Definition, backlinkReaders)
	requireBacklinkCountsAreQ(t, database, b.Definition, backlinkReaders)
}

// TestRegisterDuringDistribution holds the lock registration and distribution share: while A's
// distribution of a write's raw mark stands before its commit, B's registration waits for it; the
// distribution moves the mark into no row of B, since B was not registered when it read, and B's
// fill counts after it, so B's stored counts are Q with the write the mark named. A distribution
// after B's registration moves a raw mark into B's queue too, which B then takes. While a departed
// definition registered beside them retains the marks A takes, A's reads stay its own
// (requireBacklinkReadsBounded).
func TestRegisterDuringDistribution(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	departed := departedBacklinkDefinition(t, database, "definition-departed")
	a := filledBacklinkWorker(t, database, "definition-a")
	requireBacklinkReadsBounded(t, database, backlinkOneConnection(t, database), a, departed, "ACME-4")
	mark := lastMark(t, database.Pool)
	citeFromTheComment(t, database, seed, "ACME-4")
	written := markIDsAbove(t, database.Pool, mark)
	if len(written) != 1 {
		t.Fatalf("the write left the raw marks %v, want one", written)
	}
	hold := newBacklinkHold()
	a.at = func(_ context.Context, point backlinkPoint, _ pgx.Tx, _ string) error {
		if point == backlinkDistributeBeforeCommit {
			hold.stand()
		}
		return nil
	}
	passed := make(chan error, 1)
	passDone := make(chan struct{})
	t.Cleanup(func() {
		hold.release()
		testwait.Receive(t, "A's pass to finish during cleanup", passDone)
	})
	go func() {
		defer close(passDone)
		_, err := a.Pass(ctx)
		passed <- err
	}()
	testwait.Receive(t, "A's distribution to stand before its commit", hold.standing)

	type registration struct {
		definition BacklinkDefinition
		err        error
	}
	registered := make(chan registration, 1)
	registrationDone := make(chan struct{})
	t.Cleanup(func() {
		hold.release()
		testwait.Receive(t, "B's registration to finish during cleanup", registrationDone)
	})
	go func() {
		defer close(registrationDone)
		definition, differ, err := registerBacklinkDefinition(ctx, database.Pool, backlinkTestBuild("definition-b"))
		if err == nil && len(differ) > 0 {
			err = fmt.Errorf("unverifiable: %q", differ)
		}
		registered <- registration{definition, err}
	}()
	testwait.Until(t, "B's registration to wait for the lock A's distribution holds", func() (int, bool) {
		select {
		case early := <-registered:
			t.Fatalf("B's registration ended while A's distribution held the lock: %+v", early)
		default:
		}
		waiting, err := storetest.CountLockWaits(ctx, database, "%dispatch-backlink-definitions%")
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 1
	})
	hold.release()
	if err := testwait.Receive(t, "A's pass to commit its distribution and end", passed); err != nil {
		t.Fatalf("A's pass: %v", err)
	}
	b := testwait.Receive(t, "B's registration to commit", registered)
	if b.err != nil {
		t.Fatalf("B's registration: %v", b.err)
	}
	if marks := markIDsAbove(t, database.Pool, mark); len(marks) != 0 {
		t.Errorf("A's distribution left the raw marks %v in the inbox", marks)
	}
	if rows := definitionMarkRows(t, database.Pool, b.definition.ID, written[0]); rows != 0 {
		t.Errorf("A's distribution, which read before B registered, left B %d rows of the write's raw mark, want none", rows)
	}
	a.at = nil
	bWorker := &BacklinkWorker{Pool: database.Pool, Definition: b.definition.ID, Process: "backlink-test-b", Logger: a.Logger, build: b.definition.build}
	fillToTheEnd(t, bWorker)
	settleBacklinks(t, database, a, bWorker)
	requireBacklinkCountsAreQ(t, database, bWorker.Definition, backlinkReaders)

	mark = lastMark(t, database.Pool)
	citeFromTheComment(t, database, seed, "ACME-5")
	written = markIDsAbove(t, database.Pool, mark)
	if len(written) != 1 {
		t.Fatalf("the write after B registered left the raw marks %v, want one", written)
	}
	settleBacklinks(t, database, a)
	if untaken, _ := backlinkOwed(t, database.Pool, bWorker.Definition); untaken != 1 {
		t.Errorf("once A settled after B registered, B owes %d raw marks it has not taken, want the write's one", untaken)
	}
	if rows := definitionMarkRows(t, database.Pool, bWorker.Definition, written[0]); rows != 1 {
		t.Errorf("A's distribution after B registered left B %d rows of the write's raw mark, want one", rows)
	}
	settleBacklinks(t, database, bWorker)
	if rows := definitionMarkRows(t, database.Pool, bWorker.Definition, written[0]); rows != 0 {
		t.Errorf("once B took the write's raw mark it still holds %d rows of it", rows)
	}
	requireBacklinkCountsAreQ(t, database, a.Definition, backlinkReaders)
	requireBacklinkCountsAreQ(t, database, bWorker.Definition, backlinkReaders)
}

// TestEachStopOnTheWayToTheIssueMarksKeepsTheMark holds each boundary of a raw mark's way from the
// inbox to the issue marks of the live definition B, beside a departed definition A, for one write
// into ACME-2, by a pass of B that a fault stops at each boundary in turn, as a crash would:
//
//   - in its distribution, before the commit: the mark is still in the inbox, and neither
//     definition holds a row of it;
//   - after its distribution, once its take has read B's rows: the mark has left the inbox, and
//     each definition holds its row of it, past the stop;
//   - in its take, after the expansion and before the commit: B still holds its row, and no issue
//     mark of the raw mark;
//   - after its take's commit: B holds the issue marks, its row is gone, and A still holds its own.
//
// B's next passes then store Q. While A retains the marks B takes, B's reads stay its own
// (requireBacklinkReadsBounded).
func TestEachStopOnTheWayToTheIssueMarksKeepsTheMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	departed := departedBacklinkDefinition(t, database, "definition-departed")
	live := filledBacklinkWorker(t, database, "definition-live")
	requireBacklinkReadsBounded(t, database, backlinkOneConnection(t, database), live, departed, "ACME-4")
	marked := lastMark(t, database.Pool)
	citeFromTheComment(t, database, seed, "ACME-2")
	written := markIDsAbove(t, database.Pool, marked)
	if len(written) != 1 {
		t.Fatalf("the write left the raw marks %v, want one", written)
	}
	mark := written[0]
	issueMarks := func() int {
		var n int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from backlink_issue_marks where definition_id = $1 and mark_id = $2
		`, live.Definition, mark).Scan(&n); err != nil {
			t.Fatalf("read B's issue marks of the write's raw mark: %v", err)
		}
		return n
	}
	for _, stop := range []struct {
		point            backlinkPoint
		where            string
		inbox            bool
		live, departed   int
		issueMarksOfMark bool
	}{
		{backlinkDistributeBeforeCommit, "in its distribution before the commit", true, 0, 0, false},
		{backlinkTakeAfterMarkRead, "after its distribution, once its take read B's rows", false, 1, 1, false},
		{backlinkTakeAfterExpansion, "in its take after the expansion, before the commit", false, 1, 1, false},
		{backlinkTakeAfterCommit, "after its take's commit", false, 0, 1, true},
	} {
		live.at = func(_ context.Context, point backlinkPoint, _ pgx.Tx, _ string) error {
			if point == stop.point {
				return errBacklinkStopped
			}
			return nil
		}
		if _, err := live.Pass(ctx); !errors.Is(err, errBacklinkStopped) {
			t.Fatalf("B's pass stopped %s answered %v, want the stop", stop.where, err)
		}
		if marks := markIDsAbove(t, database.Pool, mark-1); (len(marks) > 0 && marks[0] == mark) != stop.inbox {
			t.Errorf("with B's pass stopped %s the inbox holds the raw marks %v from the write's %d on, want the write's there: %t", stop.where, marks, mark, stop.inbox)
		}
		if rows := definitionMarkRows(t, database.Pool, live.Definition, mark); rows != stop.live {
			t.Errorf("with B's pass stopped %s B holds %d rows of the raw mark, want %d", stop.where, rows, stop.live)
		}
		if rows := definitionMarkRows(t, database.Pool, departed, mark); rows != stop.departed {
			t.Errorf("with B's pass stopped %s A holds %d rows of the raw mark, want %d", stop.where, rows, stop.departed)
		}
		if n := issueMarks(); (n > 0) != stop.issueMarksOfMark {
			t.Errorf("with B's pass stopped %s B holds %d issue marks of the raw mark, want some: %t", stop.where, n, stop.issueMarksOfMark)
		}
	}
	live.at = nil
	settleBacklinks(t, database, live)
	requireBacklinkCountsAreQ(t, database, live.Definition, backlinkReaders)
	if rows := definitionMarkRows(t, database.Pool, departed, mark); rows != 1 {
		t.Errorf("once B settled, A holds %d rows of the raw mark, want its own one", rows)
	}
}

// TestARetiredDefinitionFillsAgainOnReturn holds retirement: a definition no process of which was
// seen for more than seven days is retired, at the next distribution of another definition's
// worker, with its row, its stored counts, its issue marks, its queue of raw marks and its report
// rows; a definition seen within them is kept. A process of the retired definition that starts
// again registers it again and fills it, and its stored counts are Q.
func TestARetiredDefinitionFillsAgainOnReturn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	old := newBacklinkProcess(t, database, "backlink-old", thisBacklinkBuild())
	oldWorker := old.fill(t, database)
	definition := old.current(t)
	other := filledBacklinkWorker(t, database, "definition-newer")
	settleBacklinks(t, database, oldWorker, other)
	mark := lastMark(t, database.Pool)
	citeFromTheComment(t, database, seed, "ACME-4")
	takeBacklinks(t, oldWorker)
	citeFromTheComment(t, database, seed, "ACME-5")
	settleBacklinks(t, database, other)
	if rows := definitionRows(t, database.Pool, definition.ID); rows["backlink_issue_marks"] == 0 || rows["backlink_mark_queue"] != 1 {
		t.Fatalf("before its retirement the definition holds the rows %v, want issue marks of the first write and its queue's row of the second", rows)
	}
	if _, err := database.Pool.Exec(ctx, `
		update backlink_count_definitions set seen_at = case id when $1 then now() - interval '7 days 1 minute' else now() - interval '6 days' end
	`, definition.ID); err != nil {
		t.Fatalf("date the definitions' last sight: %v", err)
	}
	settleBacklinks(t, database, other)
	rows := definitionRows(t, database.Pool, definition.ID)
	kept := 0
	for _, n := range rows {
		kept += n
	}
	if kept != 0 {
		t.Errorf("the retired definition keeps the rows %v", rows)
	}
	if rows := definitionRows(t, database.Pool, other.Definition); rows["backlink_count_definitions"] != 1 || rows["issue_backlink_counts"] == 0 {
		t.Errorf("the definition seen six days ago keeps the rows %v, want its row and its stored counts", rows)
	}
	if marks := markIDsAbove(t, database.Pool, mark); len(marks) != 0 {
		t.Errorf("once the definition was retired the writes' raw marks are still in the inbox: %v", marks)
	}
	requireStoredRead(t, database, "ACME-4", definition.ID, false, "once the definition was retired,")

	returned := newBacklinkProcess(t, database, "backlink-returned", thisBacklinkBuild())
	if again := returned.current(t); again.ID != definition.ID {
		t.Errorf("the returning process registered %s, want the retired definition %s again", again.ID, definition.ID)
	}
	if started, ended := fillTimes(t, database, definition.ID); !started.IsZero() || !ended.IsZero() {
		t.Errorf("the definition registered again starts with its fill started at %s and ended at %s, want neither", started, ended)
	}
	returned.fill(t, database)
	if started, ended := fillTimes(t, database, definition.ID); started.IsZero() || ended.IsZero() {
		t.Errorf("the definition registered again filled from %s to %s, want both recorded", started, ended)
	}
	requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
}
