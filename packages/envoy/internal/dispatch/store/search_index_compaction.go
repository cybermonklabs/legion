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
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/poolguard"
)

// SearchIndexStepTimeout is how long a step of the search index compaction (CompactSearchIndex) may
// work, its lock waits included. Its process cancels it then, and its join starts again from the
// beginning.
//
// A step holds a snapshot, and a concurrent index build of any table waits for every older snapshot.
// README.md ("Joins of the bm25 indexes' segments") says how long each kind of build waits. Most give
// up after pgmigrate.IndexBuildLockTimeout, which is shorter than this limit, so a step is also
// cancelled where a build waits for it (EndSearchIndexStepWaitedFor). The build then waits for the
// step's clean-up too, which gives back the pages that the step wrote. It grows with the amount
// written and not with this limit: 88 to 139 s for 10 GB.
//
// The limit is measured for a step that writes one segment, of at most 4,095 MB, which takes 2 to 9
// minutes. A step writes several where 8 segments of a level do not fit into one, as those of more than
// 512 MB do not (CompactLargeSegments). One over 8 of 1.05 GB each took 234 s beside many writes. Beside
// the clean-up after a cancel with 10 GB written, a write of search_items took up to 27 s of its 30
// (RoleStatementTimeout). The search items worker makes that write, and takes fewer rows after one that
// was cut off.
//
// Nothing that died after a step began can be vacuumed while it runs, so each read and update of the
// small busy tables (issue_facts_cursor and backlink_pending among them) passes over more dead rows
// the longer the limit is and the more is written to them. 15 minutes were measured at the write
// rates of December 2026. The same limit costs more once those rates have grown, so measure again
// before you raise it.
//
// The statement_timeout of a step (searchIndexStepStatementTimeout), in place of the role's default
// (RoleStatementTimeout), is a third longer. It ends a step whose process stalls or is gone. It fires
// once, but also into the clean-up after a cancel, which is part of the same statement, and then the
// pages that are left are lost. So no process cancels a step later than searchIndexStepLastCancel,
// which leaves a clean-up four minutes. At the slowest rate measured, 14 s for each GB, that is
// enough for about 17 GB written: measure again before a step can write more.
//
// No limit holds for the whole step: SearchIndexStepLockTimeout holds for each lock wait and
// IdleTransactionTimeout for each gap between two statements. A transaction_timeout would hold for all
// of it, but would end a session inside a join too, and the pages that the join had written would be
// lost to the index until a REINDEX (searchIndexStepSession).
const SearchIndexStepTimeout = 15 * time.Minute

// searchIndexWriteOutTimeout is the statement_timeout of a write-out (WriteOutSearchIndexes). Where an
// index lacks the option of LeaveSearchIndexJoinsToSteps, pg_textsearch ends a write-out with a join
// where one is due, so that join has this limit and not SearchIndexStepTimeout, and no process looks
// whether a session waits for it.
const searchIndexWriteOutTimeout = 4 * time.Minute

func searchIndexStepStatementTimeout(limit time.Duration) time.Duration { return limit + limit/3 }

// searchIndexStepLastCancel is the age of a step from which on no process cancels it, its own
// included: a minute past the limit, in which its own process finds it there. An older step is left
// to its statement_timeout.
func searchIndexStepLastCancel(limit time.Duration) time.Duration { return limit + limit/15 }

// searchIndexStepLong is the age from which a step counts as one that hangs. Its statement_timeout
// has ended its work long before, and nothing bounds the clean-up after that.
func searchIndexStepLong(limit time.Duration) time.Duration { return 2 * limit }

// searchIndexStepSession keeps a session at its statement when its process has gone: a step's, and one
// that waits for a cancelled step under the lease of the cancels. PostgreSQL would end it in the
// middle once it looked for its client or sent it a notice, and at a transaction_timeout. A step
// that ends like that gives no page back.
const searchIndexStepSession = "set local client_connection_check_interval = 0; set local client_min_messages = error; set local transaction_timeout = 0"

// searchIndexStepEndSession is searchIndexStepSession for the session that waits for a cancelled
// step. Its wait is one for a lock, so at a lock_timeout of its login it would give the lease of the
// cancels back while the step still cleans up.
const searchIndexStepEndSession = searchIndexStepSession + "; set local lock_timeout = 0"

