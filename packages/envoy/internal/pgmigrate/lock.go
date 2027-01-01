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

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
)

const LockTimeout = 5 * time.Second

// FirstLockTimeout must exceed deadlock_timeout, or PostgreSQL cancels not even a routine autovacuum
// for the waiting lock.
const FirstLockTimeout = 2 * time.Second

// IndexBuildLockTimeout bounds each lock wait of a non-transactional migration's concurrent index
// build or drop, and of the drop of the INVALID index an earlier build left (ExecNonTransactional):
// it is the zero Locking's IndexBuildTimeout. A concurrent build waits, as a ShareLock on a
// virtualxid, for every transaction in its database whose snapshot is older than its own, and a
// DROP INDEX CONCURRENTLY waits the same way for every transaction holding any lock on its table.
// Serving pods run search statements of up to 15 s all the time (SearchStatementBound in
// internal/dispatch/api/search/searchkit/search.go), and production records statements of up to 165.2 s
// (max_exec_time in pg_stat_statements), so the bound is five minutes, above both. It does not
// bound a transaction: one that runs several statements, or one of the serving process's loops
// whose transactions no statement_timeout bounds, can outlast it, and the build then gives up. It
// blocks no read or write: while it waits, a concurrent build or drop holds only SHARE UPDATE
// EXCLUSIVE on its table, which no plain read or write conflicts with, and the drop's last ACCESS
// EXCLUSIVE is on an index no session can use any more. The cost is that it holds SHARE UPDATE
// EXCLUSIVE longer, which holds up an autovacuum, an ANALYZE, another index build or DDL on that
// table, and that its caller waits as long. Each wait is bounded, not the attempt: a build waits
// more than once (for the table's writers, then for older snapshots), and an attempt that follows
// a timed-out one first drops its leftover. A build or drop that gives up on its first wait spends
// more than LockTimeoutRetryBudget in that one wait, so that attempt is the start's last, and the
// next start tries again (RetryLockTimeouts); a build or drop that succeeds spends none of the
// budget, however long it ran. The cut of a run's budget (ForRun, budgetCut) cancels only a wait
// for ACCESS EXCLUSIVE or of a backend that holds it, so a concurrent build's wait for older
// snapshots is not cancelled once its attempt would take the run past the budget: the build still
// makes each of its remaining waits (for writers, for older snapshots, and the drop of a leftover),
// each up to IndexBuildLockTimeout. A runner whose release must not wait out a long build leaves
// that build to a session of its own that gives way to the release's migrations
// (Locking.GiveWayTo). Nothing stops a build or drop of a boot at the Deployment's 600 s progress
// deadline: the deploy's apply reports a roll whose build or drop runs past it as failed, and a
// drop goes on up to its statement_timeout (buildStatementTimeout: the bound the migration
// declares, then Locking.StatementTimeout, else IndexBuildStatementTimeout), a build until it ends
// (indexBuildSettings). Where that is longer than what is left of the app container's startup
// probe of 30 minutes (dispatchAppStartupPeriodSeconds × dispatchAppStartupFailures in
// packages/envoy/infra/gcp/dispatch_kube.go), the probe may end the container first. pgx's
// error-close path sends a CancelRequest before closing the connection, which can end the
// statement and leave the index INVALID; abrupt process termination cannot run that path, so the
// backend may run the statement on until it detects the lost connection.
const IndexBuildLockTimeout = 5 * time.Minute

// MigrationStatementTimeout bounds each statement of a transactional migration a runner applies,
// and of the runner's own statements in that migration's transaction, under the zero Locking's
// StatementTimeout: Pin sets it transaction-local beside lock_timeout, and a migration that needs
// longer raises its own bound with SET LOCAL statement_timeout or Migration.StatementTimeout.
// A statement in the runner's transaction keeps its locks until that transaction ends, so this
// stops an unexpected long scan or rewrite from holding a table for an hour while leaving room
// for ordinary migrations on a busy database. A non-transactional concurrent drop uses
// IndexBuildStatementTimeout instead, unless the migration declares its own bound or Locking sets
// StatementTimeout, and a concurrent build runs with none (indexBuildSettings).
const MigrationStatementTimeout = 5 * time.Minute

