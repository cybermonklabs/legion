package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

// otherProcessPool is a pool of the test's own on store's database, holding at most size
// connections: another process's pool, with a set of ensured versions of its own.
func otherProcessPool(t *testing.T, store *Store, size int32) *Pool {
	t.Helper()
	return tracedProcessPool(t, store, size, nil)
}

// tracedProcessPool is otherProcessPool with tracer on each of its connections, where tracer is not
// nil.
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

// finalizeCounter counts the DETACH ... FINALIZE statements run on the connections it traces.
type finalizeCounter struct {
	mu    sync.Mutex
	count int
}

func (f *finalizeCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(strings.ToLower(data.SQL), "detach partition") && strings.Contains(strings.ToLower(data.SQL), "finalize") {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.count++
	}
	return ctx
}

func (f *finalizeCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// partitionNames is the names of partitions, in their order.
func partitionNames(partitions []TextTreePartition) []string {
	names := make([]string, 0, len(partitions))
	for _, p := range partitions {
		names = append(names, p.Name)
	}
	return names
}

// readPartitions is TextTreePartitions on store's pool, failing t on an error.
func readPartitions(t *testing.T, store *Store) []TextTreePartition {
	t.Helper()
	partitions, err := TextTreePartitions(context.Background(), store.Pool)
	if err != nil {
		t.Fatalf("read the partitions of text_trees: %v", err)
	}
	return partitions
}

// partitionNamed is the partition of text_trees named name, failing t where there is none.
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

// ensure is EnsureTextTreePartition on store's pool, failing t on an error.
func ensure(t *testing.T, store *Store, version int) {
	t.Helper()
	if err := EnsureTextTreePartition(context.Background(), store.Pool, version); err != nil {
		t.Fatalf("make the partition of version %d: %v", version, err)
	}
}

// leaveDetachPending starts a concurrent detach of the partition name and ends it while the
// detach waits for a transaction that holds a lock on text_trees, after its first step committed:
// the partition is left pending (pg_inherits.inhdetachpending), as a detach that ran past its
// statement_timeout or whose process died leaves it.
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
	if !isSQLState(err, "57014") {
		t.Fatalf("the detach of %s beside a holder of text_trees answered %v, want its statement timeout 57014", name, err)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if p := partitionNamed(t, store, name); !p.DetachPending {
		t.Fatalf("control: %s is %+v after the interrupted detach, want its detach pending", name, p)
	}
}

// A row no partition covers is told from a CHECK violation by the error's fields, not its words:
// Postgres refuses the first with 23514 naming text_trees and no constraint, and the second with
// 23514 naming a partition and the constraint. The CHECK constraint here is named so that its
// violation's message reads "no partition of relation", which a test of the message would take for
// the routing error; messages are also translated under lc_messages.
func TestARowNoPartitionCoversIsToldFromACheckViolationByItsFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	if _, err := store.Pool.Exec(ctx, `alter table public.text_trees add constraint "no partition of relation" check (mode <> 9)`); err != nil {
		t.Fatal(err)
	}
	_, checkErr := store.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256('check'), 9, 12, '\x7b7d')`)
	if !isSQLState(checkErr, "23514") {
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

// A partition's bound reads as the catalog writes it: the legacy partition's from MINVALUE, below
// every version, and a version's from N to N+1.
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

// An ensure of a version no partition covers makes text_trees_v<N> for it alone, which a row of
// that version is stored in; a second ensure, and an ensure of a version the legacy partition
// covers, make none.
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
	// The partition carries the parent's key and version index.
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

// The pool Open returns - production's - keeps the versions it has made the partition of, and its
// display tree fill's pool shares that set: a second ensureTextTreePartitionOnce of a version on
// either reads nothing and takes no key. Another process holds textTreePartitionLockKey while they
// run, so an ensure that took the key again would wait out textTreeEnsureLockTimeout and fail with
// 55P03. The control is a full ensure of a version no partition covers yet beside the same holder,
// which takes the key to make one and fails so.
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
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, textTreePartitionLockKey); err != nil {
		t.Fatalf("hold the partition key: %v", err)
	}
	defer func() {
		if _, err := holder.Exec(ctx, `select pg_advisory_unlock($1)`, textTreePartitionLockKey); err != nil {
			t.Errorf("give the partition key back: %v", err)
		}
	}()
	if err := EnsureTextTreePartition(ctx, store.Pool, version+1); !IsLockNotAvailable(err) {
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

// Eight sessions of as many processes ensuring one version at once make one partition, and none of
// them fails: the advisory lock serializes them, and each reads the catalog only once it holds it.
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

// An ensure of a version only a partition whose detach is pending covers - a newer build's retention
// was interrupted detaching it, and a rollback brought back a build at that version - finishes the
// detach with FINALIZE and attaches the same table again for its bound, with its rows. FINALIZE
// leaves a CHECK constraint matching the bound, so the attach reads none of them. An ensure that
// refused instead would leave the rolled-back build unable to store at its version, and its fill,
// which stores through the ensure, unable to reach the retention that would attach it.
func TestAnEnsureOfAVersionOnlyAPendingPartitionCoversAttachesTheSameTableAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	insertTextTrees(t, store, 12, 5, "seed")
	var before uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees_v12'::regclass::oid`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	leaveDetachPending(t, store, "text_trees_v12")
	reads := readTableReads(t, store.Pool, before)

	if err := EnsureTextTreePartition(ctx, store.Pool, 12); err != nil {
		t.Fatalf("an ensure of version 12 while text_trees_v12's detach is pending: %v", err)
	}
	flushTableStats(t, store.Pool)
	if after := readTableReads(t, store.Pool, before); after.SeqScans != reads.SeqScans || after.HeapBlocks != reads.HeapBlocks {
		t.Errorf("text_trees_v12's counters moved across the ensure, from %+v to %+v: its attach read its rows", reads, after)
	}
	if p := partitionNamed(t, store, "text_trees_v12"); p.DetachPending || p.From != 12 || p.To != 13 {
		t.Errorf("text_trees_v12 is %+v after the ensure, want it attached from 12 to 13", p)
	}
	var after uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees_v12'::regclass::oid`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("the ensure attached table %d, want the pending table %d again", after, before)
	}
	if got := countAtVersion(t, store, 12); got != 5 {
		t.Errorf("a read at version 12 answers %d rows after the ensure, want the 5 the pending partition held", got)
	}
}

