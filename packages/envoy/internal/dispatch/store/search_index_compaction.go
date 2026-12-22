package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/poolguard"
)

// The nine bm25 indexes of search_items (searchIndexes) are built with compaction = 'manual', and
// migration 20261221071117 sets it on the ones a database already has. pg_textsearch 1.5.1's
// default, 'inline', has the writing backend run one compaction pass after each memtable spill
// (pg_textsearch's src/access/build.c, tp_apply_compaction_policy), inside the transaction that
// spilled. Every writer of search_items holds the search items lock to its commit
// (lockSearchItemsQuery), so a pass of seconds held that lock for seconds, and every worker batch
// and every person's write waiting on the worker waited behind it: on a production-shaped copy, a
// refresh rewriting the issue rows 50 at a time for 22 minutes held the lock up to 43.3 s through
// an inline merge of search_items_bm25, and a worker write waited up to 42.8 s for its row; with
// the compactor instead, 2.6 s and 2.3 s. With 'manual' a spill leaves its segment at level 0
// and the writer compacts nothing; the compactor here runs the passes instead, each in a
// transaction of its own that never takes the search items lock (CompactSearchIndex), and api's
// RunSearchIndexCompaction calls it.
//
// pg_textsearch's own 'background' mode would move the pass out of the writer too, but it needs
// pg_durable preloaded and installed in the database, which Cloud SQL does not offer
// (https://cloud.google.com/sql/docs/postgres/extensions). A level 0 that no pass reduces costs a
// search one more segment to read for each spill; it never refuses a write, since pg_textsearch
// 1.5.1 bounds level 0 at 65,535 segments outside its tests (src/debug/injection.c).

// SearchIndexCompactionKey is the transaction-level advisory key each step of the compactor tries
// before it compacts (CompactSearchIndex): "SRCHCMPT" as a 64-bit key, which no hashtext key
// reaches, for the reason processes.registryLock gives, and none of the store's other fixed keys
// is (TestTheStoresFixedAdvisoryKeysAreDistinct). A step that finds it held compacts nothing
// (ErrSearchIndexCompactionHeld), so two processes never compact at once, and the one that found
// it held waits for its next poll. It is never the search items lock (lockSearchItemsQuery), which
// a step never takes. Exported for a test that holds it as another process would.
const SearchIndexCompactionKey int64 = 0x53524348434D5054

// ErrSearchIndexCompactionHeld is what CompactSearchIndex answers, having compacted nothing, where
// another session holds SearchIndexCompactionKey: another process's step.
var ErrSearchIndexCompactionHeld = errors.New("another session holds the search index compactor's advisory key (store.SearchIndexCompactionKey), so this step compacts nothing")

// ErrSearchIndexCompactionBusy is what CompactSearchIndex answers, joined to Postgres's lock
// timeout, where its pass waited searchIndexCompactionLockTimeout for a lock and did not get it:
// the index's maintenance, which a VACUUM of search_items, a REINDEX or pg_textsearch's own
// explicit compaction holds, or a lock on the index itself. The pass compacted nothing.
var ErrSearchIndexCompactionBusy = errors.New("a search index compaction step waited for a lock past its lock timeout and compacted nothing")

// searchIndexCompactionLockTimeout bounds each lock wait of a step's pass. A pass waits for the
// index's maintenance before it starts and for the publication barrier, which a spill holds
// shared while it publishes its segment (pg_textsearch's ARCHITECTURE.md, "Compaction phases"),
// before it publishes. A spill publishes in about a second at most on production's volume, so
// five seconds rides over one; a VACUUM holds the maintenance for minutes, and there the step
// gives its shared-pool connection back rather than hold it that long, and the next poll tries
// again.
const searchIndexCompactionLockTimeout = "5s"

// SearchIndexLevels is one bm25 index of search_items as the compactor reads it: its name, its
// segments at each level (bm25_level_counts; nil for an index not valid, ready and live, which the
// compactor leaves alone), and whether a step would run a pass on it (bm25_needs_compaction).
type SearchIndexLevels struct {
	Index  string
	Levels []int32
	Owing  bool
}

// L0 is the index's level 0 count: the segments its spills wrote that no pass has merged yet.
func (l SearchIndexLevels) L0() int32 { return levelZero(l.Levels) }

func levelZero(levels []int32) int32 {
	if len(levels) == 0 {
		return 0
	}
	return levels[0]
}

// searchIndexLevelsQuery reads every bm25 index of search_items, by name, with its level counts and
// whether it owes a pass. An index not valid, ready and live - one a build is making, or the
// leftover of a build that failed - is read with no counts and owing nothing: the CASE evaluates
// neither function on it. bm25_needs_compaction runs pg_textsearch's selection without publishing
// anything, reads only segment headers, and reports true where another session holds the index's
// maintenance; a level of over-budget segments that no pass can reduce reports false, so the
// compactor never loops on one.
const searchIndexLevelsQuery = `
	select c.relname,
	       case when i.indisvalid and i.indisready and i.indislive then bm25_level_counts(c.oid::regclass) end,
	       case when i.indisvalid and i.indisready and i.indislive then bm25_needs_compaction(c.oid::regclass) else false end
	  from pg_index i
	  join pg_class c on c.oid = i.indexrelid
	  join pg_am a on a.oid = c.relam
	 where i.indrelid = 'search_items'::regclass and a.amname = 'bm25'
	 order by c.relname`

