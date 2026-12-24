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
// (Locking.GiveWayTo). Nothing stops a build or drop at the Deployment's 600 s progress deadline:
// the deploy's apply reports a roll whose build or drop runs past it as failed, and a drop goes on
// up to its statement_timeout (buildStatementTimeout: the bound the migration declares, else
// IndexBuildStatementTimeout), a build until it ends (indexBuildSettings). Where that is longer
// than what is left of the app container's startup probe of 30 minutes
// (dispatchAppStartupPeriodSeconds × dispatchAppStartupFailures in
// packages/envoy/infra/gcp/dispatch_kube.go), the probe may end the container first, and the
// backend runs the statement on: pgx closes the connection and sends no cancel.
const IndexBuildLockTimeout = 5 * time.Minute

// MigrationStatementTimeout bounds each statement of a transactional migration a runner applies,
// and of the runner's own statements in that migration's transaction: Pin sets it
// transaction-local beside lock_timeout, and a migration that needs longer raises its own bound
// with SET LOCAL statement_timeout or Migration.StatementTimeout. A statement in the runner's
// transaction keeps its locks until that transaction ends, so this stops an unexpected long scan
// or rewrite from holding a table for an hour while leaving room for ordinary migrations on a
// busy database. A non-transactional concurrent drop uses IndexBuildStatementTimeout instead,
// unless the migration declares its own bound, and a concurrent build runs with none
// (indexBuildSettings).
const MigrationStatementTimeout = 5 * time.Minute

// IndexBuildStatementTimeout is the statement_timeout ExecNonTransactional sets for the session of
// a concurrent index drop where the migration declares no bound of its own
// (Migration.StatementTimeout): twice IndexBuildLockTimeout, ten minutes, since a statement's first
// lock wait alone may take IndexBuildLockTimeout. In Dispatch's database the session would
// otherwise start at the role's default (store.RoleStatementTimeout), which a statement waiting
// behind serving pods outlasts. Ten minutes is under Dispatch's startup probe of 30 minutes, so a
// drop that runs too long fails with its error and migration's name, rather than the kubelet ending
// a pod whose backend still runs it. A drop that needs longer declares its own bound
// (-- pgmigrate:statement-timeout). A build, and the drop of its leftover, run with no statement
// bound (indexBuildSettings): one that ends a build before it commits leaves the index INVALID.
const IndexBuildStatementTimeout = 2 * IndexBuildLockTimeout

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

const indexBuildSettings = `select set_config('maintenance_work_mem',
         case when pg_size_bytes(current_setting('maintenance_work_mem')) >= pg_size_bytes($1)
              then current_setting('maintenance_work_mem') else $1 end, false),
       set_config('max_parallel_maintenance_workers', '0', false),
       set_config('statement_timeout', '0', false),
       case when current_setting('transaction_timeout', true) is null then null
            else set_config('transaction_timeout', '0', false) end,
       set_config('client_min_messages', 'error', false)`

var indexBuildSettingNames = []string{"maintenance_work_mem", "max_parallel_maintenance_workers", "statement_timeout", "transaction_timeout", "client_min_messages"}

const diagnosisCleanupTimeout = 1 * time.Second

const lockNotAvailable = "55P03"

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
	Timeout           time.Duration
	IndexBuildTimeout time.Duration
	RetryBudget       time.Duration
	Deadline          clock.Deadline
	Clock             clock.Clock
	WatchConn         func(ctx context.Context) (conn *pgx.Conn, release func(), err error)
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
	// watchOptions are what a test gives each lock watch that the Locking starts (watchExec), such
	// as withRewrittenReadings; production sets none.
	watchOptions []watchOption
	run          *runBudget
}

type runBudget struct {
	spent time.Duration
	cut   time.Time
}

func (r *runBudget) begin(now time.Time, budget time.Duration) {
	r.cut = now.Add(budget - r.spent)
}

