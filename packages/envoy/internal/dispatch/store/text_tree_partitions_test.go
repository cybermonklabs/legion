package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

func otherProcessPool(t *testing.T, store *Store, size int32) *Pool {
	t.Helper()
	return tracedProcessPool(t, store, size, nil)
}

func tracedProcessPool(t *testing.T, store *Store, size int32, tracer pgx.QueryTracer) *Pool {
	t.Helper()
	config := store.Pool.Config()
	config.MaxConns = size
	config.MinConns = 0
	config.MinIdleConns = 0
	if tracer != nil {
		config.ConnConfig.Tracer = tracer
	}
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open another pool on the test's database: %v", err)
	}
	t.Cleanup(opened.Close)
	return NewPool(opened)
}

func holdUntilWaitedFor(t *testing.T, store *Store, d time.Duration, statement string, ended func() bool) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a statement like %q to wait %s for a lock, or to end", statement, d), func() (bool, bool) {
		if ended() {
			return true, true
		}
		var waited bool
		if err := store.Pool.QueryRow(context.Background(), `select exists(select from pg_stat_activity a
			join pg_locks l on l.pid = a.pid and not l.granted
			where a.datname = current_database() and a.pid <> pg_backend_pid() and a.query ilike $1
			  and clock_timestamp() - l.waitstart >= make_interval(secs => $2))`, statement, d.Seconds()).Scan(&waited); err != nil {
			t.Fatal(err)
		}
		return waited, waited
	})
}

func partitionNames(partitions []TextTreePartition) []string {
	names := make([]string, 0, len(partitions))
	for _, p := range partitions {
		names = append(names, p.Name)
	}
	return names
}

func readPartitions(t *testing.T, store *Store) []TextTreePartition {
	t.Helper()
	partitions, err := TextTreePartitions(context.Background(), store.Pool)
	if err != nil {
		t.Fatalf("read the partitions of text_trees: %v", err)
	}
	return partitions
}

func partitionNamed(t *testing.T, store *Store, name string) TextTreePartition {
	t.Helper()
	for _, p := range readPartitions(t, store) {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("text_trees has no partition %s", name)
	return TextTreePartition{}
}

func ensure(t *testing.T, store *Store, version int) {
	t.Helper()
	if err := EnsureTextTreePartition(context.Background(), store.Pool, version); err != nil {
		t.Fatalf("make the partition of version %d: %v", version, err)
	}
}

func leaveDetachPending(t *testing.T, store *Store, name string) {
	t.Helper()
	ctx := context.Background()
	holder := connectForTest(t, ctx, store)
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(ctx, `select from public.text_trees limit 0`); err != nil {
		t.Fatalf("hold a lock on text_trees: %v", err)
	}
	detacher := connectForTest(t, ctx, store)
	if _, err := detacher.Exec(ctx, `set statement_timeout = '1s'`); err != nil {
		t.Fatal(err)
	}
	_, err = detacher.Exec(ctx, `alter table public.text_trees detach partition `+pgx.Identifier{"public", name}.Sanitize()+` concurrently`)
	if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the detach of %s beside a holder of text_trees answered %v, want its statement timeout 57014", name, err)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if p := partitionNamed(t, store, name); !p.DetachPending {
		t.Fatalf("control: %s is %+v after the interrupted detach, want its detach pending", name, p)
	}
}

func TestARowNoPartitionCoversIsToldFromACheckViolationByItsFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	if _, err := store.Pool.Exec(ctx, `alter table public.text_trees add constraint "no partition of relation" check (mode <> 9)`); err != nil {
		t.Fatal(err)
	}
	_, checkErr := store.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256('check'), 9, 12, '\x7b7d')`)
	if !ReadSQLState(checkErr).Is(pgerrcode.CheckViolation) {
		t.Fatalf("control: an insert that breaks the CHECK constraint answered %v, want 23514", checkErr)
	}
	if isNoTextTreePartition(checkErr) {
		t.Errorf("a CHECK violation (%v) was taken for a row no partition covers", checkErr)
	}
	_, routingErr := store.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256('routing'), 0, 13, '\x7b7d')`)
	if !isNoTextTreePartition(routingErr) {
		t.Errorf("an insert at version 13, which no partition covers, answered %v, which was not taken for one", routingErr)
	}
}

func TestTextTreePartitionBoundsParse(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		bound    string
		from, to int
		refusing bool
	}{
		{bound: "FOR VALUES FROM (MINVALUE) TO (11)", from: math.MinInt, to: 11},
		{bound: "FOR VALUES FROM (11) TO (12)", from: 11, to: 12},
		{bound: "FOR VALUES FROM (-3) TO (1)", from: -3, to: 1},
		{bound: "DEFAULT", refusing: true},
		{bound: "FOR VALUES FROM (11) TO (MAXVALUE)", refusing: true},
		{bound: "FOR VALUES IN (11)", refusing: true},
	} {
		from, to, err := parseTextTreePartitionBound(row.bound)
		if row.refusing {
			if err == nil {
				t.Errorf("%q parsed as from %d to %d, want a refusal", row.bound, from, to)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", row.bound, err)
			continue
		}
		if from != row.from || to != row.to {
			t.Errorf("%q parsed as from %d to %d, want from %d to %d", row.bound, from, to, row.from, row.to)
		}
	}
}