// A store on the request path at a version only a detach-pending partition covers returns at once,
// naming the partition: it runs no FINALIZE, which waits for every older snapshot in the database,
// so it holds no connection of its pool. Here a repeatable-read transaction older than any FINALIZE
// stays open, eight stores at version 12 start on a pool of four connections, and a plain read on
// that pool a second later answers at once. The partition stays pending for the boot or the fill.
func TestAStoreAtAVersionOnlyAPendingPartitionCoversReturnsAtOnceHoldingNoConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	insertTextTrees(t, store, 12, 5, "seed")
	leaveDetachPending(t, store, "text_trees_v12")
	old := connectForTest(t, ctx, store)
	snapshot, err := old.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = snapshot.Rollback(context.Background()) })
	if _, err := snapshot.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	pool := otherProcessPool(t, store, 4)
	controlBegan := time.Now()
	if _, err := pool.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	control := time.Since(controlBegan)

	type storeResult struct {
		err  error
		took time.Duration
	}
	results := make(chan storeResult, 8)
	began := time.Now()
	for index := range 8 {
		go func() {
			err := InsertTextTrees(ctx, pool, 12, func(ctx context.Context) error {
				_, err := pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree)
					values (sha256(convert_to('store/' || $1::integer, 'UTF8')), 0, 12, '\x7b7d')`, index)
				return err
			})
			results <- storeResult{err, time.Since(began)}
		}()
	}
	time.Sleep(time.Second)
	readBegan := time.Now()
	_, readErr := pool.Exec(ctx, `select 1`)
	read := time.Since(readBegan)
	for range 8 {
		stored := <-results
		if stored.err == nil || !strings.Contains(stored.err.Error(), "text_trees_v12") {
			t.Errorf("a store at version 12 while only the pending text_trees_v12 covers it answered %v, want an error naming text_trees_v12", stored.err)
		}
		if stored.took > 5*time.Second {
			t.Errorf("a store at version 12 ended after %s: it waited", stored.took)
		}
	}
	if readErr != nil || read > time.Second {
		t.Errorf("a read on the pool a second after the stores took %s (%v), against %s on the idle pool: the stores held its connections", read, readErr, control)
	}
	if p := partitionNamed(t, store, "text_trees_v12"); !p.DetachPending {
		t.Errorf("text_trees_v12 is %+v after the stores, want it still pending: no store repairs it", p)
	}
}

// waitForFinalizeWaiting waits until another backend runs a DETACH ... FINALIZE that waits on a lock
// while it holds ACCESS EXCLUSIVE on the partition name.
func waitForFinalizeWaiting(t *testing.T, store *Store, name string) {
	t.Helper()
	ctx := context.Background()
	testwait.Until(t, "a FINALIZE to wait, holding "+name, func() (bool, bool) {
		var waiting bool
		if err := store.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity a
			where a.datname = current_database() and a.pid <> pg_backend_pid() and a.wait_event_type = 'Lock'
			  and a.query ilike '%detach partition%finalize%'
			  and exists(select from pg_locks l where l.pid = a.pid and l.locktype = 'relation' and l.granted
			             and l.relation = to_regclass('public.' || $1) and l.mode = 'AccessExclusiveLock'))`, name).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
}

// A store on the request path while a repair's FINALIZE waits for an older snapshot - holding
// ACCESS EXCLUSIVE on the pending partition the whole time - returns at once: its read of the
// partitions opens none of them. At a version only the pending partition covers it answers with an
// error naming it; at a version an attached partition covers it stores. The control is the same
// two stores with no repair running.
func TestAStoreBesideARepairWhoseFinalizeWaitsReturnsAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	ensure(t, store, 13)
	leaveDetachPending(t, store, "text_trees_v12")
	stores := func(label string) (pendingTook, coveredTook time.Duration) {
		t.Helper()
		pool := otherProcessPool(t, store, 2)
		began := time.Now()
		err := InsertTextTrees(ctx, pool, 12, func(ctx context.Context) error {
			_, err := pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256(convert_to($1, 'UTF8')), 0, 12, '\x7b7d')`, label)
			return err
		})
		pendingTook = time.Since(began)
		if err == nil || !strings.Contains(err.Error(), "text_trees_v12") {
			t.Errorf("%s: a store at version 12 answered %v, want an error naming the pending text_trees_v12", label, err)
		}
		began = time.Now()
		if err := InsertTextTrees(ctx, pool, 13, func(ctx context.Context) error {
			_, err := pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256(convert_to($1, 'UTF8')), 0, 13, '\x7b7d')`, label)
			return err
		}); err != nil {
			t.Errorf("%s: a store at version 13 answered %v, want it stored", label, err)
		}
		return pendingTook, time.Since(began)
	}
	controlPending, controlCovered := stores("no repair running")

	old := connectForTest(t, ctx, store)
	snapshot, err := old.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = snapshot.Rollback(context.Background()) })
	if _, err := snapshot.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	repaired := make(chan error, 1)
	repair := otherProcessPool(t, store, 1)
	go func() { repaired <- EnsureTextTreePartition(ctx, repair, 12) }()
	waitForFinalizeWaiting(t, store, "text_trees_v12")

	pendingTook, coveredTook := stores("beside a repair")
	if pendingTook > time.Second || coveredTook > time.Second {
		t.Errorf("beside a repair whose FINALIZE waits, the store at the pending version took %s and the one at a covered version %s, against %s and %s with no repair running: they waited on the FINALIZE",
			pendingTook, coveredTook, controlPending, controlCovered)
	}
	if err := snapshot.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-repaired; err != nil {
		t.Errorf("the repair once the old snapshot ended answered %v, want it done", err)
	}
}

