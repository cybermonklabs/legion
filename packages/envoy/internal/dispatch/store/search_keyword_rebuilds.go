package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The keyword indexes' scheduled rebuild. A bm25 index's word statistics may still count a row
// that left a reader's access or was deleted until the index is rebuilt (spec R2's exception), so
// one process of all those serving the database rebuilds each bm25 index of the keyword table's
// partitions, and of the public keyword table, with REINDEX INDEX CONCURRENTLY on a fixed schedule,
// under the duty hold SearchKeywordRebuildHold (api.RunSearchKeywordRebuild), and records each
// index's newest rebuild in search_keyword_rebuilds (20261210170000).

// SearchKeywordRebuildHold is the duty hold the keyword indexes' scheduled rebuild runs under in a
// serving process, one process at a time (duty.TryHold).
const SearchKeywordRebuildHold = "search-keyword-rebuild"

// SearchKeywordTable is the keyword table whose partitions' bm25 indexes the scheduled rebuild
// keeps. Where the table does not exist, the rebuild finds no index of it and does nothing for it.
const SearchKeywordTable = "public.search_items_bm25"

// SearchKeywordPublicTable is the table of the public projects' rows, one per row, whose bm25
// indexes count only rows that every reader of every public project may read; the scheduled
// rebuild keeps its indexes too, and first deletes its rows of every project that is not public
// now (PruneKeywordPublicRows), so that a rebuild counts none of them. Where the table does not
// exist, the rebuild finds no index of it and does nothing for it.
const SearchKeywordPublicTable = "public.search_items_bm25_public"

// KeywordIndex is one bm25 index the scheduled rebuild keeps, by schema-qualified name, with its
// table's: a partition of SearchKeywordTable, or SearchKeywordPublicTable.
type KeywordIndex struct {
	Index string
	Table string
}

// KeywordRebuild is one row of search_keyword_rebuilds: an index the rebuild keeps, when it first
// saw it, and the start, end and outcome of its newest rebuild. Outcome is one of
// KeywordRebuildSeen, KeywordRebuildRunning, KeywordRebuildDone and KeywordRebuildFailed.
type KeywordRebuild struct {
	Index      string
	Table      string
	Outcome    string
	ObservedAt time.Time
	StartedAt  *time.Time
	FinishedAt *time.Time
	Error      string
}

// The outcomes a row of search_keyword_rebuilds records.
const (
	KeywordRebuildSeen    = "seen"
	KeywordRebuildRunning = "running"
	KeywordRebuildDone    = "done"
	KeywordRebuildFailed  = "failed"
)

// keywordIndexErrorBytes bounds the error text a failed rebuild records.
const keywordIndexErrorBytes = 1000

// keywordIndexesQuery lists the valid bm25 indexes of the direct partitions of $1 and of the table
// $2, by name.
const keywordIndexesQuery = `select format('%I.%I', ni.nspname, ci.relname), format('%I.%I', nt.nspname, ct.relname)
  from pg_index i
  join pg_class ct on ct.oid = i.indrelid
  join pg_namespace nt on nt.oid = ct.relnamespace
  join pg_class ci on ci.oid = i.indexrelid and ci.relkind = 'i'
  join pg_namespace ni on ni.oid = ci.relnamespace
  join pg_am am on am.oid = ci.relam and am.amname = 'bm25'
 where (ct.oid in (select h.inhrelid from pg_inherits h where h.inhparent = to_regclass($1))
        or ct.oid = to_regclass($2))
   and i.indisvalid
 order by 1`

// keywordLeftoversQuery lists the invalid bm25 indexes a REINDEX INDEX CONCURRENTLY that did not
// finish left on the partitions of $1 or on the table $2. PostgreSQL names the copy it builds
// <index>_ccnew and, once it has swapped the copy in, the original <index>_ccold, each with a
// number after it where that name is taken (_ccnew1, _ccold2). A rebuild that fails or is cancelled
// before the swap leaves an invalid _ccnew beside the original, which stays valid and is rebuilt
// again on schedule; one that fails after the swap, while dropping the original, leaves the
// original as an invalid _ccold, and its rebuild proper succeeded. PostgreSQL's REINDEX page
// ("Rebuilding Indexes Concurrently") recommends dropping either. A valid index, an index of any
// other table and an index of another access method are never listed.
const keywordLeftoversQuery = `select format('%I.%I', ni.nspname, ci.relname)
  from pg_index i
  join pg_class ci on ci.oid = i.indexrelid and ci.relkind = 'i'
  join pg_namespace ni on ni.oid = ci.relnamespace
  join pg_am am on am.oid = ci.relam and am.amname = 'bm25'
 where (i.indrelid in (select h.inhrelid from pg_inherits h where h.inhparent = to_regclass($1))
        or i.indrelid = to_regclass($2))
   and not i.indisvalid and ci.relname ~ '_cc(new|old)[0-9]*$'
 order by 1`

