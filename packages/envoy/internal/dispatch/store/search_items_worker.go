package store

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

const searchItemsQueuedQuery = `select exists (select from search_items_queue)`

func (s *Store) SearchItemsQueued(ctx context.Context) (bool, error) {
	var queued bool
	if err := s.Pool.QueryRow(ctx, searchItemsQueuedQuery).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether the search items queue holds a row: %w", err)
	}
	return queued, nil
}

// SearchItemsQueueBatch is the most queue rows one batch of the search items worker takes.
const SearchItemsQueueBatch = 500

// SearchItemsQueueBatchTarget is how long a batch of the worker may hold the search items lock
// before the next one takes fewer rows (NextTimedBatch). It is the two seconds in which an item's
// row is to follow a person's commit at p95 (BM25CountsFillBatchTarget): a batch that holds the
// lock longer makes every row behind it late. It is a fifteenth of RoleStatementTimeout, so that
// limit ends the next batch only where its rows are many times larger than the last one's.
const SearchItemsQueueBatchTarget = 2 * time.Second

const drainSearchItemsQueueQuery = `
	delete from search_items_queue
	 where id <= (select max(id) from (select id from search_items_queue order by id limit $1) as batch)
	returning kind, item_id`

const deleteSearchItemsQuery = `
	delete from search_items s
	 using unnest($1::text[], $2::text[]) as gone (kind, id)
	 where s.kind = gone.kind and s.id = gone.id`

type searchItemKey struct{ kind, id string }

const moveSearchItemToQueueEndQuery = `update search_items_queue set id = default where kind = $1 and item_id = $2`

const searchItemsBatchEndedLine = "dispatch: a search items worker batch ran into its time limit; the worker goes on with fewer rows"

// DrainSearchItemsQueue drains the queue in batches, each a transaction of its own, until one takes
// fewer rows than it asked for, and answers how many rows it took in all.
//
// Each batch asks for the size that the time of the last one leaves (NextTimedBatch,
// SearchItemsQueueBatchTarget), from one row in a new Store and at most SearchItemsQueueBatch. The
// Store keeps the size between calls, for every caller in the process. A batch that came back short
// inside the target leaves the size as it was, since its time says nothing of a full one's.
//
// A batch that the statement_timeout ended wrote nothing, and the same rows would end the same batch
// again, so the drain goes on at once with at most half of them. Where one row alone is ended, its
// batch moves it to the queue's end before it lets the search items lock go, so no other process
// takes it first and the rows behind it are next. The drain then fails with an error that names its
// item. The move queues no row, so it wakes no worker. Any other failure ends the drain and leaves
// the queue and the size as they were.
func (s *Store) DrainSearchItemsQueue(ctx context.Context, form versions.Form) (int, error) {
	drained := 0
	for {
		asked := max(int(s.searchItemsQueueRows.Load()), 1)
		taken, held, err := s.drainSearchItemsQueueBatch(ctx, form, asked)
		if err != nil && (taken == 0 || ReadCancellation(ctx, err) != TimedOut) {
			return drained, err
		}
		next := nextSearchItemsQueueBatch(asked, taken, held)
		if err != nil {
			next = max(min(next, taken/2), 1)
		}
		s.searchItemsQueueRows.Store(int64(next))
		switch {
		case err != nil && taken == 1:
			return drained, err
		case err != nil:
			slog.Warn(searchItemsBatchEndedLine, "rows", taken, "held", held, "next", next, "error", err)
		default:
			drained += taken
			if taken < asked {
				return drained, nil
			}
		}
	}
}

func nextSearchItemsQueueBatch(asked, taken int, held time.Duration) int {
	if taken < asked && held <= SearchItemsQueueBatchTarget {
		return asked
	}
	return NextTimedBatch(taken, SearchItemsQueueBatch, held, SearchItemsQueueBatchTarget, false)
}