func TestAnEnsureMakesOnePartitionForItsVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	before := readPartitions(t, store)
	if names := partitionNames(before); !slices.Equal(names, []string{"text_trees_legacy"}) {
		t.Fatalf("control: a migrated database holds partitions %v, want text_trees_legacy alone", names)
	}

	ensure(t, store, 12)
	ensure(t, store, 12)
	ensure(t, store, 0)
	after := readPartitions(t, store)
	if names := partitionNames(after); !slices.Equal(names, []string{"text_trees_legacy", "text_trees_v12"}) {
		t.Fatalf("after ensuring versions 12, 12 and 0 text_trees holds partitions %v, want text_trees_legacy and text_trees_v12", names)
	}
	if p := after[1]; p.From != 12 || p.To != 13 || p.DetachPending {
		t.Errorf("text_trees_v12 is %+v, want from 12 to 13, attached", p)
	}
	insertTextTrees(t, store, 12, 1, "v12")
	var table string
	if err := store.Pool.QueryRow(ctx, `select tableoid::regclass::text from text_trees where version = 12`).Scan(&table); err != nil {
		t.Fatalf("read where the row of version 12 landed: %v", err)
	}
	if table != "text_trees_v12" {
		t.Errorf("the row of version 12 landed in %s, want text_trees_v12", table)
	}
	var indexes []string
	rows, err := store.Pool.Query(ctx, `select parent.relname::text from pg_inherits i
		join pg_class parent on parent.oid = i.inhparent
		join pg_index x on x.indexrelid = i.inhrelid
		where x.indrelid = 'public.text_trees_v12'::regclass order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	if indexes, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(indexes, []string{"text_trees_by_version", "text_trees_pkey"}) {
		t.Errorf("text_trees_v12's indexes are attached to %v, want text_trees_by_version and text_trees_pkey", indexes)
	}
}

func TestAPoolOpenReturnsAndItsFillPoolDoNotEnsureAVersionTwice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	const version = 41
	if err := ensureTextTreePartitionOnce(ctx, store.Pool, version); err != nil {
		t.Fatalf("ensure version %d: %v", version, err)
	}
	fill, err := store.Pool.TextTrees()
	if err != nil {
		t.Fatalf("open the display tree fill's pool: %v", err)
	}
	holder, err := otherProcessPool(t, store, 1).Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, TextTreePartitionLockKey); err != nil {
		t.Fatalf("hold the partition key: %v", err)
	}
	defer func() {
		if _, err := holder.Exec(ctx, `select pg_advisory_unlock($1)`, TextTreePartitionLockKey); err != nil {
			t.Errorf("give the partition key back: %v", err)
		}
	}()
	if err := EnsureTextTreePartition(ctx, store.Pool, version+1); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("control: a full ensure of version %d beside the key's holder answered %v, want 55P03", version+1, err)
	}
	for _, ensured := range []struct {
		name string
		pool *Pool
	}{{"the pool Open returned", store.Pool}, {"its display tree fill's pool", fill}} {
		if err := ensureTextTreePartitionOnce(ctx, ensured.pool, version); err != nil {
			t.Errorf("%s ensured version %d again, taking the partition key: %v", ensured.name, version, err)
		}
	}
}

func TestConcurrentEnsuresOfOneVersionMakeOnePartition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	pools := make([]*Pool, 8)
	for i := range pools {
		pools[i] = otherProcessPool(t, store, 1)
	}
	for _, version := range []int{20, 21, 22} {
		start := make(chan struct{})
		errs := make(chan error, len(pools))
		var ensures sync.WaitGroup
		for _, pool := range pools {
			ensures.Go(func() {
				<-start
				errs <- EnsureTextTreePartition(ctx, pool, version)
			})
		}
		close(start)
		ensures.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Errorf("an ensure of version %d beside seven others failed: %v", version, err)
			}
		}
		var made int
		for _, p := range readPartitions(t, store) {
			if p.Name == fmt.Sprintf("text_trees_v%d", version) {
				made++
			}
		}
		if made != 1 {
			t.Errorf("eight ensures of version %d made %d partitions of it, want one", version, made)
		}
	}
}

func TestAPassThatEndsBetweenTheDetachAndTheDropLeavesATableTheNextPassDrops(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	for _, version := range []int{9, 10, 11} {
		ensure(t, store, version)
		insertTextTrees(t, store, version, 2, "seed")
	}
	for _, name := range []string{"text_trees_v9", "text_trees_v11"} {
		if err := detachTextTreePartition(ctx, store.Pool, name, detachConcurrently); err != nil {
			t.Fatalf("detach %s: %v", name, err)
		}
	}
	if !tableExists(t, store, "text_trees_v9") || slices.Contains(partitionNames(readPartitions(t, store)), "text_trees_v9") {
		t.Fatalf("control: after its detach text_trees_v9 is not a standalone table")
	}

	dropped, skipped, err := DropTextTreePartitionsBelow(ctx, store.Pool, 10)
	if err != nil {
		t.Fatalf("the next pass: %v", err)
	}
	if names := dropped; !slices.Equal(names, []string{"text_trees_v9", "text_trees_legacy"}) || len(skipped) > 0 {
		t.Errorf("the next pass dropped %v, want the standalone text_trees_v9 and then text_trees_legacy", names)
	}
	if tableExists(t, store, "text_trees_v9") {
		t.Errorf("the standalone text_trees_v9 is still on disk after the next pass")
	}
	if !tableExists(t, store, "text_trees_v11") {
		t.Errorf("the next pass dropped the standalone text_trees_v11, a version above its bound")
	}
	if names := partitionNames(readPartitions(t, store)); !slices.Equal(names, []string{"text_trees_v10"}) {
		t.Errorf("after the next pass text_trees holds partitions %v, want text_trees_v10", names)
	}
}

func TestAnEnsureOfAVersionAStandaloneTableNamesDropsItAndMakesThePartition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	insertTextTrees(t, store, 12, 3, "before the detach")
	if err := detachTextTreePartition(ctx, store.Pool, "text_trees_v12", detachConcurrently); err != nil {
		t.Fatalf("detach text_trees_v12: %v", err)
	}
	var standalone uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees_v12'::regclass::oid`).Scan(&standalone); err != nil {
		t.Fatal(err)
	}

	ensure(t, store, 12)
	p := partitionNamed(t, store, "text_trees_v12")
	if p.DetachPending || p.From != 12 || p.To != 13 {
		t.Errorf("text_trees_v12 is %+v after the ensure, want it attached from 12 to 13", p)
	}
	var attached uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees_v12'::regclass::oid`).Scan(&attached); err != nil {
		t.Fatal(err)
	}
	if attached == standalone {
		t.Errorf("the ensure attached the standalone table %d again, want a new one", standalone)
	}
	if got := countAtVersion(t, store, 12); got != 0 {
		t.Errorf("a read at version 12 answers %d rows after the ensure, want none of the standalone table's", got)
	}
}

