package store

import (
	"context"
	"net"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
)

// healthPoolSize bounds the connections the health probe uses. The probe answers one question -
// is Postgres reachable, and at which schema - and asks it on a connection nothing else can take,
// so one is not a ration but the whole design.
const healthPoolSize = 1

// HealthPoolName is the name that Pool.Stats gives the health probe's pool.
const HealthPoolName = "health"

// healthRetirementAllowance is how many failed health connections may finish closing on Postgres
// outside the health pool while the pool opens a replacement on its one slot. A probe whose round
// trip fails closes the failed connection's underlying transport socket synchronously before
// releasing any pool permit, then detaches the connection when this slot is free so the next probe
// can dial at once rather than wait up to 15 s for pgconn's cancel/cleanup handshake. Closing the
// raw socket before Hijack keeps at most one active pooled health client socket (plus pgconn's
// transient cancel sockets, which do not take a max_connections backend slot), while the retiring
// server backend may still be exiting as the replacement connects; this allowance accounts for
// that one overlapping server backend inside ConnectionsPerProcess. releaseOrRetireHealthConn
// counts the retirements in flight against this allowance: at the allowance, a further failure
// falls back to ordinary pool release so the process never exceeds healthPoolSize +
// healthRetirementAllowance health backends.
const healthRetirementAllowance = 1

// healthApplicationName is how a connection of the health pool names itself in pg_stat_activity.
const healthApplicationName = "dispatch-health"

// healthProbeTimeout bounds the health probe's own wait, dial and query together, and owns the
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
const healthProbeTimeout = 2 * time.Second

// HealthProbeTimeout is healthProbeTimeout, for cmd/dispatch: its shutdown's health probes each
// run within it (shutdownProbes), its boot refuses a test process's
// DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT longer than it, and a row of its tests
// (TestAHealthProbeOverAnOpenConnectionToAFrozenDatabaseEndsAtTheStoresBound) holds that it ends a
// probe over an open connection, the warm case above.
const HealthProbeTimeout = healthProbeTimeout

// HealthyOn reports the highest schema migration Postgres has applied, read within
// healthProbeTimeout on a connection of a pool nothing else uses; the read is the reachability
// probe too, so an error means the database did not answer. /healthz makes this read through
// HealthyOnBy on clock.Real, under the end its handler is given (the zero value, healthProbeTimeout,
// in a deployment), and it must never queue behind a writer: proving the shared pool has a free
// connection is the wrong question, because during a busy period it legitimately has none. Like
// the rooms pool this one is outside the nested-acquire guard, because a separate pool cannot
// close the cycle the guard prevents.
//
// The version is read from schema_migrations on every call rather than remembered from this
// process's own Migrate, so it reports what the database holds: a deploy check compares it with
// the highest migration in the commit the image was built from.
//
// It answers while Close waits for the connections still in use, so a caller waiting on Close
// (cmd/dispatch's shutdown) can tell a database still finishing work from one that has stopped
// answering; once Close has closed every other pool it closes this one and HealthyOn refuses
// (ErrPoolClosed).
//
// healthProbeTimeout is armed on c, for a caller whose own waits run on a
// clock a test moves, such as a shutdown that counts failed probes toward its decision to exit
// and whose test ends each probe by moving a clocktest.Fake to the bound. The bound is the read's,
// armed on c alone with no wall-clock bound beneath it, so a read on a fake ends when the test
// moves the fake there and never because the test was slow to: on a fake, the read's context
// reports no deadline of its own (TestHealthyOnEndsItsProbeAtTheBoundArmedOnItsClock). It is not a
// cold dial's: pgxpool's two-minute ConnectTimeout bounds a dial on the wall clock
// (healthProbeTimeout). A nil c is clock.Real.
func (p *Pool) HealthyOn(ctx context.Context, c clock.Clock) (int, error) {
	return p.HealthyOnBy(ctx, c, clock.Deadline{})
}

