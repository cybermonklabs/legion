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
// snapshot and a concurrent index build of any table waits for every older snapshot no longer than
// that. The minute between the two is for the clean-up: a step that its limit ends gives back the
// pages it wrote before its transaction ends.
const SearchIndexStepTimeout = 4 * time.Minute

// SearchIndexStepLockTimeout bounds each lock wait of a step, of which two matter.
//
// The first is for the lock under which pg_textsearch joins an index's segments. A write that
// spills can join under it too, until the role's default ends that write (RoleStatementTimeout),
// so a step waits longer than the longest write: PostgreSQL gives the lock to a step that already
// waits before any later write can try for it. A VACUUM can hold it for minutes. There the step
// gives up (ErrSearchIndexStepBusy) and a later one tries again.
//
// The second comes at the end, before a step publishes its join, and a spill holds that lock for
// about a second. A step that gives up there has lost its join (ErrSearchIndexStepCut).
const SearchIndexStepLockTimeout = 40 * time.Second

// SearchIndexStepIdleTimeout is how long a step's session may sit idle inside its transaction,
// between two of its statements, before PostgreSQL ends the session. A process that freezes there,
// or loses its network, would otherwise keep the lease of the steps, and no process could join. It
// covers those gaps alone: a session that joins, or waits for a lock, is not idle. A
// transaction_timeout would end a session inside a join too, and the pages that the join had
// written would be lost to the index until a REINDEX.
const SearchIndexStepIdleTimeout = 30 * time.Second

// SearchIndexStepApplicationName is the application_name of a step's transaction, and of nothing
// else. pg_stat_activity shows a running step by it, and the reads that wait for the open
// transactions of all clients, or count them, pass over a session that has it and the lease of the
// steps (WritingClientBackend), since a step writes no row.
const SearchIndexStepApplicationName = "dispatch-search-index-compaction"

const searchIndexCompactionLease = "search-index-compaction"

// ErrSearchIndexStepHeld is CompactSearchIndex's answer where another session holds the lease of
// the steps, as another process's step does. It joined nothing.
var ErrSearchIndexStepHeld = errors.New("another session holds the lease " + searchIndexCompactionLease + ", so this step joins nothing")

// ErrSearchIndexStepBusy is CompactSearchIndex's answer where the step waited
// SearchIndexStepLockTimeout for a lock before it began a join.
var ErrSearchIndexStepBusy = errors.New("a search index compaction step waited for a lock until its lock timeout and joined nothing")

// ErrSearchIndexStepCut is CompactSearchIndex's answer where the step lost a join it had begun: its
// SearchIndexStepTimeout ended it, or its SearchIndexStepLockTimeout did as it published.
// PostgreSQL does not say which lock wait it ended, so the time decides: a step that ended more
// than a quarter past its lock timeout had worked before it waited.
var ErrSearchIndexStepCut = errors.New("a search index compaction step was cut off and lost its join")

// SearchIndexLevels is one bm25 index of search_items: its name, and its segments at each level (nil
// for an index that is not valid, ready and live).
type SearchIndexLevels struct {
	Index  string
	Levels []int32
}

const searchIndexLevelsQuery = `
	select c.relname,
	       case when ` + searchIndexReadable + ` then bm25_level_counts(c.oid::regclass) end
	  from pg_index i
	  join pg_class c on c.oid = i.indexrelid
	  join pg_am a on a.oid = c.relam
	 where i.indrelid = 'search_items'::regclass and a.amname = 'bm25'
	 order by c.relname`

// SearchIndexLevels reads every bm25 index of search_items, in the order of their names. It reads one
// page of each. It needs the extension pg_textsearch (RankerBM25).
func (s *Store) SearchIndexLevels(ctx context.Context) ([]SearchIndexLevels, error) {
	rows, err := s.Pool.Query(ctx, searchIndexLevelsQuery)
	if err != nil {
		return nil, fmt.Errorf("read the bm25 indexes of search_items: %w", err)
	}
	levels, err := pgx.CollectRows(rows, pgx.RowToStructByPos[SearchIndexLevels])
	if err != nil {
		return nil, fmt.Errorf("read the bm25 indexes of search_items: %w", err)
	}
	return levels, nil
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

const searchIndexStepQuery = `
	select s.ran, bm25_level_counts($1::text::regclass)
	  from bm25_compact_step($1::text::regclass) as s(ran)`

// CompactSearchIndex joins segments of the bm25 index of search_items named index, in one step of
// pg_textsearch at most, in a transaction of its own on the shared pool. One step runs at a time
// over all the indexes and all the processes, under the lease search-index-compaction
// (duty.TryTransactionLease, ErrSearchIndexStepHeld). A step never takes the search items lock
// (lockSearchItemsQuery), and while it runs, a write that spills passes over its own join, so the
// worker goes on writing.
//
// The message that begins the transaction sets its name (SearchIndexStepApplicationName) and its
// limits, so no moment of it holds the lease without them. The transaction writes no row of any
// table, which is what lets the reads that wait for open transactions, or count them, pass over it
// (WritingClientBackend). So nothing that writes a row may be added to it.
//
// A join that a step has published stands whatever becomes of its transaction. A step that is cut
// off answers the levels it left as well (ErrSearchIndexStepCut).
func (s *Store) CompactSearchIndex(ctx context.Context, index string) (step SearchIndexStep, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, lockTimeout, err := s.beginSearchIndexStep(ctx, index)
	if err != nil {
		return step, err
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, searchIndexLevelCountsQuery, index).Scan(&step.LevelsBefore); err != nil {
		return step, fmt.Errorf("read the levels of %s: %w", index, err)
	}
	started := time.Now()
	err = tx.QueryRow(ctx, searchIndexStepQuery, index).Scan(&step.Ran, &step.Levels)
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

func (s *Store) beginSearchIndexStep(ctx context.Context, index string) (tx pgx.Tx, lockTimeout time.Duration, err error) {
	lockTimeout = cmp.Or(s.searchIndexStepLockTimeout, SearchIndexStepLockTimeout)
	idleTimeout := cmp.Or(s.searchIndexStepIdleTimeout, SearchIndexStepIdleTimeout)
	tx, err = s.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: "begin; set local application_name = " + QuoteLiteral(SearchIndexStepApplicationName) +
		"; " + StatementTimeoutSetting(cmp.Or(s.searchIndexStepTimeout, SearchIndexStepTimeout)) +
		"; set local " + idleTransactionSetting + " = " + strconv.FormatInt(AtLeastMilliseconds(idleTimeout), 10) +
		"; set local lock_timeout = " + strconv.FormatInt(AtLeastMilliseconds(lockTimeout), 10)})
	if err != nil {
		return nil, lockTimeout, fmt.Errorf("begin a step of %s: %w", index, err)
	}
	held, err := duty.TryTransactionLease(ctx, tx, searchIndexCompactionLease)
	if err == nil && !held {
		err = ErrSearchIndexStepHeld
	}
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, lockTimeout, err
	}
	return tx, lockTimeout, nil
}

