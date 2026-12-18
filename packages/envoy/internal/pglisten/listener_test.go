package pglisten

import (
	"context"
	"encoding/json"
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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain runs the package's tests storetest.DefaultParallel at a time (SetDefaultParallel), under
// storetest.Main.
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

// testChannels are the channels the listener under test listens on: the delivery hub's three, the
// one deployment where three channels share a connection (api/delivery_live_hub.go).
var testChannels = []string{"delivery_changes", "delivery_freshness", "dispatch_events"}

// fakeStart is where the fake clock of a listener or hub under test stands until the row moves it.
var fakeStart = time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)

// testBackoff is the fixed wait before each redial of a listener or hub under test, in place of
// RedialBackoff, whose jitter puts the redial at a moment no row knows.
const testBackoff = time.Second

// listenerNote is one notification a listener under test reported.
type listenerNote struct{ channel, payload string }

// listenerProbe records what a Listener under test does: each dial, each connection a dial
// returned, each OnConnected and each notification. clock is the fake its listener runs on
// (listener), standing at fakeStart until the row moves it.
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

// listener is a Listener that dials with dial and reports to the probe, on the probe's fake clock
// at production's DialTimeout, ListenIdle and PingTimeout, with a fixed backoff of testBackoff.
// Every wait the listener makes - its dial's deadline, its LISTEN's deadline, the idle period, the
// ping's deadline, the close's and the backoff - is then a timer on the fake, which ends only when
// the row moves the fake past it: a row that leaves the fake where it stands sees no ping and no
// redial however slow the machine, and a row about the ping or the redial sees its timer armed at
// a moment it knows and moves the fake there, so no row waits out an idle period or a backoff on
// the wall clock. What the backoff is for every caller that sets none is RedialBackoff's own test,
// and the test of a listener returning while it backs off sets a wait of its own.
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

// dialing is dial, counted and recorded by the probe.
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

// lastConn is the connection the listener's latest successful dial returned.
func (p *listenerProbe) lastConn(t *testing.T) *pgx.Conn {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.conns) == 0 {
		t.Fatal("the listener has dialed no connection")
	}
	return p.conns[len(p.conns)-1]
}

// waitConnected waits for OnConnected, bounded by the test binary's deadline; a wait that gives up
// prints how many dials the listener had made.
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

// runListener runs listener until the returned cancel is called or the test ends; done closes
// once Run has returned. The test's cleanup waits for Run to return once its context has ended.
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

// emptyStore is a store on an empty database of the test's own (storetest.Empty), opened with
// store.Open and never migrated: LISTEN, NOTIFY and pg_stat_activity read no table, so a test that
// uses nothing else neither makes nor clones the package's migrated template. The store is closed
// before the database is dropped.
func emptyStore(t *testing.T) *store.Store {
	t.Helper()
	database, err := store.Open(context.Background(), storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the empty database: %v", err)
	}
	// Registered after storetest.Empty's drop, so it runs before it: the drop finds no connection
	// of the store's pool left.
	t.Cleanup(database.Pool.Close)
	return database
}

func notifyChannel(t *testing.T, database *store.Store, channel, payload string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `select pg_notify($1, $2)`, channel, payload); err != nil {
		t.Fatalf("pg_notify(%q, %q): %v", channel, payload, err)
	}
}

func terminateBackend(t *testing.T, database *store.Store, pid uint32) {
	t.Helper()
	var terminated bool
	if err := database.Pool.QueryRow(context.Background(), `select pg_terminate_backend($1)`, int(pid)).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("pg_terminate_backend(%d) = %v, %v; want true", pid, terminated, err)
	}
}

