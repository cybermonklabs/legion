package pglisten

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

// pglistenTestParallelism is how many of this package's tests run at once when the command line
// names no -parallel. Each parallel test has a database of its own on the test server, a pool on it
// and the connections its listener or hub dials, so go test's default of GOMAXPROCS, hundreds on a
// dev box, would there open more connections than the server allows. Four is CI's runner's count.
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const pglistenTestParallelism = 4

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(pglistenTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(testwait.Run(m))
}

var testChannels = []string{"delivery_changes", "delivery_freshness", "dispatch_events"}

var fakeStart = time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)

const testBackoff = time.Second

type listenerNote struct{ channel, payload string }

type listenerProbe struct {
	dials     atomic.Int32
	connected chan struct{}
	notes     chan listenerNote
	stop      chan struct{}
	clock     *clocktest.Fake
	mu        sync.Mutex
	conns     []*pgx.Conn
}

func newListenerProbe() *listenerProbe {
	return &listenerProbe{
		connected: make(chan struct{}, 16), notes: make(chan listenerNote, 64), stop: make(chan struct{}),
		clock: clocktest.New(fakeStart),
	}
}

func (p *listenerProbe) listener(dial func(context.Context) (*pgx.Conn, error)) *Listener {
	return &Listener{
		Dial:     p.dialing(dial),
		Channels: testChannels,
		OnConnected: func() {
			select {
			case p.connected <- struct{}{}:
			case <-p.stop:
			}
		},
		OnNotify: p.notify,
		Backoff:  func(int) time.Duration { return testBackoff },
		Clock:    p.clock,
	}
}

func (p *listenerProbe) dialing(dial func(context.Context) (*pgx.Conn, error)) func(context.Context) (*pgx.Conn, error) {
	return func(ctx context.Context) (*pgx.Conn, error) {
		p.dials.Add(1)
		conn, err := dial(ctx)
		if err == nil {
			p.mu.Lock()
			p.conns = append(p.conns, conn)
			p.mu.Unlock()
		}
		return conn, err
	}
}

func (p *listenerProbe) notify(channel, payload string) {
	select {
	case p.notes <- listenerNote{channel: channel, payload: payload}:
	case <-p.stop:
	}
}

func (p *listenerProbe) lastConn(t *testing.T) *pgx.Conn {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.conns) == 0 {
		t.Fatal("the listener has dialed no connection")
	}
	return p.conns[len(p.conns)-1]
}

func (p *listenerProbe) waitConnected(t *testing.T, when string) {
	t.Helper()
	testwait.Until(t, "OnConnected "+when, func() (string, bool) {
		select {
		case <-p.connected:
			return "", true
		default:
			return fmt.Sprintf("%d dials", p.dials.Load()), false
		}
	})
}

func (p *listenerProbe) waitNote(t *testing.T, when string) listenerNote {
	t.Helper()
	return testwait.Receive(t, "OnNotify: "+when, p.notes)
}

func runListener(t *testing.T, probe *listenerProbe, listener *Listener) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		listener.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		close(probe.stop)
		testwait.Receive(t, "Run's return after its context ended", done)
	})
	return cancel, done
}

// testDatabase is an empty database of the test's own: Pool runs the test's own statements on it,
// and Listener dials a connection of its own for a listener or hub under test, as a caller's Dial
// does.
type testDatabase struct {
	Pool *pgxpool.Pool
}

func (d *testDatabase) Listener(ctx context.Context) (*pgx.Conn, error) {
	return pgx.ConnectConfig(ctx, d.Pool.Config().ConnConfig)
}