// searchIndexStepLookInterval is how often a process looks whether its step has to end.
const searchIndexStepLookInterval = 2 * time.Second

// An operator's command tries searchIndexStepEndTries times, searchIndexStepEndPause apart, for the
// lease of the cancels. Each look of a process has that lease for a moment and cancels nothing as a
// rule. Only a session that has cancelled a step keeps it.
const (
	searchIndexStepEndTries = 10
	searchIndexStepEndPause = 500 * time.Millisecond
)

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

const searchIndexStepEndLease = "search-index-compaction-end"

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
// work that it had begun on an index, as a step its join: it had reached its SearchIndexStepTimeout or
// searchIndexWriteOutTimeout, or its SearchIndexStepLockTimeout ended it as it published.
// PostgreSQL does not say which lock wait it ended, so the time decides: a step that ended more
// than a quarter past its lock timeout had worked before it waited.
var ErrSearchIndexStepCut = errors.New("the work on a search index was cut off and is lost")

// ErrSearchIndexStepShort is the answer of a step whose caller gave it a limit, and which that limit ended. The
// old pages that it gave back stay so, and a join that it had begun is lost.
var ErrSearchIndexStepShort = errors.New("a step with a short limit was ended by it")

// ErrSearchIndexStepGaveWay is CompactSearchIndex's answer where the step was cancelled before its
// limit, because a session waited for it (EndSearchIndexStepWaitedFor) or by an operator. It joined
// nothing, and it says nothing of whether the join fits the limit.
var ErrSearchIndexStepGaveWay = errors.New("a search index compaction step was cancelled before its limit and joined nothing")

const (
	searchIndexStepLookLine     = "dispatch: looking whether the running step of the search index compaction has to end failed; the next look is due in seconds"
	searchIndexStepLongLine     = "dispatch: a step that joins segments of a search index still runs long after its time limit, so its clean-up may hang; until it ends no other step begins and every concurrent index build waits for it. pg_terminate_backend(pid) ends it, and the pages that it has not given back by then are lost to the index until a REINDEX"
	searchIndexStepOutlivedLine = "dispatch: a step that joins segments of a search index runs on past this process's stop; a worker process that runs looks after it"
)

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
// Only these two have both such a lock and SHARE UPDATE EXCLUSIVE on the table. A write that joins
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

// searchIndexShortStepMark begins the query of a step with a short limit. No process cancels such a step
// (endSearchIndexStepQuery), because its limit could be the second cancel, and ends it in seconds anyway.
const searchIndexShortStepMark = "/* short */ "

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
// While the step works, the process looks every searchIndexStepLookInterval whether it has to end.
// Where ctx ends first, as it does when the process stops, the step runs on in PostgreSQL without
// the process, and its join can still stand: a cancel by a process that is gone the next moment would
// be one that no other process knows of (EndSearchIndexStepWaitedFor).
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
	SearchIndexStepLevels   = 3
)

// SearchIndexLargeJoinNew is how many new segments of more than 512 MB make CompactLargeSegments worth its time.
// Eight of up to 512 MB become one of about 0.9 GB, so four fill one segment of at most 4,095 MB, and each of them
// is written once more and not at each new one.
const SearchIndexLargeJoinNew = 4

// SearchIndexLevelFull is whether CompactFullSearchIndex joins segments of an index with these at its levels:
// whether one of the first SearchIndexStepLevels levels has enough for a step. The segments above them have
// more than 512 MB each, and CompactLargeSegments joins those.
func SearchIndexLevelFull(levels []int32) bool {
	return slices.ContainsFunc(levels[:min(len(levels), SearchIndexStepLevels)], func(segments int32) bool { return segments >= searchIndexStepSegments })
}

// CompactFullSearchIndex is CompactSearchIndex for an index that leaves its joins to the steps. It joins
// nothing where no level is full (SearchIndexLevelFull), or where segments were joined since the caller counted
// them: another process's step would leave a step of more than 4 GB as the next one, or old pages that the
// caller knows nothing of, for which its limit can be too long. It looks under the lease, and the caller counts
// again. So a step joins 4 GB at most, but for the segments of an index that was built with the option on: those
// all have level 0, whatever their size. A limit above 0 takes the place of the step's statement_timeout where a
// cut step loses no page (searchIndexStepLimitQuery).
func (s *Store) CompactFullSearchIndex(ctx context.Context, counted SearchIndexLevels, limit time.Duration) (step SearchIndexStep, err error) {
	return s.compactSearchIndex(ctx, counted.Index, func(levels []int32) bool {
		return SearchIndexLevelFull(levels) && !SearchIndexJoinedSince(counted.Levels, levels)
	}, limit)
}

