package storetest

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func CountLockWaits(ctx context.Context, database *store.Store, like string) (int, error) {
	var waiting int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting+` and query like $1
	`, like).Scan(&waiting); err != nil {
		return 0, fmt.Errorf("inspect database locks: %w", err)
	}
	return waiting, nil
}

// OwnerLockWaiters counts the sessions that wait for an owner lock, and those of them that hold a transaction id. It leaves
// out the settlement of a document, which starts by itself beside the request that a test waits for and is named only where
// the test hooks are on (docs.SettlementApplicationName).
func OwnerLockWaiters(t testing.TB, database *store.Store) (waiting, holdingXid int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), count(*) filter (where backend_xid is not null)
		from pg_stat_activity
		where datname = current_database() and `+lockwaittest.WaitingOn("advisory")+`
		  and (query = $1 or query like '%owner_lock%') and pid <> pg_backend_pid()
		  and not starts_with(application_name, 'dispatch-settlement')
	`, store.OwnerLockStatement).Scan(&waiting, &holdingXid); err != nil {
		t.Fatalf("read pg_stat_activity and pg_locks: %v", err)
	}
	return waiting, holdingXid
}

func AwaitOwnerLockWaiter[T any](t testing.TB, database *store.Store, what string, answered <-chan T) (T, bool, int) {
	t.Helper()
	type seen struct {
		answer              T
		early               bool
		waiting, holdingXid int
	}
	got := testwait.Until(t, what+" to wait on an owner lock, or to answer (the owner-lock waiters last read)", func() (seen, bool) {
		select {
		case early := <-answered:
			return seen{answer: early, early: true}, true
		default:
		}
		waiting, holdingXid := OwnerLockWaiters(t, database)
		return seen{waiting: waiting, holdingXid: holdingXid}, waiting > 0
	})
	return got.answer, got.early, got.holdingXid
}

func HoldsTransactionID(ctx context.Context, database *store.Store, pid uint32) (bool, error) {
	var holds bool
	if err := database.Pool.QueryRow(ctx, `
		select exists (
			select 1 from pg_locks
			where pid = $1 and locktype = 'transactionid' and mode = 'ExclusiveLock' and granted
		)`, pid).Scan(&holds); err != nil {
		return false, fmt.Errorf("read whether backend %d holds a transaction id: %w", pid, err)
	}
	return holds, nil
}

func waitingBehind(holder string) string {
	return `
	with recursive waiting(pid) as (
		select pid from pg_locks
		where not granted and ` + holder + ` = any(pg_blocking_pids(pid))
		union
		select blocked.pid from pg_locks blocked, waiting
		where not blocked.granted and waiting.pid = any(pg_blocking_pids(blocked.pid))
	)
