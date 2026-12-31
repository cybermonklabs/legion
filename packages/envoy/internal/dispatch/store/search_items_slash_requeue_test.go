package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func seedSlashNamedSearchItems(t *testing.T, ctx context.Context, database *Store) []SearchItemKey {
	t.Helper()
	seedSearchItemsProject(t, database)
	spec := seedSearchItemsIssue(t, database, 1, `Write "The Spec" for Dispatch/Legion/Envoy`)
	seedSearchItemsIssue(t, database, 2, "No slash in this title")
	plans := seedSearchItemsRow(t, database, "the project document", `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('SRCH', 'plans-rollout-md', 'plans/rollout.md', 'doc', $1) returning id::text`, searchItemsBob)
	seedSearchItemsVersion(t, database, plans, 1, "The rollout plan.")
	drainSearchItems(t, database)
	old := map[SearchItemKey]string{
		{Kind: "issue", ID: spec}:     `srch 1 write "the spec" for dispatch/legion/envoy`,
		{Kind: "document", ID: plans}: "plans/rollout plans rollout md",
	}
	keys := make([]SearchItemKey, 0, len(old))
	for key, name := range old {
		execFixture(t, ctx, database, "the name the build before wrote for "+key.ID,
			`update search_items set name = $3 where kind = $1 and id = $2`, key.Kind, key.ID, name)
		keys = append(keys, key)
	}
	return keys
}

func queuedSearchItemKeys(t *testing.T, ctx context.Context, database *Store) map[SearchItemKey]bool {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `select kind, item_id from search_items_queue`)
	if err != nil {
		t.Fatalf("read the queue: %v", err)
	}
	defer rows.Close()
	queued := map[SearchItemKey]bool{}
	for rows.Next() {
		var key SearchItemKey
		if err := rows.Scan(&key.Kind, &key.ID); err != nil {
			t.Fatalf("read a queue row: %v", err)
		}
		queued[key] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the queue: %v", err)
	}
	return queued
}

