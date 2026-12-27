// Package store stands in for the server's store: the lock every writer of search_items takes,
// the writers that take it, and the writers a route of api reaches.
package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// lockSearchItemsQuery is the statement of the search items lock.
const lockSearchItemsQuery = `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`

const upsertSearchItemsQuery = `insert into search_items (kind, id) values ($1, $2)
	on conflict (kind, id) do update set id = excluded.id`

// Store is the store.
type Store struct {
	Pool *pgx.Pool
	Tx   pgx.Tx
}

// DrainSearchItemsQueueIn takes the lock through lockSearchItems, then writes through
// upsertSearchItems and deletes the rows of the items gone: the worker's batch, which a search's
// drain runs past its stop.
func DrainSearchItemsQueueIn(ctx context.Context, tx pgx.Tx) error {
	if err := lockSearchItems(ctx, tx); err != nil {
		return err
	}
	if err := upsertSearchItems(ctx, tx); err != nil {
		return err
	}
	return tx.Exec(ctx, "delete from search_items s using unnest($1::text[]) as gone (id) where s.id = gone.id")
}

// FillSearchItems takes the lock in a function literal of its own, then writes through
// upsertSearchItems: the fill's batch.
func (s *Store) FillSearchItems(ctx context.Context) error {
	return inTransaction(ctx, func(tx pgx.Tx) error {
		if err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
			return err
		}
		return upsertSearchItems(ctx, tx)
	})
}

// upsertSearchItems writes for its callers, each of which takes the lock first.
func upsertSearchItems(ctx context.Context, tx pgx.Tx) error {
	return tx.Exec(ctx, upsertSearchItemsQuery)
}

func inTransaction(ctx context.Context, run func(pgx.Tx) error) error { return run(nil) }

// Relabel takes the lock and writes: it keeps the lock, and a route that reaches it runs a write
// of search_items in a person's write.
func (s *Store) Relabel(ctx context.Context, key string) error {
	if err := s.Tx.Exec(ctx, lockSearchItemsQuery); err != nil {
		return err
	}
	return s.Tx.Exec(ctx, "update search_items set project_key = $2 where issue_key = $1", key)
}

// Refill writes under the lock, on the goroutine a route starts.
func (s *Store) Refill(ctx context.Context) {
	s.Tx.Exec(ctx, lockSearchItemsQuery)
	s.Tx.Exec(ctx, "with gone as (delete from search_items where kind = 'ask' returning id) select count(*) from gone")
}

// Clear writes under the lock, handed to a call as a value.
func (s *Store) Clear(ctx context.Context) error {
	s.Tx.Exec(ctx, lockSearchItemsQuery)
	return s.Tx.Exec(ctx, "truncate table search_items")
}

// Rewrite writes under the lock, through the interface a route calls.
func (s *Store) Rewrite(ctx context.Context) error {
	s.Tx.Exec(ctx, lockSearchItemsQuery)
	return s.Tx.Exec(ctx, "merge into search_items s using search_items_queue q on s.id = q.item_id when matched then delete")
}

// CopyItems copies under the lock, into the table an Identifier names.
func (s *Store) CopyItems(ctx context.Context) error {
	s.Tx.Exec(ctx, lockSearchItemsQuery)
	_, err := s.Tx.CopyFrom(ctx, pgx.Identifier{"public", "search_items"}, nil, nil)
	return err
}

// QueueItems reads search_items and writes its queue and the word counts, none of which writes
// search_items.
func (s *Store) QueueItems(ctx context.Context) error {
	s.Tx.Exec(ctx, "select kind, id from search_items where id = $1")
	s.Tx.Exec(ctx, "insert into search_items_queue (kind, item_id) values ($1, $2)")
	s.Tx.Exec(ctx, "delete from search_items_fill")
	return s.Tx.Exec(ctx, "insert into search_word_counts (project_key, word, items) values ($1, $2, 1)")
}

// lockSearchItems takes the lock as its first statement, so its callers hold it once it answers.
func lockSearchItems(ctx context.Context, tx pgx.Tx) error {
	if err := ExecLockWait(ctx, tx, lockSearchItemsQuery); err != nil {
		return err
	}
	return nil
}

// DrainSearchItemsQueue runs the worker's batch in the store's transaction.
func (s *Store) DrainSearchItemsQueue(ctx context.Context) error {
	return DrainSearchItemsQueueIn(ctx, s.Tx)
}

// Reindex writes under the lock, given to a call as a method expression's receiver.
func (s *Store) Reindex(ctx context.Context) error {
	s.Tx.Exec(ctx, lockSearchItemsQuery)
	return s.Tx.Exec(ctx, "delete from search_items where kind = 'message'")
}
