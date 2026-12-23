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

// searchItemsKey is lockSearchItemsQuery as a batch holds it before its transaction begins.
var searchItemsKey = AdvisoryKey{
	What:    "the search items",
	Session: `select pg_advisory_lock(hashtext('dispatch-search-items'), 0)`,
	Xact:    lockSearchItemsQuery,
	Unlock:  `select pg_advisory_unlock(hashtext('dispatch-search-items'), 0)`,
}

// SearchItemsQueueBatch is the most queue rows one batch of DrainSearchItemsQueue reads.
//
// The worker drains on a wake that finds the queue holding a row, at most once a second, and
// drains again at once while a batch leaves rows behind, so the size bounds one batch and not the
// rate: a burst of writes drains in batches of this size within the same pass. Each item of a
// batch is one probe of its table's primary key and of the joins its arm makes, and the batch two
// statements more, the upsert and the delete of what is gone, so 500 keeps one batch of short items
// short, and with it the time a fill batch waits behind it on the shared lock. It is a bound and
// not a measured optimum. What bounds a batch of long items is SearchItemsBatchBytes.
const SearchItemsQueueBatch = 500

// SearchItemsBatchBytes is the most text, by searchItemSizes, one batch of DrainSearchItemsQueue
// reads and writes, past its first item, which it writes whatever its size.
//
// Why bytes. The time a batch holds the search items lock, and keeps its transaction open, is set
// by the bytes of text it writes, not by its count of items: each changed text is read and
// normalized again and written into the bm25 indexes. The upsert of 500 changed 8 KB documents in
// one batch, with the data in memory, took 5.3 to 6.1 s.
//
// Why this budget. A batch's time on production's storage is its elapsed time plus every page it
// reads from storage at production's 0.687 ms a page. Measured on Postgres 18 with the bm25
// indexes' compaction manual (20261216004846) and compacted before each shape, as the leased
// compaction loop leaves them; shared buffers emptied before each batch (pg_buffercache_evict_all);
// and the pages read counted from the worker connection's backend I/O statistics
// (pg_stat_get_backend_io). The OS page cache was not emptied, so each read is charged at 0.687 ms
// rather than timed at it. At 250 KB, a burst of 500 changed 12 KB documents drained in 25 batches
// of 20 (241 KB), each 0.36 to 0.46 s and 486 to 754 pages, 0.73 to 0.96 s charged; the first
// batch of a queue of 500 changed 8 KB documents (31, 249 KB) took 0.52 to 0.91 s and read 687 to
// 788 pages, 1.00 to 1.45 s charged; and 320 changed comments of 800 bytes took 0.70 to 0.99 s and
// read 559 to 647 pages, 1.13 to 1.42 s charged: 3.0 to 5.8 ms and 2 to 3.2 pages a KB. At 300 KB a
// batch of 8 KB documents took 1.69 s charged (1.12 s elapsed), past 1.5 s, so the budget stops at
// 250 KB. One document of its largest text, contracts.MarkdownDocumentMaxBytes (1 MiB), is a batch
// of its own whatever the budget: it read 268 to 406 pages and took 1.41 to 2.03 s, 1.68 to 2.23 s
// charged, under manual and inline compaction alike (no spill inside its statement), on a machine
// where the comments' batch above took 0.69 to 1.05 s; on a faster one, 0.77 to 0.80 s and 0.92 to
// 1.00 s charged. Either stays well within the 5 s a transaction keeps, and the budget is what
// holds a batch there as a burst of long items grows: 500 changed 8 KB documents in one batch took
// 5.3 to 6.1 s.
const SearchItemsBatchBytes = 250 << 10

// searchItemsQueueChunk is how many queue rows a batch reads and sizes at a time
// (drainSearchItemsQueue): it reads no chunk past the one whose item fills its budget, so a burst
// of long items costs each batch the sizes of at most one chunk it does not write, rather than of
// every row SearchItemsQueueBatch allows.
const searchItemsQueueChunk = 64