func requeueSlashNamesIn(t *testing.T, ctx context.Context, database *Store, build string) (int64, error) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local statement_timeout = '7s'`); err != nil {
		t.Fatal(err)
	}
	queued, requeue := RequeueSlashNamedSearchItems(ctx, tx, build)
	var timeout string
	if err := tx.QueryRow(ctx, `select current_setting('statement_timeout')`).Scan(&timeout); err != nil {
		t.Fatalf("the transaction runs no statement after the requeue (%v): %v", requeue, err)
	}
	if timeout != "7s" {
		t.Errorf("after the requeue (%v) statement_timeout reads %q, want the transaction's 7s", requeue, timeout)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit after the requeue (%v): %v", requeue, err)
	}
	return queued, requeue
}

// A build before this one named its search items with a '/' kept in a word. The requeue queues each
// issue and document whose title, name or slug holds a '/', and nothing else, and the drain then
// writes every item as this build names it. The requeue records its receipt, so a second one queues
// nothing, even where a name holds a '/' again.
func TestTheSlashRequeueQueuesTheOldNamesOnceForTheDrainToWriteThem(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	slashed := seedSlashNamedSearchItems(t, ctx, database)
	stored, expected := storedSearchItems(t, database), expectedSearchItems(t, database)
	for _, key := range slashed {
		if stored[key][searchItemName] == expected[key][searchItemName] {
			t.Fatalf("control: %s %s is stored as this build names it, %q, before the requeue", key.Kind, key.ID, stored[key][searchItemName])
		}
	}

	queued, err := requeueSlashNamesIn(t, ctx, database, "build-a")
	if err != nil || queued != int64(len(slashed)) {
		t.Fatalf("the requeue queued %d rows (%v), want %d", queued, err, len(slashed))
	}
	inQueue := queuedSearchItemKeys(t, ctx, database)
	for _, key := range slashed {
		if !inQueue[key] {
			t.Errorf("%s %s, named with a '/', is not queued", key.Kind, key.ID)
		}
	}
	if len(inQueue) != len(slashed) {
		t.Errorf("the queue holds %v, want the %d items named with a '/' alone", inQueue, len(slashed))
	}
	drainSearchItems(t, database)
	requireSearchItems(t, storedSearchItems(t, database), expectedSearchItems(t, database))

	var build string
	if err := database.Pool.QueryRow(ctx, `select build from release_pass_receipts where pass = $1`, SlashNamesRequeuePass).Scan(&build); err != nil || build != "build-a" {
		t.Errorf("the receipt names build %q (%v), want build-a", build, err)
	}
	execFixture(t, ctx, database, "a name with a '/' again", `update search_items set name = $3 where kind = $1 and id = $2`,
		slashed[0].Kind, slashed[0].ID, "srch 1 a/b")
	if queued, err := requeueSlashNamesIn(t, ctx, database, "build-b"); err != nil || queued != 0 {
		t.Errorf("a second requeue queued %d rows (%v), want none", queued, err)
	}
	if inQueue := queuedSearchItemKeys(t, ctx, database); len(inQueue) != 0 {
		t.Errorf("after a second requeue the queue holds %v, want nothing", inQueue)
	}
}

// A requeue that its bound ends rolls back alone, whether it waits to read its receipt or
// to queue the items: it answers within the bound, far inside the transaction's own 7 s, the
// transaction goes on and commits with no queue row and no receipt, and the next requeue queues the
// items.
func TestASlashRequeueThatTheBoundEndsLeavesTheTransactionToGoOn(t *testing.T) {
	t.Parallel()
	for _, held := range []string{
		`lock table release_pass_receipts in access exclusive mode`,
		`lock table search_items_queue in share mode`,
	} {
		t.Run(held, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openTestStore(t)
			slashed := seedSlashNamedSearchItems(t, ctx, database)

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if _, err := holder.Exec(ctx, held); err != nil {
				t.Fatalf("%s: %v", held, err)
			}
			started := time.Now()
			queued, err := requeueSlashNamesIn(t, ctx, database, "build-a")
			if took := time.Since(started); took >= 3*time.Second {
				t.Errorf("the requeue behind the lock took %v, want its own bound and not the transaction's 7 s", took)
			}
			if err == nil || queued != 0 {
				t.Fatalf("a requeue behind the lock queued %d rows (%v), want none and an error", queued, err)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			var receipts int
			if err := database.Pool.QueryRow(ctx, `select count(*) from release_pass_receipts where pass = $1`, SlashNamesRequeuePass).Scan(&receipts); err != nil || receipts != 0 {
				t.Errorf("the ended requeue left %d receipts (%v), want none", receipts, err)
			}
			if inQueue := queuedSearchItemKeys(t, ctx, database); len(inQueue) != 0 {
				t.Errorf("the ended requeue left %v in the queue, want nothing", inQueue)
			}

			if queued, err := requeueSlashNamesIn(t, ctx, database, "build-a"); err != nil || queued != int64(len(slashed)) {
				t.Errorf("the requeue after the lock went queued %d rows (%v), want %d", queued, err, len(slashed))
			}
		})
	}
}

// One bound covers every statement of the requeue together: a requeue that waits 600 ms to read its
// receipt and would wait 800 ms more to queue the items, each under 1 s, ends at its bound with no
// queue row and no receipt, and the transaction goes on and commits. Both waits are timed from the
// moment the requeue is seen waiting for the receipt's lock, so a stall before that moment shortens
// neither.
func TestASlashRequeueEndsAtOneBoundForAllItsStatements(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	seedSlashNamedSearchItems(t, ctx, database)
	hold := func(lock string) pgx.Tx {
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := holder.Exec(ctx, lock); err != nil {
			t.Fatalf("%s: %v", lock, err)
		}
		return holder
	}
	receipts := hold(`lock table release_pass_receipts in access exclusive mode`)
	queue := hold(`lock table search_items_queue in share mode`)
	receiptsHolder := receipts.Conn().PgConn().PID()
	released, returned := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(released)
		unheld := context.WithoutCancel(ctx)
		defer queue.Rollback(unheld)
		defer receipts.Rollback(unheld)
		var waits, early bool
		var unread error
		if err := testwait.InHelper(t.Name(), "the requeue to wait for the receipt's lock", func() bool {
			select {
			case <-returned:
				early = true
				return true
			default:
			}
			unread = database.Pool.QueryRow(ctx, waitingBehind("$1::integer")+`select exists (select 1 from waiting)`, int32(receiptsHolder)).Scan(&waits)
			return waits || unread != nil
		}); err != nil || unread != nil {
			t.Errorf("the requeue was never seen waiting for the receipt's lock: %v", errors.Join(err, unread))
			return
		}
		if early {
			t.Error("the requeue returned while the receipt's lock was held, and was never seen waiting for it")
			return
		}
		const heldFor = "the requeue's bound runs on the server's clock, so each lock is held for the part of it that the test gives that statement"
		seen := time.Now()
		testwait.Span(t, 600*time.Millisecond, heldFor)
		if err := receipts.Rollback(unheld); err != nil {
			t.Errorf("release the receipt's lock: %v", err)
		}
		testwait.Span(t, time.Until(seen.Add(1400*time.Millisecond)), heldFor)
		if err := queue.Rollback(unheld); err != nil {
			t.Errorf("release the queue's lock: %v", err)
		}
	}()
	started := time.Now()
	queued, err := func() (int64, error) {
		defer close(returned)
		return requeueSlashNamesIn(t, ctx, database, "build-a")
	}()
	<-released
	if err == nil || queued != 0 {
		t.Fatalf("a requeue that waited %v in all queued %d rows (%v), want none and an error", time.Since(started), queued, err)
	}
	var left int
	if err := database.Pool.QueryRow(ctx, `select count(*) from release_pass_receipts where pass = $1`, SlashNamesRequeuePass).Scan(&left); err != nil || left != 0 {
		t.Errorf("the ended requeue left %d receipts (%v), want none", left, err)
	}
	if inQueue := queuedSearchItemKeys(t, ctx, database); len(inQueue) != 0 {
		t.Errorf("the ended requeue left %v in the queue, want nothing", inQueue)
	}
}

// The requeue's rows of search_items_queue send no write stamp (search_items_queue_stamp), so the
// release that queues thousands of items logs no SearchWriteCommittedLine for them. It sets
// dispatch.search_write_stamps back as it found it: a write the same transaction makes after it is
// stamped, which is also the control that this connection receives the stamps.
func TestASlashRequeueStampsNoWrite(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	slashed := seedSlashNamedSearchItems(t, ctx, database)
	config := database.Pool.Config().ConnConfig.Copy()
	config.Tracer = nil
	config.RuntimeParams[searchWriteStampsSetting] = "on"
	config.RuntimeParams["client_min_messages"] = "notice"
	var mu sync.Mutex
	var stamped []string
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		if notice.Message == queuedSearchItemNotice {
			mu.Lock()
			stamped = append(stamped, notice.Detail)
			mu.Unlock()
		}
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if queued, err := RequeueSlashNamedSearchItems(ctx, tx, "build-a"); err != nil || queued != int64(len(slashed)) {
		t.Fatalf("the requeue queued %d rows (%v), want %d", queued, err, len(slashed))
	}
	if _, err := tx.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('issue', 'SRCH-2')`); err != nil {
		t.Fatalf("queue a write after the requeue: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(stamped, []string{"issue SRCH-2"}) {
		t.Errorf("the commit stamped %v; want the write after the requeue alone, issue SRCH-2", stamped)
	}
}