// emptyDatabase is an empty database of the test's own on the Postgres server
// DISPATCH_TEST_DATABASE_URL names (testdb.DatabaseOn), dropped when the test ends, which the
// package's postgres service sets (services, BUILD.bazel). LISTEN, NOTIFY and pg_stat_activity
// read no table, so no test here needs a schema. A test that calls it skips where the variable is
// unset. The pool is closed before the database is dropped.
func emptyDatabase(t *testing.T) *testDatabase {
	t.Helper()
	server := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if server == "" {
		t.Skip("DISPATCH_TEST_DATABASE_URL must be set to run the Postgres listener's tests")
	}
	pool, err := testpool.NewPool(context.Background(), testdb.DatabaseOn(t, server, "", "pglisten"))
	if err != nil {
		t.Fatalf("open the test database: %v", err)
	}
	// Registered after testdb.DatabaseOn's drop, so it runs before it: the drop finds no connection
	// of the pool left.
	t.Cleanup(pool.Close)
	return &testDatabase{Pool: pool}
}

func notifyChannel(t *testing.T, database *testDatabase, channel, payload string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `select pg_notify($1, $2)`, channel, payload); err != nil {
		t.Fatalf("pg_notify(%q, %q): %v", channel, payload, err)
	}
}

func terminateBackend(t *testing.T, database *testDatabase, pid uint32) {
	t.Helper()
	var terminated bool
	if err := database.Pool.QueryRow(context.Background(), `select pg_terminate_backend($1)`, int(pid)).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("pg_terminate_backend(%d) = %v, %v; want true", pid, terminated, err)
	}
}

