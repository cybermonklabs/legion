package store

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
)

// HealthProbeTimeout bounds the health probe's own wait, dial and query together, and owns the
// argument for why the probe is bounded at all. Every prober treats silence as a dead process:
// the ALB fails a poll at five seconds and three consecutive failures replace the task,
// cancelling every in-flight request of every other client, and the compose healthcheck and
// the deploy script are tighter still at three (deploy/compose/dispatch.compose.yml,
// deploy/scripts/autodeploy.sh). Two seconds fits inside the tightest of them, so a database
// that has stopped answering comes back as a 503 they can read.
//
// Nothing else bounds it usefully. A cold dial is floored at two minutes, not unbounded -
// pgxpool sets ConnectTimeout to two minutes whenever the config leaves it at zero, under
// pgx's own "ensure that a connect won't hang forever", and pgconn applies that to the whole
// connection process - but two minutes is forty times the tightest deadline above. Once the
// connection is up nothing bounds the query at all, because an http.Server request context
// carries no deadline, and warm is production's normal state: the probe runs every few seconds
// and an idle connection lives for half an hour. A link that drops packets - a security-group
// change, an availability-zone partition, an endpoint that accepts and then stalls - is the
// unbounded case whenever the connection was already open.
const HealthProbeTimeout = 2 * time.Second

// HealthRetirementAllowance is how many failed health connections may finish closing on Postgres
// outside the health pool while the pool opens a replacement on its one slot. A probe whose round
// trip fails closes the failed connection's underlying transport socket synchronously before
// releasing any pool permit, then detaches the connection when this slot is free so the next probe
// can dial at once rather than wait up to 15 s for pgconn's cancel/cleanup handshake. Closing the
// raw socket before Hijack keeps at most one active pooled health client socket (plus pgconn's
// transient cancel sockets, which do not take a max_connections backend slot), while the retiring
// server backend may still be exiting as the replacement connects; this allowance accounts for
// that one overlapping server backend in cmd/dispatch's connectionsPerProcess. releaseOrRetire
// counts the retirements in flight against this allowance: at the allowance, a further failure
// falls back to ordinary pool release so the process never exceeds the health pool's size plus
// HealthRetirementAllowance health backends.
const HealthRetirementAllowance = 1

// HealthProbe is the health probe: its pool, a purpose pool its user declares (cmd/dispatch's
// healthPurpose), and every read through it: the boot's probe before a process joins the registry
// (SchemaVersionWithin), /readyz (PingWithin), /healthz (SchemaVersionOnBy) and shutdown's probes
// (SchemaVersionOn). cmd/dispatch makes one per process and closes it last (Close), once the
// shared pool has closed, so the probe answers for as long as that close waits. Each read runs on
// a connection nothing else takes, so it never queues behind a writer: proving the shared pool has
// a free connection is the wrong question, because during a busy period it legitimately has none.
// Like every purpose pool its user does not wrap in a Pool, the health pool is outside the
// nested-acquire guard, because a separate pool cannot close the cycle the guard prevents.
//
// Its pool sends no ping when a connection is taken (NewHealthProbe turns it off): each read
// runs its own statement at once, and a ping that failed inside Acquire would be destroyed by
// pgxpool where no caller can close its socket or retire it. run instead retries once, on a fresh
// connection within the same context, a read whose first attempt left its connection closed.
type HealthProbe struct {
	pool *PurposePool
	mu   sync.Mutex
	// retirements is how many failed health connections are finishing cleanup outside the health
	// pool (finishRetirement), never more than HealthRetirementAllowance. retirementsDone counts
	// the same retirements: releaseOrRetire adds each one under mu before Hijack frees its pool
	// permit, and the retirement marks it done once BeforeClose, Close and PgConn.CleanupDone have
	// finished, so Close waits on it.
	retirements     int
	retirementsDone sync.WaitGroup
}

// NewHealthProbe is the health probe over a purpose pool of purpose beside base, its user's
// declaration, with the ping on a taken connection turned off. It opens nothing: the pool opens at
// the probe's first read.
func NewHealthProbe(base *Pool, purpose Purpose) *HealthProbe {
	purpose.noAcquirePing = true
	return &HealthProbe{pool: NewPurposePool(base, purpose)}
}