func (r *runBudget) spend(d time.Duration) time.Duration {
	r.spent += d
	return r.spent
}

const maxLockTimeout = math.MaxInt32 * time.Millisecond

var errUnpinnableTimeout = fmt.Errorf("a timeout bound is zero, for its default, or a whole number of milliseconds, at least one and at most %d", maxLockTimeout.Milliseconds())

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

// statementTimeoutRefusal is why Postgres cannot take m's StatementTimeout as statement_timeout,
// nil where it is zero (no declaration) or a whole number of milliseconds from 1 to 2147483647
// (maxLockTimeout). Exec and ExecNonTransactional return it before pinning the transaction or the
// session, so a Migration built in Go with a bound Postgres cannot take is refused as Load refuses
// one in a file (statementTimeoutDeclaration), and never runs under 0ms (no bound) or a rounded
// bound.
func (m Migration) statementTimeoutRefusal() error {
	if pinnable(m.StatementTimeout) {
		return nil
	}
	return fmt.Errorf("%w; its StatementTimeout is %v: Postgres takes statement_timeout in whole milliseconds, reads 0 as no bound at all and refuses one above %d ms", errUnpinnableTimeout, m.StatementTimeout, maxLockTimeout.Milliseconds())
}

func pinnable(d time.Duration) bool {
	return d == 0 || (d > 0 && d <= maxLockTimeout && d%time.Millisecond == 0)
}

func (l Locking) timeout() time.Duration { return cmp.Or(l.Timeout, LockTimeout) }

func (l Locking) clock() clock.Clock { return cmp.Or[clock.Clock](l.Clock, clock.Real()) }

func (l Locking) timeoutSetting() string {
	return millisecondsSetting(l.timeout())
}

func (l Locking) indexBuildTimeout() time.Duration {
	return cmp.Or(l.IndexBuildTimeout, IndexBuildLockTimeout)
}

func (l Locking) indexBuildTimeoutSetting() string {
	return millisecondsSetting(l.indexBuildTimeout())
}

func (l Locking) firstLockTimeout() time.Duration { return min(l.timeout(), FirstLockTimeout) }

func (l Locking) firstLockTimeoutSetting() string {
	return millisecondsSetting(l.firstLockTimeout())
}

func millisecondsSetting(d time.Duration) string {
	return strconv.FormatInt(d.Milliseconds(), 10) + "ms"
}

type setting struct{ name, value string }

var textSettings = []setting{
	{"standard_conforming_strings", StandardConformingStrings},
	{"backslash_quote", "safe_encoding"},
	{"client_encoding", "UTF8"},
}

// StandardConformingStrings is the value of standard_conforming_strings under which the runners
// apply a text (textSettings), which a check of a caller's that the setting did not move compares.
const StandardConformingStrings = "on"

func withTextSettings(settings ...setting) []setting {
	return append(settings, textSettings...)
}

var resetSettings = []string{"session_authorization", "role", "search_path"}

var resetLocal, resetSession = resetText("set local"), resetText("set")

func resetText(set string) string {
	var text strings.Builder
	for _, name := range resetSettings {
		fmt.Fprintf(&text, "%s %s to default;", set, name)
	}
	return text.String()
}

func (l Locking) pinSettings() []setting {
	return withTextSettings(setting{"lock_timeout", l.timeoutSetting()})
}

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

// yet, and the query of each reading under Locking.GiveWayTo before the cut, on the wall clock, as
// the watch's close is (watchCloseTimeout). A reading that cannot be had then must not hold the
// start, the first cutting reading, which under Locking.GiveWayTo waits for a reading before the
// cut, or the watch's stop any longer; a second is far longer than one round trip on a connection
// open to the database.
const deadlineCancelTimeout = 1 * time.Second

const deadlineInterval = 100 * time.Millisecond

const deadlineCleanup = deadlineCancelTimeout + watchCloseTimeout + LockTimeout + diagnosisCleanupTimeout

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

