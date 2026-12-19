package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The pools a Pool opens, by the name each one carries: its connections' application_name in
// pg_stat_activity is dispatch-<name>, after the connection string's own name and a slash where it
// names one (applicationName), and the name is its entry in Stats and what Use is asked about.
const (
	// RequestsPool is the request pool store.Open opens: what every API request reads and writes
	// through (SharedPoolSize).
	RequestsPool = "requests"
	// RoomsPool is where a document load takes its connection (Pool.Rooms).
	RoomsPool = "rooms"
	// RoomAppendsPool is where a document room's browser updates are stored (Pool.RoomAppends).
	RoomAppendsPool = "room-appends"
	// HealthPool is the health probe's one connection (Pool.Healthy).
	HealthPool = "health"
	// ListenPool is what the LISTEN connections are dialled through (Pool.Listener).
	ListenPool = "listen"
	// LeasesPool is where a leased maintenance pass holds its lease (Pool.Leases).
	LeasesPool = "leases"
	// OutboxPool is the events outbox's two connections, its scan's and its hold renewal's (Pool.Outbox).
	OutboxPool = "outbox"
	// CompactionPool is where a document's compaction reads and writes (Pool.Compaction).
	CompactionPool = "compaction"
	// BackgroundPool is the background loops' pool (Pool.Background).
	BackgroundPool = "background"
	// LivePool is the live-update readers' pool (Pool.Live).
	LivePool = "live"
	// SettlementsPool is the document settlements' pool (Pool.Settlements).
	SettlementsPool = "settlements"
	// HorizonPool is the event log's safe horizon's pool (Pool.Horizon).
	HorizonPool = "horizon"
	// TextTreesPool is where the background display tree fill reads and writes (Pool.TextTrees).
	TextTreesPool = "text-trees"
	// RegistryPool is the server process registry's own pool, which processes.Register opens
	// (NameRegistryPool).
	RegistryPool = "registry"
)

// poolNames is every pool name. The registry's pool is opened by processes.Register
// (NameRegistryPool).
var poolNames = [...]string{
	RequestsPool, RoomsPool, RoomAppendsPool, HealthPool, ListenPool, LeasesPool, OutboxPool,
	CompactionPool, BackgroundPool, LivePool, SettlementsPool, TextTreesPool, HorizonPool,
	RegistryPool,
}

// applicationNamePrefix begins every pool's own name in application_name: dispatch-<pool>, the one
// convention every pool of the process shares, so pg_stat_activity groups a process's connections
// by pool (applicationName).
const applicationNamePrefix = "dispatch-"

// maxApplicationName is how many bytes of an application_name pg_stat_activity shows: Postgres
// keeps NAMEDATALEN - 1 of them and drops the rest.
const maxApplicationName = 63

// applicationName is the application_name of pool's connections: the pool's own name,
// dispatch-<pool>, and, where the connection string names an application_name of its own (client),
// that name and a slash before it, <client>/dispatch-<pool>. Each says what the other cannot. The
// pool's is what an operator reading pg_stat_activity during an incident needs, and it is the same
// in every deployment; the connection string's is how a deployment, or a test running two builds
// on one database, tells its processes' connections from another's. client is cut short so the
// whole fits maxApplicationName, so the part cut is never the pool's name. Each byte of it outside
// printable ASCII becomes '?' first, as Postgres before 16 makes it (16 and later write it as the
// four bytes \xNN), so what is cut here is the length pg_stat_activity shows.
func applicationName(client, pool string) string {
	own := applicationNamePrefix + pool
	if client == "" {
		return own
	}
	printable := []byte(client)
	for i, c := range printable {
		if c < ' ' || c > '~' {
			printable[i] = '?'
		}
	}
	room := maxApplicationName - len(own) - len("/")
	return string(printable[:min(len(printable), room)]) + "/" + own
}

// defaultAcquireBound is pool name's acquire bound, which its acquire tracer puts on every acquire
// of that pool (acquireTracer); zero is none. No pool has a bound yet, so it answers zero for every
// name: an acquire on a full pool waits for a connection for as long as its caller's own context
// lets it. A bound turns that wait into a refusal (ErrPoolBusy), which is safe only where every
// caller of the pool handles the refusal, so each pool's bound comes with the change that makes
// its callers handle it. A test bounds a pool's acquires itself (BoundAcquires,
// Pool.SetAcquireBoundForTest).
func defaultAcquireBound(string) time.Duration {
	return 0
}

