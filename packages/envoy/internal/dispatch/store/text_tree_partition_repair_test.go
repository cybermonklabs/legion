package store

// The repair of a detach-pending partition of text_trees (attachPendingTextTreePartitionAgain), the
// session-level partition key it holds (withTextTreePartitionKeyHeld), and what a store, an ensure
// and retention do beside it. text_tree_partitions_test.go holds the helpers both files use.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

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

// holdOldSnapshot opens a REPEATABLE READ transaction on a connection of its own, which has read,
// and commits a transaction id after it, so every snapshot taken later - a FINALIZE's - is newer
// and FINALIZE waits for it. The transaction rolls back at the test's end where the caller has not
// ended it before.
func holdOldSnapshot(t *testing.T, store *Store) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	snapshot, err := connectForTest(t, ctx, store).BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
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
	return snapshot
}

// partitionKeyHolders is how many sessions of store's database hold TextTreePartitionLockKey.
func partitionKeyHolders(t *testing.T, store *Store) int {
	t.Helper()
	var holders int
	if err := store.Pool.QueryRow(context.Background(), `select count(*)::int from pg_locks
		where locktype = 'advisory' and granted and database = (select oid from pg_database where datname = current_database())
		  and ((classid::bigint << 32) | objid::bigint) = $1`, TextTreePartitionLockKey).Scan(&holders); err != nil {
		t.Fatal(err)
	}
	return holders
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

	if err := EnsureTextTreePartition(ctx, store.Pool, store.TextTreeVersions(), 12); err != nil {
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

// The repair's attach of the pending table again runs under the detach's bound
// (textTreeDetachStatementTimeout), whatever the connection's own is: the boot repairs on the
// shared pool, whose sessions opened after the role-default migration start at the role's default.
// An event trigger at the end of each ALTER TABLE records the statement it ends and the
// statement_timeout in force inside it.
func TestTheRepairsAttachRunsUnderTheDetachsBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	insertTextTrees(t, store, 12, 5, "seed")
	leaveDetachPending(t, store, "text_trees_v12")
	for _, statement := range []string{
		`create table alter_timeouts_seen (seen bigserial primary key, query text not null, milliseconds bigint not null)`,
		`create function record_alter_timeout() returns event_trigger language plpgsql as $$
		begin
			insert into alter_timeouts_seen (query, milliseconds)
			values (current_query(), (select setting::bigint from pg_settings where name = 'statement_timeout'));
		end $$`,
		`create event trigger record_alter_timeout on ddl_command_end when tag in ('ALTER TABLE') execute function record_alter_timeout()`,
	} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("record each ALTER TABLE's statement_timeout: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = store.Pool.Exec(context.Background(), `drop event trigger if exists record_alter_timeout`)
	})

	if err := EnsureTextTreePartition(ctx, store.Pool, NewTextTreeVersions(), 12); err != nil {
		t.Fatalf("an ensure of version 12 while text_trees_v12's detach is pending: %v", err)
	}
	rows, err := store.Pool.Query(ctx, `select milliseconds from alter_timeouts_seen where query ilike '%attach partition%' order by seen`)
	if err != nil {
		t.Fatal(err)
	}
	seen, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{textTreeDetachStatementTimeout.Milliseconds()}; !slices.Equal(seen, want) {
		t.Fatalf("the repair's attach ran under statement_timeout %v (milliseconds), want the detach's bound, %v", seen, want)
	}
}

