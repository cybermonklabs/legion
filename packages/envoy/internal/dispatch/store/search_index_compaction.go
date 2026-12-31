package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/poolguard"
)

// SearchIndexStepTimeout is the statement_timeout of a step of the search index compaction
// (CompactSearchIndex), its lock waits included, in place of the role's default
// (RoleStatementTimeout), which would end a long join. A join that is ended starts again from the
// beginning.
//
// The limit is a minute shorter than pgmigrate.IndexBuildLockTimeout, because a step holds a snapshot,
// a concurrent index build of any table waits for every older snapshot, and most builds give up after
// that time. The minute is for the clean-up: a step that its limit ends gives back the pages it wrote
// before its transaction ends. README.md ("Joins of the bm25 indexes' segments") says how long each
// kind of build waits, and why a whole step can last longer than this limit.
//
// A step has no transaction_timeout, which would end a session inside a join too, and the pages that
// the join had written would be lost to the index until a REINDEX.
const SearchIndexStepTimeout = 4 * time.Minute

// SearchIndexStepLockTimeout bounds each lock wait of a step, of which two matter.
//
// The first is for the lock under which pg_textsearch joins an index's segments. Until an index
// leaves its joins to the steps (LeaveSearchIndexJoinsToSteps), a write that spills can join under it
// too, until the role's default ends that write (RoleStatementTimeout), so a step waits longer than
// the longest write: PostgreSQL gives the lock to a step that already waits before any later write
// can try for it. A step that waits in vain gives up
// (ErrSearchIndexStepBusy), and a later one tries again. It leaves the index to a VACUUM or an
// ANALYZE that has the lock or waits for it (searchIndexVacuumed).
//
// The second comes at the end, before a step publishes its join, and a spill holds that lock for
// about a second. A step that gives up there has lost its join (ErrSearchIndexStepCut). A VACUUM or
// an ANALYZE spills too as it cleans the index up, and an automatic one that a step waits for there
// can be ended: no look can see it coming when the step begins.
const SearchIndexStepLockTimeout = 40 * time.Second

// SearchIndexStepApplicationName is the application_name of a step's transaction, and of nothing
// else. pg_stat_activity shows a running step by it, and the reads that wait for the open
// transactions of all clients, or count them, pass over a session that has it and the lease of the
// steps (WritingClientBackend), since a step writes no row.
const SearchIndexStepApplicationName = "dispatch-search-index-compaction"

const searchIndexCompactionLease = "search-index-compaction"

// SearchIndexWriteOutApplicationName is to the write-out of an index (WriteOutSearchIndexes) what
// SearchIndexStepApplicationName is to a step, and goes with a lease of its own. So a write-out and a
// step run beside each other.
const SearchIndexWriteOutApplicationName = "dispatch-search-index-write-out"

const searchIndexWriteOutLease = "search-index-write-out"

// ErrSearchIndexStepHeld is the answer of CompactSearchIndex and WriteOutSearchIndexes where another
// session holds the lease of that work, as another process's does. A step joined nothing, and a
// write-out cleared no note.
var ErrSearchIndexStepHeld = errors.New("another session holds the lease of this work on the search indexes")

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

// SearchIndexLevels is one bm25 index of search_items: its name, its segments at each level, and
// whether a write that spills joins some of them itself (LeaveSearchIndexJoinsToSteps).
type SearchIndexLevels struct {
	Index         string
	Levels        []int32
	JoinsInWrites bool
}

const searchIndexNamesQuery = `
	select c.relname
	  from pg_index i
	  join pg_class c on c.oid = i.indexrelid
	  join pg_am a on a.oid = c.relam
	 where i.indrelid = 'search_items'::regclass and a.amname = 'bm25' and ` + searchIndexReadable + `
	 order by c.relname`

// SearchIndexNames reads the names of the bm25 indexes of search_items that are valid, ready and live,
// in their order.
func (s *Store) SearchIndexNames(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, searchIndexNamesQuery)
	if err != nil {
		return nil, fmt.Errorf("read the bm25 indexes of search_items: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the bm25 indexes of search_items: %w", err)
	}
	return names, nil
}

// searchIndexJoinsInWrites is the SQL condition that a write that spills into the bm25 index c, a row of
// pg_class, joins segments: by its option compaction, or by pg_textsearch's default without one.
const searchIndexJoinsInWrites = `coalesce((
	       select lower(o.option_value) from pg_options_to_table(c.reloptions) o where o.option_name = 'compaction'), 'inline') = 'inline'`