// ErrPoolBusy is a call a bound of this server's own, and not the caller's context, ended
// before the database answered it, and after which nothing the caller asked for can have
// committed. Four calls produce it:
//
//   - an acquire that ran out its pool's acquire bound while the caller was still waiting,
//     every connection of that pool having stayed taken for the whole bound (boundedAcquire); no
//     pool has an acquire bound yet (defaultAcquireBound), so only a pool a test bounded answers
//     this;
//   - a call the database stopped answering on before the call reached it at all
//     (pgconn.SafeToRetry), which is no call at all (poolBusy, commitTimedOut);
//   - a call the database stopped answering on that commits nothing wherever it got to - an
//     acquire's ping, the BEGIN that opens a transaction, a statement of the read-only
//     transaction a pool opens of its own under an as-of cut (poolBusy, commitsNothing);
//   - a read-only transaction's COMMIT the database never answered, which commits nothing
//     whether or not it ran (commitTimedOut).
//
// The caller may retry; a request answers it as busy rather than as a failure. An acquire's
// error wraps context.DeadlineExceeded too, so errors.Is finds both, and IsPoolBusy tells any
// of them from a deadline of the caller's own.
//
// Every pool answers a bound it ran out with it, the wrapped pools (Pool) and the raw ones (the
// pgx pools it hands out whole: rooms, room-appends, compaction, horizon, leases, listen,
// registry, health) alike, since the acquire tracer every one of them carries answers it itself
// (boundedAcquire). So a caller tells a pool that could not serve it from its own deadline by
// IsPoolBusy rather than by guessing from a bare context.DeadlineExceeded - a guess that would
// read a commit the database never answered (ErrCommitTimeout), whose outcome is unknown, as a
// pool that refused before anything ran.
var ErrPoolBusy = errors.New("a bound of this server's ended the call before the database answered it")

// IsPoolBusy reports whether err is a call one of this server's bounds ended before the database
// answered it and before anything of it could have committed (ErrPoolBusy), as opposed to the
// caller's own deadline or cancellation. It may be retried whatever it was. The two calls whose
// outcome a lost answer leaves unknown are told apart before they reach here: a commit is
// ErrCommitTimeout (commitTimedOut) and a statement this pool ran outside a transaction is
// ErrStatementOutcomeUnknown.
func IsPoolBusy(err error) bool { return errors.Is(err, ErrPoolBusy) }

// ErrStatementOutcomeUnknown is a statement one of these pools ran outside a transaction that
// reached the database and was never answered: a bound of this server's stopped the read of its
// answer (DatabaseStalled), or the connection ended under it (connectionLost), and pgconn does not
// mark it safe to retry, so it may have run. A statement outside a transaction commits itself, so
// its outcome is unknown exactly as an unanswered commit's is (ErrCommitTimeout), and it is not
// retryable: a client that sent it again could write twice. A write route answers it 500
// COMMIT_OUTCOME_UNKNOWN with no Retry-After and an ERROR line; a read route answers it 503
// DATABASE_BUSY, since what a read runs commits nothing and sending the GET again only reads
// (admission.WriteUnserved).
//
// Only a statement is this. A call of a pool's that commits nothing whatever the database did
// with it - an acquire, with the ping and the statement-cache deallocation pgx runs inside it,
// and the BEGIN that opens a transaction, which leaves a transaction that rolls back or no
// transaction at all - is a busy pool (commitsNothing, poolBusy).
//
// A statement inside a transaction is none of this either: its transaction rolls back, or ends
// with its connection, so nothing of it committed, and it never passes through this package's
// pools in the first place - it runs on the pgx transaction the caller holds.
var ErrStatementOutcomeUnknown = errors.New(
	"this statement reached the database, and the database stopped answering or the connection ended before its answer came; it ran outside a transaction, so its outcome is unknown",
)

// IsStatementOutcomeUnknown reports whether err is a statement run outside a transaction whose
// answer never came and which may have committed (ErrStatementOutcomeUnknown).
func IsStatementOutcomeUnknown(err error) bool { return errors.Is(err, ErrStatementOutcomeUnknown) }

