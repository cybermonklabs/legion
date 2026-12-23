package pgmigrate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
)

// LockTimeout bounds every lock wait of every transactional migration a production runner applies,
// and of the runner's own statements: it is the zero Locking's Timeout (Locking), which the package
// functions Exec, ExecNonTransactional, Pin and PinSession run under. A non-transactional
// migration's concurrent index build or drop, and the drop of a build's leftover, wait under
// IndexBuildLockTimeout instead. A migration's statements take locks production's reads and
// writes queue behind - ALTER TABLE takes ACCESS EXCLUSIVE, which conflicts with a plain read -
// and Postgres waits for a lock without limit unless lock_timeout says otherwise, so a migration
// queued behind one long transaction (a psql session left idle in its transaction, a stuck job)
// holds every caller of that table queued behind its own request for as long as the holder lives.
// Five seconds is far longer than any of the services' own transactions holds a table, so an
// ordinary deploy never trips it, and short enough that a deploy stalled behind a stray holder
// fails, and is noticed, instead of being absorbed by every request queued behind it. Exec sets it
// on every migration it runs; a migration that needs another bound sets its own with SET LOCAL
// lock_timeout, which lasts until its statements have run. Exec then sets LockTimeout again (Pin)
// for the runner's own statements after them, such as its insert of the migration's version.
const LockTimeout = 5 * time.Second

// FirstLockTimeout bounds the runner's SHARE UPDATE EXCLUSIVE first lock on each existing table a
// transactional migration locks in a mode an autovacuum blocks (FirstLockTables), which
// Locking.Exec takes before the migration's own statements run, under its Locking's
// firstLockTimeout, min(Locking.Timeout, FirstLockTimeout): 2 s in production, shorter only under a
// test's shorter Timeout. Two seconds is longer than production's deadlock_timeout (1 s), so
// Postgres cancels a routine autovacuum that holds one of those tables, even when the migration's
// own statements set a 500 ms lock_timeout.
//
// Why the first lock is safe: SHARE UPDATE EXCLUSIVE conflicts with autovacuum's lock (and with
// VACUUM, ANALYZE, CREATE INDEX [CONCURRENTLY], some ALTER TABLE forms and another migration),
// never with ACCESS SHARE, ROW SHARE or ROW EXCLUSIVE, so a plain read or write never waits for
// the first lock and can never be in a deadlock cycle with it. Once it is held, no autovacuum holds
// up the migration's own statements, even under a lock_timeout shorter than deadlock_timeout, such
// as 0066's 500 ms: a routine autovacuum skips a table whose lock it cannot take at once
// (VACOPT_SKIP_LOCKED), and an anti-wraparound one, which waits for that lock instead, waits
// behind the first lock, and Postgres queues a stronger lock the runner then asks for on the table
// ahead of a waiter whose request conflicts with a lock the runner holds. The cost: while the
// migration runs, the first lock holds up Dispatch's own ANALYZE in
// internal/dispatch/graphcensus/backfill.go, a manual VACUUM or ANALYZE, and another session's DDL
// or index build on those tables. Postgres cancels none of those, nor an anti-wraparound
// autovacuum: the first lock waits for each FirstLockTimeout an attempt, whatever lock_timeout the
// migration sets for its own statements, and times out on one that outlasts it, as any wait does.
const FirstLockTimeout = 2 * time.Second

// IndexBuildLockTimeout bounds each lock wait of a non-transactional migration's concurrent index
// build or drop, and of the drop of the INVALID index an earlier build left
// (ExecNonTransactional): it is the zero Locking's IndexBuildTimeout. A concurrent build waits, as
// a ShareLock on a virtualxid, for every transaction in its database whose snapshot is older than
// its own, and a DROP INDEX CONCURRENTLY waits the same way for every transaction holding any lock
// on its table. Serving pods run search statements of up to 15 s all the time
// (searchStatementBound in internal/dispatch/api/search.go), and production records statements of
// up to 165.2 s (max_exec_time in pg_stat_statements), so the bound is five minutes, above both.
// It does not bound a transaction: one that runs several statements, or one of the serving
// process's loops whose transactions no statement_timeout bounds, can outlast it, and the build
// then gives up.
// It blocks no read or write: while it waits, a concurrent build or drop holds only SHARE
// UPDATE EXCLUSIVE on its table, which no plain read or write conflicts with, and the drop's last
// ACCESS EXCLUSIVE is on an index no session can use any more. The cost is that it holds SHARE
// UPDATE EXCLUSIVE longer, which holds up an autovacuum, an ANALYZE, another index build or DDL on
// that table, and that its caller waits as long. Each wait is bounded, not the attempt: a build
// waits more than once (for the table's writers, then for older snapshots), and an attempt that
// follows a timed-out one first drops its leftover. A build or drop that gives up on its first
// wait spends more than LockTimeoutRetryBudget in that one wait, so that attempt is the start's
// last, and the next start tries again (RetryLockTimeouts); a build or drop that succeeds spends
// none of the budget, however long it ran. The cut of a run's budget (ForRun, budgetCut) cancels
// only a wait that holds readers (cancelWaitQuery), so a concurrent build's wait for older
// snapshots is not cancelled once its attempt would take the run past the budget: the build still
// makes each of its remaining waits (for writers, for older snapshots, and the drop of a
// leftover), each up to IndexBuildLockTimeout. A runner whose release must not wait out a long
// build leaves that build to a session of its own that gives way to the release's migrations
// (Locking.GiveWayTo).
const IndexBuildLockTimeout = 5 * time.Minute

// MigrationStatementTimeout bounds each statement of a transactional migration a runner applies,
// and of the runner's own statements in that migration's transaction: Pin sets it
// transaction-local beside lock_timeout, and a migration that needs longer raises its own bound
// with SET LOCAL statement_timeout, which reviewers and the migration linter can see. A statement
// in the runner's transaction keeps its locks until that transaction ends, so this stops an
// unexpected long scan or rewrite from holding a table for an hour while leaving room for ordinary
// migrations on a busy database. A non-transactional concurrent build or drop gets no statement
// bound: it can run longer on a large table, and it holds no lock that stops ordinary writes.
const MigrationStatementTimeout = 5 * time.Minute

// IndexBuildMaintenanceWorkMem is the maintenance_work_mem a non-transactional migration's
// concurrent index build runs with (ExecNonTransactional), set for its session alone and given
// back after it. A build reads the server's setting otherwise, and production's Cloud SQL instance
// holds the default, 64 MB (dispatch://INFRA-6601/artifact/infra6601-meaning-plans-out-txt). An HNSW
// build keeps its graph in that memory: a graph past it goes on to insert each further vector into
// the index on disk, which pgvector warns "takes significantly more time". Each vector of 1,536
// dimensions is about 6.5 kB of graph, so 64 MB holds about 9,800 of them, and the per-kind meaning
// indexes of dispatch://INFRA-6601 hold 21,947 to 75,079 (production's counts on 2026-12-06). On
// PostgreSQL 18.6 with pgvector 0.8.7, a build over 75,000 random vectors of 1,536 dimensions with
// two parallel maintenance workers took 10 min 51 s at 64 MB and 2 min 56 s at 1 GB, and with
// none took 2 min 51 s at 1 GB.
// The build takes this or the session's own maintenance_work_mem, whichever is larger, so an
// operator's larger setting stands. It runs with no parallel maintenance worker: a parallel HNSW
// build asks the host for one dynamic shared memory segment of nearly the whole allotment
// (pgvector's HnswBeginParallel), and a container holds /dev/shm to 64 MB by default, so a server
// in one refused a 1 GB segment ("could not resize shared memory segment ... No space left on
// device", a review's probe on PostgreSQL 18.6 and pgvector 0.8.7), where a serial build keeps its
// graph in the backend's own memory and asks the host for nothing (cmd/dispatch-seed's
// hnswBuildSettings says the same). Serial cost nothing measurable: the 75,000-vector build above
// took 2 min 51 s serial and 2 min 56 s with two workers. The migration runner serializes its
// builds under its advisory lock; the post-boot search build has a separate key and may overlap.
const IndexBuildMaintenanceWorkMem = "1GB"

// indexBuildSettings sets a concurrent build's session to IndexBuildMaintenanceWorkMem ($1) or its
// own maintenance_work_mem, whichever is larger, to no parallel maintenance worker, to
// statement_timeout and, when available, transaction_timeout 0, and to client_min_messages error.
//
// A build of minutes outlasts a statement or transaction timeout a role or database default may
// give the session, leaving the index INVALID. lock_timeout still bounds each wait of the build
// (IndexBuildLockTimeout). transaction_timeout exists from PostgreSQL 17; PostgreSQL 16 has no
// such limit to clear or restore. Dispatch still requires PostgreSQL 17 for pg_textsearch.
//
// client_min_messages at error, so the build sends its client no NOTICE and no WARNING. Postgres
// sends each message it sends the client at once (send_message_to_frontend, elog.c), and learns
// there that the client has gone: the write fails, and the backend ends FATAL ("connection to
// client lost") at its next check for interrupts, which a bm25 build holds until its scan ends, so
// before the index is valid, and the index is left INVALID. The first write after the client
// closed its end is accepted, since the kernel queues it, so the loss takes a second message
// before the index is valid. The messages a build sends otherwise, each read with its source line
// (VERBOSITY verbose) on PostgreSQL 18.6:
//   - pg_textsearch 1.5.1, in a CREATE INDEX CONCURRENTLY: three NOTICEs as the build begins
//     (tp_build, src/access/build.c:1648, 1672 and 1675), and "BM25 index build completed" once
//     the statement's work has returned and the index is valid (tp_build_progress_end,
//     build.c:143). A build over 1,100,000 rows sent the same four: the NOTICE for a table of
//     1,000,000 rows or more built with no parallel worker (TP_WARN_NO_PARALLEL_TUPLES) comes only
//     where no CREATE INDEX tracks the build, as in a REINDEX, which also reports the completion
//     right after the serial scan (record_or_report_build_completion, build.c:187). It also sends a
//     WARNING for each row whose TID it cannot read.
//   - pgvector 0.8.7: one NOTICE when an HNSW graph outgrows maintenance_work_mem (hnswbuild.c).
//     Being one write, it does not end a build alone: three clients killed while their HNSW build
//     waited for a writer each left the index VALID.
//
// Two of eight clients killed while their bm25 build waited for a writer left the index INVALID,
// the backend logging "could not send data to client: Broken pipe"; with client_min_messages error
// the backend sends nothing until the build's own answer, after the index is valid. INFO, which
// Postgres sends whatever client_min_messages says, neither extension sends in a build, and
// Postgres sends no other message before a statement's end. So a build outlives its client's exit
// (ExecNonTransactionalOutlivingCancel). No reader loses a message: pgx drops a notice no OnNotice
// reads, and a WARNING still goes to the server's log as log_min_messages says.
const indexBuildSettings = `select set_config('maintenance_work_mem',
         case when pg_size_bytes(current_setting('maintenance_work_mem')) >= pg_size_bytes($1)
              then current_setting('maintenance_work_mem') else $1 end, false),
       set_config('max_parallel_maintenance_workers', '0', false),
       set_config('statement_timeout', '0', false),
       case when current_setting('transaction_timeout', true) is null then null
            else set_config('transaction_timeout', '0', false) end,
       set_config('client_min_messages', 'error', false)`

// indexBuildSettingNames are the settings indexBuildSettings may set, which ExecNonTransactional
// reads first and gives back on return when the server supports them.
var indexBuildSettingNames = []string{"maintenance_work_mem", "max_parallel_maintenance_workers", "statement_timeout", "transaction_timeout", "client_min_messages"}

// diagnosisCleanupTimeout bounds the rollback and the close that end a diagnosis's connection,
// which run together on a context of their own once the diagnosis is done: the diagnosis's own
// context may have run out, and the one left by taking its cancellation off (context.WithoutCancel
// keeps the values and drops the deadline) carries no bound at all, so a transport that has failed
// without saying so would hold the runner for as long as that transport takes to notice - while
// the runner is already reporting a failed migration and someone is waiting on that report. The
// rollback and the close are one round trip each on a connection already open, so a second is far
// longer than either needs. The timer starts when the cleanup does, so diagnoseHolders returns
// within LockTimeout and a second however slow the diagnosis itself was, unless the Locking's
// Deadline gives both bounds an end of its own (Locking.Deadline). Both bounds run on the
// Locking's Clock, so a test that holds the cleanup open moves its fake clock past this one rather
// than waiting it out.
const diagnosisCleanupTimeout = 1 * time.Second

// lockNotAvailable is the SQLSTATE Postgres cancels a statement with when its lock_timeout runs
// out.
const lockNotAvailable = "55P03"

// queryCanceled is the SQLSTATE Postgres cancels a statement with on a statement_timeout or a
// cancel signal. The lock watch's own cancel of a wait past its attempt's cut (budgetCut) ends the
// statement with it, as a statement_timeout does, and watchExec tells the two apart
// (isStatementTimeout).
const queryCanceled = "57014"

