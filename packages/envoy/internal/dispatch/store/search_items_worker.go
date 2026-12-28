package store

import (
	"context"
	"fmt"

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

// DocumentItemsQueued answers whether search_items_queue still holds a document item of any of
// ids: whether the search items worker has yet to write it. api's file text extractor reads it
// before each batch of its backlog lane, for the text file its last batch wrote, so the lane of one
// process waits for its own last item, whatever the other writes in the queue. The queue has no
// index on item_id: the worker empties it within seconds, so this reads the few rows it holds.
func (s *Store) DocumentItemsQueued(ctx context.Context, ids []string) (bool, error) {
	var queued bool
	if err := s.Pool.QueryRow(ctx,
		`select exists (select 1 from search_items_queue where kind = 'document' and item_id = any($1))`, ids).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether the search items queue holds the backlog's last items: %w", err)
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

func (s *Store) DrainSearchItemsQueue(ctx context.Context, form versions.Form) (int, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin a search items worker batch: %w", err)
	}
	defer tx.Rollback(ctx)
	taken, err := DrainSearchItemsQueueIn(ctx, tx, form, true)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit a search items worker batch: %w", err)
	}
	return taken, nil
}

// DrainSearchItemsQueueIn runs one batch of the search items worker in tx, a transaction of the
// caller's that the caller commits: the batch holds the search items lock until tx ends, and the
// queue rows it takes go only with tx's commit. It answers how many queue rows it took. fileText says
// whether the schema holds file_text (migration 20261224024523), which a tool on an older schema
// (dispatch-seed) reads from the catalogue: form came before it, so form cannot say.
func DrainSearchItemsQueueIn(ctx context.Context, tx pgx.Tx, form versions.Form, fileText bool) (int, error) {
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
		if len(ids) == 0 || source.fileText && !fileText {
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