// SearchIndexJoinedSince is whether segments of an index with these at its levels now were joined since counted. A
// join changes the number at a level above the lowest, and without one only the lowest gains segments.
func SearchIndexJoinedSince(counted, levels []int32) bool {
	if len(counted) == 0 || len(levels) == 0 {
		return len(counted) != len(levels)
	}
	return levels[0] < counted[0] || !slices.Equal(levels[1:], counted[1:])
}

// SearchIndexLargeSegments is how many segments of more than 512 MB an index with these at its levels has.
func SearchIndexLargeSegments(levels []int32) int32 {
	if len(levels) <= SearchIndexStepLevels {
		return 0
	}
	return levels[SearchIndexStepLevels]
}

// SearchIndexLargeJoinDue is whether CompactLargeSegments joins segments of an index with these at its levels,
// where stood segments of more than 512 MB stood after its last such join.
func SearchIndexLargeJoinDue(levels []int32, stood int32) bool {
	return !SearchIndexLevelFull(levels) && SearchIndexLargeSegments(levels) >= max(searchIndexStepSegments, stood+SearchIndexLargeJoinNew)
}

// CompactLargeSegments is CompactSearchIndex for the segments of more than 512 MB of an index that leaves its joins
// to the steps. pg_textsearch takes the eight newest of them and joins neighbours while the new segment has at
// most 4,095 MB; older ones that fit to none stay as they are. It looks under the lease, as
// CompactFullSearchIndex does: where a level below is full by now, a step would join that one, and where segments
// were joined since counted, it would give their old pages back in one go.
func (s *Store) CompactLargeSegments(ctx context.Context, counted SearchIndexLevels, stood int32) (step SearchIndexStep, err error) {
	return s.compactSearchIndex(ctx, counted.Index, func(levels []int32) bool {
		return SearchIndexLargeJoinDue(levels, stood) && !SearchIndexJoinedSince(counted.Levels, levels)
	}, 0)
}

func (s *Store) compactSearchIndex(ctx context.Context, index string, due func(levels []int32) bool, shortLimit time.Duration) (step SearchIndexStep, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	limit := cmp.Or(s.searchIndexStepTimeout, SearchIndexStepTimeout)
	lockTimeout := cmp.Or(s.searchIndexStepLockTimeout, SearchIndexStepLockTimeout)
	pooled, err := s.Pool.Acquire(ctx)
	if err != nil {
		return step, fmt.Errorf("take a connection for a compaction step of %s: %w", index, err)
	}
	defer poolguard.Hold(ctx)()
	tx, err := pooled.BeginTx(ctx, pgx.TxOptions{BeginQuery: "begin; set local application_name = " + QuoteLiteral(SearchIndexStepApplicationName) +
		"; " + searchIndexStepSession +
		"; " + StatementTimeoutSetting(searchIndexStepStatementTimeout(limit)) +
		"; " + lockTimeoutSetting(lockTimeout)})
	if err != nil {
		ReleaseAsNew(ctx, pooled)
		return step, fmt.Errorf("begin a compaction step of %s: %w", index, err)
	}
	outlived := false
	defer func() {
		if !outlived {
			_ = tx.Rollback(ctx)
			ReleaseAsNew(ctx, pooled)
		}
	}()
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
	if !due(step.LevelsBefore) {
		step.Levels = step.LevelsBefore
		return step, nil
	}
	query, short := searchIndexStepQuery, false
	if shortLimit > 0 {
		set, err := tx.Exec(ctx, searchIndexStepLimitQuery, strconv.FormatInt(AtLeastMilliseconds(shortLimit), 10))
		if err != nil {
			return step, fmt.Errorf("limit the step of %s: %w", index, err)
		}
		short = set.RowsAffected() == 1
		step.NotShort = !short
		if short {
			query = searchIndexShortStepMark + query
		}
	}
	looking, stop := context.WithCancel(poolguard.ForConcurrentWorker(ctx))
	looked := make(chan bool, 1)
	go func() { looked <- s.lookAfterSearchIndexStep(looking, limit) }()
	started := time.Now()
	worked := make(chan searchIndexStepAnswer, 1)
	go func() {
		var answer searchIndexStepAnswer
		answer.err = tx.QueryRow(context.WithoutCancel(ctx), query, index).Scan(&answer.ran, &answer.levels)
		worked <- answer
	}()
	var answer searchIndexStepAnswer
	select {
	case answer = <-worked:
	case <-ctx.Done():
		outlived = true
	}
	stop()
	atLimit := <-looked
	step.Took = time.Since(started)
	if outlived {
		slog.Info(searchIndexStepOutlivedLine, "index", index, "took", step.Took)
		go s.closeOnceAnswered(pooled.Hijack(), func() { <-worked })
		return step, ctx.Err()
	}
	step.Levels = answer.levels
	if err := answer.err; err != nil {
		if short && ReadCancellation(ctx, err) == TimedOut {
			return step, ErrSearchIndexStepShort
		}
		reason := searchIndexStepEnd(err, atLimit, step.Took, lockTimeout)
		if errors.Is(reason, ErrSearchIndexStepCut) {
			_ = tx.Rollback(ctx)
			if readErr := pooled.QueryRow(ctx, searchIndexLevelCountsQuery, index).Scan(&step.Levels); readErr != nil {
				err = errors.Join(err, fmt.Errorf("read the levels it left: %w", readErr))
			}
		}
		return step, errors.Join(reason, fmt.Errorf("compact %s: %w", index, err))
	}
	if answer.ran == nil {
		return step, ErrSearchIndexStepBesideVacuum
	}
	step.Ran = *answer.ran
	s.beforeStepCommit(ctx, tx)
	if err := tx.Commit(ctx); err != nil {
		return step, fmt.Errorf("commit the compaction step of %s: %w", index, err)
	}
	return step, nil
}