// Locking is the lock discipline a runner applies its migrations
// under: Timeout, the lock_timeout each lock wait of a transactional migration and of the runner's
// own statements runs under; IndexBuildTimeout, the lock_timeout each lock wait of a
// non-transactional migration's concurrent index build or drop, and of the drop of a build's
// leftover, runs under; RetryBudget, how much time timed-out attempts and pauses may spend before
// the runner stops trying and, for a run (ForRun), when the lock watch cuts a wait that holds
// readers; Deadline, the end the bounds of holder diagnosis and session settings restore take in
// place of their durations; Clock, which the runner's timers and budget use; WatchConn, where
// the watch and holder diagnosis take their connection; and GiveWayTo, the application whose
// sessions the watch cancels where one blocks the runner. Each package function that sets or reads
// the runner's lock_timeout is a method of Locking; its package-level counterpart runs the zero
// Locking: LockTimeout and IndexBuildLockTimeout, retried within LockTimeoutRetryBudget, with each
// bound at its own duration, on clock.Real(). A test can change those bounds or RetryBudget, set a
// Deadline, and use a clocktest.Fake: a watch on a fake the test never moves never reads or dials,
// and its cut never comes.
//
// A Timeout or an IndexBuildTimeout is zero, which is LockTimeout or IndexBuildLockTimeout, or else
// a whole number of milliseconds from 1 to 2147483647 (maxLockTimeout). Pin, PinSession, Exec and
// ExecNonTransactional refuse a Locking that holds any other with an error before they
// set or start anything, and never round it or lower it (timeoutRefusal), because Postgres takes
// lock_timeout in whole milliseconds, reads 0 as no bound at all and refuses one above
// 2147483647 ms, and so that the lock_timeout Postgres runs under is the bound a LockTimeoutError
// names. Written in whole milliseconds, as lock_timeout takes it, a bound
// under a millisecond would be 0, no bound on any lock wait at all, and one of 1.5 ms would have
// Postgres give up at 1 ms while its errors said 1.5ms. One above 2147483647 ms would fail only
// when Postgres refused it, after PinSession had already reset the session's search_path.
//
// A RetryBudget is zero, which is LockTimeoutRetryBudget, or else positive. RetryLockTimeouts,
// RetryVersionTableLockTimeouts and RetryTableLockTimeouts refuse a negative one with an error
// (errNegativeRetryBudget) before their first attempt, and so does BeforeStep, as Pin refuses a
// Timeout, rather than read it as a budget already spent, which would end the retries at the first
// timed-out attempt whatever the holder. budgetCut, which a run's Exec and ExecNonTransactional
// read, does not check it.
type Locking struct {
	// Timeout is the lock_timeout the runner sets for each transactional migration and for its own
	// statements: zero is LockTimeout, and otherwise it is a
	// whole number of milliseconds from 1 to 2147483647. Every other Timeout is refused, never
	// rounded or lowered, as the type's doc says.
	Timeout time.Duration
	// IndexBuildTimeout is the lock_timeout ExecNonTransactional sets for a concurrent index build
	// or drop and for the drop of a build's INVALID leftover: zero is IndexBuildLockTimeout, and
	// otherwise it is a whole number of milliseconds from 1 to 2147483647. Every other
	// IndexBuildTimeout is refused exactly as a Timeout is.
	IndexBuildTimeout time.Duration
	// RetryBudget is how much time RetryLockTimeouts, RetryVersionTableLockTimeouts and
	// RetryTableLockTimeouts may spend on a run's steps whose lock waits time out: each attempt
	// that ends in a lock timeout spends the time it took, the diagnosis of its holders included,
	// and each pause between attempts spends the time it took, on Clock, while an attempt that
	// succeeds spends none, however long it ran. ForRun shares one budget across every step of a
	// run; where ForRun was not called, each retry call spends a budget of its own. Zero is
	// LockTimeoutRetryBudget, and otherwise it is positive; a negative RetryBudget is refused, as
	// the type's doc says. A step is tried again only while what the budget has spent, plus the
	// next pause, fits within it, and a pause that wakes past the end of the budget ends the step
	// with its last error, so no later step of the run begins. Once an attempt would take the run
	// past the budget (its cut, budgetCut), the lock watch of Exec and ExecNonTransactional cancels
	// a wait of the runner's backend that holds readers (cancelWaitQuery) while it can read; every
	// other wait keeps its own bound.
	RetryBudget time.Duration
	// Deadline is the end that three bounds of the runner take in place of their durations: the
	// restore of the session's settings after ExecNonTransactional's statement and the rollback
	// and close that end a holder's diagnosis, each bounded by diagnosisCleanupTimeout, and the
	// diagnosis's reads, bounded by LockTimeout. Each is armed on Clock as
	// clock.Deadline.WithTimeout arms it: the zero value, production's, keeps each its own
	// duration; a moment, such as the one at which a test's waits give up, ends each there; and
	// no end arms none of them. Under the zero value, the restore after a migration statement that
	// succeeded has no bound at all (ExecNonTransactional, not a build that outlives its context).
	// No other bound of the runner reads it.
	Deadline clock.Deadline
	// Clock is what the runner's timers run on, and what the time the budget spends is read on;
	// nil is clock.Real().
	Clock clock.Clock
	// WatchConn, where it is set, opens the connection the lock watch reads on (watch) and the one
	// a holder's diagnosis reads on after a timed-out wait (diagnoseHolders), in place of the
	// connection each dials otherwise from the watched connection's configuration, signed in by
	// the call's signIn, which is then not read. It answers that connection and release, nil where
	// nothing is to be given back, which the watch or the diagnosis calls once it has closed the
	// connection. A caller that counts its connections gives one of those it counts here, as
	// store.Store.BuildSearchIndexes gives one of its shared pool. Its error is a failed reading,
	// which the watch records as it records a failed dial (LockTimeoutError's WatchErr) and tries
	// again at its next reading; the statement watched never waits for it and never fails by it
	// (TestAWatchConnIsWhereTheLockWatchReads).
	WatchConn func(ctx context.Context) (conn *pgx.Conn, release func(), err error)
	// GiveWayTo is the application_name of the sessions the lock watch cancels where one blocks a
	// relation lock the runner waits for; "" cancels none, as cipherd's runner does. Under it each
	// reading of the watch (watch), from its first tick, before the attempt's cut and from it, is
	// one statement (giveWayColumn) that, where the runner's backend waits for a lock of locktype
	// relation, its first lock among them, calls pg_cancel_backend on each session of the current
	// database that pg_blocking_pids names and whose application_name is GiveWayTo, whether it
	// builds an index or drops one, and the watch logs each such session once at WARN with the
	// migration, the index, the table, its pid and the mode waited for. A wait of any other
	// locktype cancels nobody. The watch signs in as the runner does, so the runner's login must
	// be that session's role or a member of pg_signal_backend: where it may not cancel, Postgres
	// refuses the reading, which the watch records as its error, and the wait keeps its own bound.
	// Under it too, a marked build's or drop's deadlock with a session of GiveWayTo, or with one
	// that has ended, comes back as a *GiveWayDeadlockError, which RetryLockTimeouts tries again.
	// Only the session that runs a runner's background builds and drops may carry it, never a
	// pooled one: the watch cancels whatever such a session runs.
	GiveWayTo string
	// firstLockMode is the mode Exec's first lock takes, as LOCK TABLE's IN … MODE clause writes
	// it; empty is share update exclusive, production's (FirstLockTimeout says why). A test sets
	// one that conflicts with a plain write, as the control of the rule that no plain write waits
	// for the first lock (TestAUserWriteIsNeverCancelledByTheFirstLock).
	firstLockMode string
	// watchOptions are what a test gives each lock watch that the Locking starts (watchExec), such
	// as withRewrittenReadings; production sets none.
	watchOptions []watchOption
	// run is the state every copy of a run's Locking shares (ForRun): what the run has spent of
	// its RetryBudget, and the cut of the attempt or step it makes now. It is nil where ForRun
	// was not called: each RetryLockTimeouts, RetryVersionTableLockTimeouts or
	// RetryTableLockTimeouts call then spends a budget of its own, and no cut ends a lock wait of
	// Exec or ExecNonTransactional.
	run *runBudget
}

// runBudget is one migration run's retry budget as every copy of its Locking sees it (ForRun):
// Dispatch's store and the broker's store pass their run's Locking by value, so the state is
// held behind a pointer, and what one step spends, a later step reads. A retry call of a Locking
// with no run keeps one of its own (retryLockTimeouts). A run's steps run one after another, on
// one goroutine at a time, and the lock watch gets the cut as a value (watchExec), so the state
// needs no lock.
type runBudget struct {
	// spent is what the run has spent of its budget, on the Locking's Clock: the time of each
	// attempt that ended in a lock timeout, from its start to the end of the diagnosis of its
	// holders, and the time of each pause between attempts.
	spent time.Duration
	// cut is when the attempt the run makes now, or the step no retry begins whose cut BeforeStep
	// last set, would take the run past its budget: when it began plus what was left of the budget
	// then (begin). ForRun sets it to the run's start plus the whole budget.
	cut time.Time
}

// begin records that an attempt, or a step no retry begins, began at now: its cut is now plus what
// is left of budget.
func (r *runBudget) begin(now time.Time, budget time.Duration) {
	r.cut = now.Add(budget - r.spent)
}

// spend adds d to what the run has spent, and answers the sum.
func (r *runBudget) spend(d time.Duration) time.Duration {
	r.spent += d
	return r.spent
}

// maxLockTimeout is the largest Timeout or IndexBuildTimeout a Locking takes, 2147483647 ms.
// Postgres keeps lock_timeout as an int of milliseconds whose largest value is INT_MAX, and
// refuses a larger one with SQLSTATE 22023 when it is set. That refusal would come only at the
// set_config of Pin, PinSession or ExecNonTransactional, after PinSession had already reset the
// session's session_authorization, role and search_path (resetSettings), so timeoutRefusal
// refuses a larger bound first, before anything is sent.
const maxLockTimeout = math.MaxInt32 * time.Millisecond

// errUnpinnableTimeout is what a Locking whose Timeout or IndexBuildTimeout Postgres cannot take as
// lock_timeout is refused with (timeoutRefusal), so the package's tests tell that refusal from a
// failure of the database.
var errUnpinnableTimeout = fmt.Errorf("a Locking's Timeout and IndexBuildTimeout are each zero, for LockTimeout and IndexBuildLockTimeout, or a whole number of milliseconds, at least one and at most %d", maxLockTimeout.Milliseconds())

// timeoutRefusal is why Postgres cannot take l's Timeout or l's IndexBuildTimeout as lock_timeout,
// nil where it can take both: each is zero, which is LockTimeout or IndexBuildLockTimeout, or a
// whole number of milliseconds from 1 to 2147483647 (maxLockTimeout). Every entry point that reads
// either (Pin, PinSession, Exec through Pin and ExecNonTransactional) returns it first,
// before it sends a statement, begins a transaction, reads a setting or starts a watch, so a
// Locking with one bound Postgres cannot take is refused whichever bound the call would use. None
// of them rounds a bound instead: rounded down, a bound under a millisecond is 0, which Postgres
// reads as no bound at all, and a bound rounded either way would have Postgres wait under another
// bound than the one a LockTimeoutError names. None of them lowers a bound
// above 2147483647 ms to it either, for that same reason.
func (l Locking) timeoutRefusal() error {
	name, refused := "Timeout", l.Timeout
	switch {
	case !pinnable(l.Timeout):
	case !pinnable(l.IndexBuildTimeout):
		name, refused = "IndexBuildTimeout", l.IndexBuildTimeout
	default:
		return nil
	}
	return fmt.Errorf("%w; its %s is %v: Postgres takes lock_timeout in whole milliseconds, reads 0 as no bound at all and refuses one above %d ms", errUnpinnableTimeout, name, refused, maxLockTimeout.Milliseconds())
}

// pinnable reports whether a Locking takes d as a Timeout or an IndexBuildTimeout: zero, for the
// package's default, or a whole number of milliseconds from 1 to 2147483647 (maxLockTimeout),
// which Postgres takes as lock_timeout exactly.
func pinnable(d time.Duration) bool {
	return d == 0 || (d > 0 && d <= maxLockTimeout && d%time.Millisecond == 0)
}

// timeout is l's Timeout, LockTimeout where it is zero.
func (l Locking) timeout() time.Duration { return cmp.Or(l.Timeout, LockTimeout) }

// clock is l's Clock, clock.Real() where it is nil.
func (l Locking) clock() clock.Clock { return cmp.Or[clock.Clock](l.Clock, clock.Real()) }

// timeoutSetting is l's timeout as lock_timeout takes it, 5000ms for the zero Locking. It is
// exact for each Timeout that timeoutRefusal takes, a whole number of milliseconds from 1 to
// 2147483647, and Postgres takes each such setting.
func (l Locking) timeoutSetting() string {
	return millisecondsSetting(l.timeout())
}

// indexBuildTimeout is l's IndexBuildTimeout, IndexBuildLockTimeout where it is zero: the
// lock_timeout of a concurrent index build or drop and of the drop of a build's leftover
// (ExecNonTransactional).
func (l Locking) indexBuildTimeout() time.Duration {
	return cmp.Or(l.IndexBuildTimeout, IndexBuildLockTimeout)
}

// indexBuildTimeoutSetting is l's indexBuildTimeout as lock_timeout takes it, 300000ms for the zero
// Locking. It is exact for each IndexBuildTimeout that timeoutRefusal takes.
func (l Locking) indexBuildTimeoutSetting() string {
	return millisecondsSetting(l.indexBuildTimeout())
}

// firstLockTimeout is the lock_timeout Locking.Exec sets for its first lock (FirstLockTimeout says
// why): min(l.timeout(), FirstLockTimeout), so a test's shorter Locking.Timeout shortens it.
func (l Locking) firstLockTimeout() time.Duration { return min(l.timeout(), FirstLockTimeout) }

// firstLockTimeoutSetting is l's firstLockTimeout as lock_timeout takes it, 2000ms for the zero
// Locking.
func (l Locking) firstLockTimeoutSetting() string {
	return millisecondsSetting(l.firstLockTimeout())
}

// millisecondsSetting is d as a setting in milliseconds takes it, such as 5000ms: exact for a
// whole number of milliseconds, which is what timeoutRefusal takes for a Timeout.
func millisecondsSetting(d time.Duration) string {
	return strconv.FormatInt(d.Milliseconds(), 10) + "ms"
}

// setting is a run-time parameter and the value given to it.
type setting struct{ name, value string }