// searchItemsQueueQuery reads the oldest $2 queue rows after the row $1, in queue order, and the
// item each names. The shared lock is already held, so no other worker batch reads the same rows
// before this one commits.
const searchItemsQueueQuery = `select id, kind, item_id from search_items_queue where id > $1 order by id limit $2`

// takeSearchItemsQueueQuery deletes the queue rows $1 of the items a batch reads.
const takeSearchItemsQueueQuery = `delete from search_items_queue where id = any($1::bigint[])`

// deleteSearchItemsQuery deletes the rows of the items a batch claimed and no source read:
// items deleted, and items no longer searched (a document turned image, a message whose issue
// went).
const deleteSearchItemsQuery = `
	delete from search_items s
	 using unnest($1::text[], $2::text[]) as gone (kind, id)
	 where s.kind = gone.kind and s.id = gone.id`

// searchItemKey is an item as search_items keys it.
type searchItemKey struct{ kind, id string }

// queuedSearchItem is one row of search_items_queue.
type queuedSearchItem struct {
	id  int64
	key searchItemKey
}

// DrainSearchItemsQueue runs one batch of the worker in a transaction of its own: it holds the
// shared lock (lockSearchItemsQuery) from before it begins, and reads the queue from its oldest row
// in chunks of searchItemsQueueChunk rows, each with the size of the items it names
// (searchItemSizes), keeping the longest run of items from the oldest whose text stays within
// SearchItemsBatchBytes, its first item whatever its size. It reads no chunk past the first item
// that does not fit, and no more than SearchItemsQueueBatch rows in all. It takes the queue rows it
// read of the items it kept, reads the current row of each from its kind's source, writes the items
// a source read and deletes the rows of the ones none did, and commits. It answers how many queue
// rows it took, and whether it left rows for a batch at once: a batch that stopped at an item past
// its budget or read SearchItemsQueueBatch rows, so the loop that calls it drains again at once.
//
// The queue rows are read before the items are read, in the same transaction: a write that
// commits after that read queues a row it did not see, which a later batch takes and reads again,
// and a write whose row it took committed before the read, which sees it. A row of a kept item
// that the batch read past the run's end is taken with it, since its write committed before the
// item's read too. The rows go with the commit, so a batch that fails leaves them for the next one.
// form is the database's (searchItemSourcesOf): versions.HeadForm for the server's worker, and the
// form dispatch-seed read (versions.ReadForm) for its drain of a database it may fill with the
// previous release's schema.
func (s *Store) DrainSearchItemsQueue(ctx context.Context, form versions.Form) (int, bool, error) {
	batch, err := s.drainSearchItemsQueue(ctx, form, SearchItemsBatchBytes)
	return batch.taken, batch.more, err
}

// searchItemsDrain is what one batch of the worker did (drainSearchItemsQueue): the queue rows it
// took, the items it read and their size by searchItemSizes, and whether it left queue rows for a
// batch at once.
type searchItemsDrain struct {
	taken, items int
	bytes        int64
	more         bool
}

