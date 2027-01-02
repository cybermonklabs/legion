package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SearchPages is one relation whose pages a search reads.
// Blocks is how many of its pages to load, from its start, and Left how many after them have no room.
type SearchPages struct {
	OID          uint32
	Blocks, Left int64
	Name         string
}

func pagesWithinRoomSQL(relations string) string {
	return `select r.oid::bigint, least(r.blocks, greatest(r.room, 0)), r.blocks - least(r.blocks, greatest(r.room, 0)), r.name
  from (select w.oid, w.step, w.name, s.blocks,
               coalesce(nullif($1::bigint, 0), pg_size_bytes(current_setting('effective_cache_size'))) / 8192
                 - (sum(s.blocks) over (order by w.step, s.blocks, w.oid))::bigint + s.blocks as room
          from (` + relations + `) w(oid, step, name)
         cross join lateral (select pg_relation_size(w.oid) / 8192 as blocks) s
         where s.blocks is not null) r
 order by r.step, r.blocks, r.oid`
}

var searchPagesSQL = pagesWithinRoomSQL(`select w.oid, w.step, w.name
          from pg_class t
         cross join lateral (
           select i.indexrelid, 1, 'index of the long texts'::text from pg_index i where i.indrelid = t.reltoastrelid
           union all
           select t.oid, 2, 'table'
           union all
           select t.reltoastrelid, 3, 'long texts'
           union all
           select to_regclass('public.search_items_search')::oid, 4, 'index by words'
         ) w(oid, step, name)
         where t.oid = to_regclass('public.search_items') and w.oid <> 0`)

var meaningPagesSQL = pagesWithinRoomSQL(`select i.indexrelid, 1, 'keys of the items'::text from pg_index i
         where (i.indisprimary and i.indrelid = any(array(select to_regclass(t) from unnest($2::text[]) t)))
            or i.indexrelid = to_regclass('public.artifacts_id_text')
        union all
        select w.oid, w.step, w.name
          from pg_inherits h
          join pg_class c on c.oid = h.inhrelid
         cross join lateral (
           select c.oid, 2, 'rows'::text
           union all
           select i.indexrelid, 2, 'graphs and keys' from pg_index i where i.indrelid = c.oid
           union all
           select i.indexrelid, 3, 'index of the vectors' from pg_index i where $3 and i.indrelid = c.reltoastrelid
           union all
           select c.reltoastrelid, 4, 'vectors' where $3 and c.reltoastrelid <> 0
         ) w(oid, step, name)
         where h.inhparent = 'public.meaning_vectors'::regclass`)

// ReadSearchPages answers the relations whose pages a phrase reads, in the order in which to load them.
// The relation of which a phrase reads the largest part comes first, and the index by words, of which it reads a few hundred pages, last.
// Together they load no more than room, in bytes, or than effective_cache_size where room is 0: the relation that would exceed it is loaded as far as it fits, and none after it.
func ReadSearchPages(ctx context.Context, q Queryer, room int64) ([]SearchPages, error) {
	return readPages(ctx, q, "a phrase", searchPagesSQL, room)
}

// ReadMeaningPages answers the relations whose pages a search by meaning reads, in the order in which to load them, within room as ReadSearchPages.
// The keys of the tables that hold the items come first, then the graphs, rows and keys of every partition of meaning_vectors, the small ones first.
// With vectors the full vectors come last, after their index: of them a search reads the most pages, and without the others it cannot use them.
func ReadMeaningPages(ctx context.Context, q Queryer, vectors bool, room int64) ([]SearchPages, error) {
	return readPages(ctx, q, "a search by meaning", meaningPagesSQL, room, meaningPrewarmOwnerTables, vectors)
}

func readPages(ctx context.Context, q Queryer, reader, sql string, args ...any) ([]SearchPages, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("read the relations whose pages %s reads: %w", reader, err)
	}
	pages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pages SearchPages, err error) {
		var oid int64
		err = row.Scan(&oid, &pages.Blocks, &pages.Left, &pages.Name)
		pages.OID = uint32(oid)
		return pages, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the relations whose pages %s reads: %w", reader, err)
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