func waitBackendGone(t *testing.T, database *testDatabase, pid uint32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("backend %d to leave pg_stat_activity after the listener returned", pid), func() (int, bool) {
		var count int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from pg_stat_activity where pid = $1 and datname = current_database()`, int(pid)).Scan(&count); err != nil {
			t.Fatalf("read pg_stat_activity: %v", err)
		}
		return count, count == 0
	})
}

func databaseNow(t *testing.T, database *testDatabase) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

func waitForPings(t *testing.T, database *testDatabase, pid uint32, since time.Time, n int) {
	t.Helper()
	pings := map[int64]bool{}
	testwait.Until(t, fmt.Sprintf("%d pings on backend %d begun after %s", n, pid, since.Format(time.RFC3339Nano)), func() (string, bool) {
		var query string
		var started time.Time
		if err := database.Pool.QueryRow(context.Background(),
			`select query, query_start from pg_stat_activity where pid = $1 and datname = current_database()`, int(pid)).Scan(&query, &started); err != nil {
			t.Fatalf("read the listener's backend %d: %v", pid, err)
		}
		if query == "-- ping" && started.After(since) {
			pings[started.UnixMicro()] = true
		}
		return fmt.Sprintf("%d pings, last statement %q", len(pings), query), len(pings) >= n
	})
}

func pingThroughIdlePeriods(t *testing.T, database *testDatabase, probe *listenerProbe, pid uint32, idleDue time.Time, n int) time.Time {
	t.Helper()
	for ping := 1; ping <= n; ping++ {
		probe.clock.AwaitArmedAt(t, fmt.Sprintf("the idle wait before ping %d", ping), idleDue)
		before := databaseNow(t, database)
		probe.clock.Set(idleDue)
		waitForPings(t, database, pid, before, 1)
		idleDue = idleDue.Add(DefaultListenIdle)
	}
	return idleDue
}

type blindingProxy struct {
	listener net.Listener
	target   string
	closed   chan struct{}
	mu       sync.Mutex
	shut     bool
	gates    []*atomic.Bool
	conns    []net.Conn
}

func newBlindingProxy(t *testing.T, target string) *blindingProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy: %v", err)
	}
	proxy := &blindingProxy{listener: listener, target: target, closed: make(chan struct{})}
	go proxy.serve()
	t.Cleanup(proxy.close)
	return proxy
}

func (p *blindingProxy) addr() string { return p.listener.Addr().String() }

func (p *blindingProxy) serve() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		gate := &atomic.Bool{}
		p.mu.Lock()
		if p.shut {
			p.mu.Unlock()
			_ = client.Close()
			_ = server.Close()
			return
		}
		p.gates = append(p.gates, gate)
		p.conns = append(p.conns, client, server)
		p.mu.Unlock()
		go func() { _, _ = io.Copy(gatedWriter{to: server, gate: gate, closed: p.closed}, client) }()
		go func() { _, _ = io.Copy(gatedWriter{to: client, gate: gate, closed: p.closed}, server) }()
	}
}

func (p *blindingProxy) blind() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, gate := range p.gates {
		gate.Store(true)
	}
}

func (p *blindingProxy) close() {
	p.mu.Lock()
	p.shut = true
	conns := p.conns
	p.mu.Unlock()
	close(p.closed)
	_ = p.listener.Close()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

type gatedWriter struct {
	to     io.Writer
	gate   *atomic.Bool
	closed <-chan struct{}
}

func (w gatedWriter) Write(b []byte) (int, error) {
	if w.gate.Load() {
		<-w.closed
		return 0, net.ErrClosed
	}
	return w.to.Write(b)
}

func proxiedDial(database *testDatabase, proxy *blindingProxy) func(context.Context) (*pgx.Conn, error) {
	config := database.Pool.Config().ConnConfig
	config.DialFunc = func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", proxy.addr())
	}
	return func(ctx context.Context) (*pgx.Conn, error) { return pgx.ConnectConfig(ctx, config) }
}

func databaseAddress(database *testDatabase) string {
	config := database.Pool.Config().ConnConfig
	return net.JoinHostPort(config.Host, strconv.Itoa(int(config.Port)))
}

func TestTheListenerKeepsAHealthyIdleConnection(t *testing.T) {
	t.Parallel()
	database := emptyDatabase(t)
	probe := newListenerProbe()
	runListener(t, probe, probe.listener(database.Listener))
	probe.waitConnected(t, "first connection")
	pid := probe.lastConn(t).PgConn().PID()

	idleDue := pingThroughIdlePeriods(t, database, probe, pid, probe.clock.Now().Add(DefaultListenIdle), 3)
	probe.clock.AwaitArmedAt(t, "the idle wait after the third ping, on the first connection", idleDue)
	if dials := probe.dials.Load(); dials != 1 {
		t.Fatalf("dials after three idle periods = %d, want 1", dials)
	}
	select {
	case <-probe.connected:
		t.Fatal("OnConnected fired again on an idle, healthy connection")
	default:
	}
	notifyChannel(t, database, "dispatch_events", "")
	if note := probe.waitNote(t, "a notification after the idle periods"); note != (listenerNote{channel: "dispatch_events"}) {
		t.Fatalf("notification = %+v, want dispatch_events with an empty payload", note)
	}
}

func TestTheListenerReplacesAHalfOpenConnection(t *testing.T) {
	t.Parallel()
	database := emptyDatabase(t)
	proxy := newBlindingProxy(t, databaseAddress(database))
	probe := newListenerProbe()
	listener := probe.listener(proxiedDial(database, proxy))
	start := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	listener.Clock = fake
	runListener(t, probe, listener)
	probe.waitConnected(t, "first connection")
	first := probe.lastConn(t)
	notifyChannel(t, database, "delivery_changes", "")
	if note := probe.waitNote(t, "a notification through the proxy"); note != (listenerNote{channel: "delivery_changes"}) {
		t.Fatalf("notification through the proxy = %+v, want delivery_changes with an empty payload", note)
	}

	idleDue := start.Add(DefaultListenIdle)
	fake.AwaitArmedAt(t, "the idle wait on the first connection", idleDue)
	if dials := probe.dials.Load(); dials != 1 {
		t.Fatalf("dials before the connection went half-open = %d, want 1: the listener replaced a healthy connection", dials)
	}
	proxy.blind()
	fake.Set(idleDue)
	pingDue := idleDue.Add(DefaultPingTimeout)
	fake.AwaitArmedAt(t, "the deadline of the ping on the half-open connection", pingDue)
	fake.Set(pingDue)

	redialDue := pingDue.Add(listener.backoffFor(1))
	fake.AwaitArmedAt(t, "the backoff before the redial", redialDue)
	if !first.IsClosed() {
		t.Fatal("the listener backs off with the half-open connection still open")
	}
	if dials := probe.dials.Load(); dials != 1 {
		t.Fatalf("dials before the backoff ended = %d, want 1: the listener redialed before its backoff ended", dials)
	}
	fake.Set(redialDue)
	probe.waitConnected(t, "after its connection went half-open")
	if dials := probe.dials.Load(); dials != 2 {
		t.Fatalf("dials after the connection went half-open = %d, want 2", dials)
	}
	if pid := probe.lastConn(t).PgConn().PID(); pid == first.PgConn().PID() {
		t.Fatalf("the listener reconnected on backend %d, the half-open connection's", pid)
	}
	notifyChannel(t, database, "delivery_changes", "")
	if note := probe.waitNote(t, "a notification on the replacement"); note != (listenerNote{channel: "delivery_changes"}) {
		t.Fatalf("notification on the replacement = %+v, want delivery_changes with an empty payload", note)
	}
}

func TestTheListenerGivesUpADialThatOutlastsItsBound(t *testing.T) {
	t.Parallel()
	database := emptyDatabase(t)
	probe := newListenerProbe()
	hung := make(chan struct{})
	first := true
	listener := probe.listener(func(ctx context.Context) (*pgx.Conn, error) {
		if first {
			first = false
			close(hung)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return database.Listener(ctx)
	})
	runListener(t, probe, listener)
	testwait.Receive(t, "the first dial", hung)

	dialDue := fakeStart.Add(DefaultDialTimeout)
	probe.clock.AwaitArmedAt(t, "the deadline of the first dial", dialDue)
	probe.clock.Set(dialDue)
	redialDue := dialDue.Add(testBackoff)
	probe.clock.AwaitArmedAt(t, "the backoff after the dial that outlasted its bound", redialDue)
	if dials := probe.dials.Load(); dials != 1 {
		t.Fatalf("dials before the backoff ended = %d, want 1", dials)
	}
	probe.clock.Set(redialDue)
	probe.waitConnected(t, "after the dial that outlasted its bound")
	if dials := probe.dials.Load(); dials != 2 {
		t.Fatalf("dials once the listener had connected = %d, want 2", dials)
	}
}

func TestAListenerOnOneChannelWithoutAnOnConnectedHearsThatChannelAlone(t *testing.T) {
	t.Parallel()
	database := emptyDatabase(t)
	probe := newListenerProbe()
	listener := &Listener{
		Dial:     probe.dialing(database.Listener),
		Channels: []string{"dispatch_doc_changed"},
		OnNotify: probe.notify,
		Clock:    probe.clock,
	}
	runListener(t, probe, listener)

	testwait.Until(t, "the listener's backend idle after its LISTEN", func() (string, bool) {
		probe.mu.Lock()
		dialed := len(probe.conns)
		var pid uint32
		if dialed > 0 {
			pid = probe.conns[dialed-1].PgConn().PID()
		}
		probe.mu.Unlock()
		if dialed == 0 {
			return "no connection dialed", false
		}
		var state, query string
		if err := database.Pool.QueryRow(context.Background(),
			`select coalesce(state, ''), coalesce(query, '') from pg_stat_activity where pid = $1 and datname = current_database()`, int(pid)).Scan(&state, &query); err != nil {
			t.Fatalf("read the listener's backend %d: %v", pid, err)
		}
		return fmt.Sprintf("backend %d %s, last statement %q", pid, state, query), state == "idle" && query == listener.statement()
	})
	notifyChannel(t, database, "dispatch_doc_changed", "artifact-1")
	if note := probe.waitNote(t, "a notification on the one channel"); note != (listenerNote{channel: "dispatch_doc_changed", payload: "artifact-1"}) {
		t.Fatalf("notification = %+v, want dispatch_doc_changed carrying artifact-1", note)
	}

	notifyChannel(t, database, "delivery_changes", "")
	notifyChannel(t, database, "dispatch_doc_changed", "marker")
	if note := probe.waitNote(t, "the marker on the one channel"); note != (listenerNote{channel: "dispatch_doc_changed", payload: "marker"}) {
		t.Fatalf("OnNotify heard %+v before the marker: delivery_changes, which the listener does not name, or a notification heard twice", note)
	}
}

func TestTheListenerReturnsWithItsConnectionClosedWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	database := emptyDatabase(t)
	probe := newListenerProbe()
	cancel, done := runListener(t, probe, probe.listener(database.Listener))
	probe.waitConnected(t, "first connection")
	conn := probe.lastConn(t)
	pid := conn.PgConn().PID()

	cancel()
	testwait.Receive(t, "Run's return after its context ended", done)
	if !conn.IsClosed() {
		t.Fatal("Run returned with its connection open")
	}
	waitBackendGone(t, database, pid)
	if dials := probe.dials.Load(); dials != 1 {
		t.Fatalf("dials = %d, want 1", dials)
	}
}

func TestTheListenerReturnsWhileBackingOffWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	database := emptyDatabase(t)
	probe := newListenerProbe()
	listener := probe.listener(database.Listener)
	backingOff := make(chan int, 4)
	listener.Backoff = func(attempt int) time.Duration {
		backingOff <- attempt
		return time.Hour
	}
	cancel, done := runListener(t, probe, listener)
	probe.waitConnected(t, "first connection")
	conn := probe.lastConn(t)
	terminateBackend(t, database, conn.PgConn().PID())
	if attempt := testwait.Receive(t, "the listener's backoff after its backend was killed", backingOff); attempt != 1 {
		t.Fatalf("the first backoff after a lost connection is attempt %d, want 1", attempt)
	}

	cancel()
	testwait.Receive(t, "Run's return after its context ended while it backed off an hour", done)
	if !conn.IsClosed() {
		t.Fatal("Run returned with its lost connection open")
	}
	if dials := probe.dials.Load(); dials != 1 {
		t.Fatalf("dials = %d, want 1: the backoff was cut short by a redial", dials)
	}
}

func TestTheListenerBacksOffFromOneSecondToThirtyWithJitter(t *testing.T) {
	t.Parallel()
	for attempt, base := range map[int]time.Duration{
		1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second, 4: 8 * time.Second, 5: 16 * time.Second,
		6: 30 * time.Second, 7: 30 * time.Second, 50: 30 * time.Second,
	} {
		for range 200 {
			if wait := RedialBackoff(attempt); wait < base || wait > base+base/2 {
				t.Fatalf("RedialBackoff(%d) = %v, want within [%v, %v]", attempt, wait, base, base+base/2)
			}
		}
	}
	waits := map[time.Duration]bool{}
	for range 50 {
		waits[RedialBackoff(1)] = true
	}
	if len(waits) < 2 {
		t.Fatalf("RedialBackoff(1) returned %v every time, want jitter", waits)
	}
}

func TestAListenerWithNoOnNotifyDropsItsNotificationsAndDoesNotPanic(t *testing.T) {
	t.Parallel()
	database := emptyDatabase(t)
	probe := newListenerProbe()
	listener := probe.listener(database.Listener)
	listener.OnNotify = nil
	runListener(t, probe, listener)
	probe.waitConnected(t, "first connection")

	probe.clock.Advance(time.Second)
	notifyChannel(t, database, "dispatch_events", "dropped")
	idleDue := probe.clock.Now().Add(DefaultListenIdle)
	probe.clock.AwaitArmedAt(t, "the idle wait after the dropped notification, on the first connection", idleDue)
	if dials := probe.dials.Load(); dials != 1 {
		t.Fatalf("dials after a notification the listener has nowhere to report = %d, want 1: the notification cost it the connection", dials)
	}
}