// A try of the partition key that fails after Postgres may have granted it - here the statement
// takes the key and answers two columns where one is read - leaves no connection of the pool
// holding the key: the connection is closed, not released. The control is a successful hold, during
// which another session sees the key held.
func TestAFailedTryOfThePartitionKeyLeavesNoPooledConnectionHoldingIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	pool := otherProcessPool(t, store, 1)
	keyHolders := func() int {
		t.Helper()
		var holders int
		if err := store.Pool.QueryRow(ctx, `select count(*)::int from pg_locks
			where locktype = 'advisory' and granted and database = (select oid from pg_database where datname = current_database())
			  and ((classid::bigint << 32) | objid::bigint) = $1`, textTreePartitionLockKey).Scan(&holders); err != nil {
			t.Fatal(err)
		}
		return holders
	}
	if err := holdTextTreePartitionKey(ctx, pool, textTreePartitionKeyTry, func(*pgxpool.Conn) error {
		if held := keyHolders(); held != 1 {
			t.Errorf("control: while a hold runs, %d sessions hold the partition key, want 1", held)
		}
		return nil
	}); err != nil {
		t.Fatalf("control: hold the partition key: %v", err)
	}

	err := holdTextTreePartitionKey(ctx, pool, `select pg_try_advisory_lock($1), 1`, func(*pgxpool.Conn) error {
		t.Error("the hold ran its work although its try failed")
		return nil
	})
	if err == nil {
		t.Fatal("a try that answers two columns where one is read succeeded, want its error")
	}
	deadline := time.Now().Add(10 * time.Second)
	for keyHolders() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("10 s after a failed try of the partition key, %d sessions still hold it: the pool kept the connection", keyHolders())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A hold whose work panics gives the key back before the panic goes on: the pool keeps no
