package pglisten_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// hubProbe records what the callbacks of a Hub under test saw.
type hubProbe struct {
	connected    chan struct{}
	disconnected chan struct{}
	mu           sync.Mutex
	conns        []*pgx.Conn
}

func newHubProbe() *hubProbe {
	return &hubProbe{connected: make(chan struct{}, 16), disconnected: make(chan struct{}, 16)}
}

// hub is a Hub on dial whose OnConnected and OnDisconnected report to the probe, and which records
// every connection dial returned.
func (p *hubProbe) hub(dial func(context.Context) (*pgx.Conn, error)) *pglisten.Hub {
	hub := &pglisten.Hub{Owner: "pglisten hub test", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		conn, err := dial(ctx)
		if err == nil {
			p.mu.Lock()
			p.conns = append(p.conns, conn)
			p.mu.Unlock()
		}
		return conn, err
	}}
	hub.OnConnected(func() { p.connected <- struct{}{} })
	hub.OnDisconnected(func() { p.disconnected <- struct{}{} })
	return hub
}

func (p *hubProbe) lastConn(t *testing.T) *pgx.Conn {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.conns) == 0 {
		t.Fatal("the hub has dialed no connection")
	}
	return p.conns[len(p.conns)-1]
}

// dialed is how many connections the hub's dials have returned.
func (p *hubProbe) dialed() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.conns)
}

// onFake runs hub's waits on a clocktest.Fake standing at fakeStart, with a fixed backoff of
// testBackoff before each redial: the redial's wait is a timer on the fake at a moment the row
// knows, and it ends only when the row moves the fake there, so no row waits out a backoff on the
// wall clock.
func onFake(hub *pglisten.Hub) *clocktest.Fake {
	fake := clocktest.New(fakeStart)
	hub.Clock = fake
	pglisten.SetHubBackoff(hub, func(int) time.Duration { return testBackoff })
	return fake
}

// hubDialer records every connection a hub under test dials, so a test can kill the backend it
// listens on.
type hubDialer struct {
	database *store.Store
	mu       sync.Mutex
	conns    []*pgx.Conn
}

func (d *hubDialer) dial(ctx context.Context) (*pgx.Conn, error) {
	conn, err := d.database.Pool.Listener(ctx)
	if err == nil {
		d.mu.Lock()
		d.conns = append(d.conns, conn)
		d.mu.Unlock()
	}
	return conn, err
}

func (d *hubDialer) lastPID(t *testing.T) uint32 {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.conns) == 0 {
		t.Fatal("the hub has dialed no connection")
	}
	return d.conns[len(d.conns)-1].PgConn().PID()
}

// runHub runs hub until the returned stop is called or the test ends; stop returns once Run has.
func runHub(t *testing.T, hub *pglisten.Hub) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			testwait.Receive(t, "Run's return after its context ended", done)
		})
	}
	t.Cleanup(stop)
	return stop
}

// counting is a callback that sends on the returned channel each time it runs, without ever
// blocking the listener's goroutine.
func counting() (func(), chan struct{}) {
	ran := make(chan struct{}, 16)
	return func() {
		select {
		case ran <- struct{}{}:
		default:
		}
	}, ran
}

// wantNoSignal fails if ch holds something now. It proves an absence once the row has seen the
// effect of something sent after whatever would have filled ch - a marker the hub handled after
// it, or Run's return - so nothing owed to ch is still on its way.
func wantNoSignal[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("%s: got %v, want nothing", what, v)
	default:
	}
}