// KeywordIndexes lists the valid bm25 indexes of SearchKeywordTable's partitions and of
// SearchKeywordPublicTable, by name; none of a table that does not exist.
func KeywordIndexes(ctx context.Context, db *Pool) ([]KeywordIndex, error) {
	rows, err := db.Query(ctx, keywordIndexesQuery, SearchKeywordTable, SearchKeywordPublicTable)
	if err != nil {
		return nil, fmt.Errorf("list the keyword indexes: %w", err)
	}
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (KeywordIndex, error) {
		var index KeywordIndex
		return index, row.Scan(&index.Index, &index.Table)
	})
	if err != nil {
		return nil, fmt.Errorf("list the keyword indexes: %w", err)
	}
	return indexes, nil
}

// KeywordLeftovers lists the invalid indexes an unfinished rebuild left on SearchKeywordTable's
// partitions or on SearchKeywordPublicTable (keywordLeftoversQuery).
func KeywordLeftovers(ctx context.Context, db *Pool) ([]string, error) {
	rows, err := db.Query(ctx, keywordLeftoversQuery, SearchKeywordTable, SearchKeywordPublicTable)
	if err != nil {
		return nil, fmt.Errorf("list the keyword indexes' leftovers: %w", err)
	}
	leftovers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the keyword indexes' leftovers: %w", err)
	}
	return leftovers, nil
}

// PruneKeywordPublicRows deletes SearchKeywordPublicTable's rows of every project that is not
// public now, so that the rebuild of its indexes that follows counts none of them, and answers how
// many it deleted; none where the table does not exist. It runs in a transaction of its own, on
// one connection, and takes the lock every writer of search_items takes (lockSearchItemsQuery)
// before it deletes: a writer that keeps the public table's rows in its batch then never writes
// or deletes one of them between the prune's read of the projects and its commit, and the two
// never wait on each other's rows in opposite orders. It commits before it answers, so the rebuild
// that follows, whose snapshot is taken after, indexes none of the rows it deleted.
func PruneKeywordPublicRows(ctx context.Context, db *Pool) (int64, error) {
	var pruned int64
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `select to_regclass($1) is not null`, SearchKeywordPublicTable).Scan(&exists); err != nil {
			return fmt.Errorf("find the public keyword table: %w", err)
		}
		if !exists {
			return nil
		}
		if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
			return fmt.Errorf("take the search items lock to prune the public keyword table: %w", err)
		}
		tag, err := tx.Exec(ctx, `delete from `+SearchKeywordPublicTable+` x
		where not exists (select from public.projects p where p.key = x.project_key and p.visibility = 'public')`)
		if err != nil {
			return fmt.Errorf("prune the public keyword table: %w", err)
		}
		pruned = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return 0, err
	}
	return pruned, nil
}

// KeywordRebuilds reads every row of search_keyword_rebuilds, by index name.
func KeywordRebuilds(ctx context.Context, db *Pool) ([]KeywordRebuild, error) {
	rows, err := db.Query(ctx, `select index_name, table_name, outcome, observed_at, started_at, finished_at,
		coalesce(error, '') from search_keyword_rebuilds order by index_name`)
	if err != nil {
		return nil, fmt.Errorf("read the keyword rebuilds: %w", err)
	}
	rebuilds, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (KeywordRebuild, error) {
		var r KeywordRebuild
		return r, row.Scan(&r.Index, &r.Table, &r.Outcome, &r.ObservedAt, &r.StartedAt, &r.FinishedAt, &r.Error)
	})
	if err != nil {
		return nil, fmt.Errorf("read the keyword rebuilds: %w", err)
	}
	return rebuilds, nil
}