// waitBackendGone waits until Postgres no longer lists the backend pid in the test's database, so
// a backend of another test's database that took the pid since is not counted.
func waitBackendGone(t *testing.T, database *store.Store, pid uint32) {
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

// databaseNow is the database's own clock, the one pg_stat_activity dates a statement's start on.
func databaseNow(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

// waitForPings waits for the backend pid to run n pings that began after since, on the database's
// own clock. Each ping is a statement of its own and moves the backend's query_start, so the
// distinct starts pg_stat_activity shows beside "-- ping" are pings the backend ran; a loaded
// machine can only make a read miss some, and the wait then longer. A connection the listener
// replaced is closed, its backend gone from the test's database, so the read fails rather than
// count the replacement's pings.
func waitForPings(t *testing.T, database *store.Store, pid uint32, since time.Time, n int) {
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

// pingThroughIdlePeriods moves the probe's fake through n idle periods of a listener whose
// connection's backend is pid, the first ending at idleDue, and returns the deadline of the idle
// wait armed after the last. Each time, it waits until the listener has armed its idle wait for
// that deadline, reads the database's clock, moves the fake there, and waits for a ping the backend
// began after that reading (waitForPings), so after the ping before it: each of the n is a statement
// the backend ran. The ping proves the connection at the deadline the fake stands at, so the next
// idle wait ends one DefaultListenIdle on. The fake never reaches a ping's deadline, PingTimeout past
// the idle deadline: the next move waits until the next idle wait is armed, which the ping's answer
// comes before.
func pingThroughIdlePeriods(t *testing.T, database *store.Store, probe *listenerProbe, pid uint32, idleDue time.Time, n int) time.Time {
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

func TestTheListenerReconnectsAfterItsBackendIsKilled(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	probe := newListenerProbe()
	runListener(t, probe, probe.listener(database.Pool.Listener))
	probe.waitConnected(t, "first connection")
	killed := probe.lastConn(t).PgConn().PID()

	terminateBackend(t, database, killed)
	// The listener backs off testBackoff from where the fake stands before it dials again; the row
	// moves the fake there once it has seen that wait armed.
	redialDue := probe.clock.Now().Add(testBackoff)
	probe.clock.AwaitArmedAt(t, "the backoff after the backend was killed", redialDue)
	probe.clock.Set(redialDue)
	probe.waitConnected(t, "after its backend was killed")
	if dials := probe.dials.Load(); dials < 2 {
		t.Fatalf("dials after the kill = %d, want a second", dials)
	}
	if pid := probe.lastConn(t).PgConn().PID(); pid == killed {
		t.Fatalf("the listener reconnected on backend %d, the one that was killed", pid)
	}

	notifyChannel(t, database, "delivery_changes", "")
	if note := probe.waitNote(t, "a notification after the reconnect"); note != (listenerNote{channel: "delivery_changes"}) {
		t.Fatalf("notification after the reconnect = %+v, want delivery_changes with an empty payload", note)
	}
}

// blindingProxy forwards each TCP connection it accepts to target until blind is called. From then
// on the connections it already holds forward nothing, and neither side of them is closed, so each
// looks open to both ends and stays silent: a half-open connection. A connection it accepts after
// blind forwards as usual.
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

// blind stops every connection the proxy holds from forwarding, closing neither side.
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

// gatedWriter forwards writes until its gate is set, then holds every write until the proxy closes.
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

// proxiedDial dials the test database through proxy.
func proxiedDial(database *store.Store, proxy *blindingProxy) func(context.Context) (*pgx.Conn, error) {
	config := database.Pool.Config().ConnConfig
	config.DialFunc = func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", proxy.addr())
	}
	return func(ctx context.Context) (*pgx.Conn, error) { return pgx.ConnectConfig(ctx, config) }
}

func databaseAddress(database *store.Store) string {
	config := database.Pool.Config().ConnConfig
	return net.JoinHostPort(config.Host, strconv.Itoa(int(config.Port)))
}

// A healthy connection the listener has been idle on for several idle periods is pinged, not
// replaced: three pings on the first connection's backend, one dial, one OnConnected, and a
// notification still reaches OnNotify on it.
//
// The listener runs at production's ListenIdle (30 s) and PingTimeout (5 s) on the probe's fake,
// and the row moves the fake to each idle deadline only once the listener has armed it, then waits
// for the ping as the backend runs it (pingThroughIdlePeriods). The fake never reaches a ping's
// deadline, so a ping a loaded machine answers slowly still answers in time, and the row neither
// sleeps out an idle period nor holds a window the pings must land in. The idle wait armed after
// the third ping, one ListenIdle on, is the read that the listener kept that connection: one it
// gave up would arm its backoff instead, and only a move of the fake ends that.
func TestTheListenerKeepsAHealthyIdleConnection(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	probe := newListenerProbe()
	runListener(t, probe, probe.listener(database.Pool.Listener))
	probe.waitConnected(t, "first connection")
	pid := probe.lastConn(t).PgConn().PID()

	// The LISTEN proved the connection where the fake stands, so the first idle wait ends one
	// ListenIdle on.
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

// A connection that goes half-open - the proxy in front of it forwards nothing more and closes
// neither side - is replaced once a ping on it outlasts PingTimeout: the listener closes it, backs
// off, dials again, runs OnConnected, and a notification reaches OnNotify on the new connection.
// The healthy connection before it carried a notification and was not replaced: the listener
// dialed once until that ping failed.
//
// The listener runs at production's ListenIdle (30 s) and PingTimeout (5 s) on a clocktest.Fake
// (Listener.Clock), and the row moves the fake past each deadline only once the listener has armed
// it: the idle wait, one ListenIdle after the LISTEN and the notification proved the connection;
// the ping's deadline, armed once the proxy has gone half-open, so the ping hangs until the fake
// passes it; and the backoff before the redial, at which the listener has closed the connection
// and not yet dialed again. The close waits for no answer from the half-open connection (pgx
// closed it when the ping's read failed, or the close only writes its Terminate), so the close's
// deadline is released as it is armed and the backoff follows. The fake never moves while a
// LISTEN runs or while a healthy connection waits, so no deadline ends a healthy connection
// because a loaded machine was slow, and the row runs beside the others.
//
// Its database is an empty one of its own (storetest.Empty), opened with store.Open and never
// migrated: the row uses LISTEN and NOTIFY alone, which read no table, so it neither makes nor
// clones the package's migrated template. The store is closed before the database is dropped.
func TestTheListenerReplacesAHalfOpenConnection(t *testing.T) {
	t.Parallel()
	database, err := store.Open(context.Background(), storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the empty database: %v", err)
	}
	// Registered after storetest.Empty's drop, so it runs before it: the drop finds no connection
	// of the store's pool left.
	t.Cleanup(database.Pool.Close)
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

	// The LISTEN and the notification proved the connection at start, where the fake stands, so
	// the idle wait ends one ListenIdle on. Seen armed, it is the read that the listener still
	// waits on its first connection, the only one it has dialed.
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

	// The backoff, seen armed, is the read that the listener gave the half-open connection up: it
	// closed that connection before it backed off, and it dials again only once the backoff ends.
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

// A dial that never answers - a connection that went half-open after its connect and before the
// first statement its Dial runs on it, such as the shared hub's naming of its connection
// (store.Pool.Dedicated) - is given up once it outlasts DefaultDialTimeout: its context ends there,
// the listener backs off and dials again, and the LISTEN on the new connection runs OnConnected.
// Without the bound the dial waits on its connection until the operating system gives the socket
// up, and a caller that catches up in OnConnected, such as the check states settler, gets no
// catch-up in all that time.
//
// The listener runs on the probe's fake, and the row moves the fake past the dial's deadline and
// then the backoff only once the listener has armed each, so no wall clock decides when the dial
// is given up. The first dial holds until its context ends; the second dials the test's database.
func TestTheListenerGivesUpADialThatOutlastsItsBound(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	probe := newListenerProbe()
	hung := make(chan struct{})
	first := true // Only the listener's goroutine dials.
	listener := probe.listener(func(ctx context.Context) (*pgx.Conn, error) {
		if first {
			first = false
			close(hung)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return database.Pool.Listener(ctx)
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

// OnNotify gets each of the listener's three channels' payloads exactly as sent, in the order
// sent, and nothing from a channel the listener does not listen on.
func TestTheListenerPassesEachPayloadUnchanged(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	probe := newListenerProbe()
	runListener(t, probe, probe.listener(database.Pool.Listener))
	probe.waitConnected(t, "first connection")

	freshness := `{"last_event_at" : "2026-10-12T15:04:05.123456+00:00", "last_reconcile_at" : null, "last_error" : "GitHub answered 502: \"bad gateway\" (réessayer)"}`
	sent := []listenerNote{
		{channel: "delivery_changes", payload: ""},
		{channel: "delivery_freshness", payload: freshness},
		{channel: "dispatch_events", payload: ""},
	}
	// A marker sent after them, on a channel the listener names: Postgres delivers notifications
	// in the order their transactions committed, so anything else that reached OnNotify comes
	// before the marker, however slowly a loaded machine delivers it.
	marker := listenerNote{channel: "dispatch_events", payload: "marker"}
	notifyChannel(t, database, "delivery_unheard", "never reported")
	for _, note := range append(sent, marker) {
		notifyChannel(t, database, note.channel, note.payload)
	}
	for index, want := range sent {
		if got := probe.waitNote(t, "notification "+strconv.Itoa(index)); got != want {
			t.Fatalf("notification %d = %+v, want %+v", index, got, want)
		}
	}
	if !json.Valid([]byte(freshness)) {
		t.Fatal("the freshness payload sent is not JSON")
	}
	if note := probe.waitNote(t, "the marker"); note != marker {
		t.Fatalf("an extra notification reached OnNotify before the marker: %+v", note)
	}
}

// A listener listens on the channels it names and no others, and needs no OnConnected: a caller
// with nothing to catch up after a LISTEN leaves it nil (Listener.OnConnected).
func TestAListenerOnOneChannelWithoutAnOnConnectedHearsThatChannelAlone(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	probe := newListenerProbe()
	listener := &Listener{
		Dial:     probe.dialing(database.Pool.Listener),
		Channels: []string{"dispatch_doc_changed"},
		OnNotify: probe.notify,
		Clock:    probe.clock,
	}
	runListener(t, probe, listener)

	// The LISTEN has to stand before a notification can reach it, and this listener reports no
	// connection, so the row reads it from Postgres: the listener's backend idle with the LISTEN as
	// its last statement, which the backend reports only once that statement has committed. The
	// one notification sent after that is the first the listener hears.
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
	// A marker on the one channel, sent after it: Postgres delivers notifications in the order
	// their transactions committed, so a note of the other channel, had the listener heard it,
	// comes before the marker, however slowly a loaded machine delivers it.
	notifyChannel(t, database, "dispatch_doc_changed", "marker")
	if note := probe.waitNote(t, "the marker on the one channel"); note != (listenerNote{channel: "dispatch_doc_changed", payload: "marker"}) {
		t.Fatalf("OnNotify heard %+v before the marker: delivery_changes, which the listener does not name, or a notification heard twice", note)
	}
}

// The channels Dispatch's own writers notify reach a listener that names them: a settings write
// notifies delivery_changes and delivery_freshness (migration 0100) and an event insert
// dispatch_events (migration 0107).
func TestTheListenerHearsTheTriggersItListensFor(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	probe := newListenerProbe()
	runListener(t, probe, probe.listener(database.Pool.Listener))
	probe.waitConnected(t, "first connection")
	ctx := context.Background()

	if _, err := delivery.PutSettings(ctx, database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"widgets-release / widgets-release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("PutSettings: %v", err)
	}
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('LIVE', 'Live', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('LIVE-1', 'LIVE', 1, 'x', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into events (issue_key, seq, type, actor, payload, notify) values ('LIVE-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	heard := map[string]string{}
	for len(heard) < 3 {
		note := probe.waitNote(t, "the triggers' notifications")
		heard[note.channel] = note.payload
	}
	if heard["delivery_changes"] != "" || heard["dispatch_events"] != "" {
		t.Fatalf("delivery_changes and dispatch_events payloads = %q, %q; want both empty", heard["delivery_changes"], heard["dispatch_events"])
	}
	var freshness map[string]any
	if err := json.Unmarshal([]byte(heard["delivery_freshness"]), &freshness); err != nil {
		t.Fatalf("delivery_freshness payload %q is not JSON: %v", heard["delivery_freshness"], err)
	}
	for _, key := range []string{"last_event_at", "last_reconcile_at", "last_error"} {
		if _, ok := freshness[key]; !ok {
			t.Fatalf("delivery_freshness payload %q lacks %q", heard["delivery_freshness"], key)
		}
	}
}

func TestTheListenerReturnsWithItsConnectionClosedWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	probe := newListenerProbe()
	cancel, done := runListener(t, probe, probe.listener(database.Pool.Listener))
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
	database := emptyStore(t)
	probe := newListenerProbe()
	listener := probe.listener(database.Pool.Listener)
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

// The default backoff waits a second, doubling to thirty, and adds up to half of that again.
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

// RedialAtOnceWhile waits nothing before any redial while held reports true, and RedialBackoff's
// wait, from 1 s to 1.5 s for the first redial, once it reports false.
func TestRedialAtOnceWhileWaitsNothingWhileHeld(t *testing.T) {
	t.Parallel()
	held := true
	backoff := RedialAtOnceWhile(func() bool { return held })
	for attempt := 1; attempt <= 3; attempt++ {
		if wait := backoff(attempt); wait != 0 {
			t.Fatalf("redial %d while held waits %v, want none", attempt, wait)
		}
	}
	held = false
	if wait := backoff(1); wait < time.Second || wait > 1500*time.Millisecond {
		t.Fatalf("the first redial once released waits %v, want RedialBackoff's [1s, 1.5s]", wait)
	}
}

// A listener that names channels and leaves OnNotify nil drops what arrives on them and lives:
// OnNotify is nil-checked where OnConnected is, so the caller loses its notifications and
// nothing else - the connection it heard them on is still the one it waits and pings on.
// Without the check the first notification called a nil func, and the panic took the whole
// process with it - the delivery hub's listener and the event stream relay's included, since
// they run in it.
//
// The listener runs on the probe's fake at production's ListenIdle and PingTimeout, as in
// TestTheListenerKeepsAHealthyIdleConnection. The row moves the fake a second past the LISTEN's
// stamp, short of the idle deadline, and only then sends the notification, so the stamp a
// notification the listener read sets is a moment of its own: the idle wait armed one ListenIdle
// after that second is the read that the listener read the notification, dropped it, and waits
// again on the same connection. Three idle periods follow, each with a ping that backend ran
// (pingThroughIdlePeriods: each begun after a reading of the database's clock taken after the
// notification was sent and after the ping before it), and the idle wait after the third.
func TestAListenerWithNoOnNotifyDropsItsNotificationsAndDoesNotPanic(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	probe := newListenerProbe()
	listener := probe.listener(database.Pool.Listener)
	listener.OnNotify = nil
	runListener(t, probe, listener)
	probe.waitConnected(t, "first connection")
	pid := probe.lastConn(t).PgConn().PID()

	probe.clock.Advance(time.Second)
	notifyChannel(t, database, "dispatch_events", "dropped")
	idleDue := probe.clock.Now().Add(DefaultListenIdle)
	probe.clock.AwaitArmedAt(t, "the idle wait after the dropped notification, on the first connection", idleDue)
	idleDue = pingThroughIdlePeriods(t, database, probe, pid, idleDue, 3)
	probe.clock.AwaitArmedAt(t, "the idle wait after the third ping, on the first connection", idleDue)
	if dials := probe.dials.Load(); dials != 1 {
		t.Fatalf("dials after a notification the listener has nowhere to report = %d, want 1: the notification cost it the connection", dials)
	}
}