func TestADetachOfATableNoLongerAPartitionIsNoError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	if _, err := store.Pool.Exec(ctx, `alter table public.text_trees detach partition public.text_trees_v12`); err != nil {
		t.Fatal(err)
	}
	if err := detachTextTreePartition(ctx, store.Pool, "text_trees_v12", detachConcurrently); err != nil {
		t.Errorf("a detach of the already detached text_trees_v12 answered %v, want nil", err)
	}
}

func TestAConcurrentDetachWaitsOutAReaderOfTextTrees(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 9)
	reader := connectForTest(t, ctx, store)
	reading, err := reader.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reading.Exec(ctx, `select from public.text_trees limit 0`); err != nil {
		t.Fatalf("hold a reader's lock on text_trees: %v", err)
	}
	const held = 4 * time.Second
	type detachResult struct {
		err  error
		took time.Duration
	}
	result := make(chan detachResult, 1)
	began := time.Now()
	go func() {
		err := detachTextTreePartition(ctx, store.Pool, "text_trees_v9", detachConcurrently)
		result <- detachResult{err, time.Since(began)}
	}()
	holdUntilWaitedFor(t, store, held, `%detach partition%concurrently%`, func() bool { return len(result) > 0 })
	if err := reading.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	detached := <-result
	if detached.err != nil {
		t.Fatalf("the detach beside a %s reader answered %v, want it to wait the reader out", held, detached.err)
	}
	if detached.took < held {
		t.Errorf("the detach returned after %s, before the reader ended at %s", detached.took, held)
	}
	if names := partitionNames(readPartitions(t, store)); slices.Contains(names, "text_trees_v9") {
		t.Errorf("text_trees_v9 is still a partition of text_trees after the detach: %v", names)
	}
}

func TestAConcurrentDetachBehindAReaderPastItsLockTimeoutEndsWithIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 9)
	reader := connectForTest(t, ctx, store)
	reading, err := reader.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reading.Rollback(context.Background()) })
	if _, err := reading.Exec(ctx, `select from public.text_trees limit 0`); err != nil {
		t.Fatalf("hold a reader's lock on text_trees: %v", err)
	}
	began := time.Now()
	err = detachTextTreePartition(ctx, otherProcessPool(t, store, 1), "text_trees_v9", detachConcurrently)
	took := time.Since(began)
	if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Errorf("the detach beside a reader that outlasts it answered %v after %s, want its lock timeout (55P03)", err, took)
	}
	if took < textTreeDetachLockTimeout {
		t.Errorf("the detach ended after %s, before its lock timeout %s", took, textTreeDetachLockTimeout)
	}
}