// textSettings are the settings under which Postgres reads a text as libpg_query and this
// package's scanner read it. libpg_query reads with standard_conforming_strings on,
// backslash_quote at its default and UTF-8 text, and offers no way to change any of them. The
// scanner (scanSQL) reads with standard_conforming_strings on. Each setting below changes, when
// it differs, how Postgres reads the same bytes:
//
//   - standard_conforming_strings on: off, a backslash in a plain '…' literal escapes the quote
//     after it, so the literal runs on to the next quote, and a text the parser reads as one
//     statement can hold a second statement for the server;
//   - backslash_quote safe_encoding, the default: off, Postgres refuses the \' of an E'…' literal
//     (SQLSTATE 22P06), which the parser reads as an escaped quote;
//   - client_encoding UTF8: Postgres converts a text's bytes from the client encoding before it
//     scans them, and the parser reads the text as UTF-8, as pgx sends it. In SJIS, the last byte
//     of a UTF-8 character and a backslash after it can be one character, so that backslash
//     escapes nothing.
//
// Postgres's scanner (scan.l) takes no other setting: escape_string_warning only warns. Exec and
// ExecNonTransactional set the three before the text runs, transaction-local or for the
// session, so each applies whatever a session SET left on a pooled connection, a connection option
// or a database default says. Each site takes them from this list, so the sites cannot drift.
var textSettings = []setting{
	{"standard_conforming_strings", "on"},
	{"backslash_quote", "safe_encoding"},
	{"client_encoding", "UTF8"},
}

// withTextSettings is settings followed by textSettings, in a slice of its own.
func withTextSettings(settings ...setting) []setting {
	return append(settings, textSettings...)
}

// resetSettings are the settings by which Postgres resolves a name that a migration writes
// without its schema. search_path lists the schemas a lookup searches, and its default, "$user",
// public, starts with the schema named for the session user, which session_authorization sets.
// role sets the current user, whose privileges decide which of those schemas a lookup can use.
// A migration's text can change each of them with no SET of its own: stored code can
// call set_config(name, value, false) in a column default, a check constraint, a domain's check
// or default, a view's query, a rule and more places that the catalog holds, and the runner
// applies the next migration on the same pooled connection. On PostgreSQL 18.6 a column default
// that called set_config put a schema first in the search_path, and the next migration's added
// column took a domain of that schema in place of the enum the migration meant, and Postgres
// rewrote the table. Pin sets each of them, transaction-local, and PinSession for the
// session, to the value that RESET gives it: the value of a connection option, the role's
// default or the database's default, and never of a session SET.
// So a migration resolves its names as it would on a new connection, whatever an earlier
// migration did to the session. SET … TO DEFAULT gives each its value inside the server, so no value is
// written into the text, and pg_settings, where a select could read the values, does not list
// session_authorization or role. session_authorization comes first: setting it makes the session
// user the current user and ends a SET ROLE, and role and "$user" both depend on it. Each site
// takes them from this list, so the sites cannot drift.
var resetSettings = []string{"session_authorization", "role", "search_path"}

// resetLocal and resetSession are texts that set each of resetSettings, in the list's order, to
// the value that RESET gives it: resetLocal for the current transaction alone, and resetSession
// for the session. Each text holds one statement per setting. pgx sends a text with no argument
// through the simple protocol, which runs every statement of the text.
var resetLocal, resetSession = resetText("set local"), resetText("set")

// resetText is the text that runs set (SET or SET LOCAL) for each of resetSettings with the
// value DEFAULT.
func resetText(set string) string {
	var text strings.Builder
	for _, name := range resetSettings {
		fmt.Fprintf(&text, "%s %s to default;", set, name)
	}
	return text.String()
}

// pinSettings are the settings PinSession gives with set_config once resetSettings have their
// reset values: lock_timeout at l's Timeout, then the text settings. ExecNonTransactional reads
// each one's value before it pins the session and gives it back on return. They leave
// statement_timeout unchanged; Pin builds its own list, which adds statement_timeout for the
// transaction alone.
func (l Locking) pinSettings() []setting {
	return withTextSettings(setting{"lock_timeout", l.timeoutSetting()})
}

// setConfig is a select that gives each of settings its value with set_config, for the current
// transaction alone when local is true and for the session when it is false, and the select's
// arguments. Each name and value is a parameter, so no value is written into the text.
func setConfig(local bool, settings []setting) (string, []any) {
	var query strings.Builder
	query.WriteString("select ")
	args := make([]any, 0, 2*len(settings))
	for i, s := range settings {
		if i > 0 {
			query.WriteString(", ")
		}
		fmt.Fprintf(&query, "set_config($%d, $%d, %t)", 2*i+1, 2*i+2, local)
		args = append(args, s.name, s.value)
	}
	return query.String(), args
}

// currentSettings reads the session's values in order for a later restore. transaction_timeout
// alone is optional: PostgreSQL 16 does not have it. Every other unknown name is still an error.
func currentSettings(ctx context.Context, conn *pgx.Conn, names []string) ([]setting, error) {
	reads := make([]string, len(names))
	args := make([]any, len(names))
	current := make([]setting, len(names))
	destinations := make([]any, len(names))
	var transactionTimeout *string
	for i, name := range names {
		current[i].name = name
		if name == "transaction_timeout" {
			reads[i] = fmt.Sprintf("current_setting($%d, true)", i+1)
			destinations[i] = &transactionTimeout
		} else {
			reads[i] = fmt.Sprintf("current_setting($%d)", i+1)
			destinations[i] = &current[i].value
		}
		args[i] = name
	}
	if err := conn.QueryRow(ctx, "select "+strings.Join(reads, ", "), args...).Scan(destinations...); err != nil {
		return nil, err
	}
	available := current[:0]
	for _, s := range current {
		if s.name == "transaction_timeout" {
			if transactionTimeout == nil {
				continue
			}
			s.value = *transactionTimeout
		}
		available = append(available, s)
	}
	return available, nil
}

// LockTimeoutRetryPause is the first pause between the attempts of a step whose lock wait timed
// out (RetryLockTimeouts), on its Locking's Clock, holding nothing: the attempt's transaction has
// rolled back, so the reads and writes that queued behind the migration's lock request run. The
// pause doubles after each timed-out attempt up to LockTimeoutRetryPauseMax: 2 s after the first
// attempt, 4 s after the second, 8 s after the third and 10 s after each one after it. The cap
// keeps the attempts frequent: uncapped, the pauses would reach 64 s within LockTimeoutRetryBudget,
// and a lull between the holders could come and go with no attempt in it, where capped, the
// budget's three minutes hold fourteen attempts that each wait 5 s and twenty that each give up
// at once (lock_test.go's TestARetryThatAlwaysTimesOutMakesTheAttemptsItsBudgetHolds). A holder
// that ends within a pause, or soon after, lets the next attempt through; holders that outlive
// every attempt fail the start. Each lock wait is bounded by its lock_timeout — the Locking's
// Timeout (LockTimeout in production), FirstLockTimeout for the first lock, a migration's own
// SET LOCAL lock_timeout, or IndexBuildTimeout (IndexBuildLockTimeout in production) for a
// concurrent build or drop or the drop of a build's leftover — not the whole attempt: a read of a
// table that an earlier statement in the transaction already locked ACCESS EXCLUSIVE waits through
// the later statements' lock waits, their execution and the commit or rollback too.
const (
	LockTimeoutRetryPause    = 2 * time.Second
	LockTimeoutRetryPauseMax = 10 * time.Second
)

// LockTimeoutRetryBudget is how much time the zero Locking's RetryLockTimeouts,
// RetryVersionTableLockTimeouts and RetryTableLockTimeouts may spend on the steps of one migration
// run whose lock waits time out (Locking's RetryBudget, shared across the run through
// Locking.ForRun): 3 min. Each attempt that ends in a lock timeout spends the time it took, the
// diagnosis of its holders included, and each pause between attempts spends its own; an attempt
// that succeeds spends none, a concurrent index build's whole run included, so a migration's own
// run time spends none of it unless its attempt times out. After a timed-out attempt the runner
// tries the step again only while what the run has spent, plus the pause, fits within the budget,
// whatever the attempt's number, and it reads the budget again once the pause has run: a pause that
// wakes past the end of the budget ends the step with its last error and starts no further attempt,
// while a next attempt due exactly at the budget still runs. Once the budget is spent, the step's
// error ends the start, no later step begins, and the next start, or the next roll, goes on from
// that step. Within an attempt, from its cut on (when it began plus what was left of the budget
// then, budgetCut) and while the watch can read, the lock watch cancels only a wait of the runner's
// backend that holds readers (cancelWaitQuery states the rule and its bound, and the build case
// that keeps its own waits up to IndexBuildLockTimeout). Each lock wait is bounded by its
// lock_timeout, not the attempt: a read of a table that an earlier statement in the transaction
// locked waits through the later statements' lock waits, their execution and the commit or rollback
// too; and the runner applies its migrations before the server listens, so meanwhile the pod is not
// Ready and the release before it serves every request. What the runner waits for is a lull in the
// holders: reads that follow one another with no gap time out each of the migration's short waits,
// and minutes of attempts outlast such a run of reads.
//
// So the budget bounds the time a start spends in attempts that time out and in the pauses
// between them, not the start: a start also takes its migrations' successful attempts, however
// long they run, and the attempt running when the budget runs out overruns it. Where that
// attempt's wait holds readers, the watch cuts it within deadlineInterval of the cut, or, under
// Locking.GiveWayTo, of the end of a reading before the cut that the cut finds in flight, at most
// deadlineCancelTimeout past the cut, and the package's own steps after that take at most
// deadlineCleanup (8 s), once a cutting reading sends its query: each cutting reading before the
// one that cancels adds its own bound and the next tick's interval. Where its waits hold none, it
// keeps each wait up to its own bound (its lock_timeout, or IndexBuildLockTimeout for a concurrent
// build or drop), and the diagnosis after it follows (LockTimeout and diagnosisCleanupTimeout,
// 6 s). In both cases the rollback of the attempt's transaction comes on top, and in Dispatch the
// advisory key's release. The deploy's Pulumi apply waits for the Deployment's roll up to its
// progress deadline of 600 s (Kubernetes's default progressDeadlineSeconds, which Dispatch's
// Deployment in packages/envoy/infra/gcp/dispatch_kube.go keeps): a release whose migrations run
// long must fit that deadline itself, since the runner does not enforce it.
const LockTimeoutRetryBudget = 3 * time.Minute

// deadlineCancelTimeout bounds each of the lock watch's readings from an attempt's cut on
// (budgetCut, cancelWaitQuery), the dial of the watch's connection included where it has none
// yet, and the query of each reading under Locking.GiveWayTo before the cut, on the wall clock, as
// the watch's close is (watchCloseTimeout). A reading that cannot be had then must not hold the
// start, the first cutting reading, which under Locking.GiveWayTo waits for a reading before the
// cut, or the watch's stop any longer; a second is far longer than one round trip on a connection
// open to the database.
const deadlineCancelTimeout = 1 * time.Second

// deadlineInterval is how often, at most, the lock watch reads from an attempt's cut on: every
// min(watchInterval, deadlineInterval), 100 ms where the wait's own interval is longer. A
// reader-holding wait that begins after the cut — such as a second statement's wait in a
// transaction that already holds ACCESS EXCLUSIVE — is then seen, and cancelled, within one such
// interval of its start.
const deadlineInterval = 100 * time.Millisecond

// deadlineCleanup is the sum of this package's bounds on the path from an attempt's cut to the
// failed attempt's return from its retry: the reading that cancels the wait
// (deadlineCancelTimeout, 1 s), the close of the watch's connection (watchCloseTimeout, 1 s) and
// the holders' diagnosis after the attempt has returned (LockTimeout, 5 s, and
// diagnosisCleanupTimeout, 1 s), 8 s in all. A reading the watch takes once a reading's row has
// said the backend was signalled, while the runner's statement has yet to return, ends at the
// watch's stop (watch.run), so the stop waits out no second reading. The rollback of the
// attempt's transaction comes on top: one round trip on the attempt's open connection, of a
// transaction the cancel has already aborted, which no constant of this package bounds, since the
// transaction is the caller's. A failed concurrent build or drop has no transaction:
// ExecNonTransactional gives its session's settings back within diagnosisCleanupTimeout more.
// Dispatch then closes its connection under a bound of its own; the broker keeps its connection
// until the migration run ends.
const deadlineCleanup = deadlineCancelTimeout + watchCloseTimeout + LockTimeout + diagnosisCleanupTimeout

// errNegativeRetryBudget is what RetryLockTimeouts, RetryVersionTableLockTimeouts and
// RetryTableLockTimeouts, before their first attempt, and BeforeStep refuse a Locking whose
// RetryBudget is negative with (retryBudgetRefusal), so the package's tests tell that refusal from
// an attempt's failure.
var errNegativeRetryBudget = errors.New("a Locking's RetryBudget is zero, for LockTimeoutRetryBudget, or positive")

func (l Locking) retryBudgetRefusal(what, name string) error {
	if l.RetryBudget < 0 {
		return fmt.Errorf("%s %s: %w; its RetryBudget is %v", what, name, errNegativeRetryBudget, l.RetryBudget)
	}
	return nil
}

// BeforeStep is what a runner calls before it begins a step of its run, what name, that no retry
// begins for it, such as a broker transaction applying a batch of pending migrations. Where l is a
// run's (ForRun), it sets that step's cut: now plus what is left of the run's budget, from which
// the lock watch of an Exec or ExecNonTransactional in the step cancels a wait that holds readers
// (budgetCut). Without it the step would run under the cut of the run's last attempt, which can
// lie minutes behind: an attempt that succeeds after a long wait spends nothing, but its cut stays
// where the attempt began. Where l's RetryBudget is negative, it returns errNegativeRetryBudget,
// whether or not l is a run's; otherwise it returns nil.
func (l Locking) BeforeStep(what, name string) error {
	if err := l.retryBudgetRefusal(what, name); err != nil {
		return err
	}
	if l.run != nil {
		l.run.begin(l.clock().Now(), l.retryBudget())
	}
	return nil
}