// drainSearchItemsQueue is DrainSearchItemsQueue with a budget of budget bytes.
func (s *Store) drainSearchItemsQueue(ctx context.Context, form versions.Form, budget int64) (searchItemsDrain, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldKeys(searchItemsKey))
	if err != nil {
		return searchItemsDrain{}, fmt.Errorf("take the search items lock and begin a worker batch: %w", err)
	}
	defer tx.Rollback(ctx)
	var batch searchItemsDrain
	kept := map[searchItemKey]bool{}
	claimed := map[string][]string{}
	var taken []int64
	scanned, after := 0, int64(0)
	for !batch.more && scanned < SearchItemsQueueBatch {
		limit := min(searchItemsQueueChunk, SearchItemsQueueBatch-scanned)
		chunk, err := readSearchItemsQueue(ctx, tx, after, limit)
		if err != nil {
			return searchItemsDrain{}, err
		}
		sizes, err := searchItemSizes(ctx, tx, form, unkeptSearchItems(chunk, kept))
		if err != nil {
			return searchItemsDrain{}, err
		}
		for _, q := range chunk {
			switch {
			case kept[q.key]:
			case batch.more || (len(kept) > 0 && batch.bytes+sizes[q.key] > budget):
				batch.more = true
				continue
			default:
				kept[q.key] = true
				claimed[q.key.kind] = append(claimed[q.key.kind], q.key.id)
				batch.bytes += sizes[q.key]
			}
			taken = append(taken, q.id)
		}
		scanned += len(chunk)
		if len(chunk) < limit {
			break
		}
		after = chunk[len(chunk)-1].id
	}
	if len(taken) == 0 {
		return searchItemsDrain{}, nil
	}
	batch.more = batch.more || scanned == SearchItemsQueueBatch
	batch.items = len(kept)
	if _, err := tx.Exec(ctx, takeSearchItemsQueueQuery, taken); err != nil {
		return searchItemsDrain{}, fmt.Errorf("take the search items queue: %w", err)
	}
	batch.taken = len(taken)
	var items []searchItem
	for _, source := range searchItemSourcesOf(form) {
		ids := claimed[source.kind]
		if len(ids) == 0 {
			continue
		}
		read, err := readSearchItems(ctx, tx, source, source.byIDsQuery, ids)
		if err != nil {
			return searchItemsDrain{}, err
		}
		items = append(items, read...)
	}
	for _, item := range items {
		delete(kept, searchItemKey{item.kind, item.id})
	}
	// What is left of kept is the claimed items no source read.
	var goneKinds, goneIDs []string
	for key := range kept {
		goneKinds = append(goneKinds, key.kind)
		goneIDs = append(goneIDs, key.id)
	}
	if _, err := upsertSearchItems(ctx, tx, items); err != nil {
		return searchItemsDrain{}, err
	}
	if len(goneIDs) > 0 {
		if _, err := tx.Exec(ctx, deleteSearchItemsQuery, goneKinds, goneIDs); err != nil {
			return searchItemsDrain{}, fmt.Errorf("delete %d search items that are gone: %w", len(goneIDs), err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return searchItemsDrain{}, fmt.Errorf("commit a search items worker batch: %w", err)
	}
	return batch, nil
}

// readSearchItemsQueue reads the oldest limit queue rows after the row after (searchItemsQueueQuery).
func readSearchItemsQueue(ctx context.Context, tx pgx.Tx, after int64, limit int) ([]queuedSearchItem, error) {
	rows, err := tx.Query(ctx, searchItemsQueueQuery, after, limit)
	if err != nil {
		return nil, fmt.Errorf("read the search items queue: %w", err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (queuedSearchItem, error) {
		var q queuedSearchItem
		err := row.Scan(&q.id, &q.key.kind, &q.key.id)
		return q, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the search items queue: %w", err)
	}
	return queued, nil
}

// unkeptSearchItems is the ids, by kind, of the items queued names that kept does not hold, each
// once: the items of a chunk whose size the batch has not read.
func unkeptSearchItems(queued []queuedSearchItem, kept map[searchItemKey]bool) map[string][]string {
	named := map[string][]string{}
	seen := map[searchItemKey]bool{}
	for _, q := range queued {
		if !kept[q.key] && !seen[q.key] {
			seen[q.key] = true
			named[q.key.kind] = append(named[q.key.kind], q.key.id)
		}
	}
	return named
}

// searchItemSizes is the size of the text of each item named, by kind, that its source's sizeQuery
// over a database of form finds; an item it finds none of is absent, and weighs nothing.
func searchItemSizes(ctx context.Context, tx pgx.Tx, form versions.Form, named map[string][]string) (map[searchItemKey]int64, error) {
	sizes := map[searchItemKey]int64{}
	for _, source := range searchItemSourcesOf(form) {
		ids := named[source.kind]
		if len(ids) == 0 {
			continue
		}
		rows, err := tx.Query(ctx, source.sizeQuery, ids)
		if err != nil {
			return nil, fmt.Errorf("read the size of the %s items: %w", source.kind, err)
		}
		var id string
		var size int64
		if _, err := pgx.ForEachRow(rows, []any{&id, &size}, func() error {
			sizes[searchItemKey{source.kind, id}] = size
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the size of the %s items: %w", source.kind, err)
		}
	}
	return sizes, nil
}