// One connection carries every registered channel. Each notification reaches every handler and
// every wake registered on its channel, and no other channel's; each wake is also signalled after
// the LISTEN, so a caller that catches up on its wake catches up on its first connection too.
//
// The hub reads its one connection's notifications in order and runs each one's handlers and
// wakes before it reads the next, so a notification on a marker channel, sent after the one under
// test and heard by the marker's handler, says that everything the earlier one owed is done: what
// another channel's handler or wake holds then is all that notification gave it.
func TestTheHubDeliversEachChannelToEveryHandlerAndWakeRegisteredOnIt(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	probe := newHubProbe()
	hub := probe.hub(database.Pool.Listener)
	first, second, other := make(chan string, 4), make(chan string, 4), make(chan string, 4)
	hub.Handle("hub_test_a", func(payload string) { first <- payload })
	hub.Handle("hub_test_a", func(payload string) { second <- payload })
	wakeA := hub.Wake("hub_test_a")
	wakeAAgain := hub.Wake("hub_test_a")
	hub.Handle("hub_test_b", func(payload string) { other <- payload })
	wakeB := hub.Wake("hub_test_b")
	marker := make(chan string, 4)
	hub.Handle("hub_test_marker", func(payload string) { marker <- payload })
	runHub(t, hub)

	testwait.Receive(t, "the first LISTEN", probe.connected)
	for name, wake := range map[string]<-chan struct{}{"a": wakeA, "a again": wakeAAgain, "b": wakeB} {
		testwait.Receive(t, "wake "+name+" after the first LISTEN", wake)
	}
	if dialed := probe.dialed(); dialed != 1 {
		t.Fatalf("the hub dialed %d connections for its three channels, want one", dialed)
	}

	notifyChannel(t, database, "hub_test_a", "on a")
	if got := testwait.Receive(t, "the first handler of a", first); got != "on a" {
		t.Fatalf("the first handler of a heard %q, want %q", got, "on a")
	}
	if got := testwait.Receive(t, "the second handler of a", second); got != "on a" {
		t.Fatalf("the second handler of a heard %q, want %q", got, "on a")
	}
	testwait.Receive(t, "wake a after a notification on a", wakeA)
	testwait.Receive(t, "the second wake of a after a notification on a", wakeAAgain)
	notifyChannel(t, database, "hub_test_marker", "after a")
	testwait.Receive(t, "the marker after the notification on a", marker)
	wantNoSignal(t, other, "b's handler after a notification on a")
	wantNoSignal(t, wakeB, "b's wake after a notification on a")

	notifyChannel(t, database, "hub_test_b", "on b")
	if got := testwait.Receive(t, "b's handler", other); got != "on b" {
		t.Fatalf("b's handler heard %q, want %q", got, "on b")
	}
	testwait.Receive(t, "b's wake after a notification on b", wakeB)
	notifyChannel(t, database, "hub_test_marker", "after b")
	testwait.Receive(t, "the marker after the notification on b", marker)
	wantNoSignal(t, first, "a's handler after a notification on b")
	wantNoSignal(t, wakeA, "a's wake after a notification on b")
}

// A NOTIFY on one channel signals every Wake of that channel, and no other channel's. Every Wake
// is also signalled once the first LISTEN succeeds, the catch-up every subscriber gets after a
// connect.
func TestAHubNotificationSignalsItsChannelsWakes(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	dialer := &hubDialer{database: database}
	hub := &pglisten.Hub{Owner: "test hub", Dial: dialer.dial}
	first, second := hub.Wake("hub_test_a"), hub.Wake("hub_test_a")
	other := hub.Wake("hub_test_b")
	after := hub.Wake("hub_test_c")
	onConnected, connected := counting()
	hub.OnConnected(onConnected)
	runHub(t, hub)

	testwait.Receive(t, "first connection", connected)
	testwait.Receive(t, "first wake of hub_test_a after the LISTEN", first)
	testwait.Receive(t, "second wake of hub_test_a after the LISTEN", second)
	testwait.Receive(t, "wake of hub_test_b after the LISTEN", other)
	testwait.Receive(t, "wake of hub_test_c after the LISTEN", after)

	// One connection sends both, so the listener reports them in that order: once hub_test_c's
	// wake is signalled, hub_test_a's notification has been handled in full.
	ctx := context.Background()
	sender, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the sender's connection: %v", err)
	}
	defer sender.Release()
	if _, err := sender.Exec(ctx, `select pg_notify('hub_test_a', 'payload')`); err != nil {
		t.Fatalf("notify hub_test_a: %v", err)
	}
	if _, err := sender.Exec(ctx, `select pg_notify('hub_test_c', 'payload')`); err != nil {
		t.Fatalf("notify hub_test_c: %v", err)
	}
	testwait.Receive(t, "wake of hub_test_c after its NOTIFY", after)
	wantSignalled := func(wake <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-wake:
		default:
			t.Fatalf("%s was not signalled by the NOTIFY", what)
		}
	}
	wantSignalled(first, "the first wake of hub_test_a")
	wantSignalled(second, "the second wake of hub_test_a")
	wantNoSignal(t, other, "the wake of hub_test_b, after NOTIFYs on hub_test_a and hub_test_c")
}