// connection that holds it, and the next hold on the same one-connection pool takes it at once
// rather than waiting for a connection the panic kept.
func TestAHoldOfThePartitionKeyWhoseWorkPanicsGivesTheKeyBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	pool := otherProcessPool(t, store, 1)
	keyHolders := func() int {
		t.Helper()
		var holders int
		if err := store.Pool.QueryRow(ctx, `select count(*)::int from pg_locks
			where locktype = 'advisory' and granted and database = (select oid from pg_database where datname = current_database())
			  and ((classid::bigint << 32) | objid::bigint) = $1`, textTreePartitionLockKey).Scan(&holders); err != nil {
			t.Fatal(err)
		}
		return holders
	}
	recovered := func() (value any) {
		defer func() { value = recover() }()
		_ = holdTextTreePartitionKey(ctx, pool, textTreePartitionKeyTry, func(*pgxpool.Conn) error {
			if held := keyHolders(); held != 1 {
				t.Errorf("control: while the hold runs, %d sessions hold the partition key, want 1", held)
			}
			panic("the work of a hold panics")
		})
		return nil
	}()
	if recovered == nil {
		t.Fatal("the hold's panic did not reach its caller")
	}
	if held := keyHolders(); held != 0 {
		t.Errorf("after a hold whose work panicked, %d sessions hold the partition key, want none", held)
	}
	next, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := holdTextTreePartitionKey(next, pool, textTreePartitionKeyTry, func(*pgxpool.Conn) error { return nil }); err != nil {
		t.Errorf("the next hold on the same one-connection pool answered %v, want it to take the key", err)
	}
}

