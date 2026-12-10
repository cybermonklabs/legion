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
// partitions with REINDEX INDEX CONCURRENTLY on a fixed schedule, under the duty hold
// SearchKeywordRebuildHold (api.RunSearchKeywordRebuild), and records each index's newest rebuild
// in search_keyword_rebuilds (20261210170000).

// SearchKeywordRebuildHold is the duty hold the keyword indexes' scheduled rebuild runs under in a
// serving process, one process at a time (duty.TryHold).
const SearchKeywordRebuildHold = "search-keyword-rebuild"

// SearchKeywordTable is the keyword table whose partitions' bm25 indexes the scheduled rebuild
// keeps. Where the table does not exist, the rebuild finds no index and does nothing.
const SearchKeywordTable = "public.search_items_bm25"

// KeywordIndex is one bm25 index of a partition of SearchKeywordTable, by schema-qualified name,
// with its partition's.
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

// keywordIndexesQuery lists the valid bm25 indexes of the direct partitions of $1, by name.
const keywordIndexesQuery = `select format('%I.%I', ni.nspname, ci.relname), format('%I.%I', nt.nspname, ct.relname)
  from pg_inherits h
  join pg_class ct on ct.oid = h.inhrelid
  join pg_namespace nt on nt.oid = ct.relnamespace
  join pg_index i on i.indrelid = ct.oid
  join pg_class ci on ci.oid = i.indexrelid and ci.relkind = 'i'
  join pg_namespace ni on ni.oid = ci.relnamespace
  join pg_am am on am.oid = ci.relam and am.amname = 'bm25'
 where h.inhparent = to_regclass($1) and i.indisvalid
 order by 1`

// keywordLeftoversQuery lists the invalid indexes a REINDEX INDEX CONCURRENTLY that did not finish
// left on the partitions of $1: PostgreSQL names the index it builds <index>_ccnew, with a digit
// after it where that name is taken, and leaves it invalid when the rebuild fails or is cancelled.
const keywordLeftoversQuery = `select format('%I.%I', ni.nspname, ci.relname)
  from pg_inherits h
  join pg_index i on i.indrelid = h.inhrelid
  join pg_class ci on ci.oid = i.indexrelid and ci.relkind = 'i'
  join pg_namespace ni on ni.oid = ci.relnamespace
  join pg_am am on am.oid = ci.relam and am.amname = 'bm25'
 where h.inhparent = to_regclass($1) and not i.indisvalid and ci.relname ~ '_ccnew[0-9]*$'
 order by 1`

// KeywordIndexes lists the valid bm25 indexes of SearchKeywordTable's partitions, by name; none
// where the table does not exist.
func KeywordIndexes(ctx context.Context, db *Pool) ([]KeywordIndex, error) {
	rows, err := db.Query(ctx, keywordIndexesQuery, SearchKeywordTable)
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
// partitions (keywordLeftoversQuery).
func KeywordLeftovers(ctx context.Context, db *Pool) ([]string, error) {
	rows, err := db.Query(ctx, keywordLeftoversQuery, SearchKeywordTable)
	if err != nil {
		return nil, fmt.Errorf("list the keyword indexes' leftovers: %w", err)
	}
	leftovers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the keyword indexes' leftovers: %w", err)
	}
	return leftovers, nil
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
// ending cancels it, which leaves an invalid <index>_ccnew for DropKeywordLeftover.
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