func lockTimedOut(err error) bool {
	var lockTimeout *LockTimeoutError
	var pgErr *pgconn.PgError
	return errors.As(err, &lockTimeout) || errors.As(err, &pgErr) && pgErr.Code == lockNotAvailable
}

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

func triesAgain(spent, pause, budget time.Duration) bool { return spent+pause <= budget }

func nextPause(pause time.Duration) time.Duration { return min(2*pause, LockTimeoutRetryPauseMax) }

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

type execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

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
// on the connection and sets nothing on the server. The connection's connect hook
// (recordDefaultStatementTimeout in internal/dispatch/store) records the session's default
// statement_timeout in dispatch.default_statement_timeout on the server; this reset clears that
// placeholder, and LiftDefaultStatementTimeout then reads pg_settings for that connection's later
// lock waits.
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
// A migration that declares its own statement bound (Migration.StatementTimeout) runs its
// statements under that bound instead of MigrationStatementTimeout. Exec sets it transaction-local
// after its first Pin and first lock, around the migration's statements alone. Its second Pin
// restores MigrationStatementTimeout for the runner's statements after them. All these settings
// end with tx, leaving the connection's session bound unchanged. A statement that outlasts the
// bound in force fails the migration with Postgres's SQLSTATE 57014, prefixed with the migration's
// file name.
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
// name, the refusal of a Timeout that Postgres cannot take among them: the first Pin returns it
// before it sets anything, and a Migration.StatementTimeout that Postgres cannot take
// (statementTimeoutRefusal) is refused before the first Pin as well, so Exec runs no statement of
// the migration and starts no watch under either. It refuses a baseline, as it refuses a
// non-transactional file, before it sends a statement: a runner that plans baselines runs one with
// ExecBaseline, and one that plans none, the broker's, applies none.
func (l Locking) Exec(ctx context.Context, tx pgx.Tx, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error) error {
	return l.ExecEach(ctx, tx, migration, []string{migration.SQL}, nil, nil, signIn)
}