// Eight processes repairing one pending partition at once - eight boots, say - finish its detach
// once: the session-level partition key lets one of them run FINALIZE and the attach, and each of
// the others either finds it attached or skips the repair for its next attempt. None fails on a
// lock timeout.
func TestConcurrentRepairsOfOnePendingPartitionFinalizeItOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	insertTextTrees(t, store, 12, 5, "seed")
	leaveDetachPending(t, store, "text_trees_v12")
	finalizes := &finalizeCounter{}
	pools := make([]*Pool, 8)
	for index := range pools {
		pools[index] = tracedProcessPool(t, store, 1, finalizes)
	}
	start := make(chan struct{})
	errs := make(chan error, len(pools))
	var repairs sync.WaitGroup
	for _, pool := range pools {
		repairs.Go(func() {
			<-start
			errs <- EnsureTextTreePartition(ctx, pool, 12)
		})
	}
	close(start)
	repairs.Wait()
	close(errs)
	for err := range errs {
		if err != nil && !errors.Is(err, ErrTextTreePartitionRepairBusy) {
			t.Errorf("a repair beside seven others answered %v, want success or ErrTextTreePartitionRepairBusy", err)
		}
	}
	if finalizes.count != 1 {
		t.Errorf("eight repairs ran FINALIZE %d times, want once", finalizes.count)
	}
	if p := partitionNamed(t, store, "text_trees_v12"); p.DetachPending || p.From != 12 || p.To != 13 {
		t.Errorf("text_trees_v12 is %+v after the repairs, want it attached from 12 to 13", p)
	}
	if got := countAtVersion(t, store, 12); got != 5 {
		t.Errorf("a read at version 12 answers %d rows after the repairs, want the 5 it held", got)
	}
}

