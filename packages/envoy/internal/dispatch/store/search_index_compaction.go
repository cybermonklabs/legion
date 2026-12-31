package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/poolguard"
)

// SearchIndexStepTimeout is the statement_timeout of a step of the search index compaction
// (CompactSearchIndex), its lock waits included, in place of the role's default
// (RoleStatementTimeout), which would end a long join. A join that is ended starts again from the
// beginning. The limit stays under pgmigrate.IndexBuildLockTimeout, because a step holds a
// snapshot, a concurrent index build of any table waits for every older snapshot, and most builds
// give up after that. An owed index's build waits longer (owedIndexBuildLockTimeout), and a small
// build of a migration run has less and is then owed (WithIndexBuildBudget). The minute between the
// two is for the clean-up: a step that its limit ends gives back the pages it wrote before its
// transaction ends.
//
// No limit holds for the whole step. This one holds for each of its statements alone,
// SearchIndexStepLockTimeout for each lock wait and IdleTransactionTimeout for each gap between two
// statements, so in a rare case a step lasts longer than pgmigrate.IndexBuildLockTimeout, and a build
// with that limit gives up. A transaction_timeout would hold for all of it, but would end a session
// inside a join too, and the pages that the join had written would be lost to the index until a
// REINDEX.
const SearchIndexStepTimeout = 4 * time.Minute

// SearchIndexStepLockTimeout bounds each lock wait of a step, of which two matter.
//
// The first is for the lock under which pg_textsearch joins an index's segments. A write that
// spills can join under it too, until the role's default ends that write (RoleStatementTimeout),
// so a step waits longer than the longest write: PostgreSQL gives the lock to a step that already
// waits before any later write can try for it. A step that waits in vain gives up
// (ErrSearchIndexStepBusy), and a later one tries again. It leaves the index to a VACUUM or an
// ANALYZE that has the lock or waits for it (searchIndexVacuumed).
//
// The second comes at the end, before a step publishes its join, and a spill holds that lock for
// about a second. A step that gives up there has lost its join (ErrSearchIndexStepCut). A VACUUM or
// an ANALYZE spills too as it cleans the index up, and an automatic one that a step waits for there
// can be ended: no look can see it coming when the step begins.
const SearchIndexStepLockTimeout = 40 * time.Second

// SearchIndexStepApplicationName is the application_name of a step's transaction, and of nothing
// else. pg_stat_activity shows a running step by it, and the reads that wait for each open
// transaction that may write an event pass over a session that has it and the lease of the steps
// (textVersionsOpenWritersQuery), since a step writes no row.
const SearchIndexStepApplicationName = "dispatch-search-index-compaction"

const searchIndexCompactionLease = "search-index-compaction"

// ErrSearchIndexStepHeld is CompactSearchIndex's answer where another session holds the lease of
// the steps, as another process's step does. It joined nothing.
var ErrSearchIndexStepHeld = errors.New("another session holds the lease " + searchIndexCompactionLease + ", so this step joins nothing")

// ErrSearchIndexStepBusy is CompactSearchIndex's answer where the step waited
// SearchIndexStepLockTimeout for a lock before it began a join.
var ErrSearchIndexStepBusy = errors.New("a search index compaction step waited for a lock until its lock timeout and joined nothing")

// ErrSearchIndexStepBesideVacuum is CompactSearchIndex's answer where a VACUUM or an ANALYZE of
// search_items has one of pg_textsearch's locks on the index or waits for one
// (searchIndexVacuumed). It joined nothing and did not wait for that lock.
var ErrSearchIndexStepBesideVacuum = errors.New("a VACUUM of search_items works on the index, so this step joins nothing")

// ErrSearchIndexStepCut is CompactSearchIndex's answer where the step lost a join it had begun: its
// SearchIndexStepTimeout ended it, or its SearchIndexStepLockTimeout did as it published.
// PostgreSQL does not say which lock wait it ended, so the time decides: a step that ended more
// than a quarter past its lock timeout had worked before it waited.
var ErrSearchIndexStepCut = errors.New("a search index compaction step was cut off and lost its join")

// SearchIndexLevels is one bm25 index of search_items: its name, and its segments at each level (nil
// for an index that is not valid, ready and live), or the error for which they could not be counted.
type SearchIndexLevels struct {
	Index  string
	Levels []int32
	Err    error `db:"-"`
}