// ExecEach is Exec of migration that runs texts, in order, in place of migration's own text: the
// same statements, cut where the caller cuts them, with others among them that read pg_catalog and
// the size of a table a statement of the migration changes, such as a measure of that table right
// before the statement. before and after, where set, are called on tx's session right before and
// right after each text, given its place in texts; an error of either ends the migration with it.
// It pins and takes the first locks from migration's own text (takeFirstLocks) once, before any
// text runs, so a setting one text's statement sets stays for the texts after it, as in one text,
// and the ACCESS SHARE lock a measure's read takes on its table comes after the stronger lock the
// migration holds on it already; a first-lock read of texts would cost each migration a scan of
// every added statement.
func (l Locking) ExecEach(ctx context.Context, tx pgx.Tx, migration Migration, texts []string, before, after func(ctx context.Context, piece int) error, signIn func(context.Context, *pgx.ConnConfig) error) error {
	if migration.NonTransactional || nonTransactionalHeader(migration.SQL) {
		return fmt.Errorf("migration %s is non-transactional; this transactional runner cannot apply it", migration.Name)
	}
	if migration.Baseline != nil || IsBaselineText(migration.SQL) {
		return fmt.Errorf("migration %s is a baseline; Exec runs an ordinary migration, and a runner runs a baseline only on an empty version table (ExecBaseline)", migration.Name)
	}
	if err := migration.statementTimeoutRefusal(); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if err := l.Pin(ctx, tx); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if err := l.takeFirstLocks(ctx, tx, migration, signIn); err != nil {
		return err
	}
	if migration.StatementTimeout > 0 {
		declared, args := setConfig(true, []setting{{"statement_timeout", millisecondsSetting(migration.StatementTimeout)}})
		if _, err := tx.Exec(ctx, declared, args...); err != nil {
			return fmt.Errorf("migration %s: set its declared statement_timeout: %w", migration.Name, err)
		}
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
		if table.Only {
			qualified[i] = "only " + qualified[i]
		}
	}
	lock := "lock table " + strings.Join(qualified, ", ") + " in share update exclusive mode"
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

// cancels each observed wait that holds readers (cancelWaitQuery). Under l's GiveWayTo each
// reading also cancels the sessions of that application that block a relation lock conn's
// backend waits for (withGiveWay). The watch and deferred holder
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

const notCollected = " not collected: "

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

const diagnosisQuery = `
	select a.state, a.xact_start, a.backend_xid::text, a.wait_event_type, a.wait_event, a.query,
		l.locktype, l.mode, l.granted, l.relation::regclass::text
	from pg_stat_activity a left join pg_locks l on l.pid = a.pid
	where a.pid = $1
	order by l.granted desc, l.locktype, l.relation::regclass::text, l.mode`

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

const insufficientPrivilege = "<insufficient privilege>"

func visibleQuery(query *string) string {
	if query == nil || *query == insufficientPrivilege {
		return "not visible"
	}
	return strconv.Quote(redactedQuery(*query))
}

// LockWait is a lock a migration's backend was waiting for and the sessions ahead of it.
type LockWait struct {
	LockType string
	Mode     string
	Object   string
	Holders  []Session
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
	Drop             bool
	CallerRetries    bool
	FirstLock        bool
	Timeout          time.Duration
	RunDeadline      bool
	RetryBudget      time.Duration
	Wait             *LockWait
	WatchErr         error
	Diagnoses        []string
	Err              error
	diagnose         func(context.Context) []string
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

const watchReadings = 25

func watchInterval(timeout time.Duration) time.Duration { return timeout / watchReadings }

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

const lockWaitQuery = lockWaitColumns + lockWaitRows

// to the runner's own backend, never to another session; under Locking.GiveWayTo the reading also
// takes giveWayColumn, whose cancels are its own (giveWayCancelWaitQuery).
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

const watchCloseTimeout = 1 * time.Second

// by the cut, but for the query of a reading under Locking.GiveWayTo. From the cut on, readings run
// cancelWaitQuery, first at once and then every min(watchInterval, deadlineInterval), each bounded
// by deadlineCancelTimeout; once one's row has said it signalled the backend, the stop ends those
// after it too. Under Locking.GiveWayTo every reading also takes giveWayColumn, which cancels the
// sessions of that application that block a relation lock the backend waits for (giveWay), and
// neither the stop nor the cut ends the query of a reading before the cut: it runs to its row,
// within deadlineCancelTimeout, so the watch logs each session it cancels, and the first cutting
// reading follows it.
type watch struct {
	cancel    context.CancelFunc
	done      chan struct{}
	wait      *LockWait
	err       error
	cancelled bool
	heldBack  bool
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

// withRewrittenReadings gives a watch its rewrite.
func withRewrittenReadings(rewrite func(query string) string) watchOption {
	return func(w *watch) { w.rewrite = rewrite }
}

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
	backendSignalled := false
	var nextWaitReport time.Time
	// read takes one reading (watch.reading) on queryCtx (and dials on dialCtx where the watch has
	// no connection yet); cancels says it is cancelWaitQuery's, whose column says whether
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
		if ctx.Err() != nil {
			return
		}
		ticks.Took()
		switch {
		case cutting:
			readingEnd := time.Now().Add(deadlineCancelTimeout)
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

func (w *watch) observe(wait *LockWait) {
	if wait == nil {
		w.heldBack = false
		return
	}
	sameLock := w.wait != nil && w.wait.Mode == wait.Mode && w.wait.Object == wait.Object
	w.heldBack = len(wait.Holders) == 0 && sameLock && !w.heldBack
	if !w.heldBack {
		w.wait = wait
	}
}

func (w *watch) stop() (wait *LockWait, cancelled bool, err error) {
	w.cancel()
	<-w.done
	return w.wait, w.cancelled, w.err
}