// stalled reports whether err is a call pgx answered with a timeout of the socket to Postgres
// (pgconn.Timeout) while ctx, the caller's own context, was still live.
//
// pgx puts a deadline on that socket for one reason: a context it is watching was cancelled, and
// the deadline is how it stops the read in flight (pgconn's DeadlineContextWatcherHandler). So a
// socket timeout raised while the caller's context is live belongs to a bound of this server's -
// an acquire bound this package puts on the call (acquireTracer), which pgx also runs an idle
// connection's ping and that ping's statement-cache deallocation under (pgxpool's Acquire,
// pgx.Conn.Exec), or a bound that passed on an earlier call of the same pooled connection, whose
// deadline pgx had not lifted by the time this call read (the race pgconn's
// exitPotentialWriteReadDeadlock names).
//
// It is the socket's timeout alone. A context's deadline pgx reports as
// context.DeadlineExceeded is poolBusy's own case; the caller's own deadline or cancellation is
// the caller's to answer, which ctx says; a connection that ended under the call is
// connectionLost's; and any other error that is no timeout - a statement Postgres refused - stays
// the error it is, so a fault the server should be alarmed over is not hidden behind a refusal.
func stalled(ctx context.Context, err error) bool {
	return stalledWhile(ctx.Err() == nil, err)
}

// stalledWhile is stalled for a caller whose context is still live (live), where the caller has
// read that already.
func stalledWhile(live bool, err error) bool {
	return err != nil && live && !errors.Is(err, context.DeadlineExceeded) &&
		!errors.Is(err, context.Canceled) && pgconn.Timeout(err)
}

// DatabaseStalled reports whether err is a stall (stalled) after which nothing the caller asked
// for can have committed, so its request may be refused as busy and sent again. Every stall a
// caller meets outside this package's pools is one: a statement inside a transaction, which
// rolls back. Two are not, and this reports false for both, so the caller answering a client
// tells it the outcome is unknown rather than offering it a retry that could write twice:
//
//   - a statement one of these pools ran outside a transaction, which commits itself, unless
//     pgconn marks it safe to retry; poolBusy names that one ErrStatementOutcomeUnknown;
//   - a COMMIT this server sent that the database never answered, which may have committed the
//     transaction; commitTimedOut names that one ErrCommitTimeout.
func DatabaseStalled(ctx context.Context, err error) bool {
	return stalled(ctx, err) && !outcomeUnknown(err)
}

// connectionLost reports whether err is the connection to Postgres having ended under the call, in
// one of the two shapes only pgx makes, so a caller holding an error from anywhere can read it:
//
//   - pgconn.ErrConnClosed: pgconn had already closed the connection when the call took it and
//     refused the call at its lock, `conn closed` (pgconn's connLockError, which it marks safe to
//     retry, since nothing was sent), or closed it during this call and refused the read of its
//     answer. pgconn closes a connection on every failure of a call it cannot recover from - a
//     read cut off by a context or a bound (its DeadlineContextWatcherHandler puts a deadline on
//     the socket), a socket that broke, a rollback that failed (pgx's Conn.die) - so every call
//     on that connection after the one that met the failure meets this;
//   - a *pgconn.PgError of severity FATAL or PANIC: Postgres ended the session - an
//     administrator's pg_terminate_backend (57P01), an idle_in_transaction_session_timeout the
//     session runs under (25P03), a shutdown or a crash - and pgconn closes the connection on it
//     (its default OnPgError).
//
// The one call that met the broken socket itself is answered with the socket's own error, raw:
// io.ErrUnexpectedEOF, which is how pgproto3 reads the socket's EOF, or a *net.OpError for a reset
// or a closed socket (pgproto3 wraps one met while writing in a write error of its own). Those are
// not read here: the same errors come from every other socket a request touches - its client's
// body, an HTTP client's call to GitHub or the file store - and naming one of those the database's
// would offer a retry of a write that may have committed before it. A dial that failed never had
// a connection to lose (pgconn.ConnectError), and is not this either.
func connectionLost(err error) bool {
	var connect *pgconn.ConnectError
	if err == nil || errors.As(err, &connect) {
		return false
	}
	if errors.Is(err, pgconn.ErrConnClosed) {
		return true
	}
	var ended *pgconn.PgError
	if !errors.As(err, &ended) {
		return false
	}
	severity := cmp.Or(ended.SeverityUnlocalized, ended.Severity)
	return severity == "FATAL" || severity == "PANIC"
}