// A connection lost under the hub redials, runs OnConnected and signals every Wake again, so each
// subscriber catches up what was committed while nothing listened; notifications signal their
// wakes on the new connection. The redial waits on a backoff on the hub's fake (onFake), which the
// row moves to that backoff's end once it has seen it armed.
func TestAHubSignalsEveryWakeAgainAfterAReconnect(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	dialer := &hubDialer{database: database}
	hub := &pglisten.Hub{Owner: "test hub", Dial: dialer.dial}
	fake := onFake(hub)
	a, b := hub.Wake("hub_test_a"), hub.Wake("hub_test_b")
	onConnected, connected := counting()
	hub.OnConnected(onConnected)
	runHub(t, hub)

	testwait.Receive(t, "first connection", connected)
	testwait.Receive(t, "wake of hub_test_a after the first LISTEN", a)
	testwait.Receive(t, "wake of hub_test_b after the first LISTEN", b)
	killed := dialer.lastPID(t)

	terminateBackend(t, database, killed)
	redialDue := fake.Now().Add(testBackoff)
	fake.AwaitArmedAt(t, "the backoff after the backend was killed", redialDue)
	fake.Set(redialDue)
	testwait.Receive(t, "OnConnected after the redial", connected)
	if pid := dialer.lastPID(t); pid == killed {
		t.Fatalf("the hub reconnected on backend %d, the one that was killed", pid)
	}
	testwait.Receive(t, "wake of hub_test_a after the redial", a)
	testwait.Receive(t, "wake of hub_test_b after the redial", b)

	notifyChannel(t, database, "hub_test_b", "after")
	testwait.Receive(t, "wake of hub_test_b after a NOTIFY on the new connection", b)
}

// A wake folds the signals its caller has not read yet into one, and never blocks the hub: a
// caller that reads late still learns to look again, and the notifications behind it still reach
// their handlers.
//
// onNotify runs a channel's handlers and only then signals its wakes, and Run reads one
// notification at a time, so hearing a payload says nothing about that payload's wake: it is
// signalled after the handler returns. A second channel is the test's marker for it. Hearing the
// marker means Run has finished everything hub_test_a owed, the three signals among them, so the
// read below takes the one they folded into and nothing can follow it. Reading straight after the
// third payload instead would race the third signal, which is what reddened this test in CI
// (run 42256279550, job 128026760370: "the wake once read: got {}, want nothing").
func TestAWakeNobodyReadsFoldsItsSignalsAndBlocksNothing(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	probe := newHubProbe()
	hub := probe.hub(database.Pool.Listener)
	wake := hub.Wake("hub_test_a")
	heard := make(chan string, 8)
	hub.Handle("hub_test_a", func(payload string) { heard <- payload })
	marker := make(chan string, 1)
	hub.Handle("hub_test_b", func(payload string) { marker <- payload })
	runHub(t, hub)
	testwait.Receive(t, "the first LISTEN", probe.connected)

	for _, payload := range []string{"1", "2", "3"} {
		notifyChannel(t, database, "hub_test_a", payload)
	}
	for _, want := range []string{"1", "2", "3"} {
		if got := testwait.Receive(t, "notification "+want, heard); got != want {
			t.Fatalf("the handler heard %q, want %q", got, want)
		}
	}
	notifyChannel(t, database, "hub_test_b", "every wake of hub_test_a is signalled")
	testwait.Receive(t, "the marker on the second channel", marker)
	testwait.Receive(t, "the wake", wake)
	wantNoSignal(t, wake, "the wake once read")
}