const searchIndexLevelsQuery = `
	select bm25_level_counts($1::text::regclass), ` + searchIndexJoinsInWrites + `
	  from pg_class c
	 where c.oid = $1::text::regclass`

// SearchIndexLevels counts the segments of the bm25 index of search_items named index, and reads
// whether it joins them in its writes. It reads one page of the index. Each index has a statement of
// its own, so one that cannot be counted hides the counts of no other.
func (s *Store) SearchIndexLevels(ctx context.Context, index string) (SearchIndexLevels, error) {
	read := SearchIndexLevels{Index: index}
	if err := s.Pool.QueryRow(ctx, searchIndexLevelsQuery, index).Scan(&read.Levels, &read.JoinsInWrites); err != nil {
		return read, fmt.Errorf("count the segments of %s: %w", index, err)
	}
	return read, nil
}

const beginSearchIndexOptionQuery = "begin; set local lock_timeout = '500ms'"

// LeaveSearchIndexJoinsToSteps sets the option compaction of the bm25 index of search_items named index
// to manual, so that no save, write-out or VACUUM joins its segments any more and only a step does
// (CompactSearchIndex). A write-out that joins can take minutes, and the notes gather meanwhile.
//
// The change takes SHARE UPDATE EXCLUSIVE on the index alone, which no save, search or step conflicts
// with. Another change of the index's options does, and a REINDEX CONCURRENTLY: behind one of them it
// gives up after half a second and answers no error, since the caller asks again (JoinsInWrites).
//
// The index builder passes over the option (searchIndexCompactionOptionSQL), so it does not build the
// index again. A release before legion-envoy-v74.1.0 would, at each start.
func (s *Store) LeaveSearchIndexJoinsToSteps(ctx context.Context, index string) error {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: beginSearchIndexOptionQuery})
	if err != nil {
		return fmt.Errorf("begin the change of an option of %s: %w", index, err)
	}
	defer tx.Rollback(ctx)
	switch _, err := tx.Exec(ctx, "alter index "+pgx.Identifier{index}.Sanitize()+" set (compaction = 'manual')"); {
	case ReadSQLState(err).Is(pgerrcode.LockNotAvailable):
		return nil
	case err != nil:
		return fmt.Errorf("leave the joins of %s to the steps: %w", index, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the change of an option of %s: %w", index, err)
	}
	return nil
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
// table, which is what lets the reads that wait for open transactions, or count them, pass over it
// (WritingClientBackend). So nothing that writes a row may be added to it.
//
// A join that a step has published stands whatever becomes of its transaction. A step that is cut
// off answers the levels it left as well (ErrSearchIndexStepCut).
func (s *Store) CompactSearchIndex(ctx context.Context, index string) (step SearchIndexStep, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, lockTimeout, err := s.beginSearchIndexStep(ctx, index, SearchIndexStepApplicationName, searchIndexCompactionLease)
	if err != nil {
		return step, err
	}
	defer tx.Rollback(ctx)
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

func (s *Store) beginSearchIndexStep(ctx context.Context, index, application, lease string) (tx pgx.Tx, lockTimeout time.Duration, err error) {
	lockTimeout = cmp.Or(s.searchIndexStepLockTimeout, SearchIndexStepLockTimeout)
	tx, err = s.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: "begin; set local application_name = " + QuoteLiteral(application) +
		"; " + StatementTimeoutSetting(cmp.Or(s.searchIndexStepTimeout, SearchIndexStepTimeout)) +
		"; set local lock_timeout = " + strconv.FormatInt(AtLeastMilliseconds(lockTimeout), 10)})
	if err != nil {
		return nil, lockTimeout, fmt.Errorf("begin a step of %s: %w", index, err)
	}
	held, err := duty.TryTransactionLease(ctx, tx, lease)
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
//
// Moved is where the sequence search_items_moved stands. A key fill moves it on for rows that it moved
// and does not note, after they are in the indexes' memory. A write-out writes the rows of an open
// transaction too, so one that begins after Moved was read leaves none of those rows in a memory.
type SearchItemsUnwritten struct {
	Rows   int
	Moved  int64
	before string
}

const searchItemsUnwrittenQuery = `
	select h.before::text,
	       (select count(*) from (select from search_items_unwritten u where u.written < h.before limit $1) n),
	       (select case when is_called then last_value else 0 end from search_items_moved)
	  from (select pg_snapshot_xmin(pg_current_snapshot()) as before offset 0) h`

// ErrNoSearchItemsUnwritten is Store.SearchItemsUnwritten's answer where the table is missing, as its
// down file leaves it. No boot makes the table again.
var ErrNoSearchItemsUnwritten = errors.New("the database has no table search_items_unwritten")

// SearchItemsUnwritten reads the notes that WriteOutSearchIndexes can clear now.
func (s *Store) SearchItemsUnwritten(ctx context.Context) (unwritten SearchItemsUnwritten, err error) {
	if err := s.Pool.QueryRow(ctx, searchItemsUnwrittenQuery, SearchItemsUnwrittenDue).Scan(&unwritten.before, &unwritten.Rows, &unwritten.Moved); err != nil {
		if ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
			return unwritten, ErrNoSearchItemsUnwritten
		}
		return unwritten, fmt.Errorf("read the notes of search_items_unwritten: %w", err)
	}
	return unwritten, nil
}

