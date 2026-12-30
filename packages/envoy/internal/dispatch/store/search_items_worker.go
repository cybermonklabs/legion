package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

func searchItemKeyColumns(items []SearchItemKey) (kinds, ids []string) {
	for _, item := range items {
		kinds, ids = append(kinds, item.Kind), append(ids, item.ID)
	}
	return kinds, ids
}

const searchItemsQueuedQuery = `
	select coalesce(max(q.id), 0), count(*) from search_items_queue q
	 where not exists (select from unnest($1::text[], $2::text[]) as beside (kind, id)
	                    where beside.kind = q.kind and beside.id = q.item_id)`

// SearchItemsQueue is what one read of the search items queue found: the id of its newest row and
// how many rows it holds, both 0 where it holds none. A row takes its id before its write commits, so
// a row that joins the queue can leave Newest as it was, and changes Rows.
type SearchItemsQueue struct{ Newest, Rows int64 }

// SearchItemsQueued reads the search items queue without the rows of the items in beside. It takes no
// lock.
func (s *Store) SearchItemsQueued(ctx context.Context, beside ...SearchItemKey) (queue SearchItemsQueue, err error) {
	kinds, ids := searchItemKeyColumns(beside)
	if err := s.Pool.QueryRow(ctx, searchItemsQueuedQuery, kinds, ids).Scan(&queue.Newest, &queue.Rows); err != nil {
		return SearchItemsQueue{}, fmt.Errorf("read the search items queue beside %d items: %w", len(beside), err)
	}
	return queue, nil
}

// SearchItemEndedAloneError is the failure of a worker's batch that the statement_timeout ended and
// whose rows all name one item. It names the item, whose rows the batch moved to the queue's end.
type SearchItemEndedAloneError struct {
	Item SearchItemKey
	err  error
}

func (e *SearchItemEndedAloneError) Error() string {
	return fmt.Sprintf("write the search item of %s %s alone, which now waits at the queue's end: %v", e.Item.Kind, e.Item.ID, e.err)
}

func (e *SearchItemEndedAloneError) Unwrap() error { return e.err }

// SearchItemsQueueBatch is the most queue rows one batch of the drain takes. A batch asks for fewer
// where the last ones were slow, so a loop over batches goes on by TryDrainSearchItemsQueue's more.
const SearchItemsQueueBatch = 500

// SearchItemsQueueBatchTarget is how long a batch of the worker may hold the search items lock
// before the next one takes fewer rows (NextTimedBatch). It is the two seconds in which an item's
// row is to follow a person's commit at p95 (BM25CountsFillBatchTarget): a batch that holds the
// lock longer makes every row behind it late. It is a fifteenth of RoleStatementTimeout, so that
// limit ends the next batch only where its rows are many times larger than the last one's.
const SearchItemsQueueBatchTarget = 2 * time.Second

const drainSearchItemsQueueQuery = `
	with beside as (select * from unnest($2::text[], $3::text[]) as item (kind, id))
	delete from search_items_queue q
	 where q.id <= (select max(id) from (
	           select o.id from search_items_queue o
	            where not exists (select from beside where beside.kind = o.kind and beside.id = o.item_id)
	            order by o.id limit $1) as batch)
	   and not exists (select from beside where beside.kind = q.kind and beside.id = q.item_id)
	returning q.kind, q.item_id`

const deleteSearchItemsQuery = `
	delete from search_items s
	 using unnest($1::text[], $2::text[]) as gone (kind, id)
	 where s.kind = gone.kind and s.id = gone.id`

const takeSearchItemQuery = `delete from search_items_queue where kind = $1 and item_id = $2 returning kind, item_id`

const moveSearchItemToQueueEndQuery = `update search_items_queue set id = default where kind = $1 and item_id = $2`

const searchItemsBatchEndedLine = "dispatch: a search items worker batch ran into its time limit; the worker goes on with fewer rows"

