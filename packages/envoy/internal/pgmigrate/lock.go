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

	"github.com/sjawhar/envoy/clock"
)

const LockTimeout = 5 * time.Second

const FirstLockTimeout = 2 * time.Second

const IndexBuildLockTimeout = 5 * time.Minute

const MigrationStatementTimeout = 5 * time.Minute

const IndexBuildStatementTimeout = 2 * IndexBuildLockTimeout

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

type Locking struct {
	Timeout           time.Duration
	IndexBuildTimeout time.Duration
	RetryBudget       time.Duration
	Deadline          clock.Deadline
	Clock             clock.Clock
	WatchConn         func(ctx context.Context) (conn *pgx.Conn, release func(), err error)
	run               *runBudget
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

func (l Locking) RetryLockTimeouts(ctx context.Context, migration string, attempt func(context.Context) error) error {
	return l.retryLockTimeouts(ctx, "a migration", "migration", migration, func(err error) bool {
		var lockTimeout *LockTimeoutError
		return errors.As(err, &lockTimeout)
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

func lockTimedOut(err error) bool {
	var lockTimeout *LockTimeoutError
	var pgErr *pgconn.PgError
	return errors.As(err, &lockTimeout) || errors.As(err, &pgErr) && pgErr.Code == lockNotAvailable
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
		), '[]')`
	lockWaitRows = `
	from pg_locks w
	where w.pid = $1 and not w.granted
	limit 1`
)

const lockWaitQuery = lockWaitColumns + lockWaitRows

const cancelWaitQuery = lockWaitColumns + `,
		case when (w.locktype = 'relation' and w.mode = 'AccessExclusiveLock')
			or exists (
				select 1 from pg_locks h
				join pg_class c on c.oid = h.relation
				where h.pid = w.pid and h.granted and h.locktype = 'relation' and h.mode = 'AccessExclusiveLock'
			)
		then pg_cancel_backend(w.pid)
		else false
		end` + lockWaitRows

const watchCloseTimeout = 1 * time.Second

type watch struct {
	cancel    context.CancelFunc
	done      chan struct{}
	wait      *LockWait
	err       error
	cancelled bool
	heldBack  bool

	waitingMigration string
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
	read := func(dialCtx, queryCtx context.Context, query string, cancels bool) {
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
		var wait LockWait
		var signals bool
		columns := []any{&wait.LockType, &wait.Mode, &wait.Object, &wait.Holders}
		if cancels {
			columns = append(columns, &signals)
		}
		err := conn.QueryRow(queryCtx, query, pid).Scan(columns...)
		switch {
		case err == nil:
			w.observe(&wait)
			if w.waitingMigration != "" && len(wait.Holders) != 0 && !c.Now().Before(nextWaitReport) {
				reportIndexBuildWait(queryCtx, conn, w.waitingMigration, wait)
				nextWaitReport = c.Now().Add(time.Minute)
			}
			w.cancelled = w.cancelled || signals
			backendSignalled = backendSignalled || signals
		case errors.Is(err, pgx.ErrNoRows):
			w.observe(nil)
		case cancels && backendSignalled && ctx.Err() != nil:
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
			readingEnd := time.Now().Add(deadlineCancelTimeout)
			dialCtx, cancelDial := context.WithDeadline(ctx, readingEnd)
			queryParent := context.WithoutCancel(ctx)
			if backendSignalled {
				queryParent = ctx
			}
			queryCtx, cancelQuery := context.WithDeadline(queryParent, readingEnd)
			read(dialCtx, queryCtx, cancelWaitQuery, true)
			cancelQuery()
			cancelDial()
		case cuts:
			readCtx, cancel := c.WithDeadline(ctx, cut)
			read(readCtx, readCtx, lockWaitQuery, false)
			cancel()
		default:
			read(ctx, ctx, lockWaitQuery, false)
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

func (w *watch) stop() (wait *LockWait, cancelled bool, err error) {
	w.cancel()
	<-w.done
	return w.wait, w.cancelled, w.err
}