// SchemaVersionOn reports the highest schema migration Postgres has applied, read within
// HealthProbeTimeout armed on c; the read is the reachability probe too, so an error means the
// database did not answer. The version is read from schema_migrations on every call rather than
// remembered from this process's own migrations, so it reports what the database holds: a deploy
// check compares it with the highest migration in the commit the image was built from. It answers
// for as long as the probe is open, so shutdown, which closes it after the shared pool, can tell,
// while the shared pool's close waits for the connections still in use, a database still
// finishing work from one that has stopped answering; once the probe is closed it refuses
// (ErrPoolClosed).
//
// c is the clock of a caller whose own waits run on a clock a test moves, such as a shutdown that
// counts failed probes toward its decision to exit and whose test ends each probe by moving a
// clocktest.Fake to the bound. The bound is the read's, armed on c alone with no wall-clock bound
// beneath it, so a read on a fake ends when the test moves the fake there and never because the
// test was slow to: on a fake, the read's context reports no deadline of its own. It is not a
// cold dial's: pgxpool's two-minute ConnectTimeout bounds a dial on the wall clock
// (HealthProbeTimeout). A nil c is clock.Real.
func (h *HealthProbe) SchemaVersionOn(ctx context.Context, c clock.Clock) (int, error) {
	return h.SchemaVersionOnBy(ctx, c, clock.Deadline{})
}

// SchemaVersionOnBy is SchemaVersionOn with its bound the end a test gave it (d, a clock.Deadline)
// in HealthProbeTimeout's place, armed on c as d.WithTimeout arms it: the zero value keeps
// HealthProbeTimeout, a moment bounds the read there on c, and no end arms nothing, so only the
// caller's context bounds the read. A deployment passes the zero value.
func (h *HealthProbe) SchemaVersionOnBy(ctx context.Context, c clock.Clock, d clock.Deadline) (int, error) {
	if c == nil {
		c = clock.Real()
	}
	pool, err := h.pool.Open()
	if err != nil {
		return 0, err
	}
	// Derived from the caller's context, as SchemaVersionWithin's bound is.
	ctx, cancel := d.WithTimeout(c, ctx, HealthProbeTimeout)
	defer cancel()
	return h.readSchemaVersion(ctx, pool)
}

// SchemaVersionWithin is SchemaVersionOn on the wall clock with a bound the caller names, for the
// one caller whose read is not the serving process's: it reads the highest schema migration
// Postgres has applied, within bound, and an error means the database did not answer.
// HealthProbeTimeout is argued for a warm process - /healthz runs every few seconds on a
// connection the health pool already holds open - and it must stay tight, because the probers
// that read a slow answer as a dead process are tighter still. The boot's first probe
// (cmd/dispatch's registry.go) is the opposite case: the health pool opens on its first read
// (PurposePool.Open), so that read always pays a fresh dial, and two seconds bounds the
// query where it has to bound the dial as well. A caller that is always cold names a bound that
// covers one.
func (h *HealthProbe) SchemaVersionWithin(ctx context.Context, bound time.Duration) (int, error) {
	pool, err := h.pool.Open()
	if err != nil {
		return 0, err
	}
	// Derived from the caller's context, so a request the client already gave up on ends with
	// it instead of holding the probe's one connection for the full bound.
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	return h.readSchemaVersion(ctx, pool)
}

// PingWithin checks that the database answers on the health pool, within bound, without reading
// the schema.
func (h *HealthProbe) PingWithin(ctx context.Context, bound time.Duration) error {
	pool, err := h.pool.Open()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	return h.run(ctx, pool, func(ctx context.Context, conn *pgxpool.Conn) error {
		_, err := conn.Exec(ctx, "select 1")
		return err
	})
}

// readSchemaVersion is the probe's read on pool, under the bound ctx carries: the highest schema
// migration Postgres has applied.
func (h *HealthProbe) readSchemaVersion(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	var version int
	err := h.run(ctx, pool, func(ctx context.Context, conn *pgxpool.Conn) error {
		// The cast holds the result at bigint whichever type the column has: a connection that
		// prepared this read while schema_migrations.version was an integer would otherwise fail it
		// once after a boot widens the column ("cached plan must not change result type").
		return conn.QueryRow(ctx, "select coalesce(max(version), 0)::bigint from schema_migrations").Scan(&version)
	})
	if err != nil {
		return 0, err
	}
	return version, nil
}