// HealthyOnBy is HealthyOn with its bound the end a test gave it (d, a clock.Deadline) in
// healthProbeTimeout's place, armed on c as d.WithTimeout arms it: the zero value keeps
// healthProbeTimeout, a moment bounds the read there on c, and no end arms nothing, so only the
// caller's context bounds the read. A deployment passes the zero value.
func (p *Pool) HealthyOnBy(ctx context.Context, c clock.Clock, d clock.Deadline) (int, error) {
	if c == nil {
		c = clock.Real()
	}
	health, err := p.healthPool()
	if err != nil {
		return 0, err
	}
	// Derived from the caller's context, as HealthyWithin's bound is.
	ctx, cancel := d.WithTimeout(c, ctx, healthProbeTimeout)
	defer cancel()
	return p.readSchemaVersion(ctx, health)
}

// HealthyWithin is HealthyOn with a bound the caller names, for the one caller whose read is not
// the serving process's: it reads the highest schema migration Postgres has applied, within
// bound, on a connection of a pool nothing else uses, and an error means the database did not
// answer. healthProbeTimeout is argued for a warm process - /healthz runs every few seconds on a
// connection this pool already holds open - and it must stay tight, because the probers that
// read a slow answer as a dead process are tighter still. The boot's first probe
// (cmd/dispatch/registry.go) is the opposite case: the health pool opens on its first read
// (healthPool), so that read always pays a fresh dial, and two seconds bounds the query where it
// has to bound the dial as well. A caller that is always cold names a bound that covers one.
func (p *Pool) HealthyWithin(ctx context.Context, bound time.Duration) (int, error) {
	health, err := p.healthPool()
	if err != nil {
		return 0, err
	}
	// Derived from the caller's context, so a request the client already gave up on ends with
	// it instead of holding the probe's one connection for the full bound.
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	return p.readSchemaVersion(ctx, health)
}

// PingHealthWithin checks database reachability on the health pool without reading the schema.
func (p *Pool) PingHealthWithin(ctx context.Context, bound time.Duration) error {
	return p.PingHealthBy(ctx, clock.Real(), clock.Deadline{}, bound)
}

// PingHealthBy is PingHealthWithin with its bound armed on c as d arms it, as HealthyOnBy arms its
// own: the zero value of d keeps bound. /readyz pings through it, and a deployment passes
// clock.Real and the zero value.
func (p *Pool) PingHealthBy(ctx context.Context, c clock.Clock, d clock.Deadline, bound time.Duration) error {
	health, err := p.healthPool()
	if err != nil {
		return err
	}
	ctx, cancel := d.WithTimeout(c, ctx, bound)
	defer cancel()
	return p.runHealthProbe(ctx, health, func(ctx context.Context, conn *pgxpool.Conn) error {
		_, err := conn.Exec(ctx, "select 1")
		return err
	})
}

// readSchemaVersion is the health probe's read on health, under the bound ctx carries: the highest
// schema migration Postgres has applied.
func (p *Pool) readSchemaVersion(ctx context.Context, health *pgxpool.Pool) (int, error) {
	// The cast holds the result at bigint whichever type the column has: a connection that
	// prepared this read while schema_migrations.version was an integer would otherwise fail it
	// once after a boot widens the column ("cached plan must not change result type").
	var version int
	err := p.runHealthProbe(ctx, health, func(ctx context.Context, conn *pgxpool.Conn) error {
		return conn.QueryRow(ctx, "select coalesce(max(version), 0)::bigint from schema_migrations").Scan(&version)
	})
	if err != nil {
		return 0, err
	}
	return version, nil
}