// ObserveKeywordIndexes brings search_keyword_rebuilds to live, in one transaction: it deletes the
// row of each index live does not hold, records each index it holds no row of as seen at at, from
// which its schedule counts, and records each row still running, which only a holder that ended
// before its rebuild finished can leave, as failed at at.
func ObserveKeywordIndexes(ctx context.Context, db *Pool, live []KeywordIndex, at time.Time) error {
	indexes := make([]string, len(live))
	tables := make([]string, len(live))
	for position, index := range live {
		indexes[position], tables[position] = index.Index, index.Table
	}
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from search_keyword_rebuilds where not (index_name = any($1::text[]))`, indexes); err != nil {
			return fmt.Errorf("delete the rows of keyword indexes that are gone: %w", err)
		}
		if _, err := tx.Exec(ctx, `insert into search_keyword_rebuilds (index_name, table_name, outcome, observed_at)
			select index_name, table_name, 'seen', $3 from unnest($1::text[], $2::text[]) as live(index_name, table_name)
			on conflict (index_name) do nothing`, indexes, tables, at); err != nil {
			return fmt.Errorf("record the keyword indexes first seen: %w", err)
		}
		if _, err := tx.Exec(ctx, `update search_keyword_rebuilds
			set outcome = 'failed', finished_at = $1, error = 'the holder ended before the rebuild finished'
			where outcome = 'running'`, at); err != nil {
			return fmt.Errorf("record the keyword rebuilds a holder left running: %w", err)
		}
		return nil
	})
}

// StartKeywordRebuild records index's rebuild as running from at.
func StartKeywordRebuild(ctx context.Context, db *Pool, index string, at time.Time) error {
	if _, err := db.Exec(ctx, `update search_keyword_rebuilds
		set outcome = 'running', started_at = $2, finished_at = null, error = null where index_name = $1`, index, at); err != nil {
		return fmt.Errorf("record the rebuild of %s as running: %w", index, err)
	}
	return nil
}

// EndKeywordRebuild records index's rebuild as done at at, or as failed with failed's text.
func EndKeywordRebuild(ctx context.Context, db *Pool, index string, at time.Time, failed error) error {
	outcome, text := KeywordRebuildDone, ""
	if failed != nil {
		outcome, text = KeywordRebuildFailed, failed.Error()
		if len(text) > keywordIndexErrorBytes {
			text = text[:keywordIndexErrorBytes]
		}
	}
	if _, err := db.Exec(ctx, `update search_keyword_rebuilds
		set outcome = $2, finished_at = $3, error = nullif($4, '') where index_name = $1`, index, outcome, at, text); err != nil {
		return fmt.Errorf("record the end of the rebuild of %s: %w", index, err)
	}
	return nil
}

// keywordRebuildSession is what a rebuild's connection is set to before its statement and reset
// to after it: no statement bound, since a rebuild of a large partition runs for minutes, a lock
// wait of a minute at most, since REINDEX INDEX CONCURRENTLY waits for the lock a VACUUM or
// another maintenance statement of the partition holds, and a name of its own in
// pg_stat_activity, since it runs on the compaction pool's connection.
const (
	keywordRebuildSession = "set statement_timeout = 0; set lock_timeout = '60s'; set application_name = 'dispatch-keyword-rebuild'"
	keywordRebuildReset   = "reset statement_timeout; reset lock_timeout; reset application_name"
)

// RebuildKeywordIndex runs REINDEX INDEX CONCURRENTLY on index, a name KeywordIndexes answered,
// on a connection of pool of its own: the statement runs in no transaction block, and its ctx
// ending cancels it, which can leave an invalid <index>_ccnew, or after the swap an invalid
// <index>_ccold, for DropKeywordLeftover (keywordLeftoversQuery).
func RebuildKeywordIndex(ctx context.Context, pool *pgxpool.Pool, index string) error {
	return onKeywordRebuildConn(ctx, pool, "reindex index concurrently "+index)
}

// DropKeywordLeftover drops index, a name KeywordLeftovers answered, concurrently.
func DropKeywordLeftover(ctx context.Context, pool *pgxpool.Pool, index string) error {
	return onKeywordRebuildConn(ctx, pool, "drop index concurrently if exists "+index)
}

func onKeywordRebuildConn(ctx context.Context, pool *pgxpool.Pool, statement string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("take a connection for %q: %w", statement, err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, keywordRebuildSession); err != nil {
		return fmt.Errorf("set the session for %q: %w", statement, err)
	}
	_, run := conn.Exec(ctx, statement)
	_, reset := conn.Exec(context.WithoutCancel(ctx), keywordRebuildReset)
	if reset != nil {
		// A connection whose settings could not be reset goes back to no one.
		conn.Conn().Close(context.WithoutCancel(ctx)) //nolint:errcheck // the release above drops it either way.
	}
	if run != nil {
		return fmt.Errorf("%s: %w", statement, run)
	}
	return errors.Join(reset)
}
