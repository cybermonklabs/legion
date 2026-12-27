package pgmigrate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
)

const LockTimeout = 5 * time.Second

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
// that table, and that it delays the boot. Each wait is bounded, not the attempt: a build waits
// more than once (for the table's writers, then for older snapshots), and an attempt that follows
// a timed-out one first drops its leftover. A build or drop that gives up on its first wait spends
// more than LockTimeoutRetryBudget in that one wait, so that attempt is the start's last, and the
// next start tries again (RetryLockTimeouts); a build or drop that succeeds spends none of the
// budget, however long it ran. The cut of a run's budget (ForRun, budgetCut) cancels only a wait
// that holds readers (the package doc), so a concurrent build's wait for older snapshots is not
// cancelled once its attempt would take the run past the budget: the build still makes each of its
// remaining waits (for writers, for older snapshots, and the drop of a leftover), each up to
// IndexBuildLockTimeout. Nothing stops a build or drop at the Deployment's 600 s progress
// deadline: the deploy's apply reports a roll whose build or drop runs past it as failed, and a
// drop goes on up to its statement_timeout (buildStatementTimeout: the bound the migration
// declares, else IndexBuildStatementTimeout), a build until it ends (indexBuildSettings). Where
// that is longer than what is left of the app container's startup probe of 30 minutes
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

const IndexBuildMaintenanceWorkMem = "1GB"

const indexBuildSettings = `select set_config('maintenance_work_mem',
         case when $2::text <> '' then $2::text
              when pg_size_bytes(current_setting('maintenance_work_mem')) >= pg_size_bytes($1)
              then current_setting('maintenance_work_mem') else $1 end, false),
       set_config('max_parallel_maintenance_workers', $3::int::text, false),
       set_config('statement_timeout', '0', false),
       case when current_setting('transaction_timeout', true) is null then null
            else set_config('transaction_timeout', '0', false) end,
       set_config('client_min_messages', 'error', false)`

var indexBuildSettingNames = []string{"maintenance_work_mem", "max_parallel_maintenance_workers", "statement_timeout", "transaction_timeout", "client_min_messages"}

const diagnosisCleanupTimeout = 1 * time.Second

const lockNotAvailable = "55P03"

const queryCanceled = "57014"

type Locking struct {
	Timeout           time.Duration
	IndexBuildTimeout time.Duration
	RetryBudget       time.Duration
	Deadline          clock.Deadline
	Clock             clock.Clock
	WatchConn         func(ctx context.Context) (conn *pgx.Conn, release func(), err error)
	GiveWay           *GiveWay
	run               *runBudget
	cuttingBound      watchOption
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
	{"standard_conforming_strings", "on"},
	{"backslash_quote", "safe_encoding"},
	{"client_encoding", "UTF8"},
}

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

const (
	LockTimeoutRetryPause    = 2 * time.Second
	LockTimeoutRetryPauseMax = 10 * time.Second
)

const LockTimeoutRetryBudget = 3 * time.Minute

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

func RetryLockTimeouts(ctx context.Context, migration string, attempt func(context.Context) error) error {
	return Locking{}.RetryLockTimeouts(ctx, migration, attempt)
}

// RetryLockTimeouts runs attempt, which applies the migration named migration, until it succeeds,
// fails with anything but a *LockTimeoutError or a *DeadlockWithMaintenanceError (retriable), or
// has timed out with what its budget has spent, plus the next pause, past l's RetryBudget
// (LockTimeoutRetryBudget in production), or with a pause that woke past it, whatever the attempt's
// number. A deadlock with a maintenance backend is tried again as a timed-out attempt is, and spends
// the budget as one does. The budget is l's run's (ForRun), or one
// of this call's own where ForRun was not called, and only the attempts that time out, with their
// diagnoses, and the pauses spend it, on l's Clock. It makes the first attempt whatever the budget:
// a run whose budget is spent past its end has already ended at the step that spent it. Once each
// attempt returns, it runs the diagnosis of the holders that the attempt's *LockTimeoutError holds
// (DiagnoseLockTimeout). Dispatch has released its attempt's connection and session key by then;
// the broker keeps its acquired connection and, on a mixed run, its session key until the run ends.
// It logs each timed-out attempt, and each deadlock with a maintenance backend, at WARN with its
// number, what the budget has spent, the budget and its error, which names the lock, the sessions
// holding it and
// their diagnoses (LockTimeoutError), and pauses on l's Clock before the next, doubling from
// LockTimeoutRetryPause up to LockTimeoutRetryPauseMax (2 s, 4 s, 8 s, then 10 s). The last
// attempt's error comes back, wrapped with the number of attempts, so errors.As still finds the
// *LockTimeoutError. A Locking whose RetryBudget is negative is refused before the first attempt.
// A runner that applies every migration in one transaction cannot use it: rolling back an attempt
// there would roll back the earlier migrations too, and retrying inside it would hold their locks
// across the pause.
func (l Locking) RetryLockTimeouts(ctx context.Context, migration string, attempt func(context.Context) error) error {
	return l.retryLockTimeouts(ctx, "a migration", "migration", migration, retriable, attempt)
}