// lostAfterSent reports whether err is the connection ending under a call (connectionLost) that
// had been sent: pgconn marks a call it refused before sending anything safe to retry (its
// connLockError, `conn closed`), and that call cannot have run.
func lostAfterSent(err error) bool { return connectionLost(err) && !pgconn.SafeToRetry(err) }

// ConnectionLost reports whether err is a connection to Postgres that ended under a call
// (connectionLost) after which nothing the caller asked for can have committed, so its request may
// be refused as busy and sent again, as DatabaseStalled reports a stall. Every such call a caller
// meets outside this package's pools is one: a statement inside a transaction, which ends with its
// connection and commits nothing - Postgres rolls back the transaction of a backend whose client
// is gone. Two are not, and this reports false for both, so the caller answering a client tells
// it the outcome is unknown rather than offering it a retry that could write twice:
//
//   - a statement one of these pools ran outside a transaction, which commits itself, after it
//     reached the database; poolBusy names that one ErrStatementOutcomeUnknown;
//   - a COMMIT this server sent before the connection ended under it; commitTimedOut names that
//     one ErrCommitTimeout.
func ConnectionLost(err error) bool {
	return connectionLost(err) && !outcomeUnknown(err)
}

// outcomeUnknown reports whether err is a call that reached the database and may have committed
// although its answer never came: a statement one of these pools ran outside a transaction
// (ErrStatementOutcomeUnknown) or a COMMIT (ErrCommitTimeout). DatabaseStalled and ConnectionLost
// answer false for both, so neither is offered as a retry.
func outcomeUnknown(err error) bool {
	return IsStatementOutcomeUnknown(err) || IsCommitTimeout(err)
}

// outcome is what the call poolBusy maps an error for can have left behind at the database if it
// reached it, which only the caller of the pool knows: a statement it runs outside a transaction
// commits itself, and everything else a pool does commits nothing.
type outcome bool

const (
	// commitsNothing is a call that leaves nothing behind whatever the database did with it: an
	// acquire (with the ping and the statement-cache deallocation pgx runs inside it), the
	// BEGIN that opens a transaction - a BEGIN the database never answered opened no transaction
	// the caller can commit, and one it did answer is rolled back by the caller's deferred
	// rollback or ended by the connection being destroyed - and a statement of the read-only
	// transaction a pool opens of its own under an as-of cut (pool_cut.go), which Postgres lets
	// write nothing.
	commitsNothing outcome = false
	// commitsItself is a statement run outside any transaction, which commits itself: the
	// pool's Query, QueryRow, Exec, CopyFrom and SendBatch, whose statements may write.
	commitsItself outcome = true
)

// poolBusy names err for what a bound of this server's did to the call: a deadline exceeded
// while the caller's own context is still live can only be the bound acquireTracer put on the
// acquire, since the statement itself runs on the caller's context, and a socket that timed out
// under a live caller is one of those bounds too (stalled). A stall pgconn marks safe to retry
// never reached the database, and one of a call that commits nothing left nothing behind even
// though it did: both are a busy pool like any other. Only a statement that reached the
// database and commits itself may have run, and that one is ErrStatementOutcomeUnknown - as is
// such a statement whose connection ended under it (connectionLost). A connection that ended
// under any other call stays the error it is, which ConnectionLost reads: that call commits
// nothing, or never reached the database. Each wrap names what the pool met, so the line a
// refusal is logged on says which bound passed and what it left behind. A caller whose own
// deadline came first gets its own error back.
func poolBusy(ctx context.Context, pool string, err error, commits outcome) error {
	if err == nil {
		return nil
	}
	return poolBusyUntil(ctx.Done(), pool, err, commits)
}