// IndexBuildStatementTimeout is the statement_timeout ExecNonTransactional sets for the session of
// a concurrent index drop where neither the migration nor Locking declares a bound.
// Migration.StatementTimeout takes precedence over Locking.StatementTimeout.
// The default is twice IndexBuildLockTimeout, ten minutes, since a statement's first
// lock wait alone may take IndexBuildLockTimeout. In Dispatch's database the session would
// otherwise start at the role's default (store.RoleStatementTimeout), which a statement waiting
// behind serving pods outlasts. Ten minutes is under Dispatch's startup probe of 30 minutes, so a
// drop that runs too long fails with its error and migration's name, rather than the kubelet ending
// a pod whose backend still runs it. A drop that needs longer declares its own bound
// (-- pgmigrate:statement-timeout). A build, and the drop of its leftover, run with no statement
// bound (indexBuildSettings): one that ends a build before it commits leaves the index INVALID.
const IndexBuildStatementTimeout = 2 * IndexBuildLockTimeout

const IndexBuildMaintenanceWorkMem = "1GB"

// ClearTimeoutsSQL is the select-list items that set a session's statement_timeout to 0 and, on a
// server that has it (PostgreSQL 17 and later), its transaction_timeout to 0.
const ClearTimeoutsSQL = `set_config('statement_timeout', '0', false), case when current_setting('transaction_timeout', true) is null then null else set_config('transaction_timeout', '0', false) end`

const indexBuildSettings = `select set_config('maintenance_work_mem',
         case when $2::text <> '' then $2::text
              when pg_size_bytes(current_setting('maintenance_work_mem')) >= pg_size_bytes($1)
              then current_setting('maintenance_work_mem') else $1 end, false),
       set_config('max_parallel_maintenance_workers', $3::int::text, false),
       ` + ClearTimeoutsSQL + `,
       set_config('client_min_messages', 'error', false)`

var indexBuildSettingNames = []string{"maintenance_work_mem", "max_parallel_maintenance_workers", "statement_timeout", "transaction_timeout", "client_min_messages"}

const diagnosisCleanupTimeout = 1 * time.Second

