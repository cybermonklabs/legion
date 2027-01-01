package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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

// SearchIndexStepApplicationName is the application_name of the transactions that hold the lease of the
// steps: a step, a write-out between two steps, and a change of LeaveSearchIndexJoinsToSteps.
// pg_stat_activity shows a running one by it, and the reads that wait for the open
// transactions of all clients, or count them, pass over a session that has it and the lease of the
// steps (WritingClientBackend), since none of them writes a row of a table of Dispatch.
const SearchIndexStepApplicationName = "dispatch-search-index-compaction"

const searchIndexCompactionLease = "search-index-compaction"

// SearchIndexWriteOutApplicationName is to a write-out beside the steps (WriteOutSearchIndexes) what
// SearchIndexStepApplicationName is to a step, and goes with a lease of its own. So a write-out and a
// step run beside each other.
const SearchIndexWriteOutApplicationName = "dispatch-search-index-write-out"

const searchIndexWriteOutLease = "search-index-write-out"

// ErrSearchIndexStepHeld is the answer of CompactSearchIndex and WriteOutSearchIndexes where another
// session holds the lease of that work, as another process's does. A step joined nothing, and a
// write-out cleared no note.
var ErrSearchIndexStepHeld = errors.New("another session holds the lease of this work on the search indexes")

// ErrSearchItemsRebuilt is WriteOutSearchIndexes' answer where pg_repack is rebuilding search_items
// (searchItemsUnwrittenQuery). It wrote no index out and cleared no note.
var ErrSearchItemsRebuilt = errors.New("search_items is being rebuilt, so its search indexes are written out after that")

// ErrSearchIndexJoinsInWrites is WriteOutSearchIndexes's answer beside the steps where an index still joins
// segments in the session that writes one. It wrote nothing out.
var ErrSearchIndexJoinsInWrites = errors.New("a search index still joins segments in its writes, so it is written out after LeaveSearchIndexJoinsToSteps")

// ErrSearchIndexStepBusy is the answer of CompactSearchIndex and WriteOutSearchIndexes where one waited for
// a lock until its lock timeout before it began its work on an index.
var ErrSearchIndexStepBusy = errors.New("the work on a search index waited for a lock until its lock timeout and did nothing")

// ErrSearchIndexStepBesideVacuum is CompactSearchIndex's answer where a VACUUM or an ANALYZE of
// search_items has one of pg_textsearch's locks on the index or waits for one
// (searchIndexVacuumed). It joined nothing and did not wait for that lock.
var ErrSearchIndexStepBesideVacuum = errors.New("a VACUUM of search_items works on the index, so this step joins nothing")

// ErrSearchIndexStepCut is the answer of CompactSearchIndex and WriteOutSearchIndexes where one lost the
// work that it had begun on an index, as a step its join: its SearchIndexStepTimeout ended it, or its
// SearchIndexStepLockTimeout did as it published.
// PostgreSQL does not say which lock wait it ended, so the time decides: a step that ended more
// than a quarter past its lock timeout had worked before it waited.
var ErrSearchIndexStepCut = errors.New("the work on a search index was cut off and is lost")

// ErrSearchIndexStepShort is the answer of a step whose caller gave it a limit, and which that limit ended. The
// old pages that it gave back stay so, and a join that it had begun is lost.
var ErrSearchIndexStepShort = errors.New("a step with a short limit was ended by it")