// retryBudget is l's RetryBudget, LockTimeoutRetryBudget where it is zero.
func (l Locking) retryBudget() time.Duration { return cmp.Or(l.RetryBudget, LockTimeoutRetryBudget) }

// ForRun returns a copy of l that holds the state of one migration run, which every copy of it
// shares: what the run has spent of l's retryBudget (3 min in production) across every step of the
// run (RetryVersionTableLockTimeouts, RetryTableLockTimeouts and each RetryLockTimeouts), rather
// than a budget for each step, and the cut of the attempt or step the run makes now, which its Exec
// and ExecNonTransactional run under (budgetCut; BeforeStep sets it for a step no retry begins). A
// runner starts its run with it before its first step and calls each step's retry, BeforeStep, Exec
// and ExecNonTransactional on the copy or on copies of it. Only the attempts that end in a lock
// timeout, with their diagnoses, and the pauses between attempts spend the budget; an attempt that
// succeeds spends none, however long it ran. So a run whose steps meet holders shares one budget
// across them all: no attempt starts once what the run has spent, plus the pause before it, would
// pass the budget, or once that pause has woken past its end; the step then returns its last error,
// the start fails, no later step begins, and the next start goes on from that step. Within an
// attempt, from its cut on (when it began plus what was left of the budget then) and while the
// watch can read, the lock watch of an Exec or ExecNonTransactional on the copy cancels only a wait
// of the runner's backend that holds readers (cancelWaitQuery states the rule, its bound, and the
// build case), and the attempt fails with a *LockTimeoutError whose RunDeadline is true. A Locking
// without ForRun spends a budget of its own on each retry call, and no cut ends its lock waits.
func (l Locking) ForRun() Locking {
	l.run = &runBudget{cut: l.clock().Now().Add(l.retryBudget())}
	return l
}

// budgetCut is the cut of the attempt or step l's run makes now, on l's Clock (ForRun,
// runBudget.begin): when it began plus what was left of the run's budget then, from which the
// lock watch cancels a wait that holds readers. ok is false where ForRun was not called, and then
// no cut ends a lock wait.
func (l Locking) budgetCut() (cut time.Time, ok bool) {
	if l.run == nil {
		return time.Time{}, false
	}
	return l.run.cut, true
}

// RetryLockTimeouts is the zero Locking's RetryLockTimeouts, production's: it pauses on the wall
// clock.
func RetryLockTimeouts(ctx context.Context, migration string, attempt func(context.Context) error) error {
	return Locking{}.RetryLockTimeouts(ctx, migration, attempt)
}

// RetryLockTimeouts runs attempt, which applies the migration named migration, until it succeeds,
// fails with anything but a *LockTimeoutError or a *GiveWayDeadlockError (Locking.GiveWayTo), which
// it tries again as it does a lock timeout, or has timed out with what its budget has spent,
// plus the next pause, past l's RetryBudget (LockTimeoutRetryBudget in production), or with a
// pause that woke past it, whatever the attempt's number. The budget is l's run's (ForRun), or one
// of this call's own where ForRun was not called, and only the attempts that time out, with their
// diagnoses, and the pauses spend it, on l's Clock. It makes the first attempt whatever the budget:
// a run whose budget is spent past its end has already ended at the step that spent it. Once each
// attempt returns, it runs the diagnosis of the holders that the attempt's *LockTimeoutError holds
// (DiagnoseLockTimeout). Dispatch has released its attempt's connection and session key by then;
// the broker keeps its acquired connection and, on a mixed run, its session key until the run ends.
// It logs each timed-out attempt at WARN with its number, what the
// budget has spent, the budget and its error, which names the lock, the sessions holding it and
// their diagnoses (LockTimeoutError), and pauses on l's Clock before the next, doubling from
// LockTimeoutRetryPause up to LockTimeoutRetryPauseMax (2 s, 4 s, 8 s, then 10 s). The last
// attempt's error comes back, wrapped with the number of attempts, so errors.As still finds the
// *LockTimeoutError. A Locking whose RetryBudget is negative is refused before the first attempt.
// A runner that applies every migration in one transaction cannot use it: rolling back an attempt
// there would roll back the earlier migrations too, and retrying inside it would hold their locks
// across the pause.
func (l Locking) RetryLockTimeouts(ctx context.Context, migration string, attempt func(context.Context) error) error {
	return l.retryLockTimeouts(ctx, "a migration", "migration", migration, func(err error) bool {
		var lockTimeout *LockTimeoutError
		var deadlock *GiveWayDeadlockError
		return errors.As(err, &lockTimeout) || errors.As(err, &deadlock)
	}, attempt)
}

// RetryVersionTableLockTimeouts is the zero Locking's RetryVersionTableLockTimeouts,
// production's: it pauses on the wall clock.
func RetryVersionTableLockTimeouts(ctx context.Context, table string, attempt func(context.Context) error) error {
	return Locking{}.RetryVersionTableLockTimeouts(ctx, table, attempt)
}

// RetryVersionTableLockTimeouts runs attempt, which readies a runner's version table table in a
// transaction of its own (the one-time ALTER TABLE that adds the identity columns, and the reads
// around it), as RetryLockTimeouts runs a migration: again after the same pauses on l's Clock,
// while it fails with a lock timeout (SQLSTATE 55P03) and what its budget has spent, plus the
// next pause, fits within l's RetryBudget, and no pause has woken past it. A boot that starts
// while a pg_dump holds a lock on the table then waits the holder out, within the same budget a
// migration has, rather than fail on its first wait. The last attempt's error comes back, wrapped
// with the number of attempts, so a timeout that persists still reads as one and not as a
// refusal.
func (l Locking) RetryVersionTableLockTimeouts(ctx context.Context, table string, attempt func(context.Context) error) error {
	return l.retryLockTimeouts(ctx, "a runner's step on its version table", "table", table, lockTimedOut, attempt)
}

// RetryTableLockTimeouts runs attempt, a runner's statement on table outside any migration and
// outside a transaction, such as a vacuum, as RetryVersionTableLockTimeouts runs a step on the
// version table: again after the same pauses, while it fails with a lock timeout and the run's
// retry budget holds. what names the statement in its log lines.
func (l Locking) RetryTableLockTimeouts(ctx context.Context, what, table string, attempt func(context.Context) error) error {
	return l.retryLockTimeouts(ctx, what, "table", table, lockTimedOut, attempt)
}

// lockTimedOut says whether err is a lock timeout: a *LockTimeoutError, or SQLSTATE 55P03 as
// Postgres cancels a statement whose lock wait outlasted lock_timeout.
func lockTimedOut(err error) bool {
	var lockTimeout *LockTimeoutError
	var pgErr *pgconn.PgError
	return errors.As(err, &lockTimeout) || errors.As(err, &pgErr) && pgErr.Code == lockNotAvailable
}

// retryLockTimeouts is RetryLockTimeouts' loop for what, named name under the log key key, retried
// while timedOut says its error is a lock timeout. Its budget is l's run's (ForRun), shared with
// every other step of the run, or one of its own where ForRun was not called, and it spends it on
// l's Clock, the clock its pause runs on: each attempt that timedOut says timed out spends the
// time from its start to the end of its diagnosis, and each pause spends the time it took. An
// attempt that succeeds, or fails with anything else, spends nothing. On the wall clock the time
// each timed-out attempt took counts; on a clocktest.Fake only the test's moves count, so a test
// moves the fake past each pause once it is armed rather than waiting it out, and the attempts'
// own real time spends none of the budget. It gives up once what the budget has spent, plus the
// next pause, would pass the budget, whatever the attempt's number (triesAgain); a next attempt
// due exactly at the budget still runs. It reads the budget again once each pause has run, the
// pause's own time charged: a pause that woke past the end of the budget ends the step with its
// last error and starts no further attempt, so the caller's start fails there and no later step
// of the run begins. Each attempt begins by setting its cut (runBudget.begin): when it began plus
// what was left of the budget then, from which the lock watch of a run's Exec or
// ExecNonTransactional cancels a wait that holds readers. An attempt that its cut ended
// (LockTimeoutError.RunDeadline) took the run to its budget or past it, so it is always the last.
//
// ForRun starts the run with none of its budget spent, and a run whose budget is spent past its
// end has already ended at the step that spent it, so each step that begins makes its first
// attempt. A negative RetryBudget is refused before the first attempt (retryBudgetRefusal).
//
// After each attempt it runs the diagnosis that the attempt's *LockTimeoutError holds
// (DiagnoseLockTimeout), before the WARN that prints it. Dispatch's attempt has returned its
// pooled connection and released its session key before the diagnosis. The broker retains its
// connection and, on a mixed run, its session key across attempts, diagnoses and pauses; its
// failed transaction has rolled back.
//
// Each WARN it writes names the attempt, as spent what the run's timed-out attempts and pauses have
// spent of the budget with that attempt, the budget, and as lock_timeout the bound the timed-out
// wait ran under: the Timeout of the *LockTimeoutError the attempt failed with (the first lock's,
// l's IndexBuildTimeout for a non-transactional migration's build or drop, or else l's Timeout,
// Pin's, which a migration that sets its own lock_timeout replaces for its own waits), or Pin's
// (l's timeoutSetting) for a version table step or another table step (RetryTableLockTimeouts) that
// Postgres cancelled with a bare SQLSTATE 55P03, or l's IndexBuildTimeout for a marked build's or
// drop's deadlock (*GiveWayDeadlockError); and, on each WARN before a pause, that pause. Where a
// pause wakes past the end of the budget, the WARN that ends the step comes after that pause and
// names the attempt before it.
func (l Locking) retryLockTimeouts(ctx context.Context, what, key, name string, timedOut func(error) bool, attempt func(context.Context) error) error {
	if err := l.retryBudgetRefusal(what, name); err != nil {
		return err
	}
	c, budget := l.clock(), l.retryBudget()
	run := l.run
	if run == nil {
		run = &runBudget{}
	}
	pause := LockTimeoutRetryPause
	for n := 1; ; n++ {
		began := c.Now()
		run.begin(began, budget)
		err := attempt(ctx)
		DiagnoseLockTimeout(ctx, err)
		if err == nil || !timedOut(err) {
			return err
		}
		spent := run.spend(c.Now().Sub(began))
		bound := l.timeoutSetting()
		var lockTimeout *LockTimeoutError
		var deadlock *GiveWayDeadlockError
		switch {
		case errors.As(err, &lockTimeout):
			bound = millisecondsSetting(lockTimeout.Timeout)
		case errors.As(err, &deadlock):
			bound = l.indexBuildTimeoutSetting()
		}
		giveUp := func(why string) error {
			slog.Warn("pgmigrate: "+what+" gave up waiting for a lock on its last attempt; "+why+", so the runner fails", key, name, "attempt", n, "spent", spent.Round(time.Millisecond), "budget", budget, "lock_timeout", bound, "reason", err.Error())
			return fmt.Errorf("after %s: %w", attemptsMade(n), err)
		}
		if !triesAgain(spent, pause, budget) {
			return giveUp("the next pause would take the run's timed-out attempts and pauses past its retry budget")
		}
		slog.Warn("pgmigrate: "+what+" gave up waiting for a lock; after its pause the runner tries it again, unless the pause takes the run's timed-out attempts and pauses past its retry budget", key, name, "attempt", n, "spent", spent.Round(time.Millisecond), "budget", budget, "lock_timeout", bound, "pause", pause, "reason", err.Error())
		paused := c.Now()
		if c.Sleep(ctx, pause) != nil {
			return fmt.Errorf("after %s: %w", attemptsMade(n), err)
		}
		if spent = run.spend(c.Now().Sub(paused)); !triesAgain(spent, 0, budget) {
			return giveUp("the pause after it took the run's timed-out attempts and pauses past its retry budget")
		}
		pause = nextPause(pause)
	}
}

// triesAgain is the rule for a step's next attempt once its run has spent spent of budget: it
// runs, after pause, only while spent plus pause fits within budget, so a next attempt due exactly
// at the budget still runs.
func triesAgain(spent, pause, budget time.Duration) bool { return spent+pause <= budget }

// nextPause is the pause after pause between a step's timed-out attempts: twice it, at most
// LockTimeoutRetryPauseMax. retryLockTimeouts steps its pauses by it.
func nextPause(pause time.Duration) time.Duration { return min(2*pause, LockTimeoutRetryPauseMax) }

// attemptsMade words n attempts for the error a retry gives up with: "1 attempt", "3 attempts".
func attemptsMade(n int) string {
	if n == 1 {
		return "1 attempt"
	}
	return strconv.Itoa(n) + " attempts"
}

// Pin is the zero Locking's Pin, production's: lock_timeout at LockTimeout and statement_timeout at
// MigrationStatementTimeout.
func Pin(ctx context.Context, tx pgx.Tx) error {
	return Locking{}.Pin(ctx, tx)
}

// Pin gives tx, until it ends, the settings under which a runner applies a migration and records
// it: session_authorization, role and search_path at the values that RESET gives them
// (resetSettings), so a name resolves as it would on a new connection, then, in one select,
// lock_timeout at l's Timeout, statement_timeout at MigrationStatementTimeout and the text
// settings (textSettings). Exec pins the migration's own statements with it. A runner also pins
// its own statements on its version table with it, since the connection its transaction runs on
// can carry a session that an earlier migration's stored code changed: a check whether a migration
// is applied that resolved the version table under such a session could read another schema's
// table of that name.
func (l Locking) Pin(ctx context.Context, tx pgx.Tx) error {
	return l.pin(ctx, tx, true)
}