// Locking.GiveWayTo and Locking.GiveWayKeys name the sessions the lock watch cancels: a session of
// the current database whose application_name is GiveWayTo and that holds a key of GiveWayKeys, an
// advisory key taken with pg_advisory_lock(bigint), granted in that database.
// GiveWayTo "" cancels none, as cipherd's runner does, which sets neither. The name alone does not
// make a session give way, since a role's or a database's default application_name gives it to
// every session of that role or database. Under GiveWayTo, each reading of the watch, from its
// first tick, calls pg_cancel_backend on each such session that pg_blocking_pids names for the
// runner's backend's wait for a relation lock and that holds or waits for a lock on that relation,
// whether that session builds an index or drops one, and logs each such session once at WARN with
// the migration, the index, the table, its pid and the mode waited for. The watch logs that cancel
// from the reading's answer. So when the statement returns, the watch lets a reading in flight
// finish within its bound. A wait of any other locktype cancels nobody. The watch signs in as the
// runner does, so the runner's login must be that session's role or a member of pg_signal_backend;
// where it may not cancel, Postgres refuses the reading and the wait keeps its own bound.
// RetryLockTimeouts tries every attempt that lost a deadlock again, with whatever session it was
// (lostDeadlock). Only the session that runs a runner's background builds and drops may hold a key
// of GiveWayKeys under that application_name: the watch cancels whatever such a session runs.
//
// Under GiveWayTo, which every Dispatch store's run sets, a reading the stop finds in flight runs to
// its row within deadlineCancelTimeout, or within the bound a test sets in its place, so that it
// logs each session it cancelled, so no verdict puts an upper bound on the wall-clock span around a
// cut of the run's budget.
//
// The watch reads 25 times in the statement's lock_timeout, and at least once each WatchInterval
// where that is set, so a statement that may wait for days is still read. OnWait, where it is set,
// takes each wait the watch reads, on the watch's goroutine and before the statement returns.
//
// HoldLimit is how long a read or a save may wait for the statements of a transactional migration,
// and zero sets no bound. A read or a save is a session that pg_blocking_pids shows behind the
// runner's backend for a table in a mode of a read or a write, for a row, or for an advisory lock.
// Past the limit the watch cancels the migration: one at work ends as a *HeldSavesError, and one
// that itself waited for a lock ends as a *LockTimeoutError whose Held is set. The limit leaves
// alone the migration's first lock, a baseline and a concurrent index build or drop. The watch
// cancels only a statement that its reading before saw too, by its query_start, since a cancel that
// arrives late would end the runner's next statement or its commit. A reading that the stop finds
// in flight runs to its answer within deadlineCancelTimeout, so that the error can name its reason.
// With a HoldLimit, the watch logs for each migration whose statements ran how long they took and
// the longest such wait it saw.
type Locking struct {
	Timeout           time.Duration
	IndexBuildTimeout time.Duration
	StatementTimeout  time.Duration
	RetryBudget       time.Duration
	Deadline          clock.Deadline
	Clock             clock.Clock
	WatchConn         func(ctx context.Context) (conn *pgx.Conn, release func(), err error)
	WatchInterval     time.Duration
	OnWait            func(LockWait)
	GiveWayTo         string
	GiveWayKeys       []int64
	HoldLimit         time.Duration
	lockingHooks
	run *runBudget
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
	name, setting, refused := "Timeout", "lock_timeout", l.Timeout
	switch {
	case !pinnable(l.Timeout):
	case !pinnable(l.IndexBuildTimeout):
		name, refused = "IndexBuildTimeout", l.IndexBuildTimeout
	case !pinnable(l.StatementTimeout):
		name, setting, refused = "StatementTimeout", "statement_timeout", l.StatementTimeout
	default:
		return nil
	}
	return fmt.Errorf("%w; its %s is %v: Postgres takes %s in whole milliseconds, reads 0 as no bound at all and refuses one above %d ms", errUnpinnableTimeout, name, refused, setting, maxLockTimeout.Milliseconds())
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

func (l Locking) statementTimeout() time.Duration {
	return cmp.Or(l.StatementTimeout, MigrationStatementTimeout)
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

func setConfigText(local bool, settings []setting) string {
	var query strings.Builder
	query.WriteString("select ")
	for i, s := range settings {
		if i > 0 {
			query.WriteString(", ")
		}
		fmt.Fprintf(&query, "set_config(%s, %s, %t)", settingLiteral(s.name), settingLiteral(s.value), local)
	}
	return query.String()
}

var settingEscapes = strings.NewReplacer(`\`, `\\`, `'`, `''`)

func settingLiteral(text string) string {
	return "E'" + settingEscapes.Replace(text) + "'"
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

// The pause after an attempt whose NOWAIT was refused and that the lock watch saw wait, after a
// wait that timed out or after a lost deadlock starts at 2 s (LockTimeoutRetryPause) and doubles up
// to 10 s (LockTimeoutRetryPauseMax).
const (
	LockTimeoutRetryPause    = 2 * time.Second
	LockTimeoutRetryPauseMax = 10 * time.Second
)

const LockTimeoutRetryBudget = 3 * time.Minute

// LockRefusedRetryPause is the pause after an attempt whose NOWAIT was refused and that the lock watch never saw waiting.
// Nothing queued behind it, so the next one may come soon; an attempt that waited for a lock held up every later write
// and pauses longer.
const LockRefusedRetryPause = 200 * time.Millisecond

const deadlineCancelTimeout = 1 * time.Second

const deadlineInterval = 100 * time.Millisecond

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

func (l Locking) RetryLockTimeouts(ctx context.Context, migration string, attempt func(context.Context) error) error {
	return l.retryLockTimeouts(ctx, "a migration", "migration", migration, func(err error) bool {
		var lockTimeout *LockTimeoutError
		return errors.As(err, &lockTimeout) || lostDeadlock(err)
	}, attempt)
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

// RetryTableConflicts retries a rolled-back batch after lock conflicts or serialization failure.
// Each attempt must begin and end its own transaction.
func (l Locking) RetryTableConflicts(ctx context.Context, what, table string, attempt func(context.Context) error) error {
	return l.retryLockTimeouts(ctx, what, "table", table, func(err error) bool {
		return lockTimedOut(err) || lostSerialization(err)
	}, attempt)
}

func lockTimedOut(err error) bool {
	var lockTimeout *LockTimeoutError
	return errors.As(err, &lockTimeout) || isLockNotAvailable(err) || lostDeadlock(err)
}

func isLockNotAvailable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgerrcode.LockNotAvailable
}

func lostDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgerrcode.DeadlockDetected
}

func lostSerialization(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgerrcode.SerializationFailure
}

func refusedAtOnce(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgerrcode.LockNotAvailable && strings.HasPrefix(pgErr.Message, "could not obtain lock")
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
	waitedPause := LockTimeoutRetryPause
	for n := 1; ; n++ {
		began := c.Now()
		run.begin(began, budget)
		err := attempt(ctx)
		DiagnoseLockTimeout(ctx, err)
		if err == nil || !timedOut(err) {
			return err
		}
		spent := run.spend(c.Now().Sub(began))
		bound, waited := l.timeoutSetting(), !refusedAtOnce(err) && !lostSerialization(err)
		var lockTimeout *LockTimeoutError
		if errors.As(err, &lockTimeout) {
			bound = millisecondsSetting(lockTimeout.Timeout)
			waited = waited || lockTimeout.Wait != nil
		}
		pause := LockRefusedRetryPause
		if waited {
			pause, waitedPause = waitedPause, nextPause(waitedPause)
		}
		lost, reachedBound := what+" gave up waiting for a lock", false
		switch {
		case lostDeadlock(err):
			lost = what + " lost a deadlock"
		case refusedAtOnce(err):
			lost = what + " was refused a lock"
		case lostSerialization(err):
			lost = what + " could not serialize"
		case lockTimeout != nil && lockTimeout.Held != nil:
			lost = what + " stepped aside for a read or a save that waited behind it"
		default:
			reachedBound = true
		}
		attempted := func(more ...any) []any {
			fields := []any{key, name, "attempt", n, "spent", spent.Round(time.Millisecond), "budget", budget}
			if reachedBound {
				fields = append(fields, "lock_timeout", bound)
			}
			return append(append(fields, more...), "reason", err.Error())
		}
		giveUp := func(why string) error {
			slog.Warn("pgmigrate: "+lost+" on its last attempt; "+why+", so the runner fails", attempted()...)
			return fmt.Errorf("after %s: %w", attemptsMade(n), err)
		}
		if !triesAgain(spent, pause, budget) {
			return giveUp("the next pause would take the run's timed-out attempts and pauses past its retry budget")
		}
		slog.Warn("pgmigrate: "+lost+"; after its pause the runner tries it again, unless the pause takes the run's timed-out attempts and pauses past its retry budget", attempted("pause", pause)...)
		paused := c.Now()
		if c.Sleep(ctx, pause) != nil {
			return fmt.Errorf("after %s: %w", attemptsMade(n), err)
		}
		if spent = run.spend(c.Now().Sub(paused)); !triesAgain(spent, 0, budget) {
			return giveUp("the pause after it took the run's timed-out attempts and pauses past its retry budget")
		}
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
			setting{"statement_timeout", millisecondsSetting(l.statementTimeout())},
		)
	} else {
		settings = l.pinSettings()
	}
	if _, err := db.Exec(ctx, reset+setConfigText(local, settings)); err != nil {
		return fmt.Errorf("set session_authorization, role and search_path to their reset values and set migration settings: %w", err)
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
// placeholder, so the store records it again before the connection serves its pool (resetLent in
// internal/dispatch/store). While nothing has, LiftDefaultStatementTimeout reads pg_settings for
// that connection's lock waits.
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
// lock_timeout at l's Timeout and statement_timeout at l's StatementTimeout. The text
// settings (textSettings) make Postgres read the migration's text as libpg_query reads it.
// All eight settings are transaction-local: they end with tx, and they apply
// whatever the connection's session carries, a setting an earlier migration left on a pooled
// connection by a SET or through stored code that called set_config, a connection option or a
// database default. PostgreSQL reads each batch of SQL before running any of its statements.
//
// A leading LOCK TABLE ... IN ACCESS SHARE MODE NOWAIT runs before the inferred first locks,
// so a migration can fence a source whose TRUNCATE trigger locks a table that preflight needs.
// The first locks (takeFirstLocks) are SHARE UPDATE EXCLUSIVE on the tables inferred from the
// remaining SQL, under l's firstLockTimeout. Where that changed lock_timeout, Exec then sets it
// back to l's Timeout.
// It runs the migration's statements while a watch reads what tx's backend waits for, at the
// ticks of l's Clock (watch). Once they have run without an error, Exec pins tx again. Stored code
// that the migration ran can change a setting for the rest of tx, as set_config(name, value, true)
// does, and the runner's next statements in tx, its insert of the migration's version among them,
// must resolve the version table's name under the values that RESET gives. A runner calls Exec
// once it holds its own advisory lock, never before: a second process's runner waiting for that
// lock is waiting for the first to finish, which queues no read or write behind it, since nothing
// but a runner takes that lock.
//
// A migration that declares its own statement bound (Migration.StatementTimeout) runs its
// statements under that bound instead of l's StatementTimeout. It applies to the leading
// ACCESS SHARE fence and the remaining statements. Preflight and the runner's statements
// after the migration use l's StatementTimeout. All these settings end with tx. A statement
// that outlasts the bound in force fails with Postgres's SQLSTATE 57014 and the migration's name.
//
// signIn is the BeforeConnect of the pool tx came from, nil when the pool has none: the watch's
// own connection signs in as the pool's new connections do. A pool that signs in with a token
// minted per connection needs it, because tx's connection may have signed in long before (up to
// the pool's connection lifetime, plus however long the runner's advisory
// lock and earlier migrations took), past a token's own life, so its configuration's password
// cannot sign the watch in.
//
// Postgres cancels a statement whose lock wait outlasts lock_timeout saying only "canceling
// statement due to lock timeout", so Exec reports that cancellation as a *LockTimeoutError naming
// the migration, the bound that ran out (the first lock's timeout for the first lock, or l's
// Timeout for the migration's statements, given as holding unless the migration sets its own), the
// lock it wanted and the sessions holding it, as the watch last saw them. Where l is a run's (ForRun),
// the watch also cancels, from the attempt's cut on (budgetCut: once the attempt would take the run
// past its retry budget) and while it can read, a wait for ACCESS EXCLUSIVE or of a backend that
// holds it on a relation that readers can see, and Exec reports that as a *LockTimeoutError whose
// RunDeadline is true. The holders' diagnoses
// are not read yet: the error holds them pending, and DiagnoseLockTimeout reads them once tx has
// rolled back. A migration that the watch broke off at its work, because a read or a save had
// waited for it past l's HoldLimit, comes back as a *HeldSavesError. Any other error comes back
// prefixed with the migration's file name, the refusal of a Timeout that Postgres cannot take among
// them: the first Pin returns it before it sets anything, and a Migration.StatementTimeout that
// Postgres cannot take (statementTimeoutRefusal) is refused before the first Pin as well, so Exec
// runs no statement of the migration and starts no watch under either. It refuses a baseline, as it
// refuses a non-transactional file, before it sends a statement: a runner that plans baselines runs
// one with ExecBaseline, and one that plans none, the broker's, applies none.
//
// cancelWaitColumn is the cancel of a reading past the retry budget's cut. It cancels the runner's
// own wait only where that wait began before the watch's last reading that answered with a row
// ($2), or before the watch's own connection, because a reading that the watch gave up on can still
// run in PostgreSQL and would otherwise cancel a later statement's wait.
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
	finishPreExecutionPin := replayLeaf(ctx, "pre-execution-pin")
	if err := l.Pin(ctx, tx); err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	finishPreExecutionPin()
	if end := leadingAccessShareNowait(migration.SQL); end != 0 {
		if err := setDeclaredStatementTimeout(ctx, tx, migration); err != nil {
			return err
		}
		fence := migration
		fence.SQL = migration.SQL[:end]
		unheld := l
		unheld.HoldLimit = 0
		if err := unheld.execWatched(ctx, tx.Conn(), fence, signIn, nil, nil); err != nil {
			return err
		}
		if migration.StatementTimeout > 0 {
			if err := l.Pin(ctx, tx); err != nil {
				return fmt.Errorf("migration %s: after its leading lock: %w", migration.Name, err)
			}
		}
		migration.SQL = migration.SQL[end:]
	}
	if err := l.takeFirstLocks(ctx, tx, migration, signIn); err != nil {
		return err
	}
	if err := setDeclaredStatementTimeout(ctx, tx, migration); err != nil {
		return err
	}
	if err := l.execWatched(ctx, tx.Conn(), migration, signIn, nil, nil); err != nil {
		return err
	}
	finishPostExecutionPin := replayLeaf(ctx, "post-execution-pin")
	if err := l.Pin(ctx, tx); err != nil {
		return fmt.Errorf("migration %s: after its statements: %w", migration.Name, err)
	}
	finishPostExecutionPin()
	return nil
}

func setDeclaredStatementTimeout(ctx context.Context, tx pgx.Tx, migration Migration) error {
	if migration.StatementTimeout == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, setConfigText(true, []setting{{"statement_timeout", millisecondsSetting(migration.StatementTimeout)}})); err != nil {
		return fmt.Errorf("migration %s: set its declared statement_timeout: %w", migration.Name, err)
	}
	return nil
}

func leadingAccessShareNowait(sql string) int {
	r := headReader{sql: sql}
	end := len(sql)
	_ = scanSQL(sql, func(token sqlToken) error {
		switch {
		case token.kind == sqlSpace || token.kind == sqlComment:
			return nil
		case token.kind == sqlOther && sql[token.start:token.end] == ";":
			if len(r.tokens) == 0 {
				return nil
			}
			end = token.end
			return errFirstStatement
		}
		r.tokens = append(r.tokens, token)
		if len(r.tokens) == 1 && !r.peekKeyword("lock") {
			return errFirstStatement
		}
		return nil
	})
	mode := [...]string{"in", "access", "share", "mode", "nowait"}
	modeStart := len(r.tokens) - len(mode)
	if modeStart <= 2 || !r.keyword("lock") || !r.keyword("table") {
		return 0
	}
	r.at = modeStart
	if r.keywords(mode[:]...) != nil {
		return 0
	}
	return end
}

func (l Locking) takeFirstLocks(ctx context.Context, tx pgx.Tx, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error) error {
	finishFirstLockPlanning := replayLeaf(ctx, "first-lock-planning")
	tables, err := firstLockTables(ctx, tx, migration.SQL)
	finishFirstLockPlanning()
	if err != nil {
		return fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if len(tables) == 0 {
		return nil
	}
	firstTimeout := l.firstLockTimeout()
	changedTimeout := firstTimeout != l.timeout()
	if changedTimeout {
		if _, err := tx.Exec(ctx, setConfigText(true, []setting{{"lock_timeout", l.firstLockTimeoutSetting()}})); err != nil {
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
	bound := LockTimeoutError{Migration: migration.Name, FirstLock: true, Timeout: firstTimeout}
	finishFirstLockWatched := replayLeaf(ctx, "first-lock-watched")
	err = l.watchExec(ctx, tx.Conn(), bound, signIn, false, func(ctx context.Context) error {
		_, err := tx.Exec(ctx, lock)
		return err
	})
	finishFirstLockWatched()
	if err != nil {
		return err
	}
	if changedTimeout {
		if _, err := tx.Exec(ctx, setConfigText(true, []setting{{"lock_timeout", l.timeoutSetting()}})); err != nil {
			return fmt.Errorf("migration %s: restore lock_timeout after first lock: %w", migration.Name, err)
		}
	}
	return nil
}

func (l Locking) execWatched(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error, sent func(), answered func(error), opts ...watchOption) error {
	timeout := l.timeout()
	if migration.NonTransactional {
		timeout = l.indexBuildTimeout()
	}
	bound := LockTimeoutError{Migration: migration.Name, NonTransactional: migration.NonTransactional, Timeout: timeout}
	if held := l.heldSavesOf(migration); held != nil {
		opts = append(slices.Clip(opts), withHeldSaves(held))
	}
	return l.watchExec(ctx, conn, bound, signIn, sent != nil, func(ctx context.Context) error {
		defer markRunning(conn.PgConn(), migration.Name)()
		var err error
		if migration.NonTransactional {
			statementCtx := ctx
			if sent != nil {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			var statementTimeout int64
			if err := conn.QueryRow(ctx, "select setting::bigint from pg_catalog.pg_settings where name = 'statement_timeout'").Scan(&statementTimeout); err != nil {
				return fmt.Errorf("read the statement's effective statement_timeout: %w", statementCancellation(err, false))
			}
			if sent != nil {
				statementCtx = context.WithoutCancel(ctx)
				sent()
			}
			started := time.Now()
			finish := replayLeaf(ctx, "wire-nontransactional-sql")
			_, err = conn.Exec(statementCtx, migration.SQL)
			finish()
			elapsed := time.Since(started)
			err = statementCancellation(err, statementTimeout == 0 || elapsed < time.Duration(statementTimeout)*time.Millisecond)
			if _, fromPostgres := errors.AsType[*pgconn.PgError](err); answered != nil && (err == nil || fromPostgres) {
				answered(err)
			}
		} else {
			finish := replayLeaf(ctx, "wire-transactional-sql")
			_, err = conn.Exec(ctx, migration.SQL)
			finish()
		}
		return err
	}, opts...)
}

func (l Locking) watchDial(conn *pgx.Conn, signIn func(context.Context, *pgx.ConnConfig) error) func(context.Context) (*pgx.Conn, func(), error) {
	if l.WatchConn != nil {
		return l.WatchConn
	}
	config := conn.Config()
	return func(ctx context.Context) (*pgx.Conn, func(), error) {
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

func (l Locking) watchExec(ctx context.Context, conn *pgx.Conn, bound LockTimeoutError, signIn func(context.Context, *pgx.ConnConfig) error, outlives bool, fn func(context.Context) error, opts ...watchOption) error {
	dial := l.watchDial(conn, signIn)
	cut, cuts := l.budgetCut()
	opts = slices.Clip(opts)
	if l.GiveWayTo != "" {
		opts = append(opts, withGiveWay(bound.Migration, l.GiveWayTo, l.GiveWayKeys))
	}
	if l.OnWait != nil {
		opts = append(opts, func(w *watch) { w.onWait = l.OnWait })
	}
	l.runBeforeStartWatch(&opts)
	interval := watchInterval(bound.Timeout)
	if l.WatchInterval > 0 {
		interval = min(interval, l.WatchInterval)
	}
	watch := startWatch(ctx, l.clock(), interval, dial, conn.PgConn().PID(), cut, cuts, l.deadline(), opts...)
	began := l.clock().Now()
	err := fn(ctx)
	ran := l.clock().Now().Sub(began)
	wait, cancelled, watchErr := watch.stop(err)
	if err == nil {
		watch.held.logRan(bound.Migration, ran)
		return nil
	}
	held := watch.held.cutOf(err)
	if held != nil && !watch.held.queued {
		return &HeldSavesError{Migration: bound.Migration, Ran: ran, Held: *held, Err: err}
	}
	deadlineCut := cancelled && held == nil && mayBeTheCutsCancel(err)
	if !isLockNotAvailable(err) && !deadlineCut && held == nil {
		return fmt.Errorf("migration %s: %w", bound.Migration, err)
	}
	timedOut := &bound
	timedOut.Wait, timedOut.Held, timedOut.WatchErr, timedOut.Err = wait, held, watchErr, err
	if deadlineCut {
		timedOut.RunDeadline, timedOut.RetryBudget = true, l.retryBudget()
	}
	if wait != nil && !refusedAtOnce(err) {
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
	if canceled, ok := errors.AsType[*statementCanceledError](err); ok {
		return canceled.beforeBound
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgerrcode.QueryCanceled && !strings.Contains(pgErr.Message, "statement timeout")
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

func withDialed(ctx context.Context, c clock.Clock, d clock.Deadline, dial func(context.Context) (*pgx.Conn, func(), error), use func(ctx context.Context, conn *pgx.Conn) (end func(context.Context))) error {
	ctx, cancel := d.WithTimeout(c, ctx, LockTimeout)
	defer cancel()
	conn, release, err := dial(ctx)
	if err != nil {
		return err
	}
	var end func(context.Context)
	defer func() {
		cleanupCtx, cancel := d.WithTimeout(c, context.WithoutCancel(ctx), diagnosisCleanupTimeout)
		defer cancel()
		if end != nil {
			end(cleanupCtx)
		}
		_ = conn.Close(cleanupCtx)
		if release != nil {
			release()
		}
	}()
	end = use(ctx, conn)
	return nil
}

func diagnoseHolders(ctx context.Context, c clock.Clock, d clock.Deadline, dial func(context.Context) (*pgx.Conn, func(), error), holders []Session) []string {
	if len(holders) == 0 {
		return nil
	}
	var diagnoses []string
	err := withDialed(ctx, c, d, dial, func(ctx context.Context, conn *pgx.Conn) func(context.Context) {
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			diagnoses = []string{"diagnosis" + notCollected + diagnosisFailure(err)}
			return nil
		}
		diagnoses = make([]string, len(holders))
		for i, holder := range holders {
			diagnoses[i] = holderDiagnosis(ctx, tx, holder.PID)
		}
		return func(cleanup context.Context) { _ = tx.Rollback(cleanup) }
	})
	if err != nil {
		return []string{"diagnosis" + notCollected + err.Error()}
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
	Held             *HeldSave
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
	if e.Held != nil {
		ended = fmt.Sprintf("when the lock watch ended the wait under its lock_timeout (%s), because %s behind it on %s,", bound, e.Held.waited(), e.Held.Object)
	}
	if refusedAtOnce(e.Err) {
		fmt.Fprintf(&b, "%s was refused a lock that it asks for with NOWAIT%s", subject, effect)
	} else if e.Wait == nil {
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

const cancelWaitQuery = lockWaitColumns + cancelWaitColumn + lockWaitRows

const cancelWaitColumn = `,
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
		end`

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

	cuttingBound func() time.Duration
	giveWay      *giveWay
	held         *heldSaves
	onWait       func(LockWait)
	watchHooks
}

type watchOption func(*watch)

var defaultDeadline clock.Deadline

// DeadlineForTest is the Deadline of a test's give-up, as testwait answers it (GiveUpAt,
// MainGiveUpAt): that end where it reports one, and otherwise the zero Deadline, which keeps
// production's bounds rather than none.
func DeadlineForTest(end time.Time, bounded bool) clock.Deadline {
	if !bounded {
		return clock.Deadline{}
	}
	return clock.DeadlineAt(end, true)
}

// DefaultDeadlineForTest takes testwait.MainGiveUpAt's answer and gives each Locking whose Deadline
// is zero that end, for a test binary whose code under test builds a Locking the test cannot reach,
// as a command's run does. Where the binary has no deadline (bounded false, as under -timeout 0 or
// in a test binary run as a server), it leaves Deadline zero, so production's bounds hold rather
// than none. A test binary's TestMain calls it before any test runs, so a Locking reads the default
// without a lock; production never calls it, so a deploy's zero Deadline keeps production's bounds.
func DefaultDeadlineForTest(end time.Time, bounded bool) {
	watchHooks{}.runBeforeDefaultDeadline()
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
	w.runBeforeWatch(cuts, deadline, w.cuttingBound)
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
	read := func(queryCtx context.Context, cancels bool) {
		if ctx.Err() != nil {
			return
		}
		if cancels && queryCtx.Err() != nil {
			if !errors.Is(queryCtx.Err(), context.Canceled) {
				w.err = queryCtx.Err()
			}
			return
		}
		if w.giveWay != nil && !cancels {
			var endBound context.CancelFunc
			queryCtx, endBound = deadline.WithTimeout(clock.Real(), context.WithoutCancel(ctx), deadlineCancelTimeout)
			defer endBound()
		}
		var wait LockWait
		var answeredAt time.Time
		var signals bool
		var signalled []gaveWay
		columns := []any{&wait.LockType, &wait.Mode, &wait.Object, &wait.Holders, &answeredAt}
		if cancels {
			columns = append(columns, &signals)
		}
		if w.giveWay != nil {
			columns = append(columns, &signalled)
		}
		query, args := w.reading(pid, pin, cancels)
		err := conn.QueryRow(queryCtx, query, args...).Scan(columns...)
		switch {
		case err == nil:
			pin = &answeredAt
			w.observe(&wait)
			if w.onWait != nil {
				w.onWait(wait)
			}
			w.cancelled = w.cancelled || signals
			if signals {
				w.signalled.Store(true)
			}
			if w.giveWay != nil {
				w.giveWay.log(wait, signalled)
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
				read(queryCtx, true)
				cancelQuery()
			}
		case cuts:
			readCtx, cancel := c.WithDeadline(ctx, cut)
			if connect(readCtx) {
				read(readCtx, false)
			}
			cancel()
		default:
			if connect(ctx) {
				read(ctx, false)
			}
		}
		if w.held != nil && conn != nil && !w.signalled.Load() && ctx.Err() == nil {
			readCtx, endBound := deadline.WithTimeout(clock.Real(), context.WithoutCancel(ctx), deadlineCancelTimeout)
			if w.held.read(readCtx, conn, pid) != nil {
				closeConn()
			}
			endBound()
		}
		ticks.Next()
	}
}

func (w *watch) reading(pid uint32, pin *time.Time, cancels bool) (string, []any) {
	switch {
	case w.giveWay == nil && cancels:
		return cancelWaitQuery, []any{pid, pin}
	case w.giveWay == nil:
		return lockWaitQuery, []any{pid}
	case cancels:
		return giveWayCancelWaitQuery, []any{pid, pin, w.giveWay.application, w.giveWay.keys}
	default:
		return giveWayLockWaitQuery, []any{pid, w.giveWay.application, w.giveWay.keys}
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
	if w.giveWay == nil && !isLockNotAvailable(err) && (!mayBeTheCutsCancel(err) || w.signalled.Load()) {
		w.abandon()
	}
	w.runWhenStopDecided()
	<-w.done
	w.abandon()
	return w.wait, w.cancelled, w.err
}

type replayLeafProbeKey struct{}

func WithReplayLeafProbe(ctx context.Context, record func(string, time.Duration)) context.Context {
	return context.WithValue(ctx, replayLeafProbeKey{}, record)
}

func replayLeaf(ctx context.Context, phase string) func() {
	record, _ := ctx.Value(replayLeafProbeKey{}).(func(string, time.Duration))
	if record == nil {
		return func() {}
	}
	started := time.Now()
	return func() { record(phase, time.Since(started)) }
}
