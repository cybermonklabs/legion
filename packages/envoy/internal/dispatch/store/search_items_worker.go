package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/filetext"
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

const searchItemsQueueBatchText = filetext.TextLimit

const drainSearchItemsQueueQuery = `
	with head as (
	  select id from search_items_queue order by id limit $1)
	delete from search_items_queue
	 where id in (select id from head)
	returning kind, item_id, (select count(*) from head)`

const drainSearchItemsQueueByTextQuery = `
	with head as (
	  select id, kind, item_id from search_items_queue order by id limit $1),
	sized as (
	  select h.kind, h.item_id, min(h.id) as first, coalesce(max(octet_length(f.text)), 0) as bytes
	    from head h
	    left join file_text f on f.artifact_id = case when h.kind = 'document' then h.item_id::uuid end
	   group by h.kind, h.item_id),
	fits as (
	  select kind, item_id, bytes, sum(bytes) over (order by first) as upto from sized)
	delete from search_items_queue q
	 using head h join fits s using (kind, item_id)
	 where q.id = h.id and (s.bytes = 0 or s.upto = s.bytes or s.upto <= $2)
	returning q.kind, q.item_id, (select count(*) from head)`

const deleteSearchItemsQuery = `
	delete from search_items s
	 using unnest($1::text[], $2::text[]) as gone (kind, id)
	 where s.kind = gone.kind and s.id = gone.id`

type searchItemKey struct{ kind, id string }

// SearchItemsBatch is what one batch of the queue's drain did.
//
// Taken is how many queue rows it took. More is whether the queue may still hold rows that waited
// when the batch read it, so a caller that wants the queue empty runs batches until More is false.
// Taken cannot say so: a batch that leaves files for their text takes few rows.
type SearchItemsBatch struct {
	Taken int
	More  bool
}

// DrainSearchItemsQueue runs one batch (DrainSearchItemsQueueIn) in a transaction of its own.
func (s *Store) DrainSearchItemsQueue(ctx context.Context, form versions.Form) (SearchItemsBatch, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return SearchItemsBatch{}, fmt.Errorf("begin a search items worker batch: %w", err)
	}
	defer tx.Rollback(ctx)
	batch, err := DrainSearchItemsQueueIn(ctx, tx, form, true)
	if err != nil {
		return SearchItemsBatch{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SearchItemsBatch{}, fmt.Errorf("commit a search items worker batch: %w", err)
	}
	return batch, nil
}

// DrainSearchItemsQueueIn runs one batch of the search items worker in tx, a transaction of the
// caller's that the caller commits: the batch holds the search items lock until tx ends, and the
// queue rows it takes go only with tx's commit.
//
// A batch reads the 500 oldest queue rows and takes every row of each item it writes. It takes the
// text files among them, oldest first, only while their text comes to at most 1 MiB
// (filetext.TextLimit), and always the first. One statement writes the whole batch, in time that
// grows with that text, and the server role's statement timeout ends a statement that runs too
// long: a batch of any number of files would then write nothing, and the next one would take the
// same rows again. Every other item passes the files that wait.
//
// fileText says whether the schema holds file_text (migration 20261224024523), which a tool on an
// older schema (dispatch-seed) reads from the catalogue: form came before it, so form cannot say.
func DrainSearchItemsQueueIn(ctx context.Context, tx pgx.Tx, form versions.Form, fileText bool) (SearchItemsBatch, error) {
	if err := lockSearchItems(ctx, tx); err != nil {
		return SearchItemsBatch{}, err
	}
	query, limits := drainSearchItemsQueueQuery, []any{SearchItemsQueueBatch}
	if fileText {
		query, limits = drainSearchItemsQueueByTextQuery, append(limits, searchItemsQueueBatchText)
	}
	rows, err := tx.Query(ctx, query, limits...)
	if err != nil {
		return SearchItemsBatch{}, fmt.Errorf("take the search items queue: %w", err)
	}
	claimed := map[string][]string{}
	seen := map[searchItemKey]bool{}
	taken, head := 0, 0
	for rows.Next() {
		var key searchItemKey
		if err := rows.Scan(&key.kind, &key.id, &head); err != nil {
			rows.Close()
			return SearchItemsBatch{}, fmt.Errorf("read a search items queue row: %w", err)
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
		return SearchItemsBatch{}, fmt.Errorf("take the search items queue: %w", err)
	}
	if taken == 0 {
		return SearchItemsBatch{}, nil
	}
	var items []searchItem
	for _, source := range searchItemSourcesOf(form) {
		ids := claimed[source.kind]
		if len(ids) == 0 || source.fileText && !fileText {
			continue
		}
		read, err := readSearchItems(ctx, tx, source, ids)
		if err != nil {
			return SearchItemsBatch{}, err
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
		return SearchItemsBatch{}, err
	}
	if len(goneIDs) > 0 {
		if _, err := tx.Exec(ctx, deleteSearchItemsQuery, goneKinds, goneIDs); err != nil {
			return SearchItemsBatch{}, fmt.Errorf("delete %d search items that are gone: %w", len(goneIDs), err)
		}
	}
	return SearchItemsBatch{Taken: taken, More: taken < head || head == SearchItemsQueueBatch}, nil
}