// A store on the request path at a version only a detach-pending partition covers returns at once,
// naming the partition: it runs no FINALIZE, which waits for every older snapshot in the database,
// so it holds no connection of its pool. Here a repeatable-read transaction older than any FINALIZE
// stays open, eight stores at version 12 start on a pool of four connections, and a plain read on
// that pool, once the stores have returned or hold every connection of it, answers at once. The
// partition stays pending for envoy-dispatch migrate, a step-off boot or the fill.
func TestAStoreAtAVersionOnlyAPendingPartitionCoversReturnsAtOnceHoldingNoConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	insertTextTrees(t, store, 12, 5, "seed")
	leaveDetachPending(t, store, "text_trees_v12")
	holdOldSnapshot(t, store)
	pool, versions := otherProcessPool(t, store, 4), NewTextTreeVersions()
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
			err := InsertTextTrees(ctx, pool, versions, 12, func(ctx context.Context) error {
				_, err := pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree)
					values (sha256(convert_to('store/' || $1::integer, 'UTF8')), 0, 12, '\x7b7d')`, index)
				return err
			})
			results <- storeResult{err, time.Since(began)}
		}()
	}
	// The read goes once every store has returned, or once the stores hold every connection of the
	// pool, as stores that waited on a FINALIZE would.
	testwait.Until(t, "the stores to return, or to hold every connection of the pool", func() (int32, bool) {
		held := pool.Stat().AcquiredConns()
		return held, len(results) == cap(results) || held == pool.Stat().MaxConns()
	})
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
		t.Errorf("a read on the pool once the stores had returned or held its connections took %s (%v), against %s on the idle pool: the stores held its connections", read, readErr, control)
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
			where a.datname = current_database() and a.pid <> pg_backend_pid() and `+lockwaittest.Waiting+`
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
		pool, versions := otherProcessPool(t, store, 2), NewTextTreeVersions()
		began := time.Now()
		err := InsertTextTrees(ctx, pool, versions, 12, func(ctx context.Context) error {
			_, err := pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256(convert_to($1, 'UTF8')), 0, 12, '\x7b7d')`, label)
			return err
		})
		pendingTook = time.Since(began)
		if err == nil || !strings.Contains(err.Error(), "text_trees_v12") {
			t.Errorf("%s: a store at version 12 answered %v, want an error naming the pending text_trees_v12", label, err)
		}
		began = time.Now()
		if err := InsertTextTrees(ctx, pool, versions, 13, func(ctx context.Context) error {
			_, err := pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree) values (sha256(convert_to($1, 'UTF8')), 0, 13, '\x7b7d')`, label)
			return err
		}); err != nil {
			t.Errorf("%s: a store at version 13 answered %v, want it stored", label, err)
		}
		return pendingTook, time.Since(began)
	}
	controlPending, controlCovered := stores("no repair running")

	snapshot := holdOldSnapshot(t, store)
	repaired := make(chan error, 1)
	repair := otherProcessPool(t, store, 1)
	go func() { repaired <- EnsureTextTreePartition(ctx, repair, NewTextTreeVersions(), 12) }()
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
	if err := holdTextTreePartitionKey(ctx, pool, textTreePartitionKeyTry, func(*pgxpool.Conn) error {
		if held := partitionKeyHolders(t, store); held != 1 {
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
	testwait.Until(t, "no session to hold the partition key after a failed try of it: the pool closed the connection", func() (int, bool) {
		holders := partitionKeyHolders(t, store)
		return holders, holders == 0
	})
}

// A hold whose work panics gives the key back before the panic goes on: the pool keeps no
// connection that holds it, and the next hold on the same one-connection pool takes it at once
// rather than waiting for a connection the panic kept.
func TestAHoldOfThePartitionKeyWhoseWorkPanicsGivesTheKeyBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	pool := otherProcessPool(t, store, 1)
	recovered := func() (value any) {
		defer func() { value = recover() }()
		_ = holdTextTreePartitionKey(ctx, pool, textTreePartitionKeyTry, func(*pgxpool.Conn) error {
			if held := partitionKeyHolders(t, store); held != 1 {
				t.Errorf("control: while the hold runs, %d sessions hold the partition key, want 1", held)
			}
			panic("the work of a hold panics")
		})
		return nil
	}()
	if recovered == nil {
		t.Fatal("the hold's panic did not reach its caller")
	}
	if held := partitionKeyHolders(t, store); held != 0 {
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
			errs <- EnsureTextTreePartition(ctx, pool, NewTextTreeVersions(), 12)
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
// holds SHARE UPDATE EXCLUSIVE on text_trees, which holds back an ensure's ATTACH. Its lock timeout
// (textTreeDetachLockTimeout, 14 s, which bounds that wait on each old transaction's virtualxid)
// ends it with 55P03, so an ensure that tries again meanwhile succeeds once it ends: within the
// boot's 60 s window.
func TestAFinalizeBesideAnEnsureEndsAtItsBoundAndTheEnsureSucceedsAfterIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	leaveDetachPending(t, store, "text_trees_v12")

	// A snapshot older than the FINALIZE's, so the FINALIZE waits for it.
	snapshot := holdOldSnapshot(t, store)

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
			where a.datname = current_database() and a.pid <> pg_backend_pid() and `+lockwaittest.Waiting+`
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
	testwait.Until(t, "an ensure of version 14 beside the FINALIZE to succeed once the FINALIZE ends", func() (bool, bool) {
		select {
		case finalizeErr = <-finalized:
			finalizeEnded = true
		default:
		}
		err := EnsureTextTreePartition(ctx, store.Pool, store.TextTreeVersions(), 14)
		if err != nil && !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			t.Fatalf("an ensure of version 14 beside the FINALIZE answered %v, want a lock timeout or success", err)
		}
		return err == nil, err == nil
	})
	if !finalizeEnded {
		finalizeErr = <-finalized
	}
	if !ReadSQLState(finalizeErr).Is(pgerrcode.LockNotAvailable) {
		t.Errorf("the FINALIZE beside an older snapshot answered %v, want its lock timeout (55P03)", finalizeErr)
	}
	if finalizeTook < textTreeDetachLockTimeout || finalizeTook >= textTreeDetachLockTimeout+5*time.Second {
		t.Errorf("the FINALIZE ended after %s, want about its lock timeout %s", finalizeTook, textTreeDetachLockTimeout)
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

// An ensure whose repairs leave the partition pending again - as a newer build's retention
// interrupted again after each would - repairs it at most three times and then answers the plain
// ensure's last error, which names the pending partition: it does not loop. The repair here is a
// stand-in that leaves the partition as it is and counts its calls.
func TestAnEnsureRepairsAPartitionThatStaysPendingThreeTimesAndAnswersItsError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	leaveDetachPending(t, store, "text_trees_v12")
	repairs := 0
	err := ensureTextTreePartitionRepairing(ctx, store.Pool, store.TextTreeVersions(), 12, func(_ context.Context, _ *Pool, p TextTreePartition) error {
		repairs++
		if p.Name != "text_trees_v12" {
			t.Errorf("the ensure repaired %s, want text_trees_v12", p.Name)
		}
		return nil
	})
	var pending textTreePendingError
	if !errors.As(err, &pending) || pending.partition.Name != "text_trees_v12" {
		t.Errorf("an ensure whose repairs leave text_trees_v12 pending answered %v, want the plain ensure's error naming the pending text_trees_v12", err)
	}
	if repairs != 3 {
		t.Errorf("an ensure whose repairs leave text_trees_v12 pending repaired it %d times, want 3", repairs)
	}
}

// A repair whose FINALIZE waits behind a snapshot older than itself for longer than its lock
// timeout ends with that lock timeout (55P03), which the boot tries again: each single wait ends at
// the 14 s lock timeout. The 55 s statement timeout (57014, which no caller tries again, since a
// statement timeout can be a genuinely slow statement) ends only a statement stuck in its own
// catalog work, or a rare chain of four or more lock waits that together pass 55 s; the next fill
// pass repairs a partition left pending that way. The partition stays pending.
func TestARepairBehindAnOldSnapshotEndsWithItsLockTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	ensure(t, store, 12)
	leaveDetachPending(t, store, "text_trees_v12")
	holdOldSnapshot(t, store)
	began := time.Now()
	err := EnsureTextTreePartition(ctx, otherProcessPool(t, store, 1), NewTextTreeVersions(), 12)
	took := time.Since(began)
	if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Errorf("a repair behind a snapshot older than its FINALIZE answered %v after %s, want its lock timeout (55P03)", err, took)
	}
	if took < textTreeDetachLockTimeout {
		t.Errorf("the repair ended after %s, before its FINALIZE's lock timeout %s", took, textTreeDetachLockTimeout)
	}
	if p := partitionNamed(t, store, "text_trees_v12"); !p.DetachPending {
		t.Errorf("text_trees_v12 is %+v after the timed-out repair, want it still pending", p)
	}
}

// A retention pass that skips a pending partition because another session holds the partition key
// ends its pass there, with no error: while one partition is pending Postgres refuses to detach
// another (55000, "already pending detach"), so the pass detaches nothing more, and the next pass
// tries again. The control is the same pass once the key is free, which finishes the pending detach
// and drops every partition below the bound.
func TestARetentionPassThatSkipsABusyRepairEndsThere(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	for _, version := range []int{9, 10, 11} {
		ensure(t, store, version)
	}
	leaveDetachPending(t, store, "text_trees_v9")
	holder := connectForTest(t, ctx, store)
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, TextTreePartitionLockKey); err != nil {
		t.Fatalf("hold the partition key: %v", err)
	}
	retention := otherProcessPool(t, store, 1)
	dropped, skipped, err := DropTextTreePartitionsBelow(ctx, retention, 11)
	if err != nil || len(dropped) > 0 || !slices.Equal(skipped, []string{"text_trees_v9"}) {
		t.Errorf("the pass below 11 beside a holder of the partition key dropped %v, skipped %v and answered %v, want only text_trees_v9 skipped and no error", dropped, skipped, err)
	}
	for _, name := range []string{"text_trees_legacy", "text_trees_v10"} {
		if p := partitionNamed(t, store, name); p.DetachPending {
			t.Errorf("%s is %+v after the pass that skipped text_trees_v9, want it attached: the pass ends at the skip", name, p)
		}
	}

	if _, err := holder.Exec(ctx, `select pg_advisory_unlock($1)`, TextTreePartitionLockKey); err != nil {
		t.Fatalf("let go of the partition key: %v", err)
	}
	dropped, skipped, err = DropTextTreePartitionsBelow(ctx, retention, 11)
	if want := []string{"text_trees_v9", "text_trees_legacy", "text_trees_v10"}; err != nil || !slices.Equal(dropped, want) || len(skipped) > 0 {
		t.Errorf("control: the pass below 11 once the key is free dropped %v, skipped %v and answered %v, want %v dropped", dropped, skipped, err, want)
	}
}