// DrainSearchItemsQueue drains the queue in batches, each a transaction of its own, until one takes
// fewer rows than it asked for, and answers how many rows it took in all. Its batches are sized as
// the worker's are, and share their size (TryDrainSearchItemsQueue). It waits for the search items
// lock whoever holds it, and tries for no lease, as its caller must: a search where no worker runs
// drains the queue before it reads (api's drainSearchItemsBeforeSearch), and has to see the queue
// empty whoever else drains it.
func (s *Store) DrainSearchItemsQueue(ctx context.Context, form versions.Form) (int, error) {
	drained := 0
	for {
		taken, more, _, err := s.drainSizedSearchItemsBatch(ctx, form, false, nil)
		drained += taken
		if err != nil || !more {
			return drained, err
		}
	}
}

const searchItemsWorkerLease = "search-items-worker"

// SearchItemsWorkerIdleTimeout is how long a worker batch's session may sit idle inside its
// transaction, between two of its statements, before Postgres ends the session
// (TryDrainSearchItemsQueue), in place of IdleTransactionTimeout. A process that freezes there
// (stopped, starved, or cut off without its socket closing) keeps the worker's lease and the search
// items lock until then, and every process's worker is refused or waits. It covers only those idle
// gaps: a backend that sends a read to a frozen client, or waits on a lock, is not idle, so a batch
// that waits behind another writer of search_items is not ended. It is far above the longest gap a
// batch leaves, the time the client takes to name the items a batch read and to build its write,
// which api's TestTwoSearchWorkersLockWaitsUnderLoad logs.
const SearchItemsWorkerIdleTimeout = 30 * time.Second

const searchItemsWorkerIdleQuery = `select set_config('idle_in_transaction_session_timeout', $1, true)`

// TryDrainSearchItemsQueue runs one batch of the search items worker (api.RunSearchItemsWorker) in a
// transaction of its own. It answers how many queue rows it took, whether the worker goes on at once
// with another batch (more), and whether it held the worker's lease, search-items-worker
// (duty.TryTransactionLease). Where another process's worker batch holds that lease it answers held
// false at once, having taken no row, changed no size and waited on nothing: that batch drains the
// queue's head for every process, and a second worker that waited on the search items lock for it
// would hold a pooled connection, its backend and the waiting statement's snapshot, only to drain what
// it left.
//
// The batch asks for the size that the time of the last one leaves (NextTimedBatch,
// SearchItemsQueueBatchTarget), from one row in a new Store and at most SearchItemsQueueBatch. The
// Store keeps the size between calls, for every caller in the process. A batch that came back short
// inside the target leaves the size as it was, since its time says nothing of a full one's. The time
// starts once the batch holds the search items lock, so no wait for it counts. more is true where the
// batch took every row it asked for, however few those were.
//
// A batch of the rows of several items that the statement_timeout ended wrote nothing, and the same
// rows would end the same batch again, so the next asks for at most half of them: it answers no row,
// more, and no error. Where the rows of the ended batch all name one item, however many they are, it
// moves every queue row of the item to the queue's end before it lets the lease and the search items
// lock go, so no other process takes them first and the rows behind them are next. It then fails with
// a SearchItemEndedAloneError, which names the item. The move notifies no channel. Any other failure
// leaves the queue and the size as they were.
//
// The batch leaves the rows of the items in beside where they are, and takes the oldest of the others.
//
// Holding the lease, the batch takes the search items lock as every writer of search_items does
// (DrainSearchItemsQueueIn), so it waits behind a transaction that takes that lock without it, and
// no row read earlier lands over one read later. The lease is taken before the lock, nothing takes
// them in the other order and a try never waits, so the two cannot deadlock.
//
// The transaction sets its idle timeout (SearchItemsWorkerIdleTimeout, or s.SearchItemsWorkerIdle
// where a test sets one) before it tries for the lease, so no moment of it holds the lease without
// the timeout.
func (s *Store) TryDrainSearchItemsQueue(ctx context.Context, form versions.Form, beside ...SearchItemKey) (taken int, more, held bool, err error) {
	return s.drainSizedSearchItemsBatch(ctx, form, true, beside)
}

