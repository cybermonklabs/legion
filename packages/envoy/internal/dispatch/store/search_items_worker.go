package store

import (
	"cmp"
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const searchItemsQueuedQuery = `select exists (select from search_items_queue)`

func (s *Store) SearchItemsQueued(ctx context.Context) (bool, error) {
	var queued bool
	if err := s.Pool.QueryRow(ctx, searchItemsQueuedQuery).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether the search items queue holds a row: %w", err)
	}
	return queued, nil
}

const SearchItemsQueueBatch = 500

const drainSearchItemsQueueQuery = `
	delete from search_items_queue
	 where id in (select id from search_items_queue order by id limit $1)
	returning kind, item_id`

const deleteSearchItemsQuery = `
	delete from search_items s
	 using unnest($1::text[], $2::text[]) as gone (kind, id)
	 where s.kind = gone.kind and s.id = gone.id`

type searchItemKey struct{ kind, id string }

// DrainSearchItemsQueue runs one batch of the queue's drain in a transaction of its own and answers
// how many queue rows it took. It waits for the search items lock whoever holds it, and tries for no
// lease, as its caller must: a search where no worker runs drains the queue before it reads (api's
// drainSearchItemsBeforeSearch), and has to see the queue empty whoever else drains it. The worker
// drains through TryDrainSearchItemsQueue.
func (s *Store) DrainSearchItemsQueue(ctx context.Context, form versions.Form) (int, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin a batch of the search items queue: %w", err)
	}
	defer tx.Rollback(ctx)
	taken, err := DrainSearchItemsQueueIn(ctx, tx, form)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit a batch of the search items queue: %w", err)
	}
	return taken, nil
}

const searchItemsWorkerLease = "search-items-worker"

// SearchItemsWorkerIdleTimeout is how long a worker batch's session may sit idle inside its
// transaction, between two of its statements, before Postgres ends the session
// (TryDrainSearchItemsQueue). A process that freezes there (stopped, starved, or cut off without its
// socket closing) would otherwise keep the worker's lease and the search items lock, and every
// process's worker would be refused or wait until it came back. It covers only those idle gaps: a
// backend that sends a read to a frozen client, or waits on a lock, is not idle, so a batch that
// waits behind another writer of search_items is not ended. It is far above the longest gap a batch
// leaves, the time the client takes to name the items a batch read and to build its write, which
// api's TestTwoSearchWorkersLockWaitsUnderLoad logs.
const SearchItemsWorkerIdleTimeout = 30 * time.Second

const searchItemsWorkerIdleQuery = `select set_config('idle_in_transaction_session_timeout', $1, true)`

// TryDrainSearchItemsQueue runs one batch of the search items worker (api.RunSearchItemsWorker) in a
// transaction of its own, and answers how many queue rows it took and whether it held the worker's
// lease, search-items-worker (duty.TryTransactionLease). Where another process's worker batch holds
// that lease it answers false at once, having taken no row and waited on nothing: that batch drains
// the queue's head for every process, and a second worker that waited on the search items lock for it
// would hold a pooled connection, its backend and the waiting statement's snapshot, only to drain what
// it left.
//
// Holding the lease, the batch takes the search items lock as every writer of search_items does
// (DrainSearchItemsQueueIn), so it waits behind a transaction that takes that lock without it, and
// no row read earlier lands over one read later. The lease is taken before the lock, nothing takes
// them in the other order and a try never waits, so the two cannot deadlock.
//
// The transaction sets its idle timeout (SearchItemsWorkerIdleTimeout, or s.SearchItemsWorkerIdle
// where a test sets one) before it tries for the lease, so no moment of it holds the lease without
// the timeout.
func (s *Store) TryDrainSearchItemsQueue(ctx context.Context, form versions.Form) (taken int, held bool, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin a search items worker batch: %w", err)
	}
	defer tx.Rollback(ctx)
	idle := cmp.Or(s.SearchItemsWorkerIdle, SearchItemsWorkerIdleTimeout)
	if _, err := tx.Exec(ctx, searchItemsWorkerIdleQuery, strconv.FormatInt(idle.Milliseconds(), 10)); err != nil {
		return 0, false, fmt.Errorf("set the search items worker batch's idle timeout: %w", err)
	}
	if held, err = duty.TryTransactionLease(ctx, tx, searchItemsWorkerLease); err != nil || !held {
		return 0, false, err
	}
	if taken, err = DrainSearchItemsQueueIn(ctx, tx, form); err != nil {
		return 0, true, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, true, fmt.Errorf("commit a search items worker batch: %w", err)
	}
	return taken, true, nil
}

// DrainSearchItemsQueueIn runs one batch of the queue's drain in tx, a transaction of the caller's
// that the caller commits: the batch holds the search items lock until tx ends, and the queue rows it
// takes go only with tx's commit. It answers how many queue rows it took. It tries for no worker's
// lease, so a caller other than the worker, as cmd/dispatch-seed is, waits for the search items lock
// whoever holds it.
func DrainSearchItemsQueueIn(ctx context.Context, tx pgx.Tx, form versions.Form) (int, error) {
	if err := lockSearchItems(ctx, tx); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, drainSearchItemsQueueQuery, SearchItemsQueueBatch)
	if err != nil {
		return 0, fmt.Errorf("take the search items queue: %w", err)
	}
	claimed := map[string][]string{}
	seen := map[searchItemKey]bool{}
	taken := 0
	for rows.Next() {
		var key searchItemKey
		if err := rows.Scan(&key.kind, &key.id); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read a search items queue row: %w", err)
		}
		taken++
		if seen[key] {
			continue
		}
		seen[key] = true
		claimed[key.kind] = append(claimed[key.kind], key.id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("take the search items queue: %w", err)
	}
	if taken == 0 {
		return 0, nil
	}
	var items []searchItem
	for _, source := range searchItemSourcesOf(form) {
		ids := claimed[source.kind]
		if len(ids) == 0 {
			continue
		}
		read, err := readSearchItems(ctx, tx, source, ids)
		if err != nil {
			return 0, err
		}
		items = append(items, read...)
	}
	for _, item := range items {
		delete(seen, searchItemKey{item.kind, item.id})
	}
	var goneKinds, goneIDs []string
	for key := range seen {
		goneKinds = append(goneKinds, key.kind)
		goneIDs = append(goneIDs, key.id)
	}
	if _, err := upsertSearchItems(ctx, tx, items); err != nil {
		return 0, err
	}
	if len(goneIDs) > 0 {
		if _, err := tx.Exec(ctx, deleteSearchItemsQuery, goneKinds, goneIDs); err != nil {
			return 0, fmt.Errorf("delete %d search items that are gone: %w", len(goneIDs), err)
		}
	}
	return taken, nil
}