const searchBM25IndexesFrom = `
	  from pg_index i
	  join pg_class c on c.oid = i.indexrelid
	  join pg_am a on a.oid = c.relam
	 where i.indrelid = 'search_items'::regclass and a.amname = 'bm25'`

const searchBM25IndexesExcept = searchBM25IndexesFrom + `
	   and c.relname <> all(coalesce($1::text[], '{}'))
	 order by c.relname`

const searchIndexLevelsSelect = `
	select c.relname,
	       case when ` + searchIndexReadable + ` then bm25_level_counts(c.oid::regclass) end`

const searchIndexLevelsQuery = searchIndexLevelsSelect + searchBM25IndexesExcept

const searchIndexLevelsOfQuery = searchIndexLevelsSelect + searchBM25IndexesFrom + ` and c.relname = $1::text`

const searchIndexNamesQuery = `
	select c.relname` + searchBM25IndexesExcept

// SearchIndexLevels reads every bm25 index of search_items but those that except names, in the order
// of their names. It reads one page of each. It needs the extension pg_textsearch (RankerBM25).
//
// It reads them in one statement, which fails for all of them where one cannot be counted. Then it
// reads them one at a time, and an index that fails alone has its error in Err.
func (s *Store) SearchIndexLevels(ctx context.Context, except ...string) ([]SearchIndexLevels, error) {
	row := pgx.RowToStructByPos[SearchIndexLevels]
	levels, err := collectBM25Indexes(ctx, s.Pool, searchIndexLevelsQuery, except, row)
	if err == nil {
		return levels, nil
	}
	names, namesErr := collectBM25Indexes(ctx, s.Pool, searchIndexNamesQuery, except, pgx.RowTo[string])
	if namesErr != nil || len(names) == 0 {
		return nil, fmt.Errorf("read the bm25 indexes of search_items: %w", errors.Join(err, namesErr))
	}
	for _, name := range names {
		read, err := collectBM25Indexes(ctx, s.Pool, searchIndexLevelsOfQuery, name, row)
		if err != nil {
			read = []SearchIndexLevels{{Index: name, Err: fmt.Errorf("count the segments of %s: %w", name, err)}}
		}
		levels = append(levels, read...)
	}
	return levels, nil
}

func collectBM25Indexes[T any](ctx context.Context, pool *Pool, query string, argument any, row pgx.RowToFunc[T]) ([]T, error) {
	rows, err := pool.Query(ctx, query, argument)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, row)
}

// SearchIndexOwesJoin is whether a step would join segments of the bm25 index of search_items named
// index. It is also true while another session joins some. pg_textsearch plans the join to answer,
// and can read the word lists of large segments for it, so a caller that polls asks only where the
// answer can have changed.
func (s *Store) SearchIndexOwesJoin(ctx context.Context, index string) (owes bool, err error) {
	if err := s.Pool.QueryRow(ctx, `select bm25_needs_compaction($1::text::regclass)`, index).Scan(&owes); err != nil {
		return false, fmt.Errorf("read whether %s has segments to join: %w", index, err)
	}
	return owes, nil
}

// SearchIndexStep is what one step of CompactSearchIndex did: whether it joined segments, how long
// its statement took, and the index's segments at each level before and after it.
type SearchIndexStep struct {
	Ran          bool
	Took         time.Duration
	LevelsBefore []int32
	Levels       []int32
}

const searchIndexLevelCountsQuery = `select bm25_level_counts($1::text::regclass)`

// searchIndexVacuumed is the SQL condition that a VACUUM or an ANALYZE of search_items holds, or
// waits for, one of the locks that pg_textsearch takes on the index $1. An ANALYZE ends with the
// same clean-up of each index as a VACUUM. A step that waits for either ends it: PostgreSQL cancels
// an automatic one that blocks another session for longer than deadlock_timeout, 1 s by default,
// and the next one starts from the beginning.
//
// Only these two have both such a lock and SHARE UPDATE EXCLUSIVE on the table. A save that joins
// has a weaker lock on the table and a step has none, while a concurrent index build, CREATE
// STATISTICS and the forms of ALTER TABLE that take this lock on the table take none on an index
// that stands. pg_locks shows all that to every login, which pg_stat_activity.backend_type does
// not.
const searchIndexVacuumed = `exists (
		select from pg_locks on_index
		  join pg_locks on_table on on_table.pid = on_index.pid and on_table.database = on_index.database
		 where on_index.database = (select oid from pg_database where datname = current_database())
		   and on_index.locktype = 'object' and on_index.classid = 'pg_am'::regclass and on_index.objid = $1::text::regclass
		   and on_table.locktype = 'relation' and on_table.relation = 'search_items'::regclass
		   and on_table.mode = 'ShareUpdateExclusiveLock' and on_table.granted)`

