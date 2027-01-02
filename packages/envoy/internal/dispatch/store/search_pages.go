package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SearchPages is one relation of search_items whose pages a search with quotes, an OR or an excluded word reads.
type SearchPages struct {
	OID    uint32
	Blocks int64
	Name   string
}

const searchPagesSQL = `select r.oid::bigint, r.blocks, r.name
  from (select w.oid, w.step, w.name, pg_relation_size(w.oid) / 8192 as blocks,
               sum(pg_relation_size(w.oid)) over (order by w.step) as bytes
          from pg_class t
         cross join lateral (
           select i.indexrelid, 1, 'index of the long texts'::text from pg_index i where i.indrelid = t.reltoastrelid
           union all
           select to_regclass('public.search_items_search')::oid, 2, 'index by words'
           union all
           select t.oid, 3, 'table'
           union all
           select t.reltoastrelid, 4, 'long texts'
         ) w(oid, step, name)
         where t.oid = to_regclass('public.search_items') and w.oid <> 0) r
 where r.bytes <= pg_size_bytes(current_setting('effective_cache_size'))
 order by r.step`

// ReadSearchPages answers the relations whose pages a phrase reads, in the order in which to load them.
// The small ones come first, and the answer ends before the relation with which they would exceed effective_cache_size.
func ReadSearchPages(ctx context.Context, q Queryer) ([]SearchPages, error) {
	rows, err := q.Query(ctx, searchPagesSQL)
	if err != nil {
		return nil, fmt.Errorf("read the relations whose pages a phrase reads: %w", err)
	}
	pages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pages SearchPages, err error) {
		var oid int64
		err = row.Scan(&oid, &pages.Blocks, &pages.Name)
		pages.OID = uint32(oid)
		return pages, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the relations whose pages a phrase reads: %w", err)
	}
	return pages, nil
}

// LoadSearchPages reads blocks first to last of a relation with pg_prewarm's read mode and answers how many it read.
// They go into the memory of the database's machine and take no place in shared buffers.
// A relation that has since shrunk is read to its end, and one that is gone reads nothing.
func LoadSearchPages(ctx context.Context, q Queryer, relation uint32, first, last int64) (int64, error) {
	var blocks int64
	err := q.QueryRow(ctx, `select coalesce((select pg_prewarm($1::oid::regclass, 'read', 'main', $2,
		                                   least($3, pg_relation_size($1::oid::regclass) / 8192 - 1))
		                  where $2 < pg_relation_size($1::oid::regclass) / 8192), 0)::bigint`, int64(relation), first, last).Scan(&blocks)
	if err != nil {
		return 0, fmt.Errorf("load blocks %d to %d of relation %d: %w", first, last, relation, err)
	}
	return blocks, nil
}

// ReadServerStart answers when the database server started.
func ReadServerStart(ctx context.Context, q Queryer) (time.Time, error) {
	var started time.Time
	if err := q.QueryRow(ctx, `select pg_postmaster_start_time()`).Scan(&started); err != nil {
		return time.Time{}, fmt.Errorf("read when the database server started: %w", err)
	}
	return started, nil
}
