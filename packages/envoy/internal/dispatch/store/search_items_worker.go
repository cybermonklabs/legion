package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

// searchItemsQueuedQuery reads whether the queue holds a row. It takes no lock but the access share
// every read of the table takes, so it waits on no batch (lockSearchItemsQuery) and no writer.
const searchItemsQueuedQuery = `select exists (select from search_items_queue)`

// SearchItemsQueued answers whether search_items_queue holds a committed row, in one statement that
// opens no transaction block: the worker's read before it drains (api.RunSearchItemsWorker). The
// worker wakes on every commit that appends an event, and many of those queue nothing, so a pass
// that finds the queue empty costs this read alone. A row committed after the read comes with its
// own notification (migration 20261222175301_search_items_queue_notify), which earns the worker
// another pass.
func (s *Store) SearchItemsQueued(ctx context.Context) (bool, error) {
	var queued bool
	if err := s.Pool.QueryRow(ctx, searchItemsQueuedQuery).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether the search items queue holds a row: %w", err)
	}
	return queued, nil
}

// SearchItemsQueueBatch is how many queue rows one batch of DrainSearchItemsQueue takes.
//
// The worker drains on a wake that finds the queue holding a row, at most once a second, and
// drains again at once while a batch comes back full, so the size bounds one batch and not the
// rate: a burst of writes drains in batches of this size within the same pass. Each item of a
// batch is one probe of its table's primary key and of the joins its arm makes, and the batch two
// statements more, the upsert and the delete of what is gone, so 500 keeps one batch's transaction
// short, and with it the time a fill batch waits behind it on the shared lock. It is a bound and
// not a measured optimum. It also bounds what a batch holds in memory: each item's text and
// vector, which for a document is its whole markdown.
const SearchItemsQueueBatch = 500

// drainSearchItemsQueueQuery takes the oldest $1 queue rows and answers the item each names.
// The shared lock is already held, so no other worker batch takes the same rows.
const drainSearchItemsQueueQuery = `
	delete from search_items_queue
	 where id in (select id from search_items_queue order by id limit $1)
	returning kind, item_id`

// deleteSearchItemsQuery deletes the rows of the items a batch claimed and no source read:
// items deleted, and items no longer searched (a document turned image, a message whose issue
// went).
const deleteSearchItemsQuery = `
	delete from search_items s
	 using unnest($1::text[], $2::text[]) as gone (kind, id)
	 where s.kind = gone.kind and s.id = gone.id`

// searchItemKey is an item as search_items keys it.
type searchItemKey struct{ kind, id string }

// DrainSearchItemsQueue runs one batch of the worker in a transaction of its own: it takes the
// shared lock (lockSearchItemsQuery), takes the oldest SearchItemsQueueBatch queue rows, reads the
// current row of each distinct item they name from its kind's source, writes the items a source
// read and deletes the rows of the ones none did, and commits. It answers how many queue rows it
// took, so the loop that calls it drains again at once while a batch comes back full
// (SearchItemsQueueBatch).
//
// The queue rows are taken before the items are read, in the same transaction: a write that
// commits after the take queues a row the take did not see, which the next batch takes and reads
// again, and a write whose row was taken committed before the read, which sees it. The rows go
// with the commit, so a batch that fails leaves them for the next one. The server's worker passes
// versions.HeadForm as form.
func (s *Store) DrainSearchItemsQueue(ctx context.Context, form versions.Form) (int, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin a search items worker batch: %w", err)
	}
	defer tx.Rollback(ctx)
	taken, err := DrainSearchItemsQueueIn(ctx, tx, form)
	if err != nil || taken == 0 {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit a search items worker batch: %w", err)
	}
	return taken, nil
}

// DrainSearchItemsQueueIn is DrainSearchItemsQueue's batch in tx, a transaction of the caller's,
// which the caller commits, so the batch runs under the caller's bounds: dispatch-seed drains the
// queue it filled in transactions that lift the role's default statement_timeout
// (RoleStatementTimeout), with the form it read of the database. It answers how many queue rows it
// took.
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
		read, err := readSearchItems(ctx, tx, source, source.byIDsQuery, ids)
		if err != nil {
			return 0, err
		}
		items = append(items, read...)
	}
	for _, item := range items {
		delete(seen, searchItemKey{item.kind, item.id})
	}
	// What is left of seen is the claimed items no source read.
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