// A FINALIZE of a pending partition waits for every snapshot older than it in the database while it
// holds SHARE UPDATE EXCLUSIVE on text_trees, which holds back an ensure's ATTACH. It is bounded at
// 15 s (textTreeDetachTimeout, its statement and its lock timeout alike), which ends it with 55P03 or
// 57014, whichever Postgres reaches first, so an ensure that tries again meanwhile succeeds once it
// ends: within the boot's 60 s window.
func TestAFinalizeBesideAnEnsureEndsAtItsBoundAndTheEnsureSucceedsAfterIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	leaveDetachPending(t, store, "text_trees_v12")

	// A snapshot older than the FINALIZE's: a repeatable-read transaction that has read, and a
	// transaction id committed after it, so the FINALIZE's own snapshot is newer.
	old := connectForTest(t, ctx, store)
	snapshot, err := old.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = snapshot.Rollback(context.Background()) })
	if _, err := snapshot.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}

	retention := otherProcessPool(t, store, 1)
	finalizeBegan := time.Now()
	finalized := make(chan error, 1)
	var finalizeTook time.Duration
	go func() {
		_, _, err := DropTextTreePartitionsBelow(ctx, retention, 0)
		finalizeTook = time.Since(finalizeBegan)
		finalized <- err
	}()
	// The ensures start once the FINALIZE waits for the old snapshot. The control is read at that
	// moment: its backend holds SHARE UPDATE EXCLUSIVE on text_trees, which an ensure's ATTACH waits
	// for, and the partition key, which an ensure's make waits for.
	testwait.Until(t, "the FINALIZE to wait for the older snapshot, holding text_trees and the partition key", func() (bool, bool) {
		var waiting bool
		if err := store.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity a
			where a.datname = current_database() and a.pid <> pg_backend_pid() and a.wait_event_type = 'Lock'
			  and a.query ilike '%detach partition%finalize%'
			  and exists(select from pg_locks l where l.pid = a.pid and l.locktype = 'relation' and l.granted
			             and l.relation = 'public.text_trees'::regclass and l.mode = 'ShareUpdateExclusiveLock')
			  and exists(select from pg_locks k where k.pid = a.pid and k.locktype = 'advisory' and k.granted))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})

	var finalizeErr error
	finalizeEnded := false
	for {
		select {
		case finalizeErr = <-finalized:
			finalizeEnded = true
		default:
		}
		err := EnsureTextTreePartition(ctx, store.Pool, 14)
		if err == nil {
			break
		}
		if !isSQLState(err, "55P03") {
			t.Fatalf("an ensure of version 14 beside the FINALIZE answered %v, want a lock timeout or success", err)
		}
		if time.Since(finalizeBegan) > time.Minute {
			t.Fatalf("an ensure of version 14 still timed out on its lock a minute after the FINALIZE began")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !finalizeEnded {
		finalizeErr = <-finalized
	}
	if !isSQLState(finalizeErr, "55P03") && !isSQLState(finalizeErr, "57014") {
		t.Errorf("the FINALIZE beside an older snapshot answered %v, want its lock or statement timeout (55P03 or 57014)", finalizeErr)
	}
	if finalizeTook < textTreeDetachTimeout || finalizeTook > textTreeDetachTimeout+10*time.Second {
		t.Errorf("the FINALIZE ended after %s, want about its bound %s", finalizeTook, textTreeDetachTimeout)
	}
	if p := partitionNamed(t, store, "text_trees_v14"); p.DetachPending {
		t.Errorf("text_trees_v14 is %+v, want it attached", p)
	}

	// With the old snapshot gone, the next pass, whose bound is above version 12, finishes the
	// pending detach and drops the table, and the empty legacy partition after it.
	if err := snapshot.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	dropped, skipped, err := DropTextTreePartitionsBelow(ctx, retention, 13)
	if err != nil {
		t.Fatalf("the pass after the old snapshot ended: %v", err)
	}
	if names := dropped; !slices.Equal(names, []string{"text_trees_v12", "text_trees_legacy"}) || len(skipped) > 0 {
		t.Errorf("the pass after the old snapshot ended dropped %v, want text_trees_v12 and text_trees_legacy", names)
	}
	if tableExists(t, store, "text_trees_v12") {
		t.Errorf("text_trees_v12 exists after its detach was finished and dropped")
	}
}

// A partition left pending whose versions the bound keeps - its detach was interrupted, and then a
// rollback brought back a build that reads that version - is finished with FINALIZE and attached
// again, not dropped: FINALIZE leaves a CHECK constraint matching the partition's bound, so the
// ATTACH reads no row, and the version keeps its trees.
func TestAPendingPartitionTheBoundKeepsIsAttachedAgainWithItsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	insertTextTrees(t, store, 12, 5, "seed")
	leaveDetachPending(t, store, "text_trees_v12")
	var v12 uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees_v12'::regclass::oid`).Scan(&v12); err != nil {
		t.Fatal(err)
	}
	retention := otherProcessPool(t, store, 1)
	before := readTableReads(t, store.Pool, v12)

	dropped, skipped, err := DropTextTreePartitionsBelow(ctx, retention, 12)
	if err != nil {
		t.Fatalf("the pass below 12: %v", err)
	}
	flushTableStats(t, retention)
	// The counters first: the read of the rows below moves them.
	if after := readTableReads(t, store.Pool, v12); after.SeqScans != before.SeqScans || after.HeapBlocks != before.HeapBlocks {
		t.Errorf("text_trees_v12's counters moved across the pass, from %+v to %+v: its attach read its rows", before, after)
	}
	if slices.Contains(dropped, "text_trees_v12") || len(skipped) > 0 {
		t.Errorf("the pass below 12 dropped %v and skipped %v, want text_trees_v12 in neither", dropped, skipped)
	}
	if p := partitionNamed(t, store, "text_trees_v12"); p.DetachPending || p.From != 12 || p.To != 13 {
		t.Errorf("text_trees_v12 is %+v after the pass, want it attached from 12 to 13", p)
	}
	if got := countAtVersion(t, store, 12); got != 5 {
		t.Errorf("a read at version 12 answers %d rows after the pass, want the 5 it held", got)
	}

	// The control: the same counters see an ATTACH that scans. text_trees_v13, detached with its
	// rows, loses the CHECK its detach left, and its ATTACH then reads its rows to prove the bound.
	ensure(t, store, 13)
	insertTextTrees(t, store, 13, 5, "seed")
	if err := detachTextTreePartition(ctx, retention, "text_trees_v13", detachConcurrently); err != nil {
		t.Fatalf("detach text_trees_v13: %v", err)
	}
	var check string
	if err := store.Pool.QueryRow(ctx, `select conname::text from pg_constraint
		where conrelid = 'public.text_trees_v13'::regclass and contype = 'c'`).Scan(&check); err != nil {
		t.Fatalf("control: read the CHECK the detach of text_trees_v13 left: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `alter table public.text_trees_v13 drop constraint `+pgx.Identifier{check}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	var v13 uint32
	if err := store.Pool.QueryRow(ctx, `select 'public.text_trees_v13'::regclass::oid`).Scan(&v13); err != nil {
		t.Fatal(err)
	}
	unchecked := readTableReads(t, store.Pool, v13)
	if _, err := retention.Exec(ctx, `alter table public.text_trees attach partition public.text_trees_v13 for values from (13) to (14)`); err != nil {
		t.Fatalf("control: attach text_trees_v13 without its CHECK: %v", err)
	}
	flushTableStats(t, retention)
	if scanned := readTableReads(t, store.Pool, v13); scanned.SeqScans == unchecked.SeqScans && scanned.HeapBlocks == unchecked.HeapBlocks {
		t.Errorf("control: an ATTACH of text_trees_v13 without its CHECK left its counters at %+v, so they cannot show that the re-attach read no row", scanned)
	}
}

// A pass that ends between a partition's detach and its DROP - the DROP's timeout, a pod killed
// in a roll, ctx ending - leaves a standalone table, since the detach commits; the next pass drops
// it before it detaches anything. A standalone table of a version at or above the bound stays.
func TestAPassThatEndsBetweenTheDetachAndTheDropLeavesATableTheNextPassDrops(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	for _, version := range []int{9, 10, 11} {
		ensure(t, store, version)
		insertTextTrees(t, store, version, 2, "seed")
	}
	// The pass that ends after its detach: the detach is the pass's own step.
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

// An ensure of a version whose name a standalone table holds - a detach that ended before its
// DROP, and a rollback that needs the version again - drops that table, whose rows are a cache, and
// makes the partition afresh.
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

// A detach of a table that is no partition any more - someone else finished it (42P01, "is not a
// partition of relation") - is no error: the pass goes on to the guarded drop.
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

// A concurrent detach beside a reader that holds text_trees for 4 s waits the reader out and
// detaches: its lock timeout is as long as its statement timeout, since no read or store waits on
// it. The reader's transaction stays on the test goroutine; the detach runs on a goroutine of its own.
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
	time.Sleep(held)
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

// The detach's 15 s statement_timeout and lock_timeout are session SETs on one connection, which
// the pass resets: every connection of the display tree fill's pool reads the pool's own minute and
// no lock_timeout after a pass that detached.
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

// backendIO is the relation blocks a backend found in shared buffers or read into them, summed over
// every context (pg_stat_get_backend_io; pg_stat_io has no relation column).
func backendIO(t *testing.T, store *Store, pid uint32) int64 {
	t.Helper()
	var blocks int64
	if err := store.Pool.QueryRow(context.Background(), `select coalesce(sum(coalesce(reads, 0) + coalesce(hits, 0)), 0)::bigint
		from pg_stat_get_backend_io($1) where object = 'relation'`, int32(pid)).Scan(&blocks); err != nil {
		t.Fatalf("read backend %d's I/O: %v", pid, err)
	}
	return blocks
}

// singleBackend is pool's one backend's pid, with pool holding at most one connection.
func singleBackend(t *testing.T, pool *Pool) uint32 {
	t.Helper()
	var pid uint32
	if err := pool.QueryRow(context.Background(), `select pg_backend_pid()::oid`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid
}

// fillLargeTrees writes count rows of version, each with a tree of 8,000 bytes stored out of line
// and uncompressed, so each row costs about a TOAST page to read.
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

// relationBlocks is the blocks of the table name, its TOAST table and every index of both.
func relationBlocks(t *testing.T, store *Store, name string) int64 {
	t.Helper()
	var blocks int64
	if err := store.Pool.QueryRow(context.Background(), `select pg_total_relation_size(('public.' || $1)::regclass) / current_setting('block_size')::bigint`, name).Scan(&blocks); err != nil {
		t.Fatal(err)
	}
	return blocks
}

// Retention with partitions for 9, 10 and 11 and a bound of 10 drops the 9 partition and keeps 10
// and 11, and reads no row of what it drops: across the detach, the partition's own counters do not
// move; across the whole pass, the dropping backend's relation I/O is catalog work, no more than a
// pass that drops the same shapes empty, far below the dropped partitions' blocks. It finishes the
// pending detach of 8 first, and drops the standalone table of 7 a pass left behind. The scan
// counters are compared across the retention's steps alone: making a partition with LIKE ...
// INCLUDING ALL and attaching it empty each add one seq_scan.
//
// The I/O counts hits as well as reads (pg_stat_get_backend_io): the rows were just written, so
// they sit in shared buffers, and a read of them would be hits alone. Dispatch's catalog is large,
// so a detach or a drop costs hundreds of catalog blocks; the empty pass measures that in the run.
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

	// The baseline: the same shapes, empty - a standalone table, a pending detach, and a detach -
	// and the legacy partition.
	if err := detachTextTreePartition(ctx, retention, "text_trees_v3", detachConcurrently); err != nil {
		t.Fatalf("detach text_trees_v3: %v", err)
	}
	leaveDetachPending(t, store, "text_trees_v4")
	empty := pass(6, []string{"text_trees_v3", "text_trees_v4", "text_trees_legacy", "text_trees_v5"})

	// Controls, on the retention's own backend: a read of the rows of 10 moves 10's counters, and
	// moves the backend's relation I/O by at least half of 10's blocks. Both instruments see a read
	// of rows.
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

	// The detach reads no row: the partition's counters stand still across it.
	v7 := tableOID("text_trees_v7")
	beforeDetach := readTableReads(t, store.Pool, v7)
	if err := detachTextTreePartition(ctx, retention, "text_trees_v7", detachConcurrently); err != nil {
		t.Fatalf("detach text_trees_v7: %v", err)
	}
	flushTableStats(t, retention)
	if afterDetach := readTableReads(t, store.Pool, v7); afterDetach != beforeDetach {
		t.Errorf("text_trees_v7's counters moved across its detach, from %+v to %+v", beforeDetach, afterDetach)
	}
	// Only one partition can be pending at a time, so 8's detach is left pending after 7's.
	leaveDetachPending(t, store, "text_trees_v8")

	// The pass: the standalone 7 first, the pending 8, then 9.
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

// A guarded drop of a standalone table waits out maintenance on the table's TOAST and indexes,
// which its DROP locks beside the table: an autovacuum of a detached partition's TOAST holds SHARE
// UPDATE EXCLUSIVE on it, and Postgres cancels a routine one only after deadlock_timeout (1 s), the
// guard's lock timeout on the table itself. LOCK TABLE refuses a TOAST relation, so here another
// session holds it with a read of it in a transaction it keeps open for 2 s; the drop waits for it
// and drops the table. The drop runs on a goroutine of its own, on the store's pool; the holder's
// connection stays on the test goroutine, which rolls it back and then reads the drop's result.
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
	time.Sleep(held)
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

// A guarded drop that finds its table attached again - an ensure made and attached a table of the
// name between retention's read and its DROP - skips it, and takes no lock on text_trees while it
// looks: with every lock on text_trees itself held off by another transaction (LOCK TABLE ONLY, so
// the holder holds no partition), it answers at once.
func TestAGuardedDropFindsTheNameAttachedAgainAndSkipsItHoldingNoLockOnTheParent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	holdLock(t, store, "only public.text_trees", "access exclusive")
	// Control: the holder holds off any lock on text_trees, so a guard that took one would wait for
	// its lock_timeout and answer 55P03.
	probe := connectForTest(t, ctx, store)
	probeTx, err := probe.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := probeTx.Exec(ctx, `set local lock_timeout = '200ms'`); err != nil {
		t.Fatal(err)
	}
	if _, err := probeTx.Exec(ctx, `lock table only public.text_trees in access share mode`); !isSQLState(err, "55P03") {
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