// SearchIndexLevels is one bm25 index of search_items: its name, and its segments at each level.
type SearchIndexLevels struct {
	Index  string
	Levels []int32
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

// SearchIndexLevels counts the segments of the bm25 index of search_items named index. It reads one
// page of the index. Each index has a statement of its own, so one that cannot be counted hides the
// counts of no other.
func (s *Store) SearchIndexLevels(ctx context.Context, index string) (SearchIndexLevels, error) {
	read := SearchIndexLevels{Index: index}
	if err := s.Pool.QueryRow(ctx, searchIndexLevelCountsQuery, index).Scan(&read.Levels); err != nil {
		return read, fmt.Errorf("count the segments of %s: %w", index, err)
	}
	return read, nil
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
// its statement took, and the index's segments at each level before and after it. NotShort is whether it had
// its whole limit although its caller gave it one (searchIndexStepLimitQuery).
type SearchIndexStep struct {
	Ran          bool
	NotShort     bool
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

// A step gives the old pages of earlier joins back in rounds of 16 MB. A round takes its pages off the list of
// old pages, and then marks each of them free, without a look for a cancel, since pages that are on neither side
// stay lost until the index is built anew. With io_method = sync PostgreSQL itself looks for a cancel before it
// reads a page from disk. There a step keeps its whole limit.
const searchIndexStepLimitQuery = `select set_config('statement_timeout', $1, true) where current_setting('io_method', true) is distinct from 'sync'`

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
	return s.compactSearchIndex(ctx, index, func([]int32) bool { return true }, 0)
}

// A step joins searchIndexStepSegments segments, the newest of the lowest level that has as many
// (pg_textsearch.segments_per_level), and nothing in the call chooses others. A joined segment gets its level
// by its size: 1 up to 64 MB, 2 up to 512 MB, 3 up to pg_textsearch's largest of 4,095 MB.
const (
	searchIndexStepSegments = 8
	searchIndexStepLevels   = 3
)

// SearchIndexLargeJoinNew is how many new segments of more than 512 MB make CompactLargeSegments worth its time.
// Eight of up to 512 MB become one of about 0.9 GB, so four fill one segment of at most 4,095 MB, and each of them
// is written once more and not at each new one.
const SearchIndexLargeJoinNew = 4

// SearchIndexLevelFull is whether CompactFullSearchIndex joins segments of an index with these at its levels:
// whether one of the first searchIndexStepLevels levels has enough for a step. The segments above them have
// more than 512 MB each, and CompactLargeSegments joins those.
func SearchIndexLevelFull(levels []int32) bool {
	return slices.ContainsFunc(levels[:min(len(levels), searchIndexStepLevels)], func(segments int32) bool { return segments >= searchIndexStepSegments })
}

// CompactFullSearchIndex is CompactSearchIndex for an index that leaves its joins to the steps. It joins
// nothing where no level is full (SearchIndexLevelFull). It looks under the lease, because another process's
// step since the caller's look would leave a step of more than 4 GB as the next one. So a step joins 4 GB at
// most, but for the segments of an index that was built with the option on: those all have level 0, whatever
// their size. A limit above 0 takes the place of SearchIndexStepTimeout where a cut step loses no page
// (searchIndexStepLimitQuery).
func (s *Store) CompactFullSearchIndex(ctx context.Context, index string, limit time.Duration) (step SearchIndexStep, err error) {
	return s.compactSearchIndex(ctx, index, SearchIndexLevelFull, limit)
}

// SearchIndexLargeSegments is how many segments of more than 512 MB an index with these at its levels has.
func SearchIndexLargeSegments(levels []int32) int32 {
	if len(levels) <= searchIndexStepLevels {
		return 0
	}
	return levels[searchIndexStepLevels]
}

// SearchIndexLargeJoinDue is whether CompactLargeSegments joins segments of an index with these at its levels,
// where stood segments of more than 512 MB stood after its last such join.
func SearchIndexLargeJoinDue(levels []int32, stood int32) bool {
	return !SearchIndexLevelFull(levels) && SearchIndexLargeSegments(levels) >= max(searchIndexStepSegments, stood+SearchIndexLargeJoinNew)
}

// CompactLargeSegments is CompactSearchIndex for the segments of more than 512 MB of an index that leaves its joins
// to the steps. pg_textsearch takes the eight newest of them and joins neighbours while the new segment has at
// most 4,095 MB; older ones that fit to none stay as they are. It looks under the lease, as
// CompactFullSearchIndex does: where a level below is full by now, a step would join that one.
func (s *Store) CompactLargeSegments(ctx context.Context, index string, stood int32) (step SearchIndexStep, err error) {
	return s.compactSearchIndex(ctx, index, func(levels []int32) bool { return SearchIndexLargeJoinDue(levels, stood) }, 0)
}

func (s *Store) compactSearchIndex(ctx context.Context, index string, due func(levels []int32) bool, limit time.Duration) (step SearchIndexStep, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, lockTimeout, err := s.beginSearchIndexStep(ctx, index, SearchIndexStepApplicationName, searchIndexCompactionLease)
	if err != nil {
		return step, err
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, searchIndexLevelCountsQuery, index).Scan(&step.LevelsBefore); err != nil {
		return step, fmt.Errorf("read the levels of %s: %w", index, err)
	}
	if !due(step.LevelsBefore) {
		step.Levels = step.LevelsBefore
		return step, nil
	}
	short := false
	if limit > 0 {
		set, err := tx.Exec(ctx, searchIndexStepLimitQuery, strconv.FormatInt(AtLeastMilliseconds(limit), 10))
		if err != nil {
			return step, fmt.Errorf("limit the step of %s: %w", index, err)
		}
		short = set.RowsAffected() == 1
		step.NotShort = !short
	}
	started := time.Now()
	var ran *bool
	err = tx.QueryRow(ctx, searchIndexStepQuery, index).Scan(&ran, &step.Levels)
	step.Took = time.Since(started)
	if err != nil {
		if short && ReadCancellation(ctx, err) == TimedOut {
			return step, ErrSearchIndexStepShort
		}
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
	s.beforeStepCommit(ctx, tx)
	if err := tx.Commit(ctx); err != nil {
		return step, fmt.Errorf("commit the compaction step of %s: %w", index, err)
	}
	return step, nil
}

func (s *Store) beginSearchIndexStep(ctx context.Context, index, application, lease string) (tx pgx.Tx, lockTimeout time.Duration, err error) {
	lockTimeout = cmp.Or(s.searchIndexStepLockTimeout, SearchIndexStepLockTimeout)
	tx, err = s.Pool.BeginSet(ctx, pgx.TxOptions{}, "set local application_name = "+QuoteLiteral(application)+
		"; "+StatementTimeoutSetting(cmp.Or(s.searchIndexStepTimeout, SearchIndexStepTimeout))+
		"; "+lockTimeoutSetting(lockTimeout))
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

// The number of notes that makes a write-out due. Where searches read the notes it is
// SearchItemsUnwrittenDueBetweenSteps for a job that also runs the steps, and SearchItemsUnwrittenDue for
// one of its own, which no step holds up. Where no search reads them it is SearchItemsUnwrittenKept, which
// only bounds the table. Store.SearchItemsUnwritten counts no further than that.
const (
	SearchItemsUnwrittenDueBetweenSteps = 200
	SearchItemsUnwrittenDue             = 1000
	SearchItemsUnwrittenKept            = 5000
)

// SearchItemsUnwritten is the notes in search_items_unwritten that a write-out can clear now: their
// number, at most SearchItemsUnwrittenKept. A note is left out while a transaction that is as old as
// its save is still open, so an open writer makes no write-out due that would clear nothing.
//
// Moved is where the sequence search_items_moved stands, 0 before its first move. A key fill moves it on
// for rows that it moved and does not note, after they are in the indexes' memory. So does the migration
// that made the notes, for the rows saved before it. So a process begins with 0 as the value that it has
// written out, which makes its first pass write them out. A write-out writes the rows of an open
// transaction too, so one that begins after Moved was read leaves none of those rows in a memory.
//
// joinsInWrites is whether an index that takes writes still joins segments in one
// (LeaveSearchIndexJoinsToSteps). rebuilt is whether pg_repack is rebuilding search_items
// (searchItemsUnwrittenQuery).
type SearchItemsUnwritten struct {
	Rows          int
	Moved         int64
	before        string
	joinsInWrites bool
	rebuilt       bool
}

// searchItemsUnwrittenQuery reads the notes, and whether pg_repack is rebuilding search_items. A rebuild
// copies the table, builds new indexes on the copy, puts the rows saved since into their memory, and
// exchanges the files at its end. So a write-out of the old indexes says nothing about those rows, and
// their notes must stay until the new files are written out.
//
// From before its copy until the exchange, pg_repack has its trigger on search_items and holds SHARE
// UPDATE EXCLUSIVE on it. A rebuild that was stopped can leave the trigger, and a VACUUM holds the lock,
// so only both together say that one runs. One statement reads them and before: a rebuild that begins
// later copies each row whose note can be cleared with before, and one that has ended left the new files.
const searchItemsUnwrittenQuery = `
	select h.before::text,
	       (select count(*) from (select from search_items_unwritten u where u.written < h.before limit $1) n),
	       (select case when is_called then last_value else 0 end from search_items_moved),
	       exists (select` + searchIndexesSavedInto + searchIndexesThatJoinInWrites + `),
	       exists (select from pg_trigger where tgrelid = 'search_items'::regclass and tgname like 'repack%')
	         and exists (select from pg_locks where locktype = 'relation' and relation = 'search_items'::regclass and granted
	                and database = (select oid from pg_database where datname = current_database())
	                and mode in ('ShareUpdateExclusiveLock', 'ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock'))
	  from (select pg_snapshot_xmin(pg_current_snapshot()) as before offset 0) h`

// ErrNoSearchItemsUnwritten is Store.SearchItemsUnwritten's answer where the table is missing, as its
// down file leaves it. No boot makes the table again.
var ErrNoSearchItemsUnwritten = errors.New("the database has no table search_items_unwritten")

// SearchItemsUnwritten reads the notes that WriteOutSearchIndexes can clear now.
func (s *Store) SearchItemsUnwritten(ctx context.Context) (unwritten SearchItemsUnwritten, err error) {
	if err := s.Pool.QueryRow(ctx, searchItemsUnwrittenQuery, SearchItemsUnwrittenKept).Scan(&unwritten.before, &unwritten.Rows, &unwritten.Moved, &unwritten.joinsInWrites, &unwritten.rebuilt); err != nil {
		if ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
			return unwritten, ErrNoSearchItemsUnwritten
		}
		return unwritten, fmt.Errorf("read the notes of search_items_unwritten: %w", err)
	}
	return unwritten, nil
}

const (
	searchIndexesSavedInto = `
	  from pg_index i
	  join pg_class c on c.oid = i.indexrelid
	  join pg_am a on a.oid = c.relam
	 where i.indrelid = 'search_items'::regclass and a.amname = 'bm25' and i.indisready and i.indislive`

	searchIndexesThatJoinInWrites = ` and not 'compaction=manual' = any(coalesce(c.reloptions, '{}'))`
)

const (
	searchNameIndexPrefix         = "search_items_name_bm25"
	searchNameIndexNotWrittenLine = "dispatch: writing a search index of the names out failed; the next write-out tries again"
)

// searchIndexOptionLockTimeout bounds the wait of LeaveSearchIndexJoinsToSteps for the lock of its change. A
// REINDEX CONCURRENTLY of the index holds that lock, and waits for the snapshot of a transaction that waits
// for it. PostgreSQL ends one of the two once such a wait has lasted deadlock_timeout, 1 s by default, and
// a rebuild that ends so leaves an invalid index, with which pg_repack refuses the table. So the change
// gives up well before that, and a later call makes it.
const searchIndexOptionLockTimeout = 250 * time.Millisecond

const writeOutSearchIndexQuery = `select bm25_spill_index($1::text)`

// searchItemsClearedAtOnce is the most notes that one statement of the clearing deletes. A write of a
// search item waits for the statement that deletes its note, and there can be a note of each item.
const searchItemsClearedAtOnce = 5000

const clearSearchItemsUnwrittenQuery = `
	with done as materialized (
	  select kind, id from search_items_unwritten where written < $1::text::xid8 limit $2 for update skip locked)
	delete from search_items_unwritten u using done where u.kind = done.kind and u.id = done.id`

// WriteOutSearchIndexes writes the memory of each bm25 index of search_items that takes writes into a
// segment, and then clears the notes that unwritten was read with. The order is what makes the notes
// safe: a note cleared first would leave its row in an index's memory with nothing that says so. It
// includes an index that a concurrent build has not made valid yet, since saves already go into it.
//
// An index that fails does not stop the others. The notes stay until every index of the texts is
// written out, and its error is returned. The indexes of the names hold no text that a note stands
// for, so one of them that is not written out keeps no note: names is those, for WriteOutSearchNames.
//
// Each index is written out in a transaction of its own (writeOutSearchIndex), with the limits of
// CompactSearchIndex. The notes go in portions of searchItemsClearedAtOnce, each in a transaction of its
// own. Where another session holds the lease it returns ErrSearchIndexStepHeld and clears nothing. Where
// search_items was being rebuilt as unwritten was read, it returns ErrSearchItemsRebuilt and does nothing.
//
// Without besideSteps it takes the lease of the steps, so none of them runs beside it, and a write-out of an
// index without the option of LeaveSearchIndexJoinsToSteps can join segments itself. With besideSteps it
// takes the lease search-index-write-out and does not wait for a step. Then it writes nothing out while an
// index lacks the option (ErrSearchIndexJoinsInWrites), since it would wait for a step on that index and
// join there for minutes.
//
// The clearing passes over a note that a save holds. To wait for it could end in a deadlock, since
// that save can wait for a note that the clearing holds.
func (s *Store) WriteOutSearchIndexes(ctx context.Context, unwritten SearchItemsUnwritten, besideSteps bool) (names []string, err error) {
	switch {
	case unwritten.rebuilt:
		return nil, ErrSearchItemsRebuilt
	case besideSteps && unwritten.joinsInWrites:
		return nil, ErrSearchIndexJoinsInWrites
	}
	indexes, err := s.searchIndexesSavedInto(ctx, "")
	if err != nil {
		return nil, err
	}
	var failed, busy error
	for _, index := range indexes {
		if strings.HasPrefix(index, searchNameIndexPrefix) {
			names = append(names, index)
			continue
		}
		switch err := s.writeOutSearchIndex(ctx, index, besideSteps); {
		case err == nil:
		case ctx.Err() != nil, errors.Is(err, ErrSearchIndexStepHeld):
			return nil, err
		case errors.Is(err, ErrSearchIndexStepBusy):
			busy = err
		default:
			failed = errors.Join(failed, err)
		}
	}
	names, err = s.WriteOutSearchNames(ctx, names, besideSteps)
	if err := cmp.Or(failed, err, busy); err != nil {
		return nil, err
	}
	for {
		cleared, err := s.Pool.Exec(ctx, clearSearchItemsUnwrittenQuery, unwritten.before, searchItemsClearedAtOnce)
		if err != nil {
			return nil, fmt.Errorf("clear the notes of search_items_unwritten: %w", err)
		}
		if cleared.RowsAffected() < searchItemsClearedAtOnce {
			return names, nil
		}
	}
}

// WriteOutSearchNames writes the memory of each of names, indexes of the names of search_items, into a
// segment, and clears no note. It returns those that are not written out. Nothing in the database says so
// of them, and a scan can pass over a name in such a memory, so the caller tries them again. It logs each
// of them unless another session's lock kept it back.
func (s *Store) WriteOutSearchNames(ctx context.Context, names []string, besideSteps bool) (left []string, err error) {
	for _, index := range names {
		switch err := s.writeOutSearchIndex(ctx, index, besideSteps); {
		case err == nil:
			continue
		case ctx.Err() != nil, errors.Is(err, ErrSearchIndexStepHeld):
			return nil, err
		case !errors.Is(err, ErrSearchIndexStepBusy):
			slog.Error(searchNameIndexNotWrittenLine, "index", index, "error", err)
		}
		left = append(left, index)
	}
	return left, nil
}

// searchIndexesSavedInto reads the names of the bm25 indexes of search_items that take writes and meet
// condition, in their order.
func (s *Store) searchIndexesSavedInto(ctx context.Context, condition string) ([]string, error) {
	rows, err := s.Pool.Query(ctx, "select c.relname"+searchIndexesSavedInto+condition+" order by c.relname")
	if err != nil {
		return nil, fmt.Errorf("read the bm25 indexes that take writes: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the bm25 indexes that take writes: %w", err)
	}
	return names, nil
}

// LeaveSearchIndexJoinsToSteps sets the option compaction to manual on each bm25 index of search_items that
// lacks it, and the option stays. By its default, pg_textsearch joins segments in the session that writes
// one, a write-out or a save that finds the memory full. With the option only a step joins. A worker calls
// it at each of its polls, so an index that was built anew, or lost the option, gets it at the next one. It
// takes no lock where every index has the option.
//
// Each index gets it in a transaction of its own, under the lease of the steps, and where another session
// holds that lease it returns ErrSearchIndexStepHeld. A rebuild of search_items holds the lease from its
// start to its end. So the option never comes between an old index and its new one, which Cloud SQL's
// pg_repack answers by ending without its exchange. The change takes SHARE UPDATE EXCLUSIVE on the index
// alone, which no search, no write of a search item, no step and no VACUUM conflicts with. Another change of
// the index's options does, and so does a REINDEX CONCURRENTLY: beside one it returns
// ErrSearchIndexStepBusy after searchIndexOptionLockTimeout.
func (s *Store) LeaveSearchIndexJoinsToSteps(ctx context.Context) error {
	indexes, err := s.searchIndexesSavedInto(ctx, searchIndexesThatJoinInWrites)
	if err != nil {
		return err
	}
	for _, index := range indexes {
		if err := s.leaveSearchIndexJoinsToSteps(ctx, index); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) leaveSearchIndexJoinsToSteps(ctx context.Context, index string) error {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, lockTimeout, err := s.beginSearchIndexStep(ctx, index, SearchIndexStepApplicationName, searchIndexCompactionLease)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	lockTimeout = min(lockTimeout, searchIndexOptionLockTimeout)
	started := time.Now()
	if _, err := tx.Exec(ctx, lockTimeoutSetting(lockTimeout)+"; alter index "+pgx.Identifier{index}.Sanitize()+" set (compaction = 'manual')"); err != nil {
		return errors.Join(searchIndexStepEnd(ctx, err, time.Since(started), lockTimeout), fmt.Errorf("leave the joins of %s to the steps: %w", index, err))
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the option of %s: %w", index, err)
	}
	return nil
}

func (s *Store) writeOutSearchIndex(ctx context.Context, index string, besideSteps bool) error {
	ctx = poolguard.WithTransactionTracking(ctx)
	application, lease := SearchIndexStepApplicationName, searchIndexCompactionLease
	if besideSteps {
		application, lease = SearchIndexWriteOutApplicationName, searchIndexWriteOutLease
	}
	tx, lockTimeout, err := s.beginSearchIndexStep(ctx, index, application, lease)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	started := time.Now()
	if _, err := tx.Exec(ctx, writeOutSearchIndexQuery, index); err != nil {
		return errors.Join(searchIndexStepEnd(ctx, err, time.Since(started), lockTimeout), fmt.Errorf("write %s out: %w", index, err))
	}
	s.beforeStepCommit(ctx, tx)
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the write-out of %s: %w", index, err)
	}
	return nil
}

func lockTimeoutSetting(limit time.Duration) string {
	return "set local lock_timeout = " + strconv.FormatInt(AtLeastMilliseconds(limit), 10)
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