// PinSession is the zero Locking's PinSession, production's: lock_timeout at LockTimeout.
func PinSession(ctx context.Context, conn *pgx.Conn) error {
	return Locking{}.PinSession(ctx, conn)
}

// PinSession gives conn's session the reset values and lock and text settings that Pin gives a
// transaction, for a runner that applies a migration outside a transaction
// (ExecNonTransactional) and records it on the same connection. These seven settings leave
// statement_timeout unchanged. Nothing gives the session its earlier values back: a caller that
// keeps using conn reads them first, as ExecNonTransactional does, or closes conn or resets its
// session when it is done, as Dispatch's runner does.
func (l Locking) PinSession(ctx context.Context, conn *pgx.Conn) error {
	return l.pin(ctx, conn, false)
}

// execer is what pin runs its statements on: a transaction or a connection.
type execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// pin sets resetSettings to their reset values, then Pin's settings for the current transaction
// alone when local is true, or PinSession's settings for the session when it is false. It refuses
// a Timeout that Postgres cannot take (timeoutRefusal) before it sends anything, so a refused Pin
// or PinSession leaves the transaction or the session as it found it.
func (l Locking) pin(ctx context.Context, db execer, local bool) error {
	if err := l.timeoutRefusal(); err != nil {
		return err
	}
	reset := resetSession
	var settings []setting
	if local {
		reset = resetLocal
		settings = withTextSettings(
			setting{"lock_timeout", l.timeoutSetting()},
			setting{"statement_timeout", millisecondsSetting(MigrationStatementTimeout)},
		)
	} else {
		settings = l.pinSettings()
	}
	if _, err := db.Exec(ctx, reset); err != nil {
		return fmt.Errorf("set session_authorization, role and search_path to their reset values: %w", err)
	}
	set, args := setConfig(local, settings)
	if _, err := db.Exec(ctx, set, args...); err != nil {
		return fmt.Errorf("set migration settings: %w", err)
	}
	return nil
}

// ResetSession returns conn's session to the state a new pooled connection has, so a connection a
// migration ran on goes back to the pool with nothing the migration's own text left on its
// session. A migration's text can run a SET without LOCAL, and stored code can call
// set_config(name, value, false). Either one leaves a run-time parameter, a SET ROLE, a temporary
// table or a prepared statement on the session, which the next caller of that pooled connection
// would then meet. DISCARD ALL gives all of that back at once. RESET ALL does not, so DISCARD ALL
// is the one run here: it also drops temporary tables and deallocates prepared statements that
// stored code left.
//
// DISCARD ALL runs outside a transaction block, so conn holds no open transaction when this runs.
// DISCARD ALL also releases the session's advisory locks, so a caller that holds an advisory lock
// on conn gives that lock back before this runs, never after.
//
// DeallocateAll follows because the pool runs its connections in cache-statement mode. DISCARD ALL
// deallocates the server's prepared statements while pgx still names them in its own cache, so the
// next cached query would fail with SQLSTATE 26000 ("prepared statement ... does not exist").
// DeallocateAll clears pgx's statement and description caches, so the next query prepares again.
// The pool's AfterConnect (scanTimestampsInUTC in internal/dispatch/store) registers type codecs
// on the connection and sets nothing on the server, so this reset takes nothing the pool set up.
func ResetSession(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.Exec(ctx, "discard all"); err != nil {
		return fmt.Errorf("discard the session's state: %w", err)
	}
	if err := conn.DeallocateAll(ctx); err != nil {
		return fmt.Errorf("clear pgx's prepared-statement cache: %w", err)
	}
	return nil
}

// Exec is the zero Locking's Exec, production's: every lock wait of the migration bounded by
// LockTimeout, and the lock watch reading on the wall clock.
func Exec(ctx context.Context, tx pgx.Tx, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error) error {
	return Locking{}.Exec(ctx, tx, migration, signIn)
}

// Exec is how a runner applies one migration's statements in tx. It first pins tx (Pin):
// session_authorization, role and search_path at the values that RESET gives them
// (resetSettings), so the migration resolves its names as it would on a new connection, then tx's
// lock_timeout at l's Timeout and statement_timeout at MigrationStatementTimeout. The text
// settings (textSettings) make Postgres read the migration's text as libpg_query reads it.
// All eight settings are transaction-local: they end with tx, and they apply
// whatever the connection's session carries, a setting an earlier migration left on a pooled
// connection by a SET or through stored code that called set_config, a connection option or a
// database default. A setting the migration's own statements change takes effect only after
// Postgres has read the text, since Postgres reads a migration's whole text before it runs the
// first statement.
//
// Before running the migration's own statements, Exec takes a first lock (takeFirstLocks): SHARE
// UPDATE EXCLUSIVE on each table of FirstLockTables, under l's firstLockTimeout. Why that wait
// outwaits a routine autovacuum, why no plain read or write can wait for it or deadlock with it,
// and what it costs are FirstLockTimeout's doc. Exec then sets lock_timeout back to l's Timeout
// and runs the migration's statements while a watch reads what tx's backend waits for, at the
// ticks of l's Clock (watch). Once they have run without an error, Exec pins tx again. Stored code
// that the migration ran can change a setting for the rest of tx, as set_config(name, value, true)
// does, and the runner's next statements in tx, its insert of the migration's version among them,
// must resolve the version table's name under the values that RESET gives. A runner calls Exec
// once it holds its own advisory lock, never before: a second process's runner waiting for that
// lock is waiting for the first to finish, which queues no read or write behind it, since nothing
// but a runner takes that lock.
//
// signIn is the BeforeConnect of the pool tx came from, nil when the pool has none: the watch's
// own connection signs in as the pool's new connections do. A pool that signs in with a token
// minted per connection needs it, because tx's connection may have signed in long before (up to
// the pool's connection lifetime, an hour by default, plus however long the runner's advisory
// lock and earlier migrations took), past a token's own life, so its configuration's password
// cannot sign the watch in.
//
// Postgres cancels a statement whose lock wait outlasts lock_timeout saying only "canceling
// statement due to lock timeout", so Exec reports that cancellation as a *LockTimeoutError naming
// the migration, the bound that ran out (the first lock's timeout for the first lock, or l's
// Timeout for the migration's statements), the lock it wanted and the sessions holding it, as the
// watch last saw them. Where l is a run's (ForRun), the watch also cancels, from the attempt's cut
// on (budgetCut: once the attempt would take the run past its retry budget) and while it can
// read, each lock wait it sees that holds readers (cancelWaitQuery), and Exec reports that as a
// *LockTimeoutError whose RunDeadline is true. The holders' diagnoses
// are not read yet: the error holds them pending, and DiagnoseLockTimeout reads them once tx has
// rolled back (watchExec says why). Any other error comes back prefixed with the migration's file
// name, the refusal of a Timeout that Postgres
// cannot take among them: the first Pin returns it before it sets anything, so Exec runs no
// statement of the migration and starts no watch under such a Timeout. It refuses a baseline, as it
// refuses a non-transactional file, before it sends a statement: a runner that plans baselines runs
// one with ExecBaseline, and one that plans none, the broker's, applies none.
func (l Locking) Exec(ctx context.Context, tx pgx.Tx, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error) error {
	return l.ExecText(ctx, tx, migration, migration.SQL, signIn)
}

// ExecText is Exec of migration that runs text in place of migration's own text: the same
// statements with others among them that read pg_catalog and the size of a table a statement of
// the migration changes, such as a measure of that table right before the statement. It takes the
// first locks from migration's own text (takeFirstLocks) before any statement of text runs, so the
// ACCESS SHARE lock such a read takes on its table comes after the stronger lock the migration
// holds on it already; a first-lock read of text would cost each migration a scan of every added
// statement.
func (l Locking) ExecText(ctx context.Context, tx pgx.Tx, migration Migration, text string, signIn func(context.Context, *pgx.ConnConfig) error) error {
	return l.ExecEach(ctx, tx, migration, []string{text}, nil, nil, signIn)
}

// ExecEach is ExecText of migration with its text cut into texts, run in order, with before and
// after, where set, called on tx's session right before and right after each, given its place in
// texts; an error of either ends the migration with it. It pins and takes the first locks once, so
// a setting one text's statement sets stays for the texts after it, as in one text.
func (l Locking) ExecEach(ctx context.Context, tx pgx.Tx, migration Migration, texts []string, before, after func(ctx context.Context, piece int) error, signIn func(context.Context, *pgx.ConnConfig) error) error {
	if migration.NonTransactional || nonTransactionalHeader(migration.SQL) {
		return fmt.Errorf("migration %s is non-transactional; this transactional runner cannot apply it", migration.Name)
	}
	if migration.Baseline != nil || IsBaselineText(migration.SQL) {
		return fmt.Errorf("migration %s is a baseline; Exec runs an ordinary migration, and a runner runs a baseline only on an empty version table (ExecBaseline)", migration.Name)
	}
	if err := l.Pin(ctx, tx); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if err := l.takeFirstLocks(ctx, tx, migration, signIn); err != nil {
		return err
	}
	for piece, text := range texts {
		if before != nil {
			if err := before(ctx, piece); err != nil {
				return err
			}
		}
		run := migration
		run.SQL = text
		if err := l.execWatched(ctx, tx.Conn(), run, signIn, nil); err != nil {
			return err
		}
		if after != nil {
			if err := after(ctx, piece); err != nil {
				return err
			}
		}
	}
	if err := l.Pin(ctx, tx); err != nil {
		return fmt.Errorf("migration %s: after its statements: %w", migration.Name, err)
	}
	return nil
}

// takeFirstLocks takes SHARE UPDATE EXCLUSIVE (l's firstLockMode where a test sets one) on each
// table FirstLockTables answers for the migration, read on tx, in their order, in one LOCK TABLE,
// which Postgres takes table by table in the order given, each wait bounded by lock_timeout on its
// own. It waits under l's firstLockTimeout (FirstLockTimeout says why), watched and diagnosed by
// watchExec as the migration's own statements are, and sets tx's lock_timeout back to l's Timeout
// before returning.
func (l Locking) takeFirstLocks(ctx context.Context, tx pgx.Tx, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error) error {
	tables, err := FirstLockTables(ctx, tx, migration.SQL)
	if err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if len(tables) == 0 {
		return nil
	}
	firstTimeout := l.firstLockTimeout()
	changedTimeout := firstTimeout != l.timeout()
	if changedTimeout {
		set, args := setConfig(true, []setting{{"lock_timeout", l.firstLockTimeoutSetting()}})
		if _, err := tx.Exec(ctx, set, args...); err != nil {
			return fmt.Errorf("migration %s: set first-lock lock_timeout: %w", migration.Name, err)
		}
	}
	qualified := make([]string, len(tables))
	for i, table := range tables {
		qualified[i] = table.Qualified
	}
	lock := "lock table " + strings.Join(qualified, ", ") + " in " + cmp.Or(l.firstLockMode, "share update exclusive") + " mode"
	err = l.watchExec(ctx, tx.Conn(), LockTimeoutError{Migration: migration.Name, FirstLock: true, Timeout: firstTimeout}, signIn, false, func(ctx context.Context) error {
		_, err := tx.Exec(ctx, lock)
		return err
	})
	if err != nil {
		return err
	}
	if changedTimeout {
		restore, args := setConfig(true, []setting{{"lock_timeout", l.timeoutSetting()}})
		if _, err := tx.Exec(ctx, restore, args...); err != nil {
			return fmt.Errorf("migration %s: restore lock_timeout after first lock: %w", migration.Name, err)
		}
	}
	return nil
}

// execWatched executes on the connection's current transaction, explicit or implicit. Both
// execution modes set their lock bound before starting the same diagnostic watch on l's Clock, and
// a lock timeout's error names that bound: l's Timeout for a transactional migration, and l's
// IndexBuildTimeout for a non-transactional one, its concurrent build or drop or the drop of a
// build's leftover (ExecNonTransactional). The watch reads every watchInterval of that bound.
// sent, where it is not nil, makes a non-transactional statement outlive ctx's end, which
// ExecNonTransactionalOutlivingCancel states whole: where ctx has already ended, this sends no
// statement and answers ctx's error; otherwise it calls sent, runs the statement on
// context.WithoutCancel(ctx), and tells watchExec that the statement outlives ctx. Every other
// caller passes nil, and its statement keeps ctx and its cancellation. A non-transactional
// statement's deadlock comes back as l's giveWayDeadlock reads it.
func (l Locking) execWatched(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error, sent func(), opts ...watchOption) error {
	timeout := l.timeout()
	if migration.NonTransactional {
		timeout = l.indexBuildTimeout()
	}
	err := l.watchExec(ctx, conn, LockTimeoutError{Migration: migration.Name, NonTransactional: migration.NonTransactional, Timeout: timeout}, signIn, sent != nil, func(ctx context.Context) error {
		var err error
		if migration.NonTransactional {
			statementCtx := ctx
			if sent != nil {
				if err := ctx.Err(); err != nil {
					return err
				}
				statementCtx = context.WithoutCancel(ctx)
				sent()
			}
			// pgx sends a call with no arguments as one simple Query, which runs every statement of
			// its text, and each text here holds one: a migration's own, which scanConcurrentIndex
			// refused for any token after the statement's semicolon before the session was touched
			// (execNonTransactional); an IndexBuild's, which IndexBuild.migration writes from two
			// sanitized identifiers and its caller's Definition; and the drop of a build's leftover,
			// which dropOwnLeftover writes from one sanitized identifier. Postgres refuses CREATE
			// INDEX CONCURRENTLY in a query string of several statements too (SQLSTATE 25001).
			_, err = conn.Exec(statementCtx, migration.SQL)
		} else {
			_, err = conn.Exec(ctx, migration.SQL)
		}
		return err
	}, opts...)
	if migration.NonTransactional {
		return l.giveWayDeadlock(ctx, conn, migration.Name, err)
	}
	return err
}