// SearchItemsUnwrittenDue is the number of notes that make a write-out due, and the most that
// Store.SearchItemsUnwritten counts.
const SearchItemsUnwrittenDue = 200

// SearchItemsUnwritten is the notes in search_items_unwritten that a write-out can clear now: their
// number, at most SearchItemsUnwrittenDue. A note is left out while a transaction that is as old as
// its save is still open, so an open writer makes no write-out due that would clear nothing.
type SearchItemsUnwritten struct {
	Rows   int
	before string
}

const searchItemsUnwrittenQuery = `
	select h.before::text,
	       (select count(*) from (select from search_items_unwritten u where u.written < h.before limit $1) n)
	  from (select pg_snapshot_xmin(pg_current_snapshot()) as before offset 0) h`

// SearchItemsUnwritten reads the notes that WriteOutSearchIndexes can clear now.
func (s *Store) SearchItemsUnwritten(ctx context.Context) (unwritten SearchItemsUnwritten, err error) {
	if err := s.Pool.QueryRow(ctx, searchItemsUnwrittenQuery, SearchItemsUnwrittenDue).Scan(&unwritten.before, &unwritten.Rows); err != nil {
		return unwritten, fmt.Errorf("read the notes of search_items_unwritten: %w", err)
	}
	return unwritten, nil
}

const searchIndexesSavedIntoQuery = `
	select c.relname
	  from pg_index i
	  join pg_class c on c.oid = i.indexrelid
	  join pg_am a on a.oid = c.relam
	 where i.indrelid = 'search_items'::regclass and a.amname = 'bm25' and i.indisready and i.indislive
	 order by c.relname`

const writeOutSearchIndexQuery = `select bm25_spill_index($1::text)`

const clearSearchItemsUnwrittenQuery = `
	delete from search_items_unwritten u
	 using (select kind, id from search_items_unwritten where written < $1::text::xid8 for update skip locked) done
	 where u.kind = done.kind and u.id = done.id`

// WriteOutSearchIndexes writes the memory of each bm25 index of search_items that takes writes into a
// segment, and then clears the notes that unwritten was read with. The order is what makes the notes
// safe: a note cleared first would leave its row in an index's memory with nothing that says so. It
// includes an index that a concurrent build has not made valid yet, since saves already go into it.
//
// Each index is written out in a transaction of its own, under the lease and the limits of
// CompactSearchIndex, and that transaction writes no row. The notes go in a transaction of their own.
// Where another session holds the lease it returns ErrSearchIndexStepHeld and clears nothing.
//
// The clearing passes over a note that a save holds. To wait for it could end in a deadlock, since
// that save can wait for a note that the clearing holds.
func (s *Store) WriteOutSearchIndexes(ctx context.Context, unwritten SearchItemsUnwritten) error {
	rows, err := s.Pool.Query(ctx, searchIndexesSavedIntoQuery)
	if err != nil {
		return fmt.Errorf("read the bm25 indexes that take writes: %w", err)
	}
	indexes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the bm25 indexes that take writes: %w", err)
	}
	for _, index := range indexes {
		if err := s.writeOutSearchIndex(ctx, index); err != nil {
			return err
		}
	}
	if _, err := s.Pool.Exec(ctx, clearSearchItemsUnwrittenQuery, unwritten.before); err != nil {
		return fmt.Errorf("clear the notes of search_items_unwritten: %w", err)
	}
	return nil
}

func (s *Store) writeOutSearchIndex(ctx context.Context, index string) error {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, lockTimeout, err := s.beginSearchIndexStep(ctx, index)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	started := time.Now()
	if _, err := tx.Exec(ctx, writeOutSearchIndexQuery, index); err != nil {
		return errors.Join(searchIndexStepEnd(ctx, err, time.Since(started), lockTimeout), fmt.Errorf("write %s out: %w", index, err))
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the write-out of %s: %w", index, err)
	}
	return nil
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
