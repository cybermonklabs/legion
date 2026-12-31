package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/poolguard"
)

// SearchIndexStepTimeout is how long a step of the search index compaction (CompactSearchIndex) may
// work, its lock waits included. Its process cancels it then, and its join starts again from the
// beginning.
//
// A step holds a snapshot, and a concurrent index build of any table waits for every older snapshot:
// the small ones of a release for SmallIndexBuildBudget together, the job for owed indexes without a
// limit and the others for pgmigrate.IndexBuildLockTimeout, which is shorter than this limit. So a
// step is also cancelled where such a build waits for it (EndSearchIndexStepWaitedFor). The build
// then waits for the step's clean-up too, which gives back the pages that the step wrote. It grows
// with the amount written and not with this limit: 88 to 139 s for 10 GB.
//
// The limit is measured for a step that writes one segment, of at most 4,095 MB, which takes 2 to 9
// minutes. A step writes several where 8 segments of a level do not fit into one, so where an index
// has 8 of more than 512 MB (the fourth of its level counts). Beside the clean-up of such a step a
// write of search_items took up to 27 s of its 30 (RoleStatementTimeout). The search items worker
// makes that write, and takes fewer rows after one that was cut off.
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
// SearchIndexStepIdleTimeout for each gap between two statements. A transaction_timeout would hold for
// all of it, but would end a session inside a join too, and the pages that the join had written would
// be lost to the index until a REINDEX (searchIndexStepSession).
const SearchIndexStepTimeout = 15 * time.Minute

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

// SearchIndexStepIdleTimeout is how long a step's session may sit idle inside its transaction,
// between two of its statements, before PostgreSQL ends the session. A process that freezes there,
// or loses its network, would otherwise keep the lease of the steps, and no process could join. It
// covers those gaps alone: a session that joins, or waits for a lock, is not idle. A
// transaction_timeout would end a session inside a join too, and the pages that the join had
// written would be lost to the index until a REINDEX.
const SearchIndexStepIdleTimeout = 30 * time.Second

// SearchIndexStepApplicationName is the application_name of a step's transaction, and of nothing
// else. pg_stat_activity shows a running step by it, and the reads that wait for each open
// transaction that may write an event pass over a session that has it and the lease of the steps
// (textVersionsOpenWritersQuery), since a step writes no row.
const SearchIndexStepApplicationName = "dispatch-search-index-compaction"

const searchIndexCompactionLease = "search-index-compaction"

const searchIndexStepEndLease = "search-index-compaction-end"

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

// ErrSearchIndexStepCut is CompactSearchIndex's answer where the step lost a join it had begun: it
// had reached SearchIndexStepTimeout, or its SearchIndexStepLockTimeout ended it as it published.
// PostgreSQL does not say which lock wait it ended, so the time decides: a step that ended more
// than a quarter past its lock timeout had worked before it waited.
var ErrSearchIndexStepCut = errors.New("a search index compaction step was cut off and lost its join")

// ErrSearchIndexStepGaveWay is CompactSearchIndex's answer where the step was cancelled before its
// limit, because a session waited for it (EndSearchIndexStepWaitedFor) or by an operator. It joined
// nothing, and it says nothing of whether the join fits the limit.
var ErrSearchIndexStepGaveWay = errors.New("a search index compaction step was cancelled before its limit and joined nothing")

const (
	searchIndexStepLookLine     = "dispatch: looking whether the running step of the search index compaction has to end failed; the next look is due in seconds"
	searchIndexStepLongLine     = "dispatch: a step that joins segments of a search index still runs long after its time limit, so its clean-up may hang; until it ends no other step begins and every concurrent index build waits for it. pg_terminate_backend(pid) ends it, and the pages that it has not given back by then are lost to the index until a REINDEX"
	searchIndexStepOutlivedLine = "dispatch: a step that joins segments of a search index runs on past this process's stop; a worker process that runs looks after it"
)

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
// While the step works, the process looks every searchIndexStepLookInterval whether it has to end.
// Where ctx ends first, as it does when the process stops, the step runs on in PostgreSQL without
// the process, and its join can still stand: a cancel by a process that is gone the next moment would
// be one that no other process knows of (EndSearchIndexStepWaitedFor).
//
// A join that a step has published stands whatever becomes of its transaction. A step that is cut
// off answers the levels it left as well (ErrSearchIndexStepCut).
func (s *Store) CompactSearchIndex(ctx context.Context, index string) (step SearchIndexStep, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	limit := cmp.Or(s.searchIndexStepTimeout, SearchIndexStepTimeout)
	lockTimeout := cmp.Or(s.searchIndexStepLockTimeout, SearchIndexStepLockTimeout)
	idleTimeout := cmp.Or(s.searchIndexStepIdleTimeout, SearchIndexStepIdleTimeout)
	pooled, err := s.Pool.Acquire(ctx)
	if err != nil {
		return step, fmt.Errorf("take a connection for a compaction step of %s: %w", index, err)
	}
	defer poolguard.Hold(ctx)()
	tx, err := pooled.BeginTx(ctx, pgx.TxOptions{BeginQuery: "begin; set local application_name = " + QuoteLiteral(SearchIndexStepApplicationName) +
		"; " + searchIndexStepSession +
		"; " + StatementTimeoutSetting(searchIndexStepStatementTimeout(limit)) +
		"; set local " + idleTransactionSetting + " = " + strconv.FormatInt(AtLeastMilliseconds(idleTimeout), 10) +
		"; set local lock_timeout = " + strconv.FormatInt(AtLeastMilliseconds(lockTimeout), 10)})
	if err != nil {
		pooled.Release()
		return step, fmt.Errorf("begin a compaction step of %s: %w", index, err)
	}
	outlived := false
	defer func() {
		if !outlived {
			_ = tx.Rollback(ctx)
			pooled.Release()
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
	looking, stop := context.WithCancel(poolguard.ForConcurrentWorker(ctx))
	looked := make(chan bool, 1)
	go func() { looked <- s.lookAfterSearchIndexStep(looking, limit) }()
	started := time.Now()
	worked := make(chan searchIndexStepAnswer, 1)
	go func() {
		var answer searchIndexStepAnswer
		answer.err = tx.QueryRow(context.WithoutCancel(ctx), searchIndexStepQuery, index).Scan(&answer.ran, &answer.levels)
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

type searchIndexStepAnswer struct {
	ran    *bool
	levels []int32
	err    error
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

var runningSearchIndexStep = `
	  from pg_locks step
	  join pg_stat_activity session on session.pid = step.pid
	 where ` + duty.LeaseHeldCondition("step", QuoteLiteral(searchIndexCompactionLease)) + `
	   and session.application_name = '` + SearchIndexStepApplicationName + `' and session.state = 'active'`

var longSearchIndexStepQuery = `
	select step.pid, session.query_start, extract(epoch from clock_timestamp() - session.query_start)::float8` + runningSearchIndexStep + `
	   and session.query_start < clock_timestamp() - make_interval(secs => $1::float8)`

var endSearchIndexStepQuery = `
	with cancel as materialized (select coalesce(bool_or(pg_cancel_backend(step.pid)), false) as sent` + runningSearchIndexStep + `
	   and session.query_start > clock_timestamp() - make_interval(secs => $1::float8)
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
// it for its whole run: an exclusive wait behind it would last until the repack has ended.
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
	defer pooled.Release()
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
			searchIndexStepLastCancel(limit).Seconds(), whoeverWaits, duty.LeaseNamespace, searchIndexCompactionLease).Scan(&cancelled)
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