// watchExec runs fn on conn while a diagnostic watch reads what conn's backend waits for, every
// watchInterval of bound's Timeout on l's Clock. From the attempt's cut on (budgetCut), it
// cancels each observed wait that holds readers (cancelWaitQuery). Under l's GiveWayTo each
// reading also cancels the sessions of that application that block a relation lock conn's
// backend waits for (withGiveWay). The watch and deferred holder
// diagnosis read on a connection from WatchConn, or one dialed using conn's configuration and
// signIn. SQLSTATE 55P03, or 57014 other than statement_timeout after the watch sent a cancel,
// returns a *LockTimeoutError with the last wait, watch error and Postgres error; RunDeadline is
// set for the latter. The diagnosis is deferred until the attempt returns and its failed transaction
// has ended (DiagnoseLockTimeout); a caller may retain a session lock. Where outlives is true, its
// diagnosis can run after ctx ends.
func (l Locking) watchExec(ctx context.Context, conn *pgx.Conn, bound LockTimeoutError, signIn func(context.Context, *pgx.ConnConfig) error, outlives bool, fn func(context.Context) error, opts ...watchOption) error {
	dial := l.WatchConn
	if dial == nil {
		config := conn.Config()
		dial = func(ctx context.Context) (*pgx.Conn, func(), error) {
			if signIn != nil {
				if err := signIn(ctx, config); err != nil {
					return nil, nil, fmt.Errorf("sign the lock watch in: %w", err)
				}
			}
			dialed, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				return nil, nil, fmt.Errorf("connect the lock watch: %w", err)
			}
			return dialed, nil, nil
		}
	}
	cut, cuts := l.budgetCut()
	if l.GiveWayTo != "" {
		opts = append(opts, withGiveWay(bound.Migration, l.GiveWayTo))
	}
	opts = append(opts, l.watchOptions...)
	watch := startWatch(ctx, l.clock(), watchInterval(bound.Timeout), dial, conn.PgConn().PID(), cut, cuts, opts...)
	err := fn(ctx)
	wait, cancelled, watchErr := watch.stop()
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return fmt.Errorf("migration %s: %w", bound.Migration, err)
	}
	deadlineCut := cancelled && pgErr.Code == queryCanceled && !isStatementTimeout(pgErr)
	if pgErr.Code != lockNotAvailable && !deadlineCut {
		return fmt.Errorf("migration %s: %w", bound.Migration, err)
	}
	timedOut := &bound
	timedOut.Wait, timedOut.WatchErr, timedOut.Err = wait, watchErr, err
	if deadlineCut {
		timedOut.RunDeadline, timedOut.RetryBudget = true, l.retryBudget()
	}
	if wait != nil {
		c, d, holders := l.clock(), l.Deadline, wait.Holders
		timedOut.diagnose = func(ctx context.Context) []string {
			if outlives {
				ctx = context.WithoutCancel(ctx)
			}
			return diagnoseHolders(ctx, c, d, dial, holders)
		}
	}
	return timedOut
}

// isStatementTimeout reports whether pgErr is Postgres's cancellation for statement_timeout rather
// than a cancel signal (pg_cancel_backend). Both carry SQLSTATE 57014.
func isStatementTimeout(pgErr *pgconn.PgError) bool {
	return pgErr.Code == queryCanceled && strings.Contains(pgErr.Message, "statement timeout")
}

// DiagnoseLockTimeout runs the diagnosis of the holders that err's *LockTimeoutError names, once,
// and fills its Diagnoses; for any other error, nil among them, it does nothing. Exec and
// ExecNonTransactional leave that diagnosis pending in the error they return (watchExec), because
// it dials a connection and reads, and run before the attempt ends it can hold the aborted
// transaction and, inside a savepoint, an outer transaction's locks. RetryLockTimeouts,
// RetryVersionTableLockTimeouts and RetryTableLockTimeouts call it after each attempt has returned.
// Dispatch also releases its attempt's connection and session key by then; the broker retains its
// connection and, on a mixed run, its session key until the run ends. A runner that calls Exec
// outside them calls it once the attempt's transaction has rolled back. The diagnosis runs within
// LockTimeout, and its cleanup within diagnosisCleanupTimeout, or each by the Locking's Deadline,
// on the Locking's Clock (diagnoseHolders). An error that an attempt wraps around the
// *LockTimeoutError before this runs must render its message when it is read, not when it is made:
// fmt.Errorf writes its message once, at the call, before the diagnosis exists, so a wrap of that
// kind would leave the diagnoses out of every message read from it.
func DiagnoseLockTimeout(ctx context.Context, err error) {
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) || timedOut.diagnose == nil {
		return
	}
	diagnose := timedOut.diagnose
	timedOut.diagnose = nil
	timedOut.Diagnoses = diagnose(ctx)
}

// notCollected joins a diagnosis's label ("diagnosis", or a holder's "diagnosis of pid N") to why
// it was not read.
const notCollected = " not collected: "

// diagnoseHolders reads holderDiagnosis for each holder on a connection opened by dial, in a
// read-only transaction, within LockTimeout on c. The attempt has ended before the diagnosis
// runs (DiagnoseLockTimeout). Rollback and close share diagnosisCleanupTimeout, and dial's release
// follows the close. A failed dial returns one diagnosis saying why. The read's bound is
// LockTimeout whatever the Locking's Timeout, so a test's shorter lock bound does not cut it.
// The Deadline d may replace both durations with its own end, armed on c (Locking.Deadline).
func diagnoseHolders(ctx context.Context, c clock.Clock, d clock.Deadline, dial func(context.Context) (*pgx.Conn, func(), error), holders []Session) []string {
	if len(holders) == 0 {
		return nil
	}
	ctx, cancel := d.WithTimeout(c, ctx, LockTimeout)
	defer cancel()
	conn, release, err := dial(ctx)
	if err != nil {
		return []string{"diagnosis" + notCollected + err.Error()}
	}
	// The rollback goes first and the close second: the rollback needs the connection the close
	// ends. Both run on one context of their own (diagnosisCleanupTimeout), which bounds the two
	// together. The release (Locking.WatchConn) comes last, once the connection is closed.
	var tx pgx.Tx
	defer func() {
		cleanupCtx, cancel := d.WithTimeout(c, context.WithoutCancel(ctx), diagnosisCleanupTimeout)
		defer cancel()
		if tx != nil {
			_ = tx.Rollback(cleanupCtx)
		}
		_ = conn.Close(cleanupCtx)
		if release != nil {
			release()
		}
	}()
	tx, err = conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return []string{"diagnosis" + notCollected + diagnosisFailure(err)}
	}
	diagnoses := make([]string, len(holders))
	for i, holder := range holders {
		diagnoses[i] = holderDiagnosis(ctx, tx, holder.PID)
	}
	return diagnoses
}

// diagnosisQuery reads, for one session, what an operator chasing it needs: its activity, from
// pg_stat_activity, beside every lock it holds or waits for, from pg_locks. The store's README
// documents the operator's diagnostic query for running by hand against a live database.
const diagnosisQuery = `
	select a.state, a.xact_start, a.backend_xid::text, a.wait_event_type, a.wait_event, a.query,
		l.locktype, l.mode, l.granted, l.relation::regclass::text
	from pg_stat_activity a left join pg_locks l on l.pid = a.pid
	where a.pid = $1
	order by l.granted desc, l.locktype, l.relation::regclass::text, l.mode`

// holderDiagnosis reads, read-only and in a savepoint of its own, the diagnosis of the session pid
// that held a lock a migration gave up waiting for (diagnosisQuery), for the LockTimeoutError to
// carry: by the time anyone looks the session has usually ended. Its query text is printed only as
// redactedQuery leaves it, with its literals, numbers and comments taken out, so the values a query
// carries in those do not reach the runner's log. A field Postgres hides from the runner's role
// prints as not visible, whether it hides it as null or, as it hides a query alone, as a
// placeholder (visibleQuery). A diagnosis that cannot be read says so and why (a SQLSTATE, never
// Postgres's message), and the savepoint leaves tx usable for the next holder's diagnosis.
func holderDiagnosis(ctx context.Context, tx pgx.Tx, pid uint32) string {
	label := fmt.Sprintf("diagnosis of pid %d", pid)
	nested, err := tx.Begin(ctx)
	if err != nil {
		return label + notCollected + diagnosisFailure(err)
	}
	defer nested.Rollback(ctx)
	if _, err := nested.Exec(ctx, "select pg_stat_clear_snapshot()"); err != nil {
		return label + notCollected + diagnosisFailure(err)
	}
	rows, err := nested.Query(ctx, diagnosisQuery, pid)
	if err != nil {
		return label + notCollected + diagnosisFailure(err)
	}
	defer rows.Close()
	var activity string
	var locks []string
	read := false
	for rows.Next() {
		var state, xid, waitType, waitEvent, query, lockType, mode, relation *string
		var xactStart *time.Time
		var granted *bool
		if err := rows.Scan(&state, &xactStart, &xid, &waitType, &waitEvent, &query, &lockType, &mode, &granted, &relation); err != nil {
			return label + notCollected + diagnosisFailure(err)
		}
		if !read {
			read = true
			// Postgres hides another role's state, transaction start and wait together from a role
			// that may not see them, and shows them null; a visible session shows them null when it
			// has none, and a WAL sender's transaction start always (pgstatfuncs.c), which prints as
			// none too. backend_xid every role sees, null only when there is none.
			absent := "none"
			if state == nil {
				absent = "not visible"
			}
			start := absent
			if xactStart != nil {
				start = xactStart.UTC().Format(time.RFC3339Nano)
			}
			wait := absent
			if waitType != nil || waitEvent != nil {
				wait = orNotVisible(waitType) + "/" + orNotVisible(waitEvent)
			}
			text := visibleQuery(query)
			backendXID := "none"
			if xid != nil {
				backendXID = *xid
			}
			activity = fmt.Sprintf("state %s, xact_start %s, backend_xid %s, wait_event %s, query %s", orNotVisible(state), start, backendXID, wait, text)
		}
		if lockType != nil {
			lock := *lockType
			if relation != nil {
				lock += " " + *relation
			}
			lock += " " + orNotVisible(mode)
			if granted != nil && *granted {
				lock += " granted"
			} else {
				lock += " waiting"
			}
			locks = append(locks, lock)
		}
	}
	if err := rows.Err(); err != nil {
		return label + notCollected + diagnosisFailure(err)
	}
	if !read {
		return label + ": the session had ended when the diagnosis read it"
	}
	held := "none"
	if len(locks) > 0 {
		held = strings.Join(locks, ", ")
	}
	return label + ", read when refused: " + activity + "; its locks: " + held
}

// diagnosisFailure is why a diagnosis was not read: Postgres's SQLSTATE, or the error that is not
// Postgres's.
func diagnosisFailure(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return "SQLSTATE " + pgErr.Code
	}
	return err.Error()
}

func orNotVisible(s *string) string {
	if s == nil {
		return "not visible"
	}
	return *s
}

// insufficientPrivilege is what pg_stat_activity.query holds for a session the reading role may
// not see: Postgres hides that session's activity columns, query among them, and puts this
// string in that one rather than a null (pgstatfuncs.c, pg_stat_get_activity). The session's
// own identity is still there - pid is the backend's. Reading pg_stat_activity in this pod's
// PostgreSQL 18.6 as a role that may not see another's backends answers, for pid, state and
// query, "47||<insufficient privilege>": the pid, state null, query the placeholder.
const insufficientPrivilege = "<insufficient privilege>"

// visibleQuery is the holder's query text as the diagnosis prints it: not visible where Postgres
// hides it, and otherwise only as redactedQuery leaves it. The placeholder holds no literal,
// number or comment for the redactor to take out, so printing it as a statement loses no value;
// it is wrong because there is no statement there, and an operator reading the diagnosis of a
// session the runner's role may not see must be told that rather than shown a placeholder in the
// place a statement goes.
func visibleQuery(query *string) string {
	if query == nil || *query == insufficientPrivilege {
		return "not visible"
	}
	return strconv.Quote(redactedQuery(*query))
}

// LockWait is a lock a migration's backend was waiting for and the sessions ahead of it.
type LockWait struct {
	// LockType is pg_locks.locktype: relation for a table or index, transactionid for a row
	// another transaction has changed, and so on.
	LockType string
	// Mode is the lock mode it asked for, AccessExclusiveLock for most ALTER TABLE.
	Mode string
	// Object is the relation's name for a relation lock, and the lock type for any other.
	Object string
	// Holders are the sessions pg_blocking_pids named, oldest transaction first.
	Holders []Session
}

// Session is a database session a migration was queued behind. It holds no query text: what
// names a session here goes to the service's or the deployment's logs, and the one place the
// runner prints a session's query, a lock holder's diagnosis, prints it redacted
// (holderDiagnosis). XactAge is how long its transaction had been open when it was read, to the
// microsecond Postgres keeps, nil when it was in no transaction or the reading role cannot see
// its transaction: pg_stat_activity shows another role's xact_start, and its state, only to a
// superuser, a member of that role or a member of pg_read_all_stats, records neither for a
// session with track_activities off, and never records a WAL sender's xact_start, to any role,
// though a replication=database connection runs SQL in transactions.
type Session struct {
	PID         uint32         `json:"pid"`
	User        string         `json:"user"`
	Application string         `json:"application"`
	State       string         `json:"state"`
	XactAge     *time.Duration `json:"xact_age"`
}

// idleState is the state pg_stat_activity shows for a session waiting for its client outside a
// transaction, which String names as in no transaction when it shows no transaction start.
const idleState = "idle"