// SearchIndexLevels reads every bm25 index of search_items in name order (searchIndexLevelsQuery),
// in one statement on the shared pool that takes no lock but each index's AccessShareLock.
func (s *Store) SearchIndexLevels(ctx context.Context) ([]SearchIndexLevels, error) {
	rows, err := s.Pool.Query(ctx, searchIndexLevelsQuery)
	if err != nil {
		return nil, fmt.Errorf("read the bm25 indexes of search_items: %w", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SearchIndexLevels, error) {
		var levels SearchIndexLevels
		err := row.Scan(&levels.Index, &levels.Levels, &levels.Owing)
		return levels, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the bm25 indexes of search_items: %w", err)
	}
	return read, nil
}

// SearchIndexCompaction is what one step of CompactSearchIndex did: whether pg_textsearch ran a
// pass (bm25_compact_step's answer), how long the step's statement took, and the index's level
// counts just before the pass and once it had.
type SearchIndexCompaction struct {
	Ran          bool
	Took         time.Duration
	LevelsBefore []int32
	Levels       []int32
}

// L0Before is the index's level 0 count just before the step.
func (c SearchIndexCompaction) L0Before() int32 { return levelZero(c.LevelsBefore) }

// L0 is the index's level 0 count after the step.
func (c SearchIndexCompaction) L0() int32 { return levelZero(c.Levels) }

// compactSearchIndexQuery runs at most one compaction pass on the index $1 names and reads its
// level counts after it. The function in FROM runs before the select list is read, so the counts
// are the ones the pass left.
const compactSearchIndexQuery = `
	select s.ran, bm25_level_counts($1::text::regclass)
	  from bm25_compact_step($1::text::regclass) as s(ran)`

// CompactSearchIndex runs one step of the compactor on the bm25 index of search_items named index:
// at most one pg_textsearch compaction pass (bm25_compact_step), in a transaction of its own on the
// shared pool. The transaction first tries SearchIndexCompactionKey and answers
// ErrSearchIndexCompactionHeld, compacting nothing, where another session holds it; it never takes
// the search items lock (lockSearchItemsQuery), so no worker batch, fill batch or search waits for
// it on that lock. Its pass's lock waits are bounded (searchIndexCompactionLockTimeout,
// ErrSearchIndexCompactionBusy).
//
// What the pass holds while it runs, from pg_textsearch's ARCHITECTURE.md ("Admission and lock
// order", "Compaction phases"): RowExclusiveLock on the index, which conflicts with no read and no
// write of the table; the index's private maintenance lock, which only another compaction, a
// VACUUM's segment work or a REINDEX takes; the per-index LWLock shared for a moment to select its
// sources; nothing while it builds its output; then the publication barrier exclusive and the
// per-index LWLock exclusive for the moment it publishes. A spill waits for that publication and a
// ranked scan's start may wait for the exclusive LWLock, each for that moment only. A published pass
// stays published whatever the transaction does after it, so a step that fails after its pass, or
// a process killed in mid-step, loses nothing: the backend finishes the pass, its transaction ends,
// and the key is free for the next step of any process.
func (s *Store) CompactSearchIndex(ctx context.Context, index string) (SearchIndexCompaction, error) {
	var step SearchIndexCompaction
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return step, fmt.Errorf("begin a compaction step of %s: %w", index, err)
	}
	defer tx.Rollback(ctx)
	var held bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, SearchIndexCompactionKey).Scan(&held); err != nil {
		return step, fmt.Errorf("try the search index compactor's key: %w", err)
	}
	if !held {
		return step, ErrSearchIndexCompactionHeld
	}
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, searchIndexCompactionLockTimeout); err != nil {
		return step, fmt.Errorf("bound the compaction step's lock waits: %w", err)
	}
	if err := tx.QueryRow(ctx, `select bm25_level_counts($1::text::regclass)`, index).Scan(&step.LevelsBefore); err != nil {
		return step, fmt.Errorf("read the level counts of %s: %w", index, err)
	}
	started := time.Now()
	if err := tx.QueryRow(ctx, compactSearchIndexQuery, index).Scan(&step.Ran, &step.Levels); err != nil {
		if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			return step, errors.Join(ErrSearchIndexCompactionBusy, err)
		}
		return step, fmt.Errorf("compact %s: %w", index, err)
	}
	step.Took = time.Since(started)
	if s.afterCompactionStep != nil {
		if err := s.afterCompactionStep(ctx, tx); err != nil {
			return step, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return step, fmt.Errorf("commit the compaction step of %s: %w", index, err)
	}
	return step, nil
}