// poolBusyUntil is poolBusy for a caller whose context ends when ends closes (its Done): a row or
// a batch's results map their deferred error once they are read, and keep only that channel of
// the caller's context, which says whether the context has ended as its Err does.
func poolBusyUntil(ends <-chan struct{}, pool string, err error, commits outcome) error {
	switch {
	case err == nil || errors.Is(err, ErrPoolBusy) || errors.Is(err, ErrStatementOutcomeUnknown):
		return err
	case stalledWhile(!closed(ends), err):
		switch {
		case pgconn.SafeToRetry(err):
			return fmt.Errorf("%s pool: %w: the database stopped answering before the call reached it: %w", pool, ErrPoolBusy, err)
		case commits == commitsNothing:
			return fmt.Errorf("%s pool: %w: the database stopped answering on the connection, and this call commits nothing: %w", pool, ErrPoolBusy, err)
		}
		return fmt.Errorf("%s pool: %w: %w", pool, ErrStatementOutcomeUnknown, err)
	case commits == commitsItself && lostAfterSent(err):
		return fmt.Errorf("%s pool: %w: the connection ended under it: %w", pool, ErrStatementOutcomeUnknown, err)
	case closed(ends) || !errors.Is(err, context.DeadlineExceeded):
		return err
	}
	return fmt.Errorf("%s pool: %w: no connection came free within the pool's acquire bound: %w", pool, ErrPoolBusy, err)
}

// closed reports whether ends, a context's Done, is closed: whether that context has ended. A
// nil ends, the Done of a context that never ends, is never closed.
func closed(ends <-chan struct{}) bool {
	select {
	case <-ends:
		return true
	default:
		return false
	}
}

// acquireBuckets are the upper bounds of the acquire-wait histogram's buckets, from a
// millisecond, an idle pool's hand-over, to thirty seconds.
var acquireBuckets = [...]time.Duration{
	time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond, 50 * time.Millisecond,
	100 * time.Millisecond, 500 * time.Millisecond, time.Second, 2500 * time.Millisecond,
	5 * time.Second, 10 * time.Second, 30 * time.Second,
}

// AcquireBucketCount is how many buckets the acquire-wait histogram has.
const AcquireBucketCount = len(acquireBuckets)

// AcquireStats is what one pool's acquire tracer has counted since the pool opened.
type AcquireStats struct {
	// Waiting is the acquires in progress now: callers waiting for a connection of the pool.
	Waiting int64
	// Timeouts is the acquires that ran out the pool's acquire bound (ErrPoolBusy).
	Timeouts uint64
	// Count is the acquires that finished, with a connection or without one, and Sum their
	// waits added together, in seconds.
	Count uint64
	Sum   float64
	// Buckets[i] is how many of those acquires waited at most acquireBuckets[i]: cumulative, as a
	// Prometheus histogram's buckets are, so Count is the bucket past the last.
	Buckets [AcquireBucketCount]uint64
}

// PoolStats is one open pool's connection counts and acquire waits.
type PoolStats struct {
	Name    string
	Stat    *pgxpool.Stat
	Acquire AcquireStats
}

// acquireTracer bounds and measures every acquire of one pool. pgxpool's Acquire calls
// TraceAcquireStart first and waits for the connection, the ping of an idle one included, on the
// context it returns, and every way the pool hands out a connection - Query, QueryRow, Exec,
// BeginTx, SendBatch, CopyFrom, AcquireFunc - goes through Acquire. So the bound, where the pool
// has one, covers every caller of the pool, the store.Pool wrappers and the raw pgxpool users
// alike, and so does its refusal, ErrPoolBusy (boundedAcquire), while the statement still runs on
// the caller's own context. It counts the connections handed back open too (TraceRelease), which
// pgxpool reports to a configuration's Tracer the same way.
type acquireTracer struct {
	// name and client make the application_name (applicationName): client is the connection
	// string's own, kept here because a pool opened from this pool's configuration finds this
	// pool's name in that configuration's application_name by then. inner is the tracer the
	// configuration had before this one was composed with it: kept so a pool opened from this
	// pool's configuration composes its own tracer with that one rather than with this. bound is
	// the acquire bound, zero for none.
	name   string
	client string
	bound  time.Duration
	inner  pgx.QueryTracer

	waiting  atomic.Int64
	timeouts atomic.Uint64
	count    atomic.Uint64
	waited   atomic.Int64 // nanoseconds
	buckets  [AcquireBucketCount]atomic.Uint64
	// finished counts the connections handed back open and idle (TraceRelease).
	finished atomic.Uint64
}