// runHealthProbe executes probe on an explicitly acquired connection of the health pool.
//
// Because the health pool disables pgxpool's acquire-time ping (healthPool), a reused idle
// connection that the server side already ended fails the probe's own statement rather than
// Acquire: a socket that closed answers with a connection error, and a backend the server ended
// while the connection sat idle (pg_terminate_backend, idle_session_timeout) answers with a FATAL
// ErrorResponse (57P01, 57P05), which pgconn returns as a *pgconn.PgError after closing the
// connection. When the first attempt fails while ctx is still live and the connection is now
// closed, whatever the error, runHealthProbe retires that connection and retries once on a fresh
// connection within the same ctx. An error that leaves the connection open, such as a non-FATAL
// PgError (42P01, an undefined table), never retries, and neither does a probe whose context has
// ended.
func (p *Pool) runHealthProbe(ctx context.Context, health *pgxpool.Pool, probe func(context.Context, *pgxpool.Conn) error) error {
	for attempt := range 2 {
		conn, err := health.Acquire(ctx)
		if err != nil {
			return err
		}
		err = probe(ctx, conn)
		closed := conn.Conn().IsClosed()
		p.releaseOrRetireHealthConn(health, conn)
		if err == nil || attempt > 0 || !closed || ctx.Err() != nil {
			return err
		}
	}
	return nil
}

// releaseOrRetireHealthConn returns a healthy connection to the health pool and retires a closed,
// busy or non-idle one. On every retirement path (both Hijack and fallback Release) it closes the
// underlying transport socket synchronously before releasing any pool permit, so no replacement
// dial overlaps the failed client socket and TLS close_notify cannot stall the probe. While fewer
// than healthRetirementAllowance retirements are in flight, it counts this one
// (healthRetirements) and adds it to healthRetirementsDone under mu before Hijack frees the
// permit, so Pool.Close always observes and joins the retirement; at the allowance it falls back
// to ordinary Release so pgxpool holds the single pool permit until destruction completes and
// owns BeforeClose on that connection.
func (p *Pool) releaseOrRetireHealthConn(health *pgxpool.Pool, conn *pgxpool.Conn) {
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

	p.mu.Lock()
	if p.healthRetirements >= healthRetirementAllowance {
		p.mu.Unlock()
		conn.Release()
		return
	}
	p.healthRetirements++
	p.healthRetirementsDone.Add(1)
	beforeClose := health.Config().BeforeClose
	p.mu.Unlock()

	hijacked := conn.Hijack()
	go p.finishHealthRetirement(hijacked, beforeClose)
}

// finishHealthRetirement owns the inherited BeforeClose hook (exactly once, after raw socket
// closure and before pgx Close/cleanup wait) and waits for pgconn's actual CleanupDone before
// giving back its place in healthRetirements and marking healthRetirementsDone. pgconn bounds its
// network cleanup at 15 s; a caller-supplied BeforeClose hook takes no context and carries no
// wall-time bound of its own.
func (p *Pool) finishHealthRetirement(conn *pgx.Conn, beforeClose func(*pgx.Conn)) {
	defer func() {
		p.mu.Lock()
		p.healthRetirements--
		p.mu.Unlock()
		p.healthRetirementsDone.Done()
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

// healthPool is separate for the health probe's pool, whose close rule is its own: it opens and
// is handed out while Close waits for the other pools' connections, and refuses once Close has
// closed every other pool (healthClosed), so HealthyOn answers for as long as Close waits.
//
// Acquire-time ping is disabled on this pool alone: each health probe executes its own statement
// immediately after Acquire, whereas a ping cancelled inside Acquire is destroyed by pgxpool where
// no caller can close the socket or hijack the slot. runHealthProbe instead retries once, on a
// fresh connection within the same context, a probe whose first attempt left its connection
// closed: an idle connection whose socket closed, or whose backend the server ended while it sat
// idle (FATAL 57P01, 57P05).
func (p *Pool) healthPool() (*pgxpool.Pool, error) {
	if err := p.refuseOnRequest("the health probe pool"); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.healthClosed {
		return nil, ErrPoolClosed
	}
	row := poolTable[healthPool]
	if err := row.checkRoles(p.roles); err != nil {
		return nil, err
	}
	return p.openSeparateLocked(&p.health, row, row.Default, nil, closeWhenContextEnds, func(config *pgxpool.Config) {
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	})
}