// RetrySearchItem runs one batch of the search items worker that takes every queue row of item and no
// other item's, so a statement_timeout that ends it once it holds a row ends the item alone
// (SearchItemEndedAloneError). One that ends it before that is a failure like any other. It answers
// whether it held the worker's lease as TryDrainSearchItemsQueue does, and it leaves the size of that
// one's batches as it was.
func (s *Store) RetrySearchItem(ctx context.Context, form versions.Form, item SearchItemKey) (held bool, err error) {
	_, held, _, err = s.drainSearchItemsQueueBatch(ctx, true, func(ctx context.Context, tx pgx.Tx) (SearchItemsBatch, error) {
		if err := lockSearchItems(ctx, tx); err != nil {
			return SearchItemsBatch{}, err
		}
		queued, err := tx.Query(ctx, takeSearchItemQuery, item.Kind, item.ID)
		if err != nil {
			return SearchItemsBatch{}, fmt.Errorf("take the queue rows of %s %s: %w", item.Kind, item.ID, err)
		}
		return writeTakenSearchItems(ctx, tx, form, queued)
	})
	return held, err
}

func (s *Store) drainSizedSearchItemsBatch(ctx context.Context, form versions.Form, worker bool, beside []SearchItemKey) (taken int, more, held bool, err error) {
	asked := max(int(s.searchItemsQueueRows.Load()), 1)
	taken, held, took, err := s.drainSearchItemsQueueBatch(ctx, worker, func(ctx context.Context, tx pgx.Tx) (SearchItemsBatch, error) {
		return DrainSearchItemsQueueIn(ctx, tx, form, asked, beside...)
	})
	if !held || err != nil && (taken == 0 || ReadCancellation(ctx, err) != TimedOut) {
		return 0, false, held, err
	}
	next := nextSearchItemsQueueBatch(asked, taken, took)
	if err != nil {
		next = max(min(next, taken/2), 1)
	}
	s.searchItemsQueueRows.Store(int64(next))
	var alone *SearchItemEndedAloneError
	switch {
	case errors.As(err, &alone):
		return 0, false, true, err
	case err != nil:
		slog.Warn(searchItemsBatchEndedLine, "rows", taken, "held", took, "next", next, "error", err)
		return 0, true, true, nil
	}
	return taken, taken == asked, true, nil
}

func nextSearchItemsQueueBatch(asked, taken int, held time.Duration) int {
	if taken < asked && held <= SearchItemsQueueBatchTarget {
		return asked
	}
	return NextTimedBatch(taken, SearchItemsQueueBatch, held, SearchItemsQueueBatchTarget, false)
}

func (s *Store) drainSearchItemsQueueBatch(ctx context.Context, worker bool, write func(context.Context, pgx.Tx) (SearchItemsBatch, error)) (taken int, held bool, took time.Duration, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, false, 0, fmt.Errorf("begin a batch of the search items queue: %w", err)
	}
	defer tx.Rollback(ctx)
	if worker {
		idle := cmp.Or(s.SearchItemsWorkerIdle, SearchItemsWorkerIdleTimeout)
		if _, err := tx.Exec(ctx, searchItemsWorkerIdleQuery, strconv.FormatInt(idle.Milliseconds(), 10)); err != nil {
			return 0, false, 0, fmt.Errorf("set the search items worker batch's idle timeout: %w", err)
		}
		if held, err := duty.TryTransactionLease(ctx, tx, searchItemsWorkerLease); err != nil || !held {
			return 0, false, 0, err
		}
	}
	if err := lockSearchItems(ctx, tx); err != nil {
		return 0, true, 0, err
	}
	locked := s.clk().Now()
	defer func() { took = s.clk().Now().Sub(locked) }()
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return 0, true, 0, fmt.Errorf("set the savepoint of a batch of the search items queue: %w", err)
	}
	batch, failed := write(ctx, savepoint)
	switch {
	case failed == nil:
		if err := savepoint.Commit(ctx); err != nil {
			return 0, true, 0, fmt.Errorf("release the savepoint of a batch of the search items queue: %w", err)
		}
	case batch.items == 1 && ReadCancellation(ctx, failed) == TimedOut:
		err := savepoint.Rollback(ctx)
		if err == nil {
			_, err = tx.Exec(ctx, moveSearchItemToQueueEndQuery, batch.first.Kind, batch.first.ID)
		}
		if err != nil {
			return 0, true, 0, fmt.Errorf("move %s %s, whose search item the time limit ended alone, to the queue's end: %w", batch.first.Kind, batch.first.ID, err)
		}
		failed = &SearchItemEndedAloneError{Item: batch.first, err: failed}
	default:
		return batch.Taken, true, 0, failed
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, true, 0, fmt.Errorf("commit a batch of the search items queue: %w", err)
	}
	return batch.Taken, true, 0, failed
}