// The look and the step are one statement, so no round trip lies between them. A VACUUM or an
// ANALYZE that takes the lock in between is still waited for, and so ended if it is an automatic
// one.
const searchIndexStepQuery = `
	select s.ran, bm25_level_counts($1::text::regclass)
	  from (select case when ` + searchIndexVacuumed + ` then null else bm25_compact_step($1::text::regclass) end) as s(ran)`

// CompactSearchIndex joins segments of the bm25 index of search_items named index, in one step of
// pg_textsearch at most, in a transaction of its own on the shared pool. One step runs at a time
// over all the indexes and all the processes, under the lease search-index-compaction
// (duty.TryTransactionLease, ErrSearchIndexStepHeld). A step never takes the search items lock
// (lockSearchItemsQuery), and while it runs, a write that spills passes over its own join, so the
// worker goes on writing.
//
// The message that begins the transaction sets its name (SearchIndexStepApplicationName) and its
// limits, so no moment of it holds the lease without them. The transaction writes no row of any
// table, which is what lets the reads that wait for open writers of events pass over it. So nothing
// that writes a row may be added to it.
//
// A join that a step has published stands whatever becomes of its transaction. A step that is cut
// off answers the levels it left as well (ErrSearchIndexStepCut).
func (s *Store) CompactSearchIndex(ctx context.Context, index string) (step SearchIndexStep, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	lockTimeout := cmp.Or(s.searchIndexStepLockTimeout, SearchIndexStepLockTimeout)
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: "begin; set local application_name = " + QuoteLiteral(SearchIndexStepApplicationName) +
		"; " + StatementTimeoutSetting(cmp.Or(s.searchIndexStepTimeout, SearchIndexStepTimeout)) +
		"; set local lock_timeout = " + strconv.FormatInt(AtLeastMilliseconds(lockTimeout), 10)})
	if err != nil {
		return step, fmt.Errorf("begin a compaction step of %s: %w", index, err)
	}
	defer tx.Rollback(ctx)
	held, err := duty.TryTransactionLease(ctx, tx, searchIndexCompactionLease)
	if err != nil {
		return step, err
	}
	if !held {
		return step, ErrSearchIndexStepHeld
	}
	if err := tx.QueryRow(ctx, searchIndexLevelCountsQuery, index).Scan(&step.LevelsBefore); err != nil {
		return step, fmt.Errorf("read the levels of %s: %w", index, err)
	}
	started := time.Now()
	var ran *bool
	err = tx.QueryRow(ctx, searchIndexStepQuery, index).Scan(&ran, &step.Levels)
	step.Took = time.Since(started)
	if err != nil {
		reason := searchIndexStepEnd(ctx, err, step.Took, lockTimeout)
		if errors.Is(reason, ErrSearchIndexStepCut) {
			_ = tx.Rollback(ctx)
			if readErr := s.Pool.QueryRow(ctx, searchIndexLevelCountsQuery, index).Scan(&step.Levels); readErr != nil {
				err = errors.Join(err, fmt.Errorf("read the levels it left: %w", readErr))
			}
		}
		return step, errors.Join(reason, fmt.Errorf("compact %s: %w", index, err))
	}
	if ran == nil {
		return step, ErrSearchIndexStepBesideVacuum
	}
	step.Ran = *ran
	if s.beforeSearchIndexStepCommit != nil {
		if err := s.beforeSearchIndexStepCommit(ctx, tx); err != nil {
			return step, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return step, fmt.Errorf("commit the compaction step of %s: %w", index, err)
	}
	return step, nil
}

func searchIndexStepEnd(ctx context.Context, err error, took, lockTimeout time.Duration) error {
	switch {
	case ReadCancellation(ctx, err) == TimedOut:
		return ErrSearchIndexStepCut
	case !ReadSQLState(err).Is(pgerrcode.LockNotAvailable):
		return nil
	case took > lockTimeout+lockTimeout/4:
		return ErrSearchIndexStepCut
	}
	return ErrSearchIndexStepBusy
}
