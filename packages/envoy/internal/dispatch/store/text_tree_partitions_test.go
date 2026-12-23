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

// holdUntilWaitedFor returns once a backend of store's database running a statement whose text is
// ILIKE statement has waited for one lock at least d (pg_locks' waitstart), or once ended reports
// that the statement's caller has returned. A test that holds a lock its statement must wait out
// for d calls it before it lets go, so the hold is d of the statement's own wait whenever the
// statement starts.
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

// The ensure that makes a version's partition is no part of the request whose store makes it: under
// a caller's context that carries a commit step in each slot, as a keyed request's carries its mark
// of its key (api's markRequestKeyCommitted), a store's ensure and the plain ensure each make and
// attach their version's partition and take neither step.
func TestAnEnsureThatMakesAPartitionTakesNoCommitStepOfItsCaller(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	for _, try := range []struct {
		name    string
		version int
		run     func(context.Context, *Pool, int) error
	}{
		{"a store's ensure", 52, tryTextTreePartition},
		{"the plain ensure", 53, ensureTextTreePartition},
	} {
		ctx, took := callerSteps(t.Context())
		if err := try.run(ctx, store.Pool, try.version); err != nil {
			t.Fatalf("%s of version %d: %v", try.name, try.version, err)
		}
		name := textTreePartitionName(try.version)
		if !slices.ContainsFunc(readPartitions(t, store), func(p TextTreePartition) bool { return p.Name == name && !p.DetachPending }) {
			t.Errorf("%s of version %d left %s unattached", try.name, try.version, name)
		}
		if ran := took(); len(ran) > 0 {
			t.Errorf("%s of version %d took its caller's commit steps %q, want none", try.name, try.version, ran)
		}
	}
}

// The pool Open returns - production's - keeps the versions it has made the partition of, and its
// display tree fill's pool shares that set: a second ensureTextTreePartitionOnce of a version on
// either reads nothing and takes no key. Another process holds TextTreePartitionLockKey while they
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
// DROP, and a rollback that needs the version again - attaches that table again with its rows, a
// cache of that version, and drops nothing: only the display tree fill's retention drops a table.
func TestAnEnsureOfAVersionAStandaloneTableNamesAttachesItAgain(t *testing.T) {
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
	if attached != standalone {
		t.Errorf("the ensure attached table %d, want the standalone table %d attached again", attached, standalone)
	}
	if got := countAtVersion(t, store, 12); got != 3 {
		t.Errorf("a read at version 12 answers %d rows after the ensure, want the standalone table's 3", got)
	}
}

// storeBesideAHolder runs a store at version on a pool of its own (another process's, which has
// ensured nothing), and answers what it answered, whether it ran its insert, and whether it waited
// in its transaction at least 100 ms for a lock on a statement like statement (pg_locks' waitstart)
// before it returned: a store that waits for another session's lock in its transaction holds that
// transaction open behind the holder.
func storeBesideAHolder(t *testing.T, store *Store, version int, statement string) (inserted, waited bool, err error) {
	t.Helper()
	pool := otherProcessPool(t, store, 1)
	stored := make(chan error, 1)
	var ran bool
	go func() {
		stored <- InsertTextTrees(context.Background(), pool, version, func(context.Context) error {
			ran = true
			return nil
		})
	}()
	var ended error
	returned := false
	holdUntilWaitedFor(t, store, 100*time.Millisecond, statement, func() bool {
		select {
		case ended = <-stored:
			returned = true
		default:
		}
		return returned
	})
	if !returned {
		waited = true
		ended = <-stored
	}
	return ran, waited, ended
}

// A store at a version no partition covers, while another session holds the partition key - an
// ensure of another process, or a repair that holds it at session level across a FINALIZE - tries
// the key and, refused, skips the store: the trees are a cache, which the next reader rebuilds from
// the markdown, and the boot or the display tree fill makes the partition. It never waits for the
// key in its transaction.
func TestAStoreBesideAHolderOfThePartitionKeySkipsWithoutWaitingInItsTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	holder := connectForTest(t, ctx, store)
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, TextTreePartitionLockKey); err != nil {
		t.Fatalf("hold the partition key: %v", err)
	}

	inserted, waited, err := storeBesideAHolder(t, store, 50, "%advisory_xact_lock%")
	if waited {
		t.Errorf("a store of version 50 beside the partition key's holder waited for the key in its transaction")
	}
	if !errors.Is(err, ErrTextTreeStoreSkipped) || inserted {
		t.Errorf("a store of version 50 beside the partition key's holder answered %v and inserted=%t, want ErrTextTreeStoreSkipped and no insert", err, inserted)
	}
	if tableExists(t, store, "text_trees_v50") {
		t.Errorf("text_trees_v50 exists after the skipped store")
	}
}