func RetryVersionTableLockTimeouts(ctx context.Context, table string, attempt func(context.Context) error) error {
	return Locking{}.RetryVersionTableLockTimeouts(ctx, table, attempt)
}

func (l Locking) RetryVersionTableLockTimeouts(ctx context.Context, table string, attempt func(context.Context) error) error {
	return l.retryLockTimeouts(ctx, "a runner's step on its version table", "table", table, lockTimedOut, attempt)
}

func (l Locking) RetryTableLockTimeouts(ctx context.Context, what, table string, attempt func(context.Context) error) error {
	return l.retryLockTimeouts(ctx, what, "table", table, lockTimedOut, attempt)
}

func lockTimedOut(err error) bool {
	var lockTimeout *LockTimeoutError
	return errors.As(err, &lockTimeout) || isLockNotAvailable(err)
}

func isLockNotAvailable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == lockNotAvailable
}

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
		if errors.As(err, &lockTimeout) {
			bound = millisecondsSetting(lockTimeout.Timeout)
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

func Pin(ctx context.Context, tx pgx.Tx) error {
	return Locking{}.Pin(ctx, tx)
}

func (l Locking) Pin(ctx context.Context, tx pgx.Tx) error {
	return l.pin(ctx, tx, true)
}

func PinSession(ctx context.Context, conn *pgx.Conn) error {
	return Locking{}.PinSession(ctx, conn)
}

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
// read, each lock wait it sees that holds readers (the package doc), and Exec reports that as a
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
	if err := l.execWatched(ctx, tx.Conn(), migration, signIn, nil); err != nil {
		return err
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

func (l Locking) execWatched(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error, sent func(), opts ...watchOption) error {
	timeout := l.timeout()
	if migration.NonTransactional {
		timeout = l.indexBuildTimeout()
	}
	return l.watchExec(ctx, conn, LockTimeoutError{Migration: migration.Name, NonTransactional: migration.NonTransactional, Timeout: timeout}, signIn, sent != nil, func(ctx context.Context) error {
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
}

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
	if l.cuttingBound != nil || l.GiveWay != nil {
		opts = slices.Clip(opts)
	}
	if l.cuttingBound != nil {
		opts = append(opts, l.cuttingBound)
	}
	if l.GiveWay != nil {
		opts = append(opts, withGiveWay(l.GiveWay, bound.Migration))
	}
	watch := startWatch(ctx, l.clock(), watchInterval(bound.Timeout), dial, conn.PgConn().PID(), cut, cuts, l.deadline(), opts...)
	err := fn(ctx)
	wait, cancelled, watchErr := watch.stop(err)
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return fmt.Errorf("migration %s: %w", bound.Migration, err)
	}
	if pgErr.Code == deadlockDetected && l.GiveWay != nil {
		readCtx := ctx
		if outlives {
			readCtx = context.WithoutCancel(ctx)
		}
		readCtx, cancel := l.deadline().WithTimeout(l.clock(), readCtx, LockTimeout)
		pid, application, found := maintenanceParty(readCtx, dial, l.GiveWay, conn.PgConn().PID(), deadlockPIDs(pgErr.Detail))
		cancel()
		if found {
			return &DeadlockWithMaintenanceError{Migration: bound.Migration, PID: pid, Application: application, Err: err}
		}
	}
	deadlineCut := cancelled && mayBeTheCutsCancel(err)
	if !isLockNotAvailable(err) && !deadlineCut {
		return fmt.Errorf("migration %s: %w", bound.Migration, err)
	}
	timedOut := &bound
	timedOut.Wait, timedOut.WatchErr, timedOut.Err = wait, watchErr, err
	if deadlineCut {
		timedOut.RunDeadline, timedOut.RetryBudget = true, l.retryBudget()
	}
	if wait != nil {
		c, d, holders := l.clock(), l.deadline(), wait.Holders
		timedOut.diagnose = func(ctx context.Context) []string {
			if outlives {
				ctx = context.WithoutCancel(ctx)
			}
			return diagnoseHolders(ctx, c, d, dial, holders)
		}
	}
	return timedOut
}

func mayBeTheCutsCancel(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == queryCanceled && !strings.Contains(pgErr.Message, "statement timeout")
}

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

type LockWait struct {
	LockType string
	Mode     string
	Object   string
	Holders  []Session
}

type Session struct {
	PID         uint32         `json:"pid"`
	User        string         `json:"user"`
	Application string         `json:"application"`
	State       string         `json:"state"`
	XactAge     *time.Duration `json:"xact_age"`
}

const idleState = "idle"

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
		), '[]'),
		statement_timestamp()`
	lockWaitRows = `
	from pg_locks w
	where w.pid = $1 and not w.granted
	limit 1`
)

const lockWaitQuery = lockWaitColumns + lockWaitRows

const cancelWaitQuery = lockWaitColumns + `,
		case when ((w.locktype = 'relation' and w.mode = 'AccessExclusiveLock')
			or exists (
				select 1 from pg_locks h
				join pg_class c on c.oid = h.relation
				where h.pid = w.pid and h.granted and h.locktype = 'relation' and h.mode = 'AccessExclusiveLock'
			))
			and w.waitstart < greatest($2::timestamptz, (select backend_start from pg_stat_activity where pid = pg_backend_pid()))
		then case when exists (select 1 from pg_locks n where n.pid = w.pid and not n.granted and n.waitstart = w.waitstart)
			then pg_cancel_backend(w.pid)
			else false
			end
		else false
		end` + lockWaitRows

const giveWayQuery = `
	select a.pid, a.backend_start, a.application_name,
		coalesce((select w.mode || ' on ' || coalesce(w.relation::regclass::text, w.locktype)
			from pg_locks w where w.pid = $1 and not w.granted limit 1), ''),
		pg_cancel_backend(a.pid)
	from pg_stat_activity a
	where a.pid = any(pg_blocking_pids($1))
		and a.datname = current_database() and a.usename = current_user
		and starts_with(a.application_name, $4)
		and exists (select 1 from pg_locks k
			where k.pid = a.pid and k.locktype = 'advisory' and k.granted
				and k.classid::bigint = $2 and k.objid::bigint = $3 and k.objsubid = 2)`

type gaveBackend struct {
	pid   uint32
	start int64
}

func giveWayTo(ctx context.Context, conn *pgx.Conn, g *GiveWay, pid uint32, waiter string, told map[gaveBackend]bool) error {
	rows, err := conn.Query(ctx, giveWayQuery, pid, int64(uint32(g.Namespace)), int64(uint32(g.Key)), g.ApplicationPrefix)
	if err != nil {
		return err
	}
	var gave []GaveWay
	for rows.Next() {
		w := GaveWay{Waiter: waiter}
		var signalled bool
		if err = rows.Scan(&w.PID, &w.BackendStart, &w.Application, &w.Lock, &signalled); err != nil {
			break
		}
		if signalled {
			gave = append(gave, w)
		}
	}
	rows.Close()
	if err == nil {
		err = rows.Err()
	}
	for _, w := range gave {
		backend := gaveBackend{w.PID, w.BackendStart.UnixMicro()}
		if told[backend] {
			continue
		}
		told[backend] = true
		if g.Gave != nil {
			g.Gave(w)
		}
	}
	return err
}

const watchCloseTimeout = 1 * time.Second

type watch struct {
	cancel    context.CancelFunc
	abandon   context.CancelFunc
	done      chan struct{}
	wait      *LockWait
	err       error
	cancelled bool
	signalled atomic.Bool
	heldBack  bool

	cuttingBound     func() time.Duration
	stopDecided      func()
	waitingMigration string
	giveWay          *GiveWay
	waiter           string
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

func withGiveWay(giveWay *GiveWay, waiter string) watchOption {
	return func(w *watch) { w.giveWay, w.waiter = giveWay, waiter }
}

func withCuttingBound(reason string, bound func() time.Duration) watchOption {
	if strings.TrimSpace(reason) == "" {
		panic("pgmigrate: withCuttingBound needs the reason this test's cutting readings take its bound in place of the test's give-up")
	}
	return func(w *watch) { w.cuttingBound = bound }
}

func withStopDecided(decided func()) watchOption {
	return func(w *watch) { w.stopDecided = decided }
}

const zeroDeadlineCut = "pgmigrate: a lock watch armed to cut has a zero Deadline and no stated reason, so each cutting reading would end at production's deadlineCancelTimeout: give the test's Locking (a store's through its SetLockingDeadlineForTest), or its startWatch, the test's give-up, the end testwait.GiveUpAt(t) reports, or, in pgmigrate's own tests, state the reason for another bound with withCuttingBound"

const guardAndDefault = "pgmigrate: PanicOnZeroDeadlineCutsForTest and DefaultDeadlineForTest exclude each other in one binary, since the default fills every zero Deadline the guard looks for"

var (
	guardCalled, defaultCalled bool
	zeroDeadlineCutsPanic      bool
	defaultDeadline            clock.Deadline
)

// DeadlineForTest is the Deadline of a test's give-up, as testwait answers it (GiveUpAt,
// MainGiveUpAt): that end where it reports one, and otherwise the zero Deadline, which keeps
// production's bounds rather than none.
func DeadlineForTest(end time.Time, bounded bool) clock.Deadline {
	if !bounded {
		return clock.Deadline{}
	}
	return clock.DeadlineAt(end, true)
}

// PanicOnZeroDeadlineCutsForTest takes testwait.MainGiveUpAt's answer. Where the binary has a
// deadline, startWatch then panics at a watch armed to cut with a zero Deadline and no stated
// reason. Where it has none (bounded false, as under -timeout 0), no store has a give-up to take,
// so the guard stays off. A test binary's TestMain calls it before any test runs, so startWatch
// reads the switch without a lock; production never calls it.
func PanicOnZeroDeadlineCutsForTest(_ time.Time, bounded bool) {
	if defaultCalled {
		panic(guardAndDefault)
	}
	guardCalled = true
	zeroDeadlineCutsPanic = bounded
}

// DefaultDeadlineForTest takes testwait.MainGiveUpAt's answer and gives each Locking whose Deadline
// is zero that end, for a test binary whose code under test builds a Locking the test cannot reach,
// as a command's run does. Where the binary has no deadline (bounded false, as under -timeout 0 or
// in a test binary run as a server), it leaves Deadline zero, so production's bounds hold rather
// than none. A test binary's TestMain calls it before any test runs, so a Locking reads the default
// without a lock; production never calls it, so a deploy's zero Deadline keeps production's bounds.
func DefaultDeadlineForTest(end time.Time, bounded bool) {
	if guardCalled {
		panic(guardAndDefault)
	}
	defaultCalled = true
	defaultDeadline = DeadlineForTest(end, bounded)
}

func (l Locking) deadline() clock.Deadline {
	if l.Deadline.IsZero() {
		return defaultDeadline
	}
	return l.Deadline
}

func startWatch(ctx context.Context, c clock.Clock, interval time.Duration, dial func(context.Context) (*pgx.Conn, func(), error), pid uint32, cut time.Time, cuts bool, deadline clock.Deadline, opts ...watchOption) *watch {
	ctx, cancel := context.WithCancel(ctx)
	readings, abandon := context.WithCancel(context.WithoutCancel(ctx))
	w := &watch{cancel: cancel, abandon: abandon, done: make(chan struct{})}
	for _, opt := range opts {
		opt(w)
	}
	if zeroDeadlineCutsPanic && cuts && deadline.IsZero() && w.cuttingBound == nil {
		panic(zeroDeadlineCut)
	}
	go w.run(ctx, readings, c, interval, dial, pid, cut, cuts, deadline)
	return w
}

func (w *watch) cuttingReading(readings context.Context, deadline clock.Deadline) (context.Context, context.CancelFunc) {
	if w.cuttingBound != nil {
		return context.WithTimeout(readings, w.cuttingBound())
	}
	return deadline.WithTimeout(clock.Real(), readings, deadlineCancelTimeout)
}

func (w *watch) run(ctx, readings context.Context, c clock.Clock, interval time.Duration, dial func(context.Context) (*pgx.Conn, func(), error), pid uint32, cut time.Time, cuts bool, deadline clock.Deadline) {
	defer close(w.done)
	var conn *pgx.Conn
	var release func()
	var pin *time.Time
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
	told := map[gaveBackend]bool{}
	var nextWaitReport time.Time
	connect := func(dialCtx context.Context) bool {
		if conn != nil {
			return true
		}
		dialed, given, err := dial(dialCtx)
		if err != nil {
			if ctx.Err() == nil && dialCtx.Err() == nil {
				w.err = err
			}
			return false
		}
		conn, release = dialed, given
		return true
	}
	read := func(queryCtx context.Context, query string, cancels bool) {
		if ctx.Err() != nil {
			return
		}
		if cancels && queryCtx.Err() != nil {
			if !errors.Is(queryCtx.Err(), context.Canceled) {
				w.err = queryCtx.Err()
			}
			return
		}
		if w.giveWay != nil && !(cancels && w.signalled.Load()) {
			giveCtx := queryCtx
			if !cancels {
				var cancelGive context.CancelFunc
				giveCtx, cancelGive = context.WithTimeout(context.WithoutCancel(ctx), deadlineCancelTimeout)
				defer cancelGive()
			}
			if err := giveWayTo(giveCtx, conn, w.giveWay, pid, w.waiter, told); err != nil {
				if ctx.Err() == nil {
					w.err = err
				}
				closeConn()
				return
			}
		}
		var wait LockWait
		var answeredAt time.Time
		var signals bool
		columns := []any{&wait.LockType, &wait.Mode, &wait.Object, &wait.Holders, &answeredAt}
		args := []any{pid}
		if cancels {
			columns = append(columns, &signals)
			args = append(args, pin)
		}
		err := conn.QueryRow(queryCtx, query, args...).Scan(columns...)
		switch {
		case err == nil:
			pin = &answeredAt
			w.observe(&wait)
			if w.waitingMigration != "" && len(wait.Holders) != 0 && !c.Now().Before(nextWaitReport) {
				reportIndexBuildWait(queryCtx, conn, w.waitingMigration, wait)
				nextWaitReport = c.Now().Add(time.Minute)
			}
			w.cancelled = w.cancelled || signals
			if signals {
				w.signalled.Store(true)
			}
		case errors.Is(err, pgx.ErrNoRows):
			w.observe(nil)
		case cancels && errors.Is(queryCtx.Err(), context.Canceled):
			closeConn()
		case cancels:
			w.cancelled = true
			w.err = err
			closeConn()
		case queryCtx.Err() != nil:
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
			if connect(ctx) {
				queryCtx, cancelQuery := w.cuttingReading(readings, deadline)
				read(queryCtx, cancelWaitQuery, true)
				cancelQuery()
			}
		case cuts:
			readCtx, cancel := c.WithDeadline(ctx, cut)
			if connect(readCtx) {
				read(readCtx, lockWaitQuery, false)
			}
			cancel()
		default:
			if connect(ctx) {
				read(ctx, lockWaitQuery, false)
			}
		}
		ticks.Next()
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

func (w *watch) stop(err error) (wait *LockWait, cancelled bool, watchErr error) {
	w.cancel()
	if !isLockNotAvailable(err) && (!mayBeTheCutsCancel(err) || w.signalled.Load()) {
		w.abandon()
	}
	if w.stopDecided != nil {
		w.stopDecided()
	}
	<-w.done
	w.abandon()
	return w.wait, w.cancelled, w.err
}