const searchIndexesSavedIntoQuery = `
	select c.relname, ` + searchIndexJoinsInWrites + `
	  from pg_index i
	  join pg_class c on c.oid = i.indexrelid
	  join pg_am a on a.oid = c.relam
	 where i.indrelid = 'search_items'::regclass and a.amname = 'bm25' and i.indisready and i.indislive
	 order by c.relname`

const (
	searchNameIndexPrefix         = "search_items_name_bm25"
	searchNameIndexNotWrittenLine = "dispatch: writing a search index of the names out failed; the next write-out tries again"
)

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
// An index that fails does not stop the others. The notes stay until every index of the texts is
// written out, and its error is returned. The indexes of the names hold no text that a note stands
// for, so one of them that fails is logged and keeps no note.
//
// Before it writes an index out it leaves that index's joins to the steps (LeaveSearchIndexJoinsToSteps),
// since a write-out that joins can take minutes.
//
// Each index is written out in a transaction of its own, with the limits of CompactSearchIndex and the
// lease search-index-write-out, and that transaction writes no row. So a write-out does not wait for a
// step. The notes go in a transaction of their own. Where another session holds the lease it returns
// ErrSearchIndexStepHeld and clears nothing.
//
// The clearing passes over a note that a save holds. To wait for it could end in a deadlock, since
// that save can wait for a note that the clearing holds.
func (s *Store) WriteOutSearchIndexes(ctx context.Context, unwritten SearchItemsUnwritten) error {
	rows, err := s.Pool.Query(ctx, searchIndexesSavedIntoQuery)
	if err != nil {
		return fmt.Errorf("read the bm25 indexes that take writes: %w", err)
	}
	type savedInto struct {
		Name          string
		JoinsInWrites bool
	}
	indexes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[savedInto])
	if err != nil {
		return fmt.Errorf("read the bm25 indexes that take writes: %w", err)
	}
	var failed, busy error
	for _, index := range indexes {
		var err error
		if index.JoinsInWrites {
			err = s.LeaveSearchIndexJoinsToSteps(ctx, index.Name)
		}
		if err == nil {
			err = s.writeOutSearchIndex(ctx, index.Name)
		}
		named := strings.HasPrefix(index.Name, searchNameIndexPrefix)
		switch {
		case err == nil, named && errors.Is(err, ErrSearchIndexStepBusy):
		case ctx.Err() != nil, errors.Is(err, ErrSearchIndexStepHeld):
			return err
		case named:
			slog.Error(searchNameIndexNotWrittenLine, "index", index.Name, "error", err)
		case errors.Is(err, ErrSearchIndexStepBusy):
			busy = err
		default:
			failed = errors.Join(failed, err)
		}
	}
	if err := cmp.Or(failed, busy); err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, clearSearchItemsUnwrittenQuery, unwritten.before); err != nil {
		return fmt.Errorf("clear the notes of search_items_unwritten: %w", err)
	}
	return nil
}

func (s *Store) writeOutSearchIndex(ctx context.Context, index string) error {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, lockTimeout, err := s.beginSearchIndexStep(ctx, index, SearchIndexWriteOutApplicationName, searchIndexWriteOutLease)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	started := time.Now()
	if _, err := tx.Exec(ctx, writeOutSearchIndexQuery, index); err != nil {
		return errors.Join(searchIndexStepEnd(ctx, err, time.Since(started), lockTimeout), fmt.Errorf("write %s out: %w", index, err))
	}
	if s.beforeSearchIndexStepCommit != nil {
		if err := s.beforeSearchIndexStepCommit(ctx, tx); err != nil {
			return err
		}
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