// SearchItemsBatch is what one batch of the search items worker took, a batch that failed included.
type SearchItemsBatch struct {
	Taken int
	items int
	first SearchItemKey
}

// DrainSearchItemsQueueIn runs one batch of the search items worker, of at most rows queue rows, in
// tx, a transaction of the caller's that the caller commits: the batch holds the search items lock
// until tx ends, and the queue rows it takes go only with tx's commit. It takes the rows up to the
// batch's last id, one range of the primary key, but those of the items in beside, and joins no list
// of the rows it takes: the queue is almost empty
// most of the time, and with statistics or a plan from then PostgreSQL can read such a list again for
// each row of a backlog. It tries for no worker's lease, so a caller other than the worker, as
// cmd/dispatch-seed is, waits for the search items lock whoever holds it.
func DrainSearchItemsQueueIn(ctx context.Context, tx pgx.Tx, form versions.Form, rows int, beside ...SearchItemKey) (batch SearchItemsBatch, err error) {
	if err := lockSearchItems(ctx, tx); err != nil {
		return batch, err
	}
	kinds, ids := searchItemKeyColumns(beside)
	queued, err := tx.Query(ctx, drainSearchItemsQueueQuery, rows, kinds, ids)
	if err != nil {
		return batch, fmt.Errorf("take the search items queue: %w", err)
	}
	return writeTakenSearchItems(ctx, tx, form, queued)
}

func writeTakenSearchItems(ctx context.Context, tx pgx.Tx, form versions.Form, queued pgx.Rows) (batch SearchItemsBatch, err error) {
	claimed := map[string][]string{}
	seen := map[SearchItemKey]bool{}
	var applied []SearchItemKey
	for queued.Next() {
		var key SearchItemKey
		if err := queued.Scan(&key.Kind, &key.ID); err != nil {
			queued.Close()
			return batch, fmt.Errorf("read a search items queue row: %w", err)
		}
		batch.Taken++
		if seen[key] {
			continue
		}
		if batch.items == 0 {
			batch.first = key
		}
		batch.items++
		seen[key] = true
		claimed[key.Kind] = append(claimed[key.Kind], key.ID)
		applied = append(applied, key)
	}
	queued.Close()
	if err := queued.Err(); err != nil {
		return batch, fmt.Errorf("take the search items queue: %w", err)
	}
	if batch.Taken == 0 {
		return batch, nil
	}
	readAt := time.Now()
	var items []searchItem
	for _, source := range searchItemSourcesOf(form) {
		ids := claimed[source.kind]
		if len(ids) == 0 {
			continue
		}
		read, err := readSearchItems(ctx, tx, source, ids)
		if err != nil {
			return batch, err
		}
		items = append(items, read...)
	}
	for _, item := range items {
		delete(seen, SearchItemKey{item.kind, item.id})
	}
	goneKinds, goneIDs := searchItemKeyColumns(slices.Collect(maps.Keys(seen)))
	if _, err := upsertSearchItems(ctx, tx, items); err != nil {
		return batch, err
	}
	if len(goneIDs) > 0 {
		if _, err := tx.Exec(ctx, deleteSearchItemsQuery, goneKinds, goneIDs); err != nil {
			return batch, fmt.Errorf("delete %d search items that are gone: %w", len(goneIDs), err)
		}
	}
	custom := tx.Conn().PgConn().CustomData()
	pending, _ := custom[takenSearchItemsKey].([]takenSearchItems)
	custom[takenSearchItemsKey] = append(pending, takenSearchItems{items: applied, readAt: readAt})
	return batch, nil
}