// OnDisconnected says the connection the LISTEN stood on is gone: once when it is lost, before the
// redial whose LISTEN runs OnConnected and signals every wake again, and once when Run ends
// holding one. A process that is no longer listening learns it at once, not a backoff later.
//
// Each hub runs on a fake of its own (onFake), so its redial waits on a backoff that ends only when
// the row moves that fake. The first hub's fake never moves: once its connection is lost it backs
// off for good, and the row stops it there, holding no connection. The second hub's fake is moved
// to its backoff's end, and the row stops it holding the connection it redialed. Each absence is
// read once the hub has done everything that would have filled it: after a notification the hub
// heard, or after Run has returned.
func TestTheHubReportsALostConnectionAndItsReturn(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	probe := newHubProbe()
	hub := probe.hub(database.Pool.Listener)
	fake := onFake(hub)
	wake := hub.Wake("hub_test_a")
	stop := runHub(t, hub)
	testwait.Receive(t, "the first LISTEN", probe.connected)
	testwait.Receive(t, "the wake after the first LISTEN", wake)
	// A hub that lost its connection would have reported it before it could hear this, and would
	// hear nothing more while its fake stands still.
	notifyChannel(t, database, "hub_test_a", "")
	testwait.Receive(t, "the wake after a notification on the first connection", wake)
	wantNoSignal(t, probe.disconnected, "OnDisconnected while the first connection stands")

	terminateBackend(t, database, probe.lastConn(t).PgConn().PID())
	// The backoff ends only when the row moves the fake, so the callback reached here ran before
	// the redial's wait.
	testwait.Receive(t, "OnDisconnected after the backend was killed", probe.disconnected)
	// The first timer the hub arms once its connection is lost is that backoff, and it dials nothing
	// before the backoff ends. A hub that redialed without one arms its dial's deadline first and
	// dials at once, so the count read here can show it, and it never arms the backoff awaited
	// below, whose wait fails it.
	fake.AwaitArmed(t, "a timer armed after the first hub's backend was killed", 1)
	if dialed := probe.dialed(); dialed != 1 {
		t.Fatalf("the first hub dialed %d connections before its backoff ended, want 1: it redialed without backing off", dialed)
	}
	fake.AwaitArmedAt(t, "the first hub's backoff", fake.Now().Add(testBackoff))
	stop()
	wantNoSignal(t, probe.connected, "OnConnected during the redial's backoff")
	wantNoSignal(t, probe.disconnected, "OnDisconnected when Run ends with no connection")

	probe = newHubProbe()
	hub = probe.hub(database.Pool.Listener)
	fake = onFake(hub)
	wake = hub.Wake("hub_test_a")
	stop = runHub(t, hub)
	testwait.Receive(t, "the first LISTEN of the second hub", probe.connected)
	testwait.Receive(t, "the second hub's wake after its first LISTEN", wake)
	terminateBackend(t, database, probe.lastConn(t).PgConn().PID())
	testwait.Receive(t, "OnDisconnected after the second hub's backend was killed", probe.disconnected)
	redialDue := fake.Now().Add(testBackoff)
	fake.AwaitArmedAt(t, "the second hub's backoff", redialDue)
	fake.Set(redialDue)
	testwait.Receive(t, "OnConnected after the redial", probe.connected)
	testwait.Receive(t, "the wake after the redial's LISTEN", wake)
	stop()
	testwait.Receive(t, "OnDisconnected when Run ends holding a connection", probe.disconnected)
	wantNoSignal(t, probe.disconnected, "a second OnDisconnected for one connection")
}

// A hub that never gets a LISTEN to stand has no connection to lose, so a hub whose every dial
// fails reports neither a connection nor a disconnection, and runs no handler. Each failed dial
// arms the backoff before the next on the hub's fake (onFake), and the row moves the fake to each
// backoff's end in turn until the third dial has failed: its backoff, seen armed, says so.
func TestAHubThatNeverListenedReportsNoDisconnection(t *testing.T) {
	t.Parallel()
	var dials atomic.Int32
	probe := newHubProbe()
	hub := probe.hub(func(context.Context) (*pgx.Conn, error) {
		dials.Add(1)
		return nil, errors.New("the database is down")
	})
	fake := onFake(hub)
	hub.Handle("hub_test_a", func(string) { t.Error("a handler ran on a hub with no connection") })
	stop := runHub(t, hub)
	for failed := 1; ; failed++ {
		due := fake.Now().Add(testBackoff)
		fake.AwaitArmedAt(t, fmt.Sprintf("the backoff after failed dial %d", failed), due)
		if failed == 3 {
			break
		}
		fake.Set(due)
	}
	if n := dials.Load(); n != 3 {
		t.Fatalf("dials once the third backoff was armed = %d, want 3", n)
	}
	stop()
	wantNoSignal(t, probe.connected, "OnConnected with no connection")
	wantNoSignal(t, probe.disconnected, "OnDisconnected with no connection")
}

// hubTestApplication is the application_name the hubs of the rows below that read their own
// backend dial under (store.Pool.Dedicated), so the row finds that backend in pg_stat_activity.
const hubTestApplication = "pglisten hub test"