// errAcquireBound is the cause of an acquire context the bound ended, which is how
// TraceAcquireEnd and boundedAcquire tell a bound run out from the caller's own deadline or
// cancellation.
var errAcquireBound = errors.New("acquire bound reached")

type acquireKey struct{}

// acquireSpan is one acquire's state from start to end.
type acquireSpan struct {
	started time.Time
	cancel  context.CancelFunc
}

// boundedAcquire is the context a bounded acquire waits on: the acquire's own context, ended by
// the pool's acquire bound (errAcquireBound) or by the caller's context, whichever ends first.
// pgxpool and puddle answer an acquire whose context ended with that context's Err, and a pgx pool
// handed out whole has no wrapper of this package's to name the answer, so its Err names it: once
// the bound ended it, ErrPoolBusy wrapping context.DeadlineExceeded, which errors.Is finds as it
// finds the plain deadline; once the caller's context ended it, the caller's own error. Only a pool
// with a bound waits on one (TraceAcquireStart), so a production pool, which has none
// (defaultAcquireBound), never does.
type boundedAcquire struct {
	context.Context
	pool string
}

func (c boundedAcquire) Err() error {
	err := c.Context.Err()
	if err == nil || !errors.Is(context.Cause(c.Context), errAcquireBound) {
		return err
	}
	return fmt.Errorf("%s pool: %w: no connection came free within the pool's acquire bound: %w", c.pool, ErrPoolBusy, err)
}

func (t *acquireTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	t.waiting.Add(1)
	span := &acquireSpan{started: time.Now()}
	if t.bound > 0 {
		// A caller whose own deadline comes first keeps it, so its acquire ends with its own
		// error and never with ErrPoolBusy.
		if deadline, ok := ctx.Deadline(); !ok || deadline.Sub(span.started) > t.bound {
			ctx, span.cancel = context.WithTimeoutCause(ctx, t.bound, errAcquireBound)
			ctx = boundedAcquire{Context: ctx, pool: t.name}
		}
	}
	return context.WithValue(ctx, acquireKey{}, span)
}

func (t *acquireTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	t.waiting.Add(-1)
	span, ok := ctx.Value(acquireKey{}).(*acquireSpan)
	if !ok {
		return
	}
	waited := time.Since(span.started)
	if span.cancel != nil {
		if data.Err != nil && errors.Is(context.Cause(ctx), errAcquireBound) {
			t.timeouts.Add(1)
		}
		span.cancel()
	}
	t.count.Add(1)
	t.waited.Add(int64(waited))
	for i, bound := range acquireBuckets {
		if waited <= bound {
			t.buckets[i].Add(1)
			break
		}
	}
}

// TraceRelease counts a connection its caller hands back open and idle, which pgxpool keeps for its
// next caller: the work on it has finished. One pgxpool discards instead - closed by a statement
// whose context ended, or handed back mid-statement or inside a transaction - finished nothing, and
// neither did one pgxpool discards inside Acquire because its ping went unanswered, which no caller
// ever held, so it is never released.
func (t *acquireTracer) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	if data.Conn.IsClosed() || data.Conn.PgConn().IsBusy() || data.Conn.PgConn().TxStatus() != 'I' {
		return
	}
	t.finished.Add(1)
}