func TestADetachOnAPoolWithAShortLockTimeoutWaitsOutAReader(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 9)
	config := store.Pool.Config()
	config.MaxConns = 1
	config.MinConns = 0
	config.MinIdleConns = 0
	config.ConnConfig.RuntimeParams["lock_timeout"] = "500"
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(opened.Close)
	pool := NewPool(opened)
	var poolLockTimeout string
	if err := pool.QueryRow(ctx, `select current_setting('lock_timeout')`).Scan(&poolLockTimeout); err != nil || poolLockTimeout != "500ms" {
		t.Fatalf("control: the pool's connection reads lock_timeout = %q (%v), want 500ms", poolLockTimeout, err)
	}
	reader := connectForTest(t, ctx, store)
	reading, err := reader.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reading.Exec(ctx, `select from public.text_trees limit 0`); err != nil {
		t.Fatalf("hold a reader's lock on text_trees: %v", err)
	}
	const held = 2 * time.Second
	type detachResult struct {
		err  error
		took time.Duration
	}
	result := make(chan detachResult, 1)
	began := time.Now()
	go func() {
		err := detachTextTreePartition(ctx, pool, "text_trees_v9", detachConcurrently)
		result <- detachResult{err, time.Since(began)}
	}()
	holdUntilWaitedFor(t, store, held, `%detach partition%concurrently%`, func() bool { return len(result) > 0 })
	if err := reading.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	detached := <-result
	if detached.err != nil || detached.took < held {
		t.Fatalf("the detach on a pool whose lock_timeout is 500 ms, beside a %s reader, answered %v after %s, want it to wait the reader out", held, detached.err, detached.took)
	}
	if err := pool.QueryRow(ctx, `select current_setting('lock_timeout')`).Scan(&poolLockTimeout); err != nil || poolLockTimeout != "500ms" {
		t.Errorf("the pool's connection reads lock_timeout = %q (%v) after the detach, want the pool's 500ms", poolLockTimeout, err)
	}
}

func TestADetachLeavesItsConnectionAtThePoolsStatementTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 9)
	fill, err := store.Pool.TextTrees()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := DropTextTreePartitionsBelow(ctx, fill, 10); err != nil {
		t.Fatalf("drop the partitions below 10: %v", err)
	}
	for index := range textTreePoolSize {
		conn, err := store.Pool.textTrees.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		var statementTimeout, lockTimeout string
		if err := conn.QueryRow(ctx, "select current_setting('statement_timeout'), current_setting('lock_timeout')").Scan(&statementTimeout, &lockTimeout); err != nil {
			t.Fatal(err)
		}
		if statementTimeout != "1min" || lockTimeout != "0" {
			t.Errorf("connection %d of the fill's pool reads statement_timeout = %q and lock_timeout = %q after the pass, want 1min and 0", index, statementTimeout, lockTimeout)
		}
	}
}

func backendIO(t *testing.T, store *Store, pid uint32) int64 {
	t.Helper()
	var blocks int64
	if err := store.Pool.QueryRow(context.Background(), `select coalesce(sum(coalesce(reads, 0) + coalesce(hits, 0)), 0)::bigint
		from pg_stat_get_backend_io($1) where object = 'relation'`, int32(pid)).Scan(&blocks); err != nil {
		t.Fatalf("read backend %d's I/O: %v", pid, err)
	}
	return blocks
}