func (s *Store) drainSearchItemsQueueBatch(ctx context.Context, form versions.Form, rows int) (taken int, held time.Duration, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("begin a search items worker batch: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockSearchItems(ctx, tx); err != nil {
		return 0, 0, err
	}
	locked := s.clk().Now()
	defer func() { held = s.clk().Now().Sub(locked) }()
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("set the savepoint of a search items worker batch: %w", err)
	}
	batch, failed := DrainSearchItemsQueueIn(ctx, savepoint, form, rows)
	switch {
	case failed == nil:
		if err := savepoint.Commit(ctx); err != nil {
			return 0, 0, fmt.Errorf("release the savepoint of a search items worker batch: %w", err)
		}
	case batch.Taken == 1 && ReadCancellation(ctx, failed) == TimedOut:
		err := savepoint.Rollback(ctx)
		if err == nil {
			_, err = tx.Exec(ctx, moveSearchItemToQueueEndQuery, batch.first.kind, batch.first.id)
		}
		if err != nil {
			return 0, 0, fmt.Errorf("move %s %s, whose search item the time limit ended alone, to the queue's end: %w", batch.first.kind, batch.first.id, err)
		}
		failed = fmt.Errorf("write the search item of %s %s alone, which now waits at the queue's end: %w", batch.first.kind, batch.first.id, failed)
	default:
		return batch.Taken, 0, failed
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("commit a search items worker batch: %w", err)
	}
	return batch.Taken, 0, failed
}

// SearchItemsBatch is what one batch of the search items worker took, a batch that failed included.
type SearchItemsBatch struct {
	// Taken is how many queue rows the batch took.
	Taken int
	first searchItemKey
}

// DrainSearchItemsQueueIn runs one batch of the search items worker, of at most rows queue rows, in
// tx, a transaction of the caller's that the caller commits: the batch holds the search items lock
// until tx ends, and the queue rows it takes go only with tx's commit. It takes the rows up to the
// batch's last id, one range of the primary key, and joins no list of them: the queue is almost empty
// most of the time, and with statistics or a plan from then PostgreSQL can read such a list again for
// each row of a backlog.
func DrainSearchItemsQueueIn(ctx context.Context, tx pgx.Tx, form versions.Form, rows int) (batch SearchItemsBatch, err error) {
	if err := lockSearchItems(ctx, tx); err != nil {
		return batch, err
	}
	queued, err := tx.Query(ctx, drainSearchItemsQueueQuery, rows)
	if err != nil {
		return batch, fmt.Errorf("take the search items queue: %w", err)
	}
	claimed := map[string][]string{}
	seen := map[searchItemKey]bool{}
	var applied []SearchItemKey
	for queued.Next() {
		var key searchItemKey
		if err := queued.Scan(&key.kind, &key.id); err != nil {
			queued.Close()
			return batch, fmt.Errorf("read a search items queue row: %w", err)
		}
		if batch.Taken == 0 {
			batch.first = key
		}
		batch.Taken++
		if seen[key] {
			continue
		}
		seen[key] = true
		claimed[key.kind] = append(claimed[key.kind], key.id)
		applied = append(applied, SearchItemKey{Kind: key.kind, ID: key.id})
	}
	queued.Close()
	if err := queued.Err(); err != nil {
		return batch, fmt.Errorf("take the search items queue: %w", err)
	}
	if batch.Taken == 0 {
		return batch, nil
	}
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
		delete(seen, searchItemKey{item.kind, item.id})
	}
	var goneKinds, goneIDs []string
	for key := range seen {
		goneKinds = append(goneKinds, key.kind)
		goneIDs = append(goneIDs, key.id)
	}
	if _, err := upsertSearchItems(ctx, tx, items); err != nil {
		return batch, err
	}
	if len(goneIDs) > 0 {
		if _, err := tx.Exec(ctx, deleteSearchItemsQuery, goneKinds, goneIDs); err != nil {
			return batch, fmt.Errorf("delete %d search items that are gone: %w", len(goneIDs), err)
		}
	}
	custom := tx.Conn().PgConn().CustomData()
	pending, _ := custom[takenSearchItemsKey].([]SearchItemKey)
	custom[takenSearchItemsKey] = append(pending, applied...)
	return batch, nil
}