`
}

var waitingBehindHolder = waitingBehind("pg_backend_pid()")

// WaitForLockWaiters waits until want backends queue behind the locks of holder, and returns how
// many do. It reads through holder, and PostgreSQL refuses every statement of a transaction after
// one that failed, so the reading keeps the first error.
func WaitForLockWaiters(t testing.TB, holder pgx.Tx, want int) int {
	t.Helper()
	ctx := testwait.ReadingContext(t)
	type reading struct {
		Waiting int
		Err     error
	}
	var got reading
	return testwait.Until(t, fmt.Sprintf("%d backends to queue behind the held lock (the count last read)", want), func() (reading, bool) {
		if got.Err == nil {
			got.Waiting, got.Err = LockWaiters(ctx, holder)
		}
		return got, got.Err == nil && got.Waiting >= want
	}).Waiting
}

// ReleaseInTurn rolls holders back one after another, each heldFor after a backend queued behind it,
// and fails t unless writer answered nil before the last of them let go. The pass under test queues
// behind each holder in turn, and writer, a channel with room for its answer, waits for what the pass
// held first: a pass that keeps its first lock through all its waits lets the writer through after
// the last holder alone. A single holder stays until the writer has answered. The order of the two
// decides, and no time does, so a slow machine fails no pass that lets go.
func ReleaseInTurn(t testing.TB, holders []pgx.Tx, heldFor time.Duration, writer <-chan error) {
	t.Helper()
	const answer = "the writer behind the pass's first lock to end"
	var err error
	answered := len(holders) == 1
	if answered {
		err = testwait.Receive(t, answer, writer)
	}
	for index, holder := range holders {
		if len(holders) > 1 {
			WaitForLockWaiters(t, holder, 1)
			time.Sleep(heldFor)
		}
		if last := index == len(holders)-1; last && !answered && len(writer) == 0 {
			t.Errorf("the writer still waits for the pass's first lock when the last of %d holders lets go", len(holders))
		}
		if err := holder.Rollback(testwait.ReadingContext(t)); err != nil {
			t.Fatalf("let go of holder %d: %v", index+1, err)
		}
	}
	if !answered {
		err = testwait.Receive(t, answer, writer)
	}
	if err != nil {
		t.Errorf("the writer behind the pass's first lock: %v", err)
	}
}

func LockWaiters(ctx context.Context, holder pgx.Tx) (int, error) {
	var count int
	if err := holder.QueryRow(ctx, waitingBehindHolder+`select count(*) from waiting`).Scan(&count); err != nil {
		return 0, fmt.Errorf("inspect database locks: %w", err)
	}
	return count, nil
}

// sessionApplication is a backend's application_name without the process identity a store's
// sessions end it with (store.SessionName), which is the whole name when the name was empty.
const sessionApplication = `regexp_replace(activity.application_name, '(^| )[0-9a-f-]{36}$', '')`

// cutSession holds for a name that store.SessionName cut at its start so that the process identity
// fits in PostgreSQL's limit: the name, identity included, fills that limit.
const cutSession = `activity.application_name ~ ' [0-9a-f-]{36}$'
	and octet_length(activity.application_name) = current_setting('max_identifier_length')::int`

// ofApplications holds for a backend whose name, without a process identity, is a named
// application, or that application and a slash before a separate pool's name. Of a name that
// store.SessionName cut (cutSession), it holds when what is left is the end of the application, or
// the end of the application and the slash before a pool's name.
const ofApplications = `exists (
	select 1 from unnest($1::text[]) as named(application),
		lateral (select ` + sessionApplication + ` as name) session
	where session.name = named.application or starts_with(session.name, named.application || '/')
		or (` + cutSession + `
			and (right(named.application, length(session.name)) = session.name
				or (strpos(session.name, '/') > 0
					and right(named.application || '/', strpos(session.name, '/')) = left(session.name, strpos(session.name, '/'))))))`

// LockWaitersFrom counts the backends queued behind holder's lock whose application_name, without
// a process identity (store.SessionName), is application or one of more, or starts with one of
// them and a slash, as the separate pools of a store opened under that name call themselves; a
// name that store.SessionName cut at its start counts when what is left ends it (ofApplications).
func LockWaitersFrom(ctx context.Context, holder pgx.Tx, application string, more ...string) (int, error) {
	if _, err := holder.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
		return 0, fmt.Errorf("clear the transaction's snapshot of pg_stat_activity: %w", err)
	}
	var count int
	if err := holder.QueryRow(ctx, waitingBehindHolder+`
		select count(*) from waiting join pg_stat_activity activity using (pid)
		where `+ofApplications, append([]string{application}, more...)).Scan(&count); err != nil {
		return 0, fmt.Errorf("inspect database locks: %w", err)
	}
	return count, nil
}

func QueuedBehind(ctx context.Context, holder pgx.Tx, pid uint32) (bool, error) {
	var queued bool
	if err := holder.QueryRow(ctx, waitingBehindHolder+`select exists (select 1 from waiting where pid = $1)`, pid).Scan(&queued); err != nil {
		return false, fmt.Errorf("inspect database locks: %w", err)
	}
	return queued, nil
}

// QueuedAmong is those of pids whose backends queue behind a lock holder's transaction holds
// (QueuedBehind), in the order pids gives them.
func QueuedAmong(ctx context.Context, holder pgx.Tx, pids []uint32) ([]uint32, error) {
	var queued []uint32
	for _, pid := range pids {
		behind, err := QueuedBehind(ctx, holder, pid)
		if err != nil {
			return nil, err
		}
		if behind {
			queued = append(queued, pid)
		}
	}
	return queued, nil
}

func QueuedBehindBackend(ctx context.Context, database *store.Store, holderPID, pid uint32) (bool, error) {
	var queued bool
	if err := database.Pool.QueryRow(ctx, waitingBehind("$1::integer")+`select exists (select 1 from waiting where pid = $2)`, holderPID, pid).Scan(&queued); err != nil {
		return false, fmt.Errorf("inspect database locks: %w", err)
	}
	return queued, nil
}

// CurrentPID answers the backend of a pool's one connection, as it is when it is called (OpenFollowed).
type CurrentPID func() uint32

// BackendPID is the backend that a wait looks at: one whose connection stays, or the one that CurrentPID
// answers at each look.
type BackendPID interface{ uint32 | CurrentPID }

func pidOf[B BackendPID](backend B) uint32 {
	if current, moves := any(backend).(CurrentPID); moves {
		return current()
	}
	return any(backend).(uint32)
}

type lentConnection struct {
	pool atomic.Pointer[pgxpool.Pool]
	pid  atomic.Uint32
}

func (l *lentConnection) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return ctx
}

func (l *lentConnection) TraceAcquireEnd(_ context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if data.Conn != nil && pool == l.pool.Load() {
		l.pid.Store(data.Conn.PgConn().PID())
	}
}

// OpenFollowed opens a pool from config, and answers the backend of the connection that the pool lent last.
// A pool of one connection opens another, on another backend, after a limit of a call has closed the one
// the call had: the use of a session has such a limit, and a request writes that use before its own work.
// So a pid read before the call can be a backend that is gone. The pools that a store opens beside it from
// a copy of config do not count, such as the one of its listener, whose connection starts under the same
// application_name.
func OpenFollowed(ctx context.Context, config *pgxpool.Config) (*pgxpool.Pool, CurrentPID, error) {
	lent, traced := &lentConnection{}, multitracer.New(config.ConnConfig.Tracer)
	traced.PoolAcquireTracers = append(traced.PoolAcquireTracers, lent)
	config.ConnConfig.Tracer = traced
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	lent.pool.Store(opened)
	return opened, lent.pid.Load, nil
}

// WaitForQueuedBehind waits for backend to queue behind a lock the test's transaction holder holds,
// or for answered to answer first, which it reports. A CurrentPID backend is read at each look, so
// the wait is for the backend of the moment: pass the function itself, never a pid read once before
// the request.
func WaitForQueuedBehind[T any, B BackendPID](t testing.TB, holder pgx.Tx, backend B, answered <-chan T) (T, bool) {
	t.Helper()
	ctx := context.Background()
	return waitForQueued(t, fmt.Sprintf("backend %d to queue behind the lock, or its call to answer", pidOf(backend)), backend, answered,
		func() string { return "the holder" },
		func(pid uint32) (bool, error) { return QueuedBehind(ctx, holder, pid) },
		func(pid uint32) (string, error) { return LockWaitsOf(ctx, holder, pid) })
}

// LockWaitingBackend is the backend on which a call over the pool named application waits for a lock, or 0
// once answered, which must be buffered, holds the call's answer. A call that borrows a raw connection on
// its way runs its later statements on another backend, so none can be named before it waits.
func LockWaitingBackend[T any](t testing.TB, database *store.Store, application string, answered <-chan T) (pid uint32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a session of %q to wait for a lock, or its call to answer", application), func() (uint32, bool) {
		if len(answered) > 0 {
			return 0, true
		}
		if err := database.Pool.QueryRow(context.Background(), `select coalesce(min(pid), 0) from pg_stat_activity
			where datname = current_database() and application_name = $1 and `+lockwaittest.Waiting, application).Scan(&pid); err != nil {
			t.Fatalf("read the sessions of %q: %v", application, err)
		}
		return pid, pid != 0
	})
	return pid
}

// SingleConnectionNamed is SingleConnection whose sessions are named application.
func SingleConnectionNamed(t testing.TB, database *store.Store, application string) *store.Store {
	t.Helper()
	return Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.RuntimeParams["application_name"] = application
	})
}

func WaitForEachQueuedBehind(t testing.TB, holder pgx.Tx, pid uint32, more ...uint32) {
	t.Helper()
	ctx := context.Background()
	pids := append([]uint32{pid}, more...)
	testwait.Until(t, fmt.Sprintf("backends %v to queue behind the held lock (each not yet queued, and the locks it waits for)", pids), func() ([]string, bool) {
		var unqueued []string
		for _, pid := range pids {
			queued, err := QueuedBehind(ctx, holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				continue
			}
			waits, err := LockWaitsOf(ctx, holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			unqueued = append(unqueued, fmt.Sprintf("backend %d waits for: %s", pid, waits))
		}
		return unqueued, len(unqueued) == 0
	})
}

func WaitForQueuedBehindBackend[T any, H, B BackendPID](t testing.TB, database *store.Store, holder H, backend B, answered <-chan T) (T, bool) {
	t.Helper()
	ctx := context.Background()
	return waitForQueued(t, fmt.Sprintf("backend %d to queue behind backend %d, or its call to answer", pidOf(backend), pidOf(holder)), backend, answered,
		func() string { return fmt.Sprintf("backend %d", pidOf(holder)) },
		func(pid uint32) (bool, error) { return QueuedBehindBackend(ctx, database, pidOf(holder), pid) },
		func(pid uint32) (string, error) {
			var waits string
			if err := database.Pool.QueryRow(ctx, lockWaitsOf, pid).Scan(&waits); err != nil {
				return "", fmt.Errorf("inspect database locks: %w", err)
			}
			return waits, nil
		})
}

func waitForQueued[T any, B BackendPID](
	t testing.TB, what string, backend B, answered <-chan T,
	holder func() string, queued func(pid uint32) (bool, error), waits func(pid uint32) (string, error),
) (T, bool) {
	t.Helper()
	var answer T
	var early bool
	testwait.Until(t, what, func() (string, bool) {
		select {
		case answer = <-answered:
			early = true
			return "answered", true
		default:
		}
		pid := pidOf(backend)
		behind, err := queued(pid)
		if err != nil {
			t.Fatal(err)
		}
		if behind {
			return "queued", true
		}
		locks, err := waits(pid)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("not queued behind %s and not answered; backend %d waits for: %s", holder(), pid, locks), false
	})
	return answer, early
}

const lockWaitsOf = `
	select coalesce(string_agg(format('%s %s, blocked by backends %s', locktype, mode, pg_blocking_pids(pid)), '; '), 'no lock')
	from pg_locks where pid = $1 and not granted