// A store at a version no partition covers, while another session holds a lock on text_trees that
// the ATTACH waits for - a retention's DETACH ... CONCURRENTLY or FINALIZE holds SHARE UPDATE
// EXCLUSIVE up to its 55 s statement bound - attaches under a 1 ms lock_timeout and, refused, rolls
// back the table it made and skips the store.
func TestAStoreWhoseAttachMeetsAHolderOfTextTreesSkipsWithoutWaitingInItsTransaction(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	holdLock(t, store, "only public.text_trees", "share update exclusive")

	inserted, waited, err := storeBesideAHolder(t, store, 51, "%attach partition%")
	if waited {
		t.Errorf("a store of version 51 beside a holder of text_trees waited for its attach's lock in its transaction")
	}
	if !errors.Is(err, ErrTextTreeStoreSkipped) || inserted {
		t.Errorf("a store of version 51 beside a holder of text_trees answered %v and inserted=%t, want ErrTextTreeStoreSkipped and no insert", err, inserted)
	}
	if tableExists(t, store, "text_trees_v51") {
		t.Errorf("text_trees_v51 exists after the skipped store: its transaction did not roll back")
	}
}

// A store at a version whose partition's name a standalone table holds - retention detached it and
// its pass ended before the DROP, and a rollback reads the version again - drops nothing: a DROP
// waits for the table's locks and unlinks its files at its commit, which for a large table is many
// seconds. It skips the store and leaves the table to the boot's ensure or the retention.
func TestAStoreAtAVersionAStandaloneTableNamesSkipsAndDropsNothing(t *testing.T) {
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

	var inserted bool
	err := InsertTextTrees(ctx, otherProcessPool(t, store, 1), 12, func(context.Context) error {
		inserted = true
		return nil
	})
	if !errors.Is(err, ErrTextTreeStoreSkipped) || inserted {
		t.Errorf("a store of version 12 beside the standalone text_trees_v12 answered %v and inserted=%t, want ErrTextTreeStoreSkipped and no insert", err, inserted)
	}
	var after uint32
	if err := store.Pool.QueryRow(ctx, `select coalesce(to_regclass('public.text_trees_v12')::oid, 0)`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != standalone {
		t.Errorf("text_trees_v12 is table %d after the store, want the standalone table %d left in place", after, standalone)
	}
}

// A store at a version whose partition's name a standalone table holds never attaches that table
// again, which waits for the table's locks: with another session reading the table in an open
// transaction, the store answers ErrTextTreeStoreSkipped without waiting for a lock and stores
// nothing. Once the reader ends, the fill pass's ensure attaches the table again with its rows, and
// the next store at the version stores.
func TestAStoreAtAVersionAStandaloneTableNamesSkipsWithoutWaitingAndTheFillsEnsureAttachesItAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	insertTextTrees(t, store, 12, 3, "before the detach")
	if err := detachTextTreePartition(ctx, store.Pool, "text_trees_v12", detachConcurrently); err != nil {
		t.Fatalf("detach text_trees_v12: %v", err)
	}
	reader := connectForTest(t, ctx, store)
	read, err := reader.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := read.Exec(ctx, `select from public.text_trees_v12 limit 0`); err != nil {
		t.Fatalf("read text_trees_v12: %v", err)
	}

	inserted, waited, err := storeBesideAHolder(t, store, 12, "%attach partition%")
	if waited {
		t.Errorf("a store of version 12 beside a reader of the standalone text_trees_v12 waited for a lock on it")
	}
	if !errors.Is(err, ErrTextTreeStoreSkipped) || inserted {
		t.Errorf("a store of version 12 beside the standalone text_trees_v12 answered %v and inserted=%t, want ErrTextTreeStoreSkipped and no insert", err, inserted)
	}
	if err := read.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	ensure(t, store, 12)
	if p := partitionNamed(t, store, "text_trees_v12"); p.DetachPending || p.From != 12 || p.To != 13 {
		t.Errorf("text_trees_v12 is %+v after the fill's ensure, want it attached from 12 to 13", p)
	}
	if got := countAtVersion(t, store, 12); got != 3 {
		t.Errorf("a read at version 12 answers %d rows after the fill's ensure, want the standalone table's 3", got)
	}
	inserted = false
	if err := InsertTextTrees(ctx, otherProcessPool(t, store, 1), 12, func(context.Context) error {
		inserted = true
		return nil
	}); err != nil || !inserted {
		t.Errorf("a store of version 12 after the fill's ensure answered %v and inserted=%t, want it stored", err, inserted)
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

// A concurrent detach beside a reader that holds text_trees until the detach has waited 4 s for it
// (holdUntilWaitedFor) waits the reader out and detaches: its lock timeout bounds each wait at 14 s,
// long since no read or store waits on it; at 2 s it ended such a detach. The reader's transaction
// stays on the test goroutine; the detach runs on a goroutine of its own.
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

// A concurrent detach beside a reader that holds text_trees past the detach's lock timeout ends
// with that lock timeout (55P03), which the next pass tries again, and not with its statement
// timeout (57014): the lock timeout is below the statement timeout. The reader's transaction stays
// on the test goroutine; the detach runs on a goroutine of its own.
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

// The detach sets its own lock_timeout rather than take its pool's: on a pool whose connections
// start with a lock_timeout of 500 ms, a concurrent detach beside a reader that holds text_trees
// until the detach has waited 2 s for it still waits the reader out and detaches, and its
// connection reads the pool's 500 ms again afterwards.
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

// The detach's 55 s statement_timeout and 14 s lock_timeout are session SETs on one connection,
// which the pass resets: every connection of the display tree fill's pool reads the pool's own
// minute and no lock_timeout after a pass that detached.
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

// The retention's drop of a standalone table tries the locks its DROP takes beside the table's -
// its TOAST relation and its indexes - rather than wait for them in its transaction: an autovacuum
// of a detached partition's TOAST holds SHARE UPDATE EXCLUSIVE on it, which LOCK TABLE cannot take
// on a TOAST relation, so here another session holds it with a read of it in a transaction it keeps
// open for 2 s. Every try of the drop is refused at once and the drop pauses with no transaction
// open (textTreeDropBackoff): no session waits on the DROP for 100 ms at any read, and once the hold
// ends the next try drops the table.
func TestTheRetentionsDropTriesTheLocksOfItsTablesTOASTAndPausesOutsideItsTransaction(t *testing.T) {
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
		dropped, err := dropDetachedTextTreeTable(ctx, store.Pool, "text_trees_v12")
		result <- dropResult{dropped, err, time.Since(began)}
	}()
	testwait.Until(t, fmt.Sprintf("the %s hold on %s to pass, no session waiting past 100 ms on the drop", held, toast), func() (time.Duration, bool) {
		var waiting int
		if err := store.Pool.QueryRow(ctx, `select count(*) from pg_locks l join pg_stat_activity a using (pid)
			where not l.granted and a.query ilike 'drop table%' and now() - l.waitstart > interval '100 ms'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			t.Fatalf("a session waited past 100 ms on the drop of text_trees_v12 while %s was held", toast)
		}
		elapsed := time.Since(began)
		return elapsed, elapsed >= held
	})
	if err := maintenance.Rollback(ctx); err != nil {
		t.Errorf("end the hold on %s: %v", toast, err)
	}
	drop := <-result
	if drop.err != nil || !drop.dropped {
		t.Fatalf("the drop beside a %s hold on its TOAST answered dropped=%t, %v; want it dropped", held, drop.dropped, drop.err)
	}
	if drop.took < held {
		t.Errorf("the drop returned after %s, before the hold on its TOAST ended at %s", drop.took, held)
	}
	if tableExists(t, store, "text_trees_v12") {
		t.Errorf("text_trees_v12 is still on disk after the drop")
	}
}

// The retention's drop of a table found attached again - an ensure attached a table of the name
// after retention's read of the partitions - skips it, and takes no lock on text_trees while it
// looks: with every lock on text_trees itself held off by another transaction (LOCK TABLE ONLY, so
// the holder holds no partition), it answers at once.
func TestTheRetentionsDropFindsTheNameAttachedAgainAndSkipsItHoldingNoLockOnTheParent(t *testing.T) {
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
	if _, err := probeTx.Exec(ctx, `lock table only public.text_trees in access share mode`); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("control: a lock of text_trees beside the holder answered %v, want 55P03", err)
	}
	_ = probeTx.Rollback(ctx)

	began := time.Now()
	dropped, err := dropDetachedTextTreeTable(ctx, store.Pool, "text_trees_v12")
	took := time.Since(began)
	if err != nil || dropped {
		t.Errorf("the drop of the attached text_trees_v12 answered dropped=%t, %v; want a skip and no error", dropped, err)
	}
	if took >= textTreeDropBackoff {
		t.Errorf("the drop took %s, as long as its first pause: a try was refused", took)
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

// The transaction log leaves the retention's DROP of a detached partition table out on the ground
// that the DROP locks that table and its own TOAST relation and indexes alone
// (textTreeRetentionMaintenance): a foreign key from or to text_trees or one of its partitions
// would make it lock the other table too, so none stands.
func TestTextTreesHoldNoForeignKey(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	ensure(t, store, 12)
	var keys []string
	rows, err := store.Pool.Query(context.Background(), `select c.conname::text from pg_constraint c
		where c.contype = 'f' and (c.conrelid::regclass::text ~ '^(public\.)?text_trees' or c.confrelid::regclass::text ~ '^(public\.)?text_trees')`)
	if err != nil {
		t.Fatal(err)
	}
	if keys, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	if len(keys) > 0 {
		t.Errorf("text_trees or a partition of it holds foreign keys %v; the retention's DROP is left out of the transaction log only while it holds none", keys)
	}
}