// hubBackend is the one backend of the test's database named hubTestApplication: its pid, its
// last statement and when that statement started.
type hubBackend struct {
	pid        int
	query      string
	queryStart time.Time
}

// readHubBackend reads the test's database's one backend named hubTestApplication, and fails
// unless there is exactly one.
func readHubBackend(t *testing.T, database *store.Store) hubBackend {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select pid, query, query_start from pg_stat_activity
		where datname = current_database() and application_name = $1`, hubTestApplication)
	if err != nil {
		t.Fatalf("read the hub's backend: %v", err)
	}
	backends, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (hubBackend, error) {
		var b hubBackend
		return b, row.Scan(&b.pid, &b.query, &b.queryStart)
	})
	if err != nil {
		t.Fatalf("read the hub's backend: %v", err)
	}
	if len(backends) != 1 {
		t.Fatalf("the test's database holds %d backends named %q, want one: %+v", len(backends), hubTestApplication, backends)
	}
	return backends[0]
}

// dedicatedDial dials the test's database through store.Pool.Dedicated, named hubTestApplication.
func dedicatedDial(database *store.Store) func(context.Context) (*pgx.Conn, error) {
	return func(ctx context.Context) (*pgx.Conn, error) {
		return database.Pool.Dedicated(ctx, hubTestApplication)
	}
}

// A wake and a handler registered after Run, while a connection stands, hear their channel: the
// hub LISTENs on it in place, signals the wake once that LISTEN stands, and from then on each
// notification on the channel reaches both. A wake registered before Run is not signalled again
// by the late registration.
func TestALateWakeHearsANotifyAfterItsListen(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	probe := newHubProbe()
	hub := probe.hub(database.Pool.Listener)
	early := hub.Wake("hub_test_a")
	runHub(t, hub)
	testwait.Receive(t, "the first LISTEN", probe.connected)
	testwait.Receive(t, "the early wake after the first LISTEN", early)

	late := hub.Wake("hub_test_late")
	heard := make(chan string, 4)
	hub.Handle("hub_test_late", func(payload string) { heard <- payload })
	testwait.Receive(t, "the late wake once its LISTEN stands", late)
	notifyChannel(t, database, "hub_test_late", "after the late LISTEN")
	if got := testwait.Receive(t, "the late handler", heard); got != "after the late LISTEN" {
		t.Fatalf("the late handler heard %q, want %q", got, "after the late LISTEN")
	}
	testwait.Receive(t, "the late wake after a notification on its channel", late)
	wantNoSignal(t, early, "the early wake, after a late registration and a notification on another channel")
}

// A channel registered after Run is LISTENed on the connection that stands: the same backend, whose
// last statement is then that LISTEN, and no second dial. The hub runs on a fake clock (onFake), so
// no idle ping runs a statement of its own on the backend between the two reads.
func TestALateWakeIsListenedWithoutARedial(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	probe := newHubProbe()
	hub := probe.hub(dedicatedDial(database))
	onFake(hub)
	early := hub.Wake("hub_test_a")
	runHub(t, hub)
	testwait.Receive(t, "the first LISTEN", probe.connected)
	testwait.Receive(t, "the early wake after the first LISTEN", early)
	before := readHubBackend(t, database)

	late := hub.Wake("hub_test_late")
	testwait.Receive(t, "the late wake once its LISTEN stands", late)
	after := readHubBackend(t, database)
	if dialed := probe.dialed(); dialed != 1 {
		t.Fatalf("the hub dialed %d connections, want one: it redialed for the late channel", dialed)
	}
	if after.pid != before.pid {
		t.Fatalf("the hub listens on backend %d after the late registration, want %d, the backend it listened on before", after.pid, before.pid)
	}
	if after.query != "listen hub_test_late" {
		t.Fatalf("the hub's backend last ran %q, want %q: the late channel's LISTEN on the connection that stands", after.query, "listen hub_test_late")
	}
}

// A wake registered after Run is signalled once its LISTEN succeeds, with no notification on its
// channel, and once only: a notification on a marker channel, which the hub handles after the late
// registration's LISTEN and signal, says nothing more is owed to the late wake.
func TestALateWakeIsSignalledOnceItsListenSucceeds(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	probe := newHubProbe()
	hub := probe.hub(database.Pool.Listener)
	marker := make(chan string, 4)
	hub.Handle("hub_test_marker", func(payload string) { marker <- payload })
	runHub(t, hub)
	testwait.Receive(t, "the first LISTEN", probe.connected)

	late := hub.Wake("hub_test_late")
	testwait.Receive(t, "the late wake once its LISTEN stands", late)
	notifyChannel(t, database, "hub_test_marker", "after the late LISTEN")
	testwait.Receive(t, "the marker after the late LISTEN", marker)
	wantNoSignal(t, late, "a second signal of the late wake, with no notification on its channel")
}

// A channel registered after Run is in the LISTEN of every later connection: once its backend is
// killed the hub redials, signals the late wake again after the new LISTEN, and a notification on
// the late channel reaches it on the new connection. An OnConnected callback registered after Run
// runs once the channels registered before it are listened on, and again after the redial. The
// redial waits on a backoff on the hub's fake (onFake), which the row moves to its end once it has
// seen it armed.
func TestALateWakeIsSignalledAfterARedial(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	dialer := &hubDialer{database: database}
	hub := &pglisten.Hub{Owner: "test hub", Dial: dialer.dial}
	fake := onFake(hub)
	early := hub.Wake("hub_test_a")
	onConnected, connected := counting()
	hub.OnConnected(onConnected)
	runHub(t, hub)
	testwait.Receive(t, "the first LISTEN", connected)
	testwait.Receive(t, "the early wake after the first LISTEN", early)

	late := hub.Wake("hub_test_late")
	onLateConnected, lateConnected := counting()
	hub.OnConnected(onLateConnected)
	testwait.Receive(t, "the late wake once its LISTEN stands", late)
	testwait.Receive(t, "the late OnConnected once the late channel is listened on", lateConnected)
	killed := dialer.lastPID(t)

	terminateBackend(t, database, killed)
	redialDue := fake.Now().Add(testBackoff)
	fake.AwaitArmedAt(t, "the backoff after the backend was killed", redialDue)
	fake.Set(redialDue)
	testwait.Receive(t, "OnConnected after the redial", connected)
	testwait.Receive(t, "the late OnConnected after the redial", lateConnected)
	if pid := dialer.lastPID(t); pid == killed {
		t.Fatalf("the hub reconnected on backend %d, the one that was killed", pid)
	}
	testwait.Receive(t, "the late wake after the redial's LISTEN", late)
	notifyChannel(t, database, "hub_test_late", "on the new connection")
	testwait.Receive(t, "the late wake after a notification on the new connection", late)
}

// A second registration of a channel the hub already listens on sends no LISTEN of its own: the
// backend's last statement, and when it started, are still the first registration's LISTEN once
// the second wake has been signalled. A notification on the channel then reaches both wakes. The
// hub runs on a fake clock (onFake), so no idle ping runs a statement of its own on the backend.
func TestTwoRegistrationsOfOneChannelShareOneListen(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	probe := newHubProbe()
	hub := probe.hub(dedicatedDial(database))
	onFake(hub)
	early := hub.Wake("hub_test_a")
	runHub(t, hub)
	testwait.Receive(t, "the first LISTEN", probe.connected)
	testwait.Receive(t, "the early wake after the first LISTEN", early)

	first := hub.Wake("hub_test_late")
	testwait.Receive(t, "the first late wake once its LISTEN stands", first)
	listened := readHubBackend(t, database)
	second := hub.Wake("hub_test_late")
	again := hub.Wake("hub_test_a")
	testwait.Receive(t, "the second late wake", second)
	testwait.Receive(t, "a late wake of the channel listened on before Run", again)
	after := readHubBackend(t, database)
	if after.query != listened.query || !after.queryStart.Equal(listened.queryStart) {
		t.Fatalf("the hub's backend ran %q at %s after the second registrations, want still %q at %s: a registration of a channel it listens on sent a statement",
			after.query, after.queryStart, listened.query, listened.queryStart)
	}
	notifyChannel(t, database, "hub_test_late", "to both")
	testwait.Receive(t, "the first late wake after a notification", first)
	testwait.Receive(t, "the second late wake after a notification", second)
}

// A hub with no channel opens no connection: Run waits for its context and dials nothing. Its first
// registration, made once Run has started, dials and LISTENs, and signals the wake once that
// LISTEN stands.
func TestAHubWithNoChannelDialsOnItsFirstRegistration(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	var dials atomic.Int32
	idle := &pglisten.Hub{Owner: "test hub", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		dials.Add(1)
		return database.Pool.Listener(ctx)
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	idle.Run(ctx)
	if n := dials.Load(); n != 0 {
		t.Fatalf("a hub with no channel dialed %d times before its context ended, want none", n)
	}

	probe := newHubProbe()
	hub := probe.hub(database.Pool.Listener)
	runHub(t, hub)
	testwait.Until(t, "the hub's Run to start", func() (bool, bool) {
		running := pglisten.HubRunning(hub)
		return running, running
	})
	wake := hub.Wake("hub_test_a")
	testwait.Receive(t, "the first LISTEN, of the first channel registered after Run", probe.connected)
	testwait.Receive(t, "the wake after its LISTEN", wake)
	notifyChannel(t, database, "hub_test_a", "")
	testwait.Receive(t, "the wake after a notification on its channel", wake)
}

// Run twice panics: the second would listen beside the first on a connection of its own.
func TestRunningAHubTwicePanics(t *testing.T) {
	t.Parallel()
	hub := &pglisten.Hub{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	hub.Run(ctx)
	defer func() {
		recovered := recover()
		message, _ := recovered.(string)
		if !strings.Contains(message, "Hub.Run") {
			t.Fatalf("a second Run recovered %v, want a panic naming Hub.Run", recovered)
		}
	}()
	hub.Run(ctx)
}

// listenGate holds, once, the first LISTEN statement that names its channel, before pgx sends it:
// held receives once the statement is held, and the statement goes once the row closes release.
// It is the tracer of the connections gatedDial makes, so the row can act at the moment the hub
// waits on that LISTEN: Run's goroutine is inside the Exec, past the read of the registrations it
// LISTENs on.
type listenGate struct {
	statement string
	once      atomic.Bool
	held      chan struct{}
	release   chan struct{}
}

func newListenGate(channel string) *listenGate {
	return &listenGate{statement: "listen " + channel, held: make(chan struct{}, 1), release: make(chan struct{})}
}

// TraceQueryStart implements pgx.QueryTracer: it holds the first statement naming the gate's
// LISTEN, on the goroutine that sends it.
func (g *listenGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if containsStatement(data.SQL, g.statement) && g.once.CompareAndSwap(false, true) {
		g.held <- struct{}{}
		<-g.release
	}
	return ctx
}

// TraceQueryEnd implements pgx.QueryTracer.
func (*listenGate) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// containsStatement reports whether sql, a hub's LISTEN of one or more channels, holds statement
// as one of its statements, not as the start of a longer channel's name.
func containsStatement(sql, statement string) bool {
	for part := range strings.SplitSeq(sql, ";") {
		if strings.TrimSpace(part) == statement {
			return true
		}
	}
	return false
}

// gatedDial dials the test's database with gate as each connection's tracer, and records each
// connection's backend in dialer.
func gatedDial(dialer *hubDialer, gate *listenGate) func(context.Context) (*pgx.Conn, error) {
	return func(ctx context.Context) (*pgx.Conn, error) {
		config := dialer.database.Pool.Config().ConnConfig.Copy()
		config.Tracer = gate
		conn, err := pgx.ConnectConfig(ctx, config)
		if err == nil {
			dialer.mu.Lock()
			dialer.conns = append(dialer.conns, conn)
			dialer.mu.Unlock()
		}
		return conn, err
	}
}

// A wake registered while a connection stands is signalled only once its channel's LISTEN has
// been sent and answered: with that LISTEN held before pgx sends it (listenGate), the wake holds
// no signal, and once it goes the wake is signalled and a notification on the channel reaches it.
// The hub runs on a fake clock (onFake), so no deadline of the held statement ends it.
func TestALateWakeIsSignalledOnlyAfterItsListen(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	dialer := &hubDialer{database: database}
	gate := newListenGate("hub_test_late")
	hub := &pglisten.Hub{Owner: "test hub", Dial: gatedDial(dialer, gate)}
	onFake(hub)
	early := hub.Wake("hub_test_a")
	runHub(t, hub)
	testwait.Receive(t, "the early wake after the first LISTEN", early)

	late := hub.Wake("hub_test_late")
	testwait.Receive(t, "the late channel's LISTEN, held before it is sent", gate.held)
	wantNoSignal(t, late, "the late wake while its LISTEN is held")
	close(gate.release)
	testwait.Receive(t, "the late wake once its LISTEN stands", late)
	notifyChannel(t, database, "hub_test_late", "")
	testwait.Receive(t, "the late wake after a notification on its channel", late)
}

// A channel registered while a new connection's own LISTEN is in flight - after the dial read the
// registrations that LISTEN names - is LISTENed on that connection once the first LISTEN stands,
// and its wake is signalled then: the registration ends the connection's first wait, which takes
// it up in place.
func TestAChannelRegisteredDuringTheDialsListenIsListenedOnThatConnection(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	dialer := &hubDialer{database: database}
	gate := newListenGate("hub_test_a")
	hub := &pglisten.Hub{Owner: "test hub", Dial: gatedDial(dialer, gate)}
	onFake(hub)
	early := hub.Wake("hub_test_a")
	runHub(t, hub)
	testwait.Receive(t, "the first connection's LISTEN, held before it is sent", gate.held)

	mid := hub.Wake("hub_test_mid")
	close(gate.release)
	testwait.Receive(t, "the early wake after the first LISTEN", early)
	testwait.Receive(t, "the wake registered during the first LISTEN, once its own LISTEN stands", mid)
	notifyChannel(t, database, "hub_test_mid", "")
	testwait.Receive(t, "that wake after a notification on its channel", mid)
	dialer.mu.Lock()
	dialed := len(dialer.conns)
	dialer.mu.Unlock()
	if dialed != 1 {
		t.Fatalf("the hub dialed %d connections, want one", dialed)
	}
}

// A channel registered while a late registration's own LISTEN is in flight is taken up once that
// LISTEN stands, on the same connection: both wakes are signalled and both channels carry
// notifications.
func TestAChannelRegisteredDuringALateListenIsListenedAfterIt(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	dialer := &hubDialer{database: database}
	gate := newListenGate("hub_test_late")
	hub := &pglisten.Hub{Owner: "test hub", Dial: gatedDial(dialer, gate)}
	onFake(hub)
	early := hub.Wake("hub_test_a")
	runHub(t, hub)
	testwait.Receive(t, "the early wake after the first LISTEN", early)

	late := hub.Wake("hub_test_late")
	testwait.Receive(t, "the late channel's LISTEN, held before it is sent", gate.held)
	after := hub.Wake("hub_test_after")
	close(gate.release)
	testwait.Receive(t, "the late wake once its LISTEN stands", late)
	testwait.Receive(t, "the wake registered during the late LISTEN, once its own LISTEN stands", after)
	notifyChannel(t, database, "hub_test_after", "")
	testwait.Receive(t, "that wake after a notification on its channel", after)
}

// A late registration whose LISTEN fails, because the connection dies under it, is taken up by the
// next connection: the redial LISTENs on every channel registered, the failed one included, and
// signals its wake, and a notification on its channel reaches it there. The redial's backoff is on
// the hub's fake (onFake).
func TestALateChannelWhoseListenFailedIsListenedByTheRedial(t *testing.T) {
	t.Parallel()
	database := emptyStore(t)
	dialer := &hubDialer{database: database}
	gate := newListenGate("hub_test_late")
	hub := &pglisten.Hub{Owner: "test hub", Dial: gatedDial(dialer, gate)}
	fake := onFake(hub)
	early := hub.Wake("hub_test_a")
	runHub(t, hub)
	testwait.Receive(t, "the early wake after the first LISTEN", early)

	late := hub.Wake("hub_test_late")
	testwait.Receive(t, "the late channel's LISTEN, held before it is sent", gate.held)
	killed := dialer.lastPID(t)
	terminateBackend(t, database, killed)
	waitBackendGone(t, database, killed)
	close(gate.release)
	redialDue := fake.Now().Add(testBackoff)
	fake.AwaitArmedAt(t, "the backoff after the late LISTEN failed", redialDue)
	fake.Set(redialDue)
	testwait.Receive(t, "the late wake after the redial's LISTEN", late)
	if pid := dialer.lastPID(t); pid == killed {
		t.Fatalf("the hub listens on backend %d, the one that was killed", pid)
	}
	notifyChannel(t, database, "hub_test_late", "")
	testwait.Receive(t, "the late wake after a notification on the new connection", late)
}