// String is the session as every message names it, saying which fields Postgres hid.
func (s Session) String() string {
	user := "user " + s.User
	if s.User == "" {
		user = "user not visible"
	}
	state := s.State
	age := "transaction age not visible"
	switch {
	case s.XactAge != nil:
		age = "transaction open " + s.XactAge.String()
	case state == idleState:
		age = "in no transaction when read"
	}
	if state == "" {
		state = "state not visible"
	}
	return fmt.Sprintf("pid %d (%s, application %q, %s, %s)", s.PID, user, s.Application, state, age)
}

// sessionList names the sessions for a sentence, or none.
func sessionList(sessions []Session) string {
	if len(sessions) == 0 {
		return "none"
	}
	parts := make([]string, len(sessions))
	for i, s := range sessions {
		parts[i] = s.String()
	}
	return strings.Join(parts, "; ")
}

// LockTimeoutError is a migration that gave up waiting for a lock, when its lock_timeout ran out
// or, once its attempt would take the run past its retry budget, when the lock watch cancelled
// the wait (RunDeadline). A transactional migration rolled back; a concurrent build may have left
// an INVALID index, which the next attempt, or the next start, drops, and a build then builds
// again; a concurrent drop may have left its index INVALID, which the next attempt drops.
type LockTimeoutError struct {
	Migration        string
	NonTransactional bool
	// Drop reports that the timed-out statement was a concurrent drop of an index, a marked
	// migration's (ExecNonTransactional sets it) or ExecIndexDrop's, not a concurrent build or the
	// drop of a build's leftover.
	Drop bool
	// CallerRetries reports that the timed-out statement's caller tries it again itself, later
	// (ExecIndexDrop sets it, for the drop of an index a release retires), so the text names the
	// statement by its own Migration name rather than as a migration, and says it is tried again
	// rather than that the service must start again.
	CallerRetries bool
	// FirstLock reports that the timeout ended the runner's SHARE UPDATE EXCLUSIVE first lock
	// (FirstLockTimeout) rather than one of the migration's own statements.
	FirstLock bool
	// Timeout is the lock_timeout the runner set for the timed-out wait: the first lock's
	// (FirstLockTimeout) when FirstLock is true, its Locking's IndexBuildTimeout when
	// NonTransactional is true, which bounded each wait of the concurrent build or drop and of the
	// drop of a build's leftover, or else its Locking's Timeout, which bounded each of the
	// migration's lock waits unless the migration set its own.
	Timeout time.Duration
	// RunDeadline reports that the cut of the run's retry budget ended the wait rather than its
	// lock_timeout: the attempt had run past what was left of the run's RetryBudget when it began
	// (Locking.ForRun, budgetCut), and the lock watch cancelled the wait, which Postgres ended
	// with SQLSTATE 57014 (cancelWaitQuery). The attempt spends its time, so the budget is spent,
	// the retry gives up, and the next start tries the migration again.
	RunDeadline bool
	// RetryBudget is the run's retry budget where RunDeadline is true.
	RetryBudget time.Duration
	// Wait is the lock the watch last saw the migration waiting for, nil when it saw none.
	Wait *LockWait
	// WatchErr is the last error the watch's reads met, which is why Wait can be nil.
	WatchErr error
	// Diagnoses are the holders' diagnoses (holderDiagnosis), one for each of Wait.Holders, read
	// once the attempt's transaction has ended (DiagnoseLockTimeout); empty until then.
	Diagnoses []string
	// Err is Postgres's own cancellation.
	Err error
	// diagnose reads the holders' diagnoses; nil once DiagnoseLockTimeout has run it, or where the
	// watch saw no wait (watchExec).
	diagnose func(context.Context) []string
}

func (e *LockTimeoutError) Error() string {
	var b strings.Builder
	next := "the next attempt"
	if e.RunDeadline {
		next = "the next start"
	}
	effect := " and applied nothing"
	switch {
	case e.NonTransactional && e.Drop:
		effect = "; a concurrent drop may have left the index INVALID; " + next + " drops it"
	case e.NonTransactional:
		effect = "; a concurrent build or drop may have left an INVALID index; " + next + " drops that leftover, and a build then builds the index again"
	}
	subject := "migration " + e.Migration
	if e.CallerRetries {
		subject = e.Migration
	}
	bound := fmt.Sprintf("%s unless the migration sets its own", e.Timeout)
	switch {
	case e.FirstLock:
		bound = fmt.Sprintf("the first lock's %s", e.Timeout)
	case e.NonTransactional && e.Drop:
		bound = fmt.Sprintf("the concurrent drop's %s", e.Timeout)
	case e.NonTransactional:
		bound = fmt.Sprintf("the index build's %s", e.Timeout)
	}
	ended := fmt.Sprintf("when its lock_timeout ran out (%s)", bound)
	if e.RunDeadline {
		ended = fmt.Sprintf("when the lock watch cancelled the wait, which would have taken the run's timed-out attempts and pauses past its retry budget of %s, while it waited for that lock under its lock_timeout (%s)", e.RetryBudget, bound)
	}
	if e.Wait == nil {
		fmt.Fprintf(&b, "%s gave up waiting for a lock %s%s; the lock watch did not see which lock", subject, ended, effect)
		if e.WatchErr != nil {
			fmt.Fprintf(&b, " (%v)", e.WatchErr)
		}
		fmt.Fprintf(&b, ". Find the transactions open longer than that: select pid, usename, application_name, state, xact_start, query from pg_stat_activity where xact_start < now() - interval '%d milliseconds' order by xact_start", e.Timeout.Milliseconds())
	} else {
		fmt.Fprintf(&b, "%s gave up waiting for %s on %s %s%s", subject, e.Wait.Mode, e.Wait.Object, ended, effect)
		if len(e.Wait.Holders) > 0 {
			fmt.Fprintf(&b, "; it was queued behind %s", sessionList(e.Wait.Holders))
		}
		switch {
		case e.Wait.LockType == "relation":
			fmt.Fprintf(&b, ". Find the sessions holding locks on %s: select a.pid, a.usename, a.application_name, a.state, a.xact_start, a.query from pg_locks l join pg_stat_activity a on a.pid = l.pid where l.granted and l.relation = '%s'::regclass order by a.xact_start", e.Wait.Object, strings.ReplaceAll(e.Wait.Object, "'", "''"))
		case len(e.Wait.Holders) > 0:
			pids := make([]string, len(e.Wait.Holders))
			for i, holder := range e.Wait.Holders {
				pids[i] = strconv.FormatUint(uint64(holder.PID), 10)
			}
			fmt.Fprintf(&b, ". Read them: select pid, usename, application_name, state, xact_start, query from pg_stat_activity where pid in (%s)", strings.Join(pids, ", "))
		default:
			fmt.Fprintf(&b, ". Find the transactions open longer than the timeout: select pid, usename, application_name, state, xact_start, query from pg_stat_activity where xact_start < now() - interval '%d milliseconds' order by xact_start", e.Timeout.Milliseconds())
		}
	}
	for _, diagnosis := range e.Diagnoses {
		b.WriteString("; " + diagnosis)
	}
	switch {
	case e.RunDeadline:
		fmt.Fprintf(&b, "; the run's retry budget is spent, and the next start tries the migration again: %v", e.Err)
	case e.CallerRetries:
		fmt.Fprintf(&b, "; end the holder or let it finish; the drop is tried again later: %v", e.Err)
	default:
		fmt.Fprintf(&b, "; end the holder or let it finish, then start the service again: %v", e.Err)
	}
	return b.String()
}

func (e *LockTimeoutError) Unwrap() error { return e.Err }

// watchReadings is how many times a watch reads inside the lock_timeout of the wait it watches: it
// reads every watchInterval, a 25th of the wait's lock_timeout: 200 ms for the statements at
// LockTimeout, 80 ms for the first lock at FirstLockTimeout, 12 s for a concurrent build or its
// drop at IndexBuildLockTimeout.
const watchReadings = 25

// watchInterval is how often a watch reads what the migration waits for under the lock_timeout
// timeout: a 25th of the wait's lock_timeout: 200 ms for the statements at LockTimeout, 80 ms for
// the first lock at FirstLockTimeout, 12 s for a concurrent build or its drop at
// IndexBuildLockTimeout, so the last reading before Postgres gives up names the wait. The shortest
// Timeout or IndexBuildTimeout a Locking takes (timeoutRefusal), and so the shortest first-lock
// timeout, is a millisecond, so the interval is at least 40 µs, never the zero or negative
// interval that clock.NewTicker refuses with a panic.
func watchInterval(timeout time.Duration) time.Duration { return timeout / watchReadings }

// lockWaitColumns and lockWaitRows make lockWaitQuery: the columns of a reading of the lock backend
// $1 is waiting for, and the row they are read from, its one ungranted lock in pg_locks, if any.
const (
	lockWaitColumns = `
	select w.locktype, w.mode, coalesce(w.relation::regclass::text, w.locktype),
		coalesce((
			select json_agg(json_build_object(
				'pid', a.pid, 'user', a.usename, 'application', a.application_name,
				'state', a.state, 'xact_age', (extract(epoch from now() - a.xact_start) * 1000000000)::bigint)
				order by a.xact_start)
			from pg_stat_activity a
			where a.pid = any((select pg_blocking_pids(w.pid))::int[])
		), '[]')`
	lockWaitRows = `
	from pg_locks w
	where w.pid = $1 and not w.granted
	limit 1`
)

// lockWaitQuery reads the lock backend $1 is waiting for, if any, and the sessions ahead of it, each
// transaction's age in nanoseconds, as Session's time.Duration decodes it.
const lockWaitQuery = lockWaitColumns + lockWaitRows

// cancelWaitQuery is lockWaitQuery that also cancels backend $1 with pg_cancel_backend when the
// wait holds readers, answering whether it signalled it: the watch's reading from the attempt's
// cut on (budgetCut, watch). It still reads and names every wait and its holders, and calls
// pg_cancel_backend only when at the moment of the read either the ungranted lock is
// AccessExclusiveLock on a relation, or pg_locks shows a granted AccessExclusiveLock of the same
// pid on a committed relation. Every other wait — a concurrent index build waiting on a
// virtualxid for older snapshots, or a backfill waiting on a row lock while it holds no ACCESS
// EXCLUSIVE on a committed relation — keeps its own bound (lock_timeout, or
// IndexBuildLockTimeout): past the cut a build that the cut does not cancel still makes each of
// its remaining waits (for writers, for older snapshots, and the drop of a leftover), each up to
// IndexBuildLockTimeout. That is only the build running at the cut: where it then times out, it
// has spent the budget, so its step gives up and the run begins no later step, and no later build
// adds waits of its own; where it succeeds, it spent none, and the run goes on. The read and the
// cancel are one statement, so the cancel goes only to a backend that pg_locks shows in one of
// those two states as the statement reads it, never to one whose wait has already ended, and only
// to the runner's own backend, never to another session; under Locking.GiveWayTo the reading also
// takes giveWayColumn, whose cancels are its own (giveWayCancelWaitQuery).
// The watch signs in as the migration's connection does, so its role may signal that backend.
//
// The second arm joins the held lock to pg_class. Postgres takes ACCESS EXCLUSIVE on a relation
// that the transaction itself creates (create table, create index), and no reader can wait on a
// relation that is not committed yet; the watch's own session cannot see that relation's
// uncommitted pg_class row, so the join leaves such a lock out, and a migration that creates a
// table and then waits on a row lock is not cancelled for it. The first arm needs no join: a wait
// for ACCESS EXCLUSIVE on a relation the transaction created cannot exist, since the transaction
// holds that lock already, and a relation another session is creating is not one this migration can
// name.
//
// The race it leaves: Postgres can grant the lock between the statement's read of pg_locks and the
// moment the cancel takes effect. The cancel then interrupts the statement's own work, rolling a
// transactional attempt back so the next start runs the migration again. The guarantee needs a
// cutting reading that sends its query: each reader-holding lock wait the watch sees from the cut
// on is cancelled, failing the start by the cut + deadlineInterval + deadlineCleanup, plus
// diagnosisCleanupTimeout and the close of its connection for a build or a drop, plus the rollback
// (and, in Dispatch, the advisory key's release). Under Locking.GiveWayTo a reading before the cut
// that the cut finds in flight adds its own bound (deadlineCancelTimeout) before the first cutting
// reading. Each cutting reading before the one that cancels (its dial fails or uses up the
// reading's bound, or its connection breaks before Postgres runs its query) adds its own bound and
// the next tick's interval, and where every reading past the cut fails before it sends its query,
// nothing cancels the wait. It is not a promise that no work of the migration is ever interrupted.
const cancelWaitQuery = lockWaitColumns + cancelWaitColumn + lockWaitRows

// cancelWaitColumn is the column cancelWaitQuery adds to lockWaitQuery's: whether it signalled
// backend $1.
const cancelWaitColumn = `,
		case when (w.locktype = 'relation' and w.mode = 'AccessExclusiveLock')
			or exists (
				select 1 from pg_locks h
				join pg_class c on c.oid = h.relation
				where h.pid = w.pid and h.granted and h.locktype = 'relation' and h.mode = 'AccessExclusiveLock'
			)
		then pg_cancel_backend(w.pid)
		else false
		end`

// watchCloseTimeout bounds the close of the lock watch's own connection, on the wall clock, not on
// the Locking's Clock: it guards a transport that has failed, which no test waits out, and on a
// fake that a test never moves it would bound nothing.
const watchCloseTimeout = 1 * time.Second

