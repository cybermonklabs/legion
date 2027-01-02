package store

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	// SearchItemLengthsKept is how long a count of CountSearchItemLengths gives the mean length.
	SearchItemLengthsKept   = time.Hour
	searchItemLengthsSample = 4000
	searchItemLengthsLease  = "search-item-lengths"
	storedLengthExactUpTo   = 24
	storedLengthRoundedOff  = 0.0453
)

// SearchItemMeanLength is SQL for the mean length of the texts of a kind, in words. Uploaded files are
// the kind file, apart from the documents, and the empty string is every kind but that one: in the mean,
// files would lift each longer text in the order of a list. It is null without a count of the last
// SearchItemLengthsKept.
func SearchItemMeanLength(kind string) string {
	return fmt.Sprintf(`(select nullif(sum(counted.words) / nullif(sum(counted.items), 0), 0)::float8
   from search_item_lengths counted
  where (counted.kind = %[1]s or %[1]s = '' and counted.kind <> 'file')
    and counted.counted_at > now() - interval '%[2]d seconds')`, kind, int(SearchItemLengthsKept.Seconds()))
}

var searchItemLengthsCount = `
with files as materialized (select artifact_id::text as id from file_text),
     held as materialized (
  select kinds.kind, count(*) as items
    from search_items s left join files f on s.kind = 'document' and f.id = s.id
   cross join lateral (select case when f.id is null then s.kind else 'file' end as kind) kinds
   group by kinds.kind),
     long as materialized (
  select kinds.kind, count(*) as items, ` + fmt.Sprintf("sum(w.length + greatest(w.length - %d, 0) * %g)", storedLengthExactUpTo, storedLengthRoundedOff) + ` as words
    from search_items_bm25_terms w left join files f on w.kind = 'document' and f.id = w.id
   cross join lateral (select case when f.id is null then w.kind else 'file' end as kind) kinds
   group by kinds.kind),
     counted as materialized (
  select held.kind, held.items, held.items - coalesce(long.items, 0) as other_items, coalesce(long.words, 0) as long_words,
         (1::bigint << floor(log(2, greatest(1, (held.items - coalesce(long.items, 0)) / $1::bigint)::numeric))::int) as step
    from held left join long on long.kind = held.kind),
     picked as materialized (
  select counted.kind as counted_as, s.kind, s.id
    from search_items s left join files f on s.kind = 'document' and f.id = s.id
    join counted on counted.other_items > 0 and counted.kind = case when f.id is null then s.kind else 'file' end
   where hashtextextended(s.id, 0) & (counted.step - 1) = 0
     and not exists (select from search_items_bm25_terms w where w.kind = s.kind and w.id = s.id)),
     other as materialized (
  select picked.counted_as as kind, avg(sized.words) as words
    from picked join search_items s on s.kind = picked.kind and s.id = picked.id
   cross join lateral (select coalesce(sum(cardinality(u.positions)), 0) as words
                         from unnest(case when s.kind = 'document' then s.search || coalesce(to_tsvector('english', ` + SearchDocumentHeadIn("s.text", "s.node_id") + `), '') else s.search end) u) sized
   group by picked.counted_as)
insert into search_item_lengths (kind, items, words, counted_at)
select counted.kind, counted.items, counted.long_words + counted.other_items * coalesce(other.words, 0), now()
  from counted left join other on other.kind = counted.kind
on conflict (kind) do update set items = excluded.items, words = excluded.words, counted_at = excluded.counted_at`

// CountSearchItemLengths writes to search_item_lengths how many items of each kind search_items holds
// and how many words their texts have together, within a few per cent. It counts uploaded files, which
// search_items holds as documents, as the kind file. It locks no row of search_items.
// It counts nothing, and answers false, while another session counts, under the lease
// search-item-lengths (duty.TryTransactionLease), and where the last count began less than age ago.
func (s *Store) CountSearchItemLengths(ctx context.Context, age time.Duration) (counted bool, err error) {
	return s.countSearchItemLengths(ctx, age, searchItemLengthsSample)
}

func (s *Store) countSearchItemLengths(ctx context.Context, age time.Duration, sample int) (counted bool, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin the count of the lengths of the search items: %w", err)
	}
	defer tx.Rollback(ctx)
	if held, err := duty.TryTransactionLease(ctx, tx, searchItemLengthsLease); err != nil || !held {
		return false, err
	}
	var fresh bool
	if err := tx.QueryRow(ctx, `select exists (select from search_item_lengths where counted_at > now() - make_interval(secs => $1))`, age.Seconds()).Scan(&fresh); err != nil {
		return false, fmt.Errorf("read when the lengths of the search items were counted: %w", err)
	}
	if fresh {
		return false, nil
	}
	if _, err := tx.Exec(ctx, searchItemLengthsCount, sample); err != nil {
		return false, fmt.Errorf("count the lengths of the search items: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit the count of the lengths of the search items: %w", err)
	}
	return true, nil
}