type searchIndexStepAnswer struct {
	ran    *bool
	levels []int32
	err    error
}

func (s *Store) beginSearchIndexStep(ctx context.Context, index, application, lease string) (tx pgx.Tx, lockTimeout time.Duration, err error) {
	lockTimeout = cmp.Or(s.searchIndexStepLockTimeout, SearchIndexStepLockTimeout)
	tx, err = s.Pool.BeginSet(ctx, pgx.TxOptions{}, "set local application_name = "+QuoteLiteral(application)+
		"; "+StatementTimeoutSetting(cmp.Or(s.searchIndexStepTimeout, searchIndexWriteOutTimeout))+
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

// SearchItemsUnwrittenRows counts the notes in search_items_unwritten, no further than
// SearchItemsUnwrittenKept. It counts those too that SearchItemsUnwritten leaves out because an open
// transaction keeps them from being cleared, since a search of the one keyword list scores their rows
// all the same.
func (s *Store) SearchItemsUnwrittenRows(ctx context.Context) (rows int, err error) {
	err = s.Pool.QueryRow(ctx, `select count(*) from (select from search_items_unwritten limit $1) n`, SearchItemsUnwrittenKept).Scan(&rows)
	switch {
	case ReadSQLState(err).Is(pgerrcode.UndefinedTable):
		return 0, ErrNoSearchItemsUnwritten
	case err != nil:
		return 0, fmt.Errorf("count the notes of search_items_unwritten: %w", err)
	}
	return rows, nil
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
// Each index is written out in a transaction of its own (writeOutSearchIndex), with the statement_timeout
// searchIndexWriteOutTimeout. The notes go in portions of searchItemsClearedAtOnce, each in a transaction of its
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
		return errors.Join(searchIndexStepEnd(err, false, time.Since(started), lockTimeout), fmt.Errorf("leave the joins of %s to the steps: %w", index, err))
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
		return errors.Join(searchIndexStepEnd(err, false, time.Since(started), lockTimeout), fmt.Errorf("write %s out: %w", index, err))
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

// searchIndexStepEnd names the end of a step that failed with err. atLimit says that the step's own
// process looked under the lease of the cancels once the step had reached its limit, so that a cancel
// is that process's: the time that the step took says no such thing, since its clean-up is in it.
func searchIndexStepEnd(err error, atLimit bool, took, lockTimeout time.Duration) error {
	switch state := ReadSQLState(err); {
	case cancelRequested(err) && !atLimit:
		return ErrSearchIndexStepGaveWay
	case state.Is(pgerrcode.QueryCanceled):
		return ErrSearchIndexStepCut
	case !state.Is(pgerrcode.LockNotAvailable):
		return nil
	case took > lockTimeout+lockTimeout/4:
		return ErrSearchIndexStepCut
	}
	return ErrSearchIndexStepBusy
}

// lookAfterSearchIndexStep cancels this process's own step once it has worked for limit, or as soon
// as a session waits for it, and answers whether it was at the limit (searchIndexStepEnd). It looks on
// after the cancel, because the pass of this process waits for the step and tells of none that hangs.
func (s *Store) lookAfterSearchIndexStep(ctx context.Context, limit time.Duration) (atLimit bool) {
	began := s.clk().Now()
	cancelled := false
	for s.clk().Sleep(ctx, searchIndexStepLookInterval) == nil {
		var err error
		if !cancelled {
			var held bool
			pastLimit := s.clk().Now().Sub(began) >= limit
			held, cancelled, err = s.endSearchIndexStep(ctx, pastLimit)
			atLimit = atLimit || held && pastLimit
		}
		if err := errors.Join(err, s.tellOfLongSearchIndexStep(ctx)); err != nil && ctx.Err() == nil {
			slog.Warn(searchIndexStepLookLine, "error", err)
		}
	}
	return atLimit
}

type searchIndexStepStart struct {
	pid   int64
	began time.Time
}

// tellOfLongSearchIndexStep logs a running step, of whichever process, that is older than
// searchIndexStepLong. Each process does so once for each step, which it knows by its session and its
// start: a lease that is held at every look can belong to many steps in turn.
func (s *Store) tellOfLongSearchIndexStep(ctx context.Context) error {
	long := searchIndexStepLong(cmp.Or(s.searchIndexStepTimeout, SearchIndexStepTimeout))
	var step searchIndexStepStart
	var seconds float64
	err := s.Pool.QueryRow(ctx, longSearchIndexStepQuery, long.Seconds()).Scan(&step.pid, &step.began, &seconds)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("look for a compaction step that hangs: %w", err)
	}
	if told := s.longSearchIndexStep.Swap(&step); told == nil || told.pid != step.pid || !told.began.Equal(step.began) {
		slog.Warn(searchIndexStepLongLine, "pid", step.pid, "for", time.Duration(seconds*float64(time.Second)).Round(time.Second))
	}
	return nil
}

// runningSearchIndexStep leaves out the others that have the name and the lease of a step
// (SearchIndexStepApplicationName). A write-out is one of them, and its own statement_timeout could be a
// second cancel for the join in it. PostgreSQL shows only the first track_activity_query_size bytes of a
// query, so on a server with less than about 640 (the default is 1,024) no look finds a step.
var runningSearchIndexStep = `
	  from pg_locks step
	  join pg_stat_activity session on session.pid = step.pid
	 where ` + duty.LeaseHeldCondition("step", QuoteLiteral(searchIndexCompactionLease)) + `
	   and session.application_name = '` + SearchIndexStepApplicationName + `' and session.state = 'active'
	   and session.query like '%bm25_compact_step%'`

var longSearchIndexStepQuery = `
	select step.pid, session.query_start, extract(epoch from clock_timestamp() - session.query_start)::float8` + runningSearchIndexStep + `
	   and session.query_start < clock_timestamp() - make_interval(secs => $1::float8)`

var endSearchIndexStepQuery = `
	with cancel as materialized (select coalesce(bool_or(pg_cancel_backend(step.pid)), false) as sent` + runningSearchIndexStep + `
	   and session.query_start > clock_timestamp() - make_interval(secs => $1::float8)
	   and session.query not like '` + searchIndexShortStepMark + `%'
	   and ($2 or exists (select from pg_locks waiter
	                       where waiter.locktype = 'virtualxid' and not waiter.granted
	                         and waiter.virtualxid = step.virtualtransaction)))
	select case when sent then pg_advisory_xact_lock_shared($3, hashtext($4)) is not null else false end from cancel`

// EndSearchIndexStepWaitedFor cancels the running step, of whichever process, where another session
// waits for its transaction to end, as a concurrent build of an index of any table does. It answers
// whether it did, once that step has ended. Each process that joins segments calls it at each of its
// polls, because PostgreSQL goes on with the step of a process that has stopped or was killed.
//
// A step gets one cancel at most from these processes. pg_textsearch answers a cancel by giving back
// the pages that the join wrote, and a second cancel in the middle of that loses the rest of them to
// the index until a REINDEX. So one session at a time may cancel, under the lease
// search-index-compaction-end, which it keeps until the step has ended. The cancel and the wait for
// that end are one statement, so its session waits and keeps the lease also where ctx ends or this
// process is killed. The answer is then only that ctx has ended. It waits for the lease of the steps
// in shared mode, because a repack of search_items queues for that lease in this mode and then keeps
// it for its whole run: an exclusive wait behind it would last until the repack has ended, or until
// the wait's own limit, and would then fail although the step has ended.
//
// Nobody cancels a step that is older than searchIndexStepLastCancel, since its statement_timeout
// could be the second cancel. The time of that timeout also bounds the wait for the step's end, for a
// step that hangs: the wait began after the step, so the step is too old for a cancel once the wait
// gives up.
//
// A step that fails by itself, as at its lock timeout, cleans up in the same way, and nothing tells
// that from its work. A cancel that meets this clean-up ends it.
//
// A look that ends no step tells of one that hangs (tellOfLongSearchIndexStep).
func (s *Store) EndSearchIndexStepWaitedFor(ctx context.Context) (ended bool, err error) {
	if _, ended, err = s.endSearchIndexStep(ctx, false); ended || err != nil {
		return ended, err
	}
	return false, s.tellOfLongSearchIndexStep(ctx)
}

// EndSearchIndexStep is EndSearchIndexStepWaitedFor whether or not a session waits for the step, for
// an operator (envoy-dispatch end-search-index-step). It answers held false where another session
// keeps the lease of the cancels through all of its tries, and so has cancelled the step already.
func (s *Store) EndSearchIndexStep(ctx context.Context) (held, ended bool, err error) {
	for tries := 1; ; tries++ {
		held, ended, err = s.endSearchIndexStep(ctx, true)
		if held || err != nil || tries == searchIndexStepEndTries {
			return held, ended, err
		}
		if err := s.clk().Sleep(ctx, searchIndexStepEndPause); err != nil {
			return false, false, err
		}
	}
}

func (s *Store) endSearchIndexStep(ctx context.Context, whoeverWaits bool) (held, ended bool, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	limit := cmp.Or(s.searchIndexStepTimeout, SearchIndexStepTimeout)
	pooled, err := s.Pool.Acquire(ctx)
	if err != nil {
		return false, false, fmt.Errorf("take a connection for the look at a compaction step: %w", err)
	}
	defer poolguard.Hold(ctx)()
	defer ReleaseAsNew(ctx, pooled)
	tx, err := pooled.BeginTx(ctx, pgx.TxOptions{BeginQuery: "begin; " + searchIndexStepEndSession +
		"; " + StatementTimeoutSetting(searchIndexStepStatementTimeout(limit))})
	if err != nil {
		return false, false, fmt.Errorf("begin the look at a compaction step: %w", err)
	}
	outlived := false
	defer func() {
		if !outlived {
			_ = tx.Rollback(ctx)
		}
	}()
	held, err = duty.TryTransactionLease(ctx, tx, searchIndexStepEndLease)
	if err != nil || !held {
		return false, false, err
	}
	var cancelled bool
	answered := make(chan error, 1)
	go func() {
		answered <- tx.QueryRow(context.WithoutCancel(ctx), endSearchIndexStepQuery,
			searchIndexStepLastCancel(limit).Seconds(), whoeverWaits, advisorystore.LeaseNamespace, searchIndexCompactionLease).Scan(&cancelled)
	}()
	select {
	case err := <-answered:
		if err != nil {
			// Only the wait lasts long enough for the statement_timeout, and it begins with a cancel.
			cancelled = ReadCancellation(ctx, err) == TimedOut
			return true, cancelled, fmt.Errorf("cancel a compaction step and wait for its end: %w", err)
		}
		return true, cancelled, nil
	case <-ctx.Done():
		outlived = true
		go s.closeOnceAnswered(pooled.Hijack(), func() { <-answered })
		return true, false, ctx.Err()
	}
}

func (s *Store) closeOnceAnswered(conn *pgx.Conn, answered func()) {
	answered()
	closing, cancel := context.WithTimeout(context.Background(), s.lockTimeout())
	defer cancel()
	_ = conn.Close(closing)
}