// watch reads what one backend is waiting for at each tick of a clock.Ticker on the runner's
// Locking's Clock until stopped, a watchInterval apart: on the real clock a 25th of the wait's
// lock_timeout: 200 ms for the statements at LockTimeout, 80 ms for the first lock at
// FirstLockTimeout; on a clocktest.Fake only at a tick the test moves the fake to. The ticker arms
// each tick only once the reading before it is done, so a test that sees the next tick armed
// knows that reading has returned. It reads on a connection of its own, since the backend's own
// connection is busy with the statement that waits: one dial opens, at the first reading, so a
// migration that finishes inside one interval dials nothing. The connection is closed when the
// watch stops, then released where WatchConn gave it. A migration's default connection is outside
// every pool, so it cannot wait behind the callers the migration holds up. A search index build
// instead gives the watch a shared-pool connection so the process counts it.
//
// Under a run's budget (Locking.ForRun), a timer on the same Clock fires at the attempt's cut
// itself (budgetCut), not at the next tick. Each earlier reading, including its dial, is bounded
// by the cut, but for the query of a reading under Locking.GiveWayTo. From the cut on, readings run
// cancelWaitQuery, first at once and then every min(watchInterval, deadlineInterval), each bounded
// by deadlineCancelTimeout; once one's row has said it signalled the backend, the stop ends those
// after it too. Under Locking.GiveWayTo every reading also takes giveWayColumn, which cancels the
// sessions of that application that block a relation lock the backend waits for (giveWay), and
// neither the stop nor the cut ends the query of a reading before the cut: it runs to its row,
// within deadlineCancelTimeout, so the watch logs each session it cancels, and the first cutting
// reading follows it.
type watch struct {
	cancel context.CancelFunc
	done   chan struct{}
	// wait, err and cancelled are written by the watch's goroutine alone and read by stop once it
	// has ended. cancelled is true once a reading from the cut on has signalled the backend, or
	// sent cancelWaitQuery and its Scan failed so Postgres may have signalled it.
	wait      *LockWait
	err       error
	cancelled bool
	// heldBack is true exactly when the latest reading observed was held back: an empty reading of
	// the recorded wait, taken just after a reading that was not held back.
	// Only the watch's goroutine touches it.
	heldBack bool
	// signallingBound, where a test sets it (withSignallingBound), bounds each cutting reading
	// taken before a reading's row has said the backend was signalled, in place of
	// deadlineCancelTimeout, and is read as each such reading starts: a bound read then, such as
	// what is left of the test's own deadline. Those are the readings that may be the one that
	// signals, and the ones the stop does not end. Nil, as in production, leaves every cutting
	// reading at deadlineCancelTimeout.
	signallingBound func() time.Duration
	// waitingMigration, where an optional index's build sets it (waitingIndexBuild), is the
	// migration whose wait the watch reports with its holders once a minute.
	waitingMigration string
	// giveWay, where the runner's Locking sets GiveWayTo (withGiveWay), has each reading take
	// giveWayColumn and log the sessions it cancels; where it is nil, no reading cancels a session
	// but the runner's own.
	giveWay *giveWay
	// rewrite, where a test sets it (withRewrittenReadings), is what each reading sends in place of
	// its query, given that query: a test holds a reading's row on the server after the reading's
	// cancels have run.
	rewrite func(query string) string
}

// watchOption sets a field of a watch before its goroutine starts.
type watchOption func(*watch)

func waitingIndexBuild(migration string) watchOption {
	return func(w *watch) { w.waitingMigration = migration }
}

func reportIndexBuildWait(ctx context.Context, conn *pgx.Conn, migration string, wait LockWait) {
	ctx, cancel := context.WithTimeout(ctx, LockTimeout)
	defer cancel()
	for _, holder := range wait.Holders {
		var query *string
		if err := conn.QueryRow(ctx, `select query from pg_stat_activity where pid = $1`, holder.PID).Scan(&query); err != nil {
			query = nil
		}
		slog.Warn("pgmigrate: index build is still waiting", "migration", migration,
			"lock", wait.LockType, "holder", holder.String(), "query", visibleQuery(query))
	}
}

// withSignallingBound gives a watch its signallingBound. A test that needs the signalling
// reading's row, which only a row can carry, sets it to what is left of its own deadline, since a
// loaded database can answer that reading after deadlineCancelTimeout. A watch without it keeps
// that bound: TestACuttingReadingAfterAFailedOneKeepsItsScanPastTheStop's first reading, which
// never has its row, must end on it, with an error, before the test's give-up.
func withSignallingBound(bound func() time.Duration) watchOption {
	return func(w *watch) { w.signallingBound = bound }
}

// withRewrittenReadings gives a watch its rewrite.
func withRewrittenReadings(rewrite func(query string) string) watchOption {
	return func(w *watch) { w.rewrite = rewrite }
}

// startWatch starts a watch of backend pid, reading every interval on c, which from cut on cancels
// each reader-holding wait it sees (cancelWaitQuery) where cuts is true.
func startWatch(ctx context.Context, c clock.Clock, interval time.Duration, dial func(context.Context) (*pgx.Conn, func(), error), pid uint32, cut time.Time, cuts bool, opts ...watchOption) *watch {
	ctx, cancel := context.WithCancel(ctx)
	w := &watch{cancel: cancel, done: make(chan struct{})}
	for _, opt := range opts {
		opt(w)
	}
	go w.run(ctx, c, interval, dial, pid, cut, cuts)
	return w
}

func (w *watch) run(ctx context.Context, c clock.Clock, interval time.Duration, dial func(context.Context) (*pgx.Conn, func(), error), pid uint32, cut time.Time, cuts bool) {
	defer close(w.done)
	var conn *pgx.Conn
	// release is what dial answered with conn, called once conn is closed (Locking.WatchConn).
	var release func()
	closeConn := func() {
		if conn == nil {
			return
		}
		closing, cancel := context.WithTimeout(context.Background(), watchCloseTimeout)
		defer cancel()
		conn.Close(closing)
		conn = nil
		if release != nil {
			release()
			release = nil
		}
	}
	defer closeConn()
	// backendSignalled is true once a cutting reading's row has said it signalled the backend. Only
	// the watch's goroutine touches it. Unlike w.cancelled, a cutting Scan that failed does not set
	// it: that query may never have reached Postgres, and the reading after it may be the one that
	// signals.
	backendSignalled := false
	var nextWaitReport time.Time
	// read takes one reading (watch.reading) on queryCtx (and dials on dialCtx where the watch has
	// no connection yet); cancels says it is cancelWaitQuery's, whose column says whether
	// it signalled the backend. Until a reading's row has said so (backendSignalled), a cutting
	// reading's queryCtx is detached from the watch's own cancel and bounded by
	// deadlineCancelTimeout, so the stop that follows a fast cancel (Postgres answers the runner's
	// statement before the reading's row is read) does not abort the Scan that says the backend was
	// signalled. A cutting reading that fails after its query was sent (its bound ran out, or the
	// transport broke) may have signalled the backend, so it counts as a cancel: the runner's 57014
	// that follows is then the cut, with the last wait the watch read, and not a plain error that
	// names no lock. Once a row has said the backend was signalled, a later cutting reading reads
	// the wait again, and signals again while the backend still waits; but the stop comes only once
	// the runner's statement has returned, when nothing is left to signal, so such a reading runs
	// on the watch's own context: the stop ends it, rather than wait its bound out past what
	// deadlineCleanup counts, and the watch records no error for it.
	//
	// Under Locking.GiveWayTo a reading before the cut is detached from the watch's own cancel
	// too, once its connection is open, and bounded by deadlineCancelTimeout from then: it may
	// cancel a session of that application, which lets the runner's statement through, and the
	// stop that follows at once must not abort the Scan of the row that names that session, the
	// only source giveWay.log writes its line from. The stop then waits for that reading, within
	// its bound, and so does the cut, which ends the reading's dial and every reading without
	// GiveWayTo: a reading that the cut ends in flight may have cancelled a session it could no
	// longer log. The first cutting reading then begins once that row is read, at most
	// deadlineCancelTimeout past the cut.
	read := func(dialCtx, queryCtx context.Context, cancels bool) {
		if conn == nil {
			dialed, given, err := dial(dialCtx)
			if err != nil {
				if ctx.Err() == nil && (cancels || dialCtx.Err() == nil) {
					w.err = err
				}
				return
			}
			conn, release = dialed, given
		}
		if ctx.Err() != nil {
			return
		}
		if cancels && queryCtx.Err() != nil {
			// The dial used the reading's bound up, or the stop ended a reading on the watch's own
			// context after the check above: nothing was sent, so nothing was signalled, and only
			// the bound running out is a watch failure.
			if ctx.Err() == nil {
				w.err = queryCtx.Err()
			}
			return
		}
		if w.giveWay != nil && !cancels {
			var endBound context.CancelFunc
			queryCtx, endBound = context.WithTimeout(context.WithoutCancel(ctx), deadlineCancelTimeout)
			defer endBound()
		}
		var wait LockWait
		var signals bool
		var signalled []gaveWay
		columns := []any{&wait.LockType, &wait.Mode, &wait.Object, &wait.Holders}
		if cancels {
			columns = append(columns, &signals)
		}
		if w.giveWay != nil {
			columns = append(columns, &signalled)
		}
		query, args := w.reading(pid, cancels)
		if w.rewrite != nil {
			query = w.rewrite(query)
		}
		err := conn.QueryRow(queryCtx, query, args...).Scan(columns...)
		switch {
		case err == nil:
			w.observe(&wait)
			if w.waitingMigration != "" && len(wait.Holders) != 0 && !c.Now().Before(nextWaitReport) {
				reportIndexBuildWait(queryCtx, conn, w.waitingMigration, wait)
				nextWaitReport = c.Now().Add(time.Minute)
			}
			w.cancelled = w.cancelled || signals
			backendSignalled = backendSignalled || signals
			if w.giveWay != nil {
				w.giveWay.log(wait, signalled)
			}
		case errors.Is(err, pgx.ErrNoRows):
			w.observe(nil)
		case cancels && backendSignalled && ctx.Err() != nil:
			// A reading after a row said the backend was signalled, which the stop ended: it lost
			// nothing.
			closeConn()
		case cancels:
			w.cancelled = true
			w.err = err
			closeConn()
		case queryCtx.Err() != nil:
			// The watch stopped, the pre-cut reading's own bound, the cut, or a give-way reading's
			// deadlineCancelTimeout ended the read: drop the broken connection without recording a
			// watch failure.
			closeConn()
		case ctx.Err() == nil:
			// A failed read says nothing about the wait, so it is not observed at all: it neither
			// holds a reading back nor ends a run of empty ones. Do not call observe here, even with
			// nil: [named, empty, failed read, empty] would then name a holder that has left.
			w.err = err
			closeConn()
		}
	}
	ticks := clock.NewTicker(c, interval, false)
	defer func() { ticks.Stop() }()
	var cutPassed <-chan time.Time
	if cuts {
		timer := c.NewTimer(cut.Sub(c.Now()))
		defer timer.Stop()
		cutPassed = timer.C()
	}
	cutting := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-cutPassed:
			cutPassed, cutting = nil, true
			ticks.Stop()
			ticks = clock.NewTicker(c, min(interval, deadlineInterval), true)
			continue
		case <-ticks.C():
		}
		// select chooses at random among ready cases, and Next hands a tick that fell due during a
		// slow reading at once, so that tick can win over a stop that came during the reading.
		if ctx.Err() != nil {
			return
		}
		ticks.Took()
		switch {
		case cutting:
			bound := deadlineCancelTimeout
			if !backendSignalled && w.signallingBound != nil {
				bound = w.signallingBound()
			}
			readingEnd := time.Now().Add(bound)
			dialCtx, cancelDial := context.WithDeadline(ctx, readingEnd)
			queryParent := context.WithoutCancel(ctx)
			if backendSignalled {
				queryParent = ctx
			}
			queryCtx, cancelQuery := context.WithDeadline(queryParent, readingEnd)
			read(dialCtx, queryCtx, true)
			cancelQuery()
			cancelDial()
		case cuts:
			readCtx, cancel := c.WithDeadline(ctx, cut)
			read(readCtx, readCtx, false)
			cancel()
		default:
			read(ctx, ctx, false)
		}
		ticks.Next()
	}
}

// reading is the query of one reading of backend pid and its arguments: cancelWaitQuery from the
// attempt's cut on (cancels) and lockWaitQuery before it, or, under Locking.GiveWayTo, each with
// giveWayColumn, giveWayCancelWaitQuery and giveWayLockWaitQuery.
func (w *watch) reading(pid uint32, cancels bool) (string, []any) {
	switch {
	case w.giveWay == nil && cancels:
		return cancelWaitQuery, []any{pid}
	case w.giveWay == nil:
		return lockWaitQuery, []any{pid}
	case cancels:
		return giveWayCancelWaitQuery, []any{pid, w.giveWay.application}
	default:
		return giveWayLockWaitQuery, []any{pid, w.giveWay.application}
	}
}

// observe records one reading of what the migration waits for; wait is nil when it was not
// waiting at that reading. pg_locks and pg_blocking_pids read the lock table in separate passes, so
// one reading taken as the cancellation dequeues the migration can list its ungranted lock with no
// blocker: an empty reading of the recorded wait's lock is held back rather than replacing it. A
// second empty reading in a row does replace it, since a holder that has left - or one
// pg_blocking_pids cannot name, such as a prepared transaction, which it reports as pid 0 - must
// not stay named.
func (w *watch) observe(wait *LockWait) {
	if wait == nil {
		// Not waiting at this reading: an earlier wait the migration got past stays recorded, since
		// only a later one it did not get past would replace it, and a later wait starts afresh.
		w.heldBack = false
		return
	}
	sameLock := w.wait != nil && w.wait.Mode == wait.Mode && w.wait.Object == wait.Object
	w.heldBack = len(wait.Holders) == 0 && sameLock && !w.heldBack
	if !w.heldBack {
		w.wait = wait
	}
}

// stop ends the watch and returns the last wait it saw, whether a reading from the cut on
// signalled the backend, and the last error its reads met.
func (w *watch) stop() (wait *LockWait, cancelled bool, err error) {
	w.cancel()
	<-w.done
	return w.wait, w.cancelled, w.err
}