`

func LockWaitsOf(ctx context.Context, holder pgx.Tx, pid uint32) (string, error) {
	var waits string
	if err := holder.QueryRow(ctx, lockWaitsOf, pid).Scan(&waits); err != nil {
		return "", fmt.Errorf("inspect database locks: %w", err)
	}
	return waits, nil
}

func WaitForStatementBehind(t testing.TB, database *store.Store, holder pgx.Tx, statement string) uint32 {
	t.Helper()
	return testwait.Until(t, statementBehindFact(statement), readStatementBehind(t, database, holder, statement)).Queued
}

// WaitForStatementBehindBeforeAnswer is WaitForStatementBehind for a statement that call runs and
// whose answer answered carries: a call that answers before a session running statement queues
// behind holder fails t at once, naming its answer (testwait.UntilBeforeAnswer). answered must be
// buffered, since the wait sees an answer only once it stands in the channel.
func WaitForStatementBehindBeforeAnswer[T any](t testing.TB, database *store.Store, holder pgx.Tx, statement, call string, answered <-chan T) uint32 {
	t.Helper()
	return testwait.UntilBeforeAnswer(t, statementBehindFact(statement), call, answered, readStatementBehind(t, database, holder, statement)).Queued
}

type statementBehind struct {
	Running []uint32
	Queued  uint32
}

func statementBehindFact(statement string) string {
	return fmt.Sprintf("a session running %q to queue behind the lock", statement)
}

func readStatementBehind(t testing.TB, database *store.Store, holder pgx.Tx, statement string) func() (statementBehind, bool) {
	ctx := context.Background()
	return func() (statementBehind, bool) {
		rows, err := database.Pool.Query(ctx, `
			select pid from pg_stat_activity where datname = current_database() and query = $1
		`, statement)
		if err != nil {
			t.Fatalf("read the sessions running %q: %v", statement, err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the sessions running %q: %v", statement, err)
		}
		queued, err := QueuedAmong(ctx, holder, pids)
		if err != nil {
			t.Fatal(err)
		}
		if len(queued) > 0 {
			return statementBehind{Running: pids, Queued: queued[0]}, true
		}
		return statementBehind{Running: pids}, false
	}
}

// SessionsBehind is the backends of application running statement that queue behind holder's
// lock, each named application or application and a slash before a separate pool's name, with or
// without a process identity after it (store.SessionName), or the end of such a name that
// store.SessionName cut at its start (ofApplications).
func SessionsBehind(ctx context.Context, database *store.Store, holder pgx.Tx, application, statement string) ([]uint32, error) {
	_, queued, err := sessionsBehind(ctx, database, holder, application, statement)
	return queued, err
}

func sessionsBehind(ctx context.Context, database *store.Store, holder pgx.Tx, application, statement string) (candidates, queued []uint32, err error) {
	rows, err := database.Pool.Query(ctx, `
		select pid from pg_stat_activity activity
		where datname = current_database() and query = $2 and `+ofApplications+`
	`, []string{application}, statement)
	if err != nil {
		return nil, nil, fmt.Errorf("read the sessions named %q running %q: %w", application, statement, err)
	}
	candidates, err = pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		return nil, nil, fmt.Errorf("read the sessions named %q running %q: %w", application, statement, err)
	}
	queued, err = QueuedAmong(ctx, holder, candidates)
	if err != nil {
		return nil, nil, err
	}
	return candidates, queued, nil
}

// WaitForSessionBehind waits for a backend of application running statement, matched as
// SessionsBehind matches it, to queue behind holder's lock, and answers the first such backend
// outside except.
// A test that must hold or fail the writes of one server alone gives that server's pool an identity
// of its own in application_name (store.SessionName), and its trigger and its waits match that
// name. They read the backend's process id again at each look. A pool replaces a connection that it
// loses, and a hold on the old process id then never fires: the write goes on, and the test fails
// with words that point at the product.
func WaitForSessionBehind(t testing.TB, database *store.Store, holder pgx.Tx, application, statement string, except ...uint32) uint32 {
	t.Helper()
	ctx := context.Background()
	type reading struct {
		Candidates []uint32
		Queued     []uint32
		Selected   uint32
	}
	return testwait.Until(t, fmt.Sprintf("a session named %q running %q to queue behind the lock", application, statement), func() (reading, bool) {
		candidates, queued, err := sessionsBehind(ctx, database, holder, application, statement)
		if err != nil {
			t.Fatal(err)
		}
		last := reading{Candidates: candidates, Queued: queued}
		for _, pid := range queued {
			if !slices.Contains(except, pid) {
				last.Selected = pid
				break
			}
		}
		return last, last.Selected != 0
	}).Selected
}