// TraceQueryStart and TraceQueryEnd do nothing: a connection configuration's Tracer must be a
// pgx.QueryTracer, and this one traces acquires and releases only.
func (*acquireTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*acquireTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// stats reads what the tracer has counted. The counters are read one at a time, so a read that
// races an acquire may see it in one counter and not yet in another.
func (t *acquireTracer) stats() AcquireStats {
	stats := AcquireStats{
		Waiting:  t.waiting.Load(),
		Timeouts: t.timeouts.Load(),
		Count:    t.count.Load(),
		Sum:      time.Duration(t.waited.Load()).Seconds(),
	}
	var cumulative uint64
	for i := range t.buckets {
		cumulative += t.buckets[i].Load()
		stats.Buckets[i] = cumulative
	}
	return stats
}

// composedTracer is an acquireTracer composed with a tracer the configuration already had: every
// call that tracer takes still reaches it, and the acquire tracer runs first, so the other one
// sees the bounded context.
type composedTracer struct {
	*multitracer.Tracer
	acquire *acquireTracer
}

// acquireTracerOf is the acquire tracer configurePool set on a configuration, or nil.
func acquireTracerOf(tracer pgx.QueryTracer) *acquireTracer {
	switch tracer := tracer.(type) {
	case *acquireTracer:
		return tracer
	case *composedTracer:
		return tracer.acquire
	}
	return nil
}

// configurePool names config's connections after the pool in application_name, after the
// connection string's own name where it names one (applicationName), and sets the pool's acquire
// tracer, bounded at bound (zero is none) and composed with any tracer config already carries. A
// configuration copied from another pool's is re-configured from that pool's original tracer and
// the connection string's own application_name, which that pool's tracer kept, not stacked on its
// acquire tracer or its name. It sets no other session parameter: each pool's sessions carry
// what the configuration it was copied from carries (PoolConfig's sessionSettings among them).
func configurePool(config *pgxpool.Config, name string, bound time.Duration) *acquireTracer {
	inner := config.ConnConfig.Tracer
	client := config.ConnConfig.RuntimeParams["application_name"]
	if configured := acquireTracerOf(inner); configured != nil {
		inner, client = configured.inner, configured.client
	}
	tracer := &acquireTracer{name: name, client: client, bound: bound, inner: inner}
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = map[string]string{}
	}
	config.ConnConfig.RuntimeParams["application_name"] = applicationName(client, name)
	if inner == nil {
		config.ConnConfig.Tracer = tracer
		return tracer
	}
	composed := multitracer.New(inner)
	composed.PoolAcquireTracers = append([]pgxpool.AcquireTracer{tracer}, composed.PoolAcquireTracers...)
	composed.PoolReleaseTracers = append([]pgxpool.ReleaseTracer{tracer}, composed.PoolReleaseTracers...)
	config.ConnConfig.Tracer = &composedTracer{Tracer: composed, acquire: tracer}
	return tracer
}

// BoundAcquires re-configures config, a copy of an open pool's configuration (Pool.Config), so a
// pool opened from it bounds its acquires at bound, under the same pool name. Tests outside this
// package bound a full pool's wait with it, so the pool answers ErrPoolBusy in milliseconds
// rather than waiting for as long as the caller's context lets it, as production's pools do.
func BoundAcquires(config *pgxpool.Config, bound time.Duration) {
	name := RequestsPool
	if configured := acquireTracerOf(config.ConnConfig.Tracer); configured != nil {
		name = configured.name
	}
	configurePool(config, name, bound)
}

// NameRegistryPool re-configures config, a copy of an open pool's configuration (Pool.Config), as
// the server process registry's own pool (RegistryPool), which processes.Register opens and its
// Deregister closes: its connections named dispatch-registry in application_name, after the
// connection string's own name where it names one (applicationName), and its acquires traced
// under that name with the registry's acquire bound (defaultAcquireBound).
func NameRegistryPool(config *pgxpool.Config) {
	configurePool(config, RegistryPool, defaultAcquireBound(RegistryPool))
}

// TraceStatements re-configures config, a copy of an open pool's configuration (Pool.Config), so a
// pool opened from it sends each statement through tracer in place of the tracer the configuration
// carried before, under the same pool name, its connections named as that pool's are (the
// connection string's own application_name, which that pool's acquire tracer kept, before the
// pool's own), with the same acquire bound. A configuration that carries no acquire tracer is named
// and bounded as Open names and bounds the request pool (RequestsPool, defaultAcquireBound). It and
// BoundAcquires each keep what the other set, so a test may call them in either order. Tests
// outside this package trace a pool with it (storetest.Traced): the traced pool's acquires are
// counted as the pool's are (Use, Stats), and each pool opened from its configuration carries its
// own name.
func TraceStatements(config *pgxpool.Config, tracer pgx.QueryTracer) {
	name, bound := RequestsPool, defaultAcquireBound(RequestsPool)
	if configured := acquireTracerOf(config.ConnConfig.Tracer); configured != nil {
		// Once tracer has replaced the acquire tracer that kept it, configurePool reads the
		// connection string's own name from application_name, so it goes back there first.
		name, bound = configured.name, configured.bound
		config.ConnConfig.RuntimeParams["application_name"] = configured.client
	}
	config.ConnConfig.Tracer = tracer
	configurePool(config, name, bound)
}