// run executes probe on an explicitly acquired connection of the health pool.
//
// Because the health pool sends no ping when a connection is taken (NewHealthProbe), a reused idle
// connection that the server side already ended fails the probe's own statement rather than
// Acquire: a socket that closed answers with a connection error, and a backend the server ended
// while the connection sat idle (pg_terminate_backend, idle_session_timeout) answers with a FATAL
// ErrorResponse (57P01, 57P05), which pgconn returns as a *pgconn.PgError after closing the
// connection. When the first attempt fails while ctx is still live and the connection is now
// closed, whatever the error, run retires that connection and retries once on a fresh connection
// within the same ctx. An error that leaves the connection open, such as a non-FATAL PgError
// (42P01, an undefined table), never retries, and neither does a probe whose context has ended.
func (h *HealthProbe) run(ctx context.Context, pool *pgxpool.Pool, probe func(context.Context, *pgxpool.Conn) error) error {
	for attempt := range 2 {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			return err
		}
		err = probe(ctx, conn)
		closed := conn.Conn().IsClosed()
		h.releaseOrRetire(pool, conn)
		if err == nil || attempt > 0 || !closed || ctx.Err() != nil {
			return err
		}
	}
	return nil
}

// releaseOrRetire returns a healthy connection to the health pool and retires a closed, busy or
// non-idle one. On every retirement path (both Hijack and fallback Release) it closes the
// underlying transport socket synchronously before releasing any pool permit, so no replacement
// dial overlaps the failed client socket and TLS close_notify cannot stall the probe. While fewer
// than HealthRetirementAllowance retirements are in flight, it counts this one (retirements) and
// adds it to retirementsDone under mu before Hijack frees the permit, so Close always observes and
// joins the retirement; at the allowance it falls back to ordinary Release so pgxpool holds the
// single pool permit until destruction completes and owns BeforeClose on that connection.
func (h *HealthProbe) releaseOrRetire(pool *pgxpool.Pool, conn *pgxpool.Conn) {
	pgxConn := conn.Conn()
	pgConn := pgxConn.PgConn()
	if !pgxConn.IsClosed() && !pgConn.IsBusy() && pgConn.TxStatus() == 'I' {
		conn.Release()
		return
	}
	// Closing the raw socket aborts any pending read/drain rather than sending a clean Terminate
	// handshake; health probes run read-only statements outside any transaction, and pgconn's
	// asyncClose still sends CancelRequest on its own cancel socket.
	if raw := rawHealthConn(pgConn.Conn()); raw != nil {
		_ = raw.Close()
	}

	h.mu.Lock()
	if h.retirements >= HealthRetirementAllowance {
		h.mu.Unlock()
		conn.Release()
		return
	}
	h.retirements++
	h.retirementsDone.Add(1)
	beforeClose := pool.Config().BeforeClose
	h.mu.Unlock()

	hijacked := conn.Hijack()
	go h.finishRetirement(hijacked, beforeClose)
}

// finishRetirement owns the inherited BeforeClose hook (exactly once, after raw socket closure and
// before pgx Close/cleanup wait) and waits for pgconn's actual CleanupDone before giving back its
// place in retirements and marking retirementsDone. pgconn bounds its network cleanup at 15 s; a
// caller-supplied BeforeClose hook takes no context and carries no wall-time bound of its own.
func (h *HealthProbe) finishRetirement(conn *pgx.Conn, beforeClose func(*pgx.Conn)) {
	defer func() {
		h.mu.Lock()
		h.retirements--
		h.mu.Unlock()
		h.retirementsDone.Done()
	}()
	if beforeClose != nil {
		beforeClose(conn)
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	_ = conn.Close(closeCtx)
	cancel()
	<-conn.PgConn().CleanupDone()
}

// rawHealthConn unwraps tls.Conn (or any wrapper exposing NetConn) so closing a failed health
// connection closes the transport socket directly instead of waiting on TLS close_notify.
func rawHealthConn(conn net.Conn) net.Conn {
	type netConner interface{ NetConn() net.Conn }
	for conn != nil {
		wrapped, ok := conn.(netConner)
		if !ok {
			return conn
		}
		inner := wrapped.NetConn()
		if inner == nil || inner == conn {
			return conn
		}
		conn = inner
	}
	return nil
}

// Close closes the health pool, waiting for every acquired connection to be released or hijacked,
// and then for every retirement still running: releaseOrRetire adds each retirement to
// retirementsDone under mu before it calls Hijack, so this wait joins every retirement still
// running and no new one can start. A caller-supplied BeforeClose hook on a retiring health
// connection has no context and therefore carries no wall-time bound of its own.
func (h *HealthProbe) Close() {
	h.pool.Close()
	h.retirementsDone.Wait()
}

// Stat is the health pool's Stat (PurposePool.Stat), nil until the probe's first read opens the
// pool: reading it opens nothing, so a reader of the pool's figures costs no connection.
func (h *HealthProbe) Stat() *pgxpool.Stat { return h.pool.Stat() }