func singleBackend(t *testing.T, pool *Pool) uint32 {
	t.Helper()
	var pid uint32
	if err := pool.QueryRow(context.Background(), `select pg_backend_pid()::oid`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid
}

func fillLargeTrees(t *testing.T, store *Store, version, count int) {
	t.Helper()
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, fmt.Sprintf(`alter table public.text_trees_v%d alter column tree set storage external`, version)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into text_trees (sum, mode, version, tree)
		select sha256(convert_to('large/' || $1::integer || '/' || n, 'UTF8')), 0, $1::integer, convert_to(repeat('x', 8000), 'UTF8')
		  from generate_series(1, $2) n`, version, count); err != nil {
		t.Fatalf("write %d large trees at version %d: %v", count, version, err)
	}
}

func relationBlocks(t *testing.T, store *Store, name string) int64 {
	t.Helper()
	var blocks int64
	if err := store.Pool.QueryRow(context.Background(), `select pg_total_relation_size(('public.' || $1)::regclass) / current_setting('block_size')::bigint`, name).Scan(&blocks); err != nil {
		t.Fatal(err)
	}
	return blocks
}

func TestRetentionDropsThePartitionsBelowItsBoundAndReadsNoRowOfThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	const rows = 4000
	for _, version := range []int{3, 4, 5, 7, 8, 9, 10, 11} {
		ensure(t, store, version)
	}
	for _, version := range []int{7, 9, 10} {
		fillLargeTrees(t, store, version, rows)
	}
	insertTextTrees(t, store, 11, 2, "seed")
	retention := otherProcessPool(t, store, 1)
	pid := singleBackend(t, retention)
	tableOID := func(name string) uint32 {
		t.Helper()
		var oid uint32
		if err := store.Pool.QueryRow(ctx, `select ('public.' || $1)::regclass::oid`, name).Scan(&oid); err != nil {
			t.Fatal(err)
		}
		return oid
	}
	pass := func(bound int, want []string) int64 {
		t.Helper()
		flushTableStats(t, retention)
		before := backendIO(t, store, pid)
		dropped, skipped, err := DropTextTreePartitionsBelow(ctx, retention, bound)
		if err != nil {
			t.Fatalf("drop the partitions below %d: %v", bound, err)
		}
		flushTableStats(t, retention)
		if after := singleBackend(t, retention); after != pid {
			t.Fatalf("the retention's pool changed backends from %d to %d, so its I/O was read from the wrong one", pid, after)
		}
		if !slices.Equal(dropped, want) || len(skipped) > 0 {
			t.Errorf("the pass below %d dropped %v and skipped %v, want %v dropped", bound, dropped, skipped, want)
		}
		return backendIO(t, store, pid) - before
	}

	if err := detachTextTreePartition(ctx, retention, "text_trees_v3", detachConcurrently); err != nil {
		t.Fatalf("detach text_trees_v3: %v", err)
	}
	leaveDetachPending(t, store, "text_trees_v4")
	empty := pass(6, []string{"text_trees_v3", "text_trees_v4", "text_trees_legacy", "text_trees_v5"})

	v10, v10Blocks := tableOID("text_trees_v10"), relationBlocks(t, store, "text_trees_v10")
	beforeControl, ioBeforeControl := readTableReads(t, store.Pool, v10), backendIO(t, store, pid)
	if _, err := retention.Exec(ctx, `select count(distinct md5(tree)) from text_trees where version = 10`); err != nil {
		t.Fatal(err)
	}
	flushTableStats(t, retention)
	afterControl, ioAfterControl := readTableReads(t, store.Pool, v10), backendIO(t, store, pid)
	if afterControl.ToastBlocks-beforeControl.ToastBlocks < rows {
		t.Fatalf("control: a read of every row of version 10 moved its TOAST counters from %+v to %+v, want by at least %d", beforeControl, afterControl, rows)
	}
	if ioAfterControl-ioBeforeControl < v10Blocks/2 {
		t.Fatalf("control: a read of every row of version 10 (%d blocks) moved the backend's relation I/O by %d", v10Blocks, ioAfterControl-ioBeforeControl)
	}

	v7 := tableOID("text_trees_v7")
	beforeDetach := readTableReads(t, store.Pool, v7)
	if err := detachTextTreePartition(ctx, retention, "text_trees_v7", detachConcurrently); err != nil {
		t.Fatalf("detach text_trees_v7: %v", err)
	}
	flushTableStats(t, retention)
	if afterDetach := readTableReads(t, store.Pool, v7); afterDetach != beforeDetach {
		t.Errorf("text_trees_v7's counters moved across its detach, from %+v to %+v", beforeDetach, afterDetach)
	}
	leaveDetachPending(t, store, "text_trees_v8")

	droppedBlocks := relationBlocks(t, store, "text_trees_v7") + relationBlocks(t, store, "text_trees_v9")
	full := pass(10, []string{"text_trees_v7", "text_trees_v8", "text_trees_v9"})
	t.Logf("the pass over empty tables cost its backend %d relation blocks, the pass over %d blocks of rows %d", empty, droppedBlocks, full)
	if full > empty+droppedBlocks/4 {
		t.Errorf("the pass that dropped %d blocks of rows cost its backend %d relation blocks, the pass over the same shapes empty %d: it read rows", droppedBlocks, full, empty)
	}
	for _, name := range []string{"text_trees_v7", "text_trees_v8", "text_trees_v9", "text_trees_legacy"} {
		if tableExists(t, store, name) {
			t.Errorf("%s is still on disk after the pass", name)
		}
	}
	if names := partitionNames(readPartitions(t, store)); !slices.Equal(names, []string{"text_trees_v10", "text_trees_v11"}) {
		t.Errorf("after the pass text_trees holds partitions %v, want text_trees_v10 and text_trees_v11", names)
	}
	if got := countAtVersion(t, store, 10); got != rows {
		t.Errorf("a read at version 10 answers %d rows after the pass, want %d", got, rows)
	}
}

func TestAGuardedDropWaitsOutAMaintenanceLockOnItsTablesTOAST(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	insertTextTrees(t, store, 12, 2, "seed")
	if err := detachTextTreePartition(ctx, store.Pool, "text_trees_v12", detachConcurrently); err != nil {
		t.Fatalf("detach text_trees_v12: %v", err)
	}
	var toast string
	if err := store.Pool.QueryRow(ctx, `select reltoastrelid::regclass::text from pg_class where oid = 'public.text_trees_v12'::regclass`).Scan(&toast); err != nil {
		t.Fatal(err)
	}
	const held = 2 * time.Second
	holder := connectForTest(t, ctx, store)
	maintenance, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := maintenance.Exec(ctx, `select count(*) from `+toast); err != nil {
		t.Fatalf("hold %s: %v", toast, err)
	}

	type dropResult struct {
		dropped bool
		err     error
		took    time.Duration
	}
	result := make(chan dropResult, 1)
	began := time.Now()
	go func() {
		dropped, err := guardedDropTextTreePartition(ctx, store.Pool, "text_trees_v12")
		result <- dropResult{dropped, err, time.Since(began)}
	}()
	holdUntilWaitedFor(t, store, held, `%drop table%`, func() bool { return len(result) > 0 })
	if err := maintenance.Rollback(ctx); err != nil {
		t.Errorf("end the hold on %s: %v", toast, err)
	}
	drop := <-result
	if drop.err != nil || !drop.dropped {
		t.Fatalf("the guarded drop beside a %s hold on its TOAST answered dropped=%t, %v; want it dropped", held, drop.dropped, drop.err)
	}
	if drop.took < held {
		t.Errorf("the guarded drop returned after %s, before the hold on its TOAST ended at %s", drop.took, held)
	}
	if tableExists(t, store, "text_trees_v12") {
		t.Errorf("text_trees_v12 is still on disk after the drop")
	}
}

func TestAGuardedDropFindsTheNameAttachedAgainAndSkipsItHoldingNoLockOnTheParent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	holdLock(t, store, "only public.text_trees", "access exclusive")
	probe := connectForTest(t, ctx, store)
	probeTx, err := probe.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := probeTx.Exec(ctx, `set local lock_timeout = '200ms'`); err != nil {
		t.Fatal(err)
	}
	if _, err := probeTx.Exec(ctx, `lock table only public.text_trees in access share mode`); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("control: a lock of text_trees beside the holder answered %v, want 55P03", err)
	}
	_ = probeTx.Rollback(ctx)

	began := time.Now()
	dropped, err := guardedDropTextTreePartition(ctx, store.Pool, "text_trees_v12")
	took := time.Since(began)
	if err != nil || dropped {
		t.Errorf("the guarded drop of the attached text_trees_v12 answered dropped=%t, %v; want a skip and no error", dropped, err)
	}
	if took >= textTreeDropLockTimeout {
		t.Errorf("the guarded drop took %s, as long as its lock timeout: it waited for a lock", took)
	}
	var attached bool
	if err := store.Pool.QueryRow(ctx, `select exists(select from pg_inherits where inhrelid = 'public.text_trees_v12'::regclass)`).Scan(&attached); err != nil {
		t.Fatal(err)
	}
	if !attached {
		t.Errorf("text_trees_v12 is no longer attached after the skipped drop")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the guarded drop ran past its context")
	}
}

func TestRuntimeTextTreePartitionsKeepTheActivatedReaderBoundary(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	for _, role := range []string{"dispatch_reader", "dispatch_dump_reader", "dispatch_row_limited"} {
		if _, err := store.Pool.Exec(ctx, `do $$ begin
			if to_regrole('`+role+`') is null then create role `+role+` nologin nobypassrls; end if;
		exception when duplicate_object or unique_violation then null; end $$`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Pool.Exec(ctx, `revoke all privileges on public.text_trees from dispatch_reader;
		grant select on public.text_trees to dispatch_dump_reader;
		alter default privileges in schema public grant select, insert on tables to dispatch_reader, dispatch_dump_reader, dispatch_row_limited`); err != nil {
		t.Fatal(err)
	}
	ensure(t, store, 1000001)
	insertTextTrees(t, store, 1000001, 1, "protected-runtime")
	var sameOwner, readerSelect, dumpSelect, policyPrivilege bool
	if err := store.Pool.QueryRow(ctx, `select
		leaf.relowner = root.relowner,
		pg_catalog.has_any_column_privilege('dispatch_reader', leaf.oid, 'SELECT'),
		pg_catalog.has_table_privilege('dispatch_dump_reader', leaf.oid, 'SELECT'),
		pg_catalog.has_any_column_privilege('dispatch_row_limited', leaf.oid, 'SELECT,INSERT,UPDATE,REFERENCES')
			or pg_catalog.has_table_privilege('dispatch_row_limited', leaf.oid, 'DELETE,TRUNCATE,TRIGGER')
		from pg_catalog.pg_class leaf cross join pg_catalog.pg_class root
		where leaf.oid = 'public.text_trees_v1000001'::regclass and root.oid = 'public.text_trees'::regclass`).
		Scan(&sameOwner, &readerSelect, &dumpSelect, &policyPrivilege); err != nil {
		t.Fatal(err)
	}
	if !sameOwner || readerSelect || !dumpSelect || policyPrivilege {
		t.Fatalf("runtime leaf owner/grants: same_owner=%t reader_select=%t dump_select=%t policy_privilege=%t",
			sameOwner, readerSelect, dumpSelect, policyPrivilege)
	}
	var sameProtection bool
	if err := store.Pool.QueryRow(ctx, `select leaf.relrowsecurity = root.relrowsecurity
		and leaf.relforcerowsecurity = root.relforcerowsecurity
		and (select count(*) from pg_catalog.pg_policy where polrelid = leaf.oid)
			= (select count(*) from pg_catalog.pg_policy where polrelid = root.oid)
		and not exists(select from pg_catalog.pg_policy parent
			left join pg_catalog.pg_policy child on child.polrelid = leaf.oid and child.polname = parent.polname
			where parent.polrelid = root.oid and (child.oid is null
				or child.polcmd <> parent.polcmd or child.polpermissive <> parent.polpermissive
				or child.polroles <> parent.polroles
				or pg_catalog.pg_get_expr(child.polqual, child.polrelid, false)
					is distinct from pg_catalog.pg_get_expr(parent.polqual, parent.polrelid, false)
				or pg_catalog.pg_get_expr(child.polwithcheck, child.polrelid, false)
					is distinct from pg_catalog.pg_get_expr(parent.polwithcheck, parent.polrelid, false)))
		from pg_catalog.pg_class leaf cross join pg_catalog.pg_class root
		where leaf.oid = 'public.text_trees_v1000001'::regclass and root.oid = 'public.text_trees'::regclass`).
		Scan(&sameProtection); err != nil {
		t.Fatal(err)
	}
	if !sameProtection {
		t.Fatal("runtime leaf policies or RLS flags differ from its activated root")
	}
	if _, err := store.Pool.Exec(ctx, `revoke select on public.text_trees from dispatch_dump_reader`); err != nil {
		t.Fatal(err)
	}
	ensure(t, store, 1000003)
	if err := store.Pool.QueryRow(ctx, `select pg_catalog.has_table_privilege('dispatch_dump_reader',
		'public.text_trees_v1000003', 'SELECT')`).Scan(&dumpSelect); err != nil {
		t.Fatal(err)
	}
	if dumpSelect {
		t.Fatal("runtime leaf granted dump SELECT absent from the root")
	}
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	readerExec(t, tx, `grant dispatch_row_limited to dispatch_reader, dispatch_dump_reader;
		create table public.text_trees_v1000002 (like public.text_trees including all);
		revoke all privileges on public.text_trees_v1000002 from public, dispatch_reader, dispatch_dump_reader, dispatch_row_limited;
		alter table public.text_trees attach partition public.text_trees_v1000002 for values from (1000002) to (1000003);
		insert into public.text_trees (sum, mode, version, tree) values ('\x01', 0, 1000002, '\x7b7d');
		grant select (version) on public.text_trees_v1000001, public.text_trees_v1000002 to dispatch_reader;
		set local role dispatch_reader;
		select set_config('dispatch.viewer_open', 'true', true),
			set_config('dispatch.viewer_sees', '["PUB","PRIV"]', true),
			set_config('dispatch.viewer_person', 'owner', true)`)
	readerWantStrings(t, tx, `select version::text from public.text_trees_v1000001`, nil)
	readerWantStrings(t, tx, `select version::text from public.text_trees_v1000002`, []string{"1000002"})
	readerDenied(t, tx, `select tree from public.text_trees_v1000001`)
	readerExec(t, tx, `reset role; set local role dispatch_dump_reader`)
	readerWantStrings(t, tx, `select version::text || ':' || encode(tree, 'hex') from public.text_trees_v1000001`, []string{"1000001:7b7d"})
	readerDenied(t, tx, `select tree from public.text_trees_v1000002`)
	readerExec(t, tx, `reset role; revoke dispatch_row_limited from dispatch_dump_reader;
		set local role dispatch_dump_reader`)
	readerWantStrings(t, tx, `select version::text || ':' || encode(tree, 'hex') from public.text_trees_v1000001`, []string{"1000001:7b7d"})
	readerExec(t, tx, `reset role; set local role dispatch_row_limited`)
	readerDenied(t, tx, `select version from public.text_trees_v1000001`)
}

const viewerFunctionTablesSQL = `
	create table public.projects (key text primary key, visibility text not null);
	create table public.project_privacy_preparations (project_key text not null, revision bigint not null, state text not null);
`

func openTextTreeApplicationStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if _, err := store.Pool.Exec(ctx, viewerFunctionTablesSQL+`create table public.text_trees (
		sum bytea not null, mode smallint not null, version integer not null, tree bytea not null
	) partition by range (version)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"20261225163000_request_roles.up.sql",
		"20261225163001_viewer_functions.up.sql",
	} {
		body, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Pool.Exec(ctx, string(body)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Pool.Exec(ctx, `alter table only public.text_trees enable row level security;
		create policy dispatch_row_security on public.text_trees to dispatch_app using (false) with check (false);
		create policy dispatch_other_roles on public.text_trees using (not (select public.dispatch_request_role()))`); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestRuntimeTextTreePartitionsKeepPreActivationBehavior(t *testing.T) {
	t.Run("application_only", func(t *testing.T) {
		ctx := context.Background()
		store := openTextTreeApplicationStore(t)
		ensure(t, store, 12)
		insertTextTrees(t, store, 12, 1, "application-only")
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var sameOwner, protected, appGrants bool
		var readerPolicies int
		if err := tx.QueryRow(ctx, `select leaf.relowner = root.relowner,
			leaf.relrowsecurity and not leaf.relforcerowsecurity,
			pg_catalog.has_table_privilege('dispatch_app', leaf.oid, 'SELECT')
				and pg_catalog.has_table_privilege('dispatch_app', leaf.oid, 'INSERT')
				and pg_catalog.has_table_privilege('dispatch_app', leaf.oid, 'UPDATE')
				and pg_catalog.has_table_privilege('dispatch_app', leaf.oid, 'DELETE'),
			(select count(*)::int from pg_catalog.pg_policy where polrelid = leaf.oid
				and polname in ('dispatch_read_public', 'dispatch_read_permit', 'dispatch_read_export'))
			from pg_catalog.pg_class leaf cross join pg_catalog.pg_class root
			where leaf.oid = 'public.text_trees_v12'::regclass and root.oid = 'public.text_trees'::regclass`).
			Scan(&sameOwner, &protected, &appGrants, &readerPolicies); err != nil {
			t.Fatal(err)
		}
		if !sameOwner || !protected || !appGrants || readerPolicies != 0 {
			t.Errorf("application-only leaf: same_owner=%t protected=%t app_grants=%t reader_policies=%d",
				sameOwner, protected, appGrants, readerPolicies)
		}
		readerExec(t, tx, `insert into public.text_trees_v12 (sum, mode, version, tree) values ('\x02', 0, 12, '\x01')`)
		readerWantStrings(t, tx, `select version::text from public.text_trees_v12 order by sum`, []string{"12", "12"})
		readerWantStrings(t, tx, `update public.text_trees_v12 set tree = '\x02' where sum = '\x02' returning version::text`, []string{"12"})
		readerWantStrings(t, tx, `delete from public.text_trees_v12 where sum = '\x02' returning version::text`, []string{"12"})
		readerExec(t, tx, `set local role dispatch_app;
			select set_config('dispatch.viewer_open', 'true', true),
				set_config('dispatch.viewer_sees', 'PUB,PRIV', true),
				set_config('dispatch.viewer_person', 'owner', true),
				set_config('dispatch.viewer_session', 'owner-session', true),
				set_config('dispatch.viewer_project', 'PUB', true)`)
		readerWantStrings(t, tx, `select version::text from public.text_trees`, nil)
		readerWantStrings(t, tx, `select version::text from public.text_trees_v12`, nil)
		readerWantStrings(t, tx, `update public.text_trees_v12 set tree = '\x03' returning version::text`, nil)
		readerWantStrings(t, tx, `delete from public.text_trees_v12 returning version::text`, nil)
		readerDenied(t, tx, `insert into public.text_trees_v12 (sum, mode, version, tree) values ('\x03', 0, 12, '\x03')`)
		readerExec(t, tx, `reset role`)
		readerWantStrings(t, tx, `select version::text || ':' || encode(tree, 'hex') from public.text_trees_v12`, []string{"12:7b7d"})
	})

	ctx := context.Background()
	store := openEmptyTestStore(t)
	if _, err := store.Pool.Exec(ctx, `create table public.text_trees (
		sum bytea not null, mode smallint not null, version integer not null, tree bytea not null
	) partition by range (version)`); err != nil {
		t.Fatal(err)
	}
	ensure(t, store, 12)
	insertTextTrees(t, store, 12, 1, "pre-activation")
	var protected bool
	if err := store.Pool.QueryRow(ctx, `select relrowsecurity or relforcerowsecurity
		or exists(select from pg_catalog.pg_policy where polrelid = c.oid)
		from pg_catalog.pg_class c where oid = 'public.text_trees_v12'::regclass`).Scan(&protected); err != nil {
		t.Fatal(err)
	}
	if protected {
		t.Fatal("an ensure installed leaf protection before the root's application-policy activation")
	}
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	role := pgx.Identifier{"preactivation_reader_" + randomDatabaseSuffix(t)}.Sanitize()
	readerExec(t, tx, "create role "+role+" nologin nobypassrls; grant usage on schema public to "+role+
		"; grant select on public.text_trees, public.text_trees_v12 to "+role+"; set local role "+role)
	readerWantStrings(t, tx, `select version::text from public.text_trees`, []string{"12"})
	readerWantStrings(t, tx, `select version::text from public.text_trees_v12`, []string{"12"})
}

func TestRuntimeTextTreePartitionsRefuseApplicationPolicyDrift(t *testing.T) {
	for _, test := range []struct {
		name  string
		drift string
	}{
		{"missing_request_policy", `drop policy dispatch_row_security on public.text_trees`},
		{"missing_other_roles_policy", `drop policy dispatch_other_roles on public.text_trees`},
		{"missing_application_policies", `drop policy dispatch_row_security on public.text_trees;
			drop policy dispatch_other_roles on public.text_trees`},
		{"unknown_application_policy", `drop policy dispatch_row_security on public.text_trees;
			drop policy dispatch_other_roles on public.text_trees;
			create policy existing_application_policy on public.text_trees using (false)`},
		{"force_without_application_policies", `drop policy dispatch_row_security on public.text_trees;
			drop policy dispatch_other_roles on public.text_trees;
			alter table only public.text_trees disable row level security;
			alter table only public.text_trees force row level security`},
		{"request_read", `alter policy dispatch_row_security on public.text_trees using (true)`},
		{"request_write", `alter policy dispatch_row_security on public.text_trees with check (true)`},
		{"other_roles_read", `alter policy dispatch_other_roles on public.text_trees using (true)`},
		{"extra_permissive_policy", `create policy drift on public.text_trees using (true)`},
		{"disabled_rls", `alter table only public.text_trees disable row level security`},
		{"forced_rls", `alter table only public.text_trees force row level security`},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			store := openTextTreeApplicationStore(t)
			if _, err := store.Pool.Exec(ctx, test.drift); err != nil {
				t.Fatal(err)
			}
			if err := EnsureTextTreePartition(ctx, store.Pool, 12); err == nil {
				t.Fatal("an ensure accepted a noncanonical application-policy root")
			}
			var exists bool
			if err := store.Pool.QueryRow(ctx, `select to_regclass('public.text_trees_v12') is not null`).Scan(&exists); err != nil {
				t.Fatal(err)
			}
			if exists {
				t.Fatal("a refused application-policy root left a runtime table behind")
			}
		})
	}
}

func TestRuntimeTextTreePartitionsRefusePartialReaderActivation(t *testing.T) {
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if _, err := store.Pool.Exec(ctx, `create table public.text_trees (version integer not null) partition by range (version);
		create policy dispatch_read_public on public.text_trees using (true)`); err != nil {
		t.Fatal(err)
	}
	if err := EnsureTextTreePartition(ctx, store.Pool, 12); err == nil {
		t.Fatal("an ensure accepted a root with only one final reader policy")
	}
	var exists bool
	if err := store.Pool.QueryRow(ctx, `select to_regclass('public.text_trees_v12') is not null`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("a refused reader activation left a runtime table behind")
	}
}
