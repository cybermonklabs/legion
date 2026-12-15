package pglisten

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
func (p *hubProbe) hub(dial func(context.Context) (*pgx.Conn, error)) *Hub {
	hub := &Hub{Owner: "pglisten hub test", Dial: func(ctx context.Context) (*pgx.Conn, error) {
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
func onFake(hub *Hub) *clocktest.Fake {
	fake := clocktest.New(fakeStart)
	hub.Clock = fake
	hub.backoff = func(int) time.Duration { return testBackoff }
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
func runHub(t *testing.T, hub *Hub) (stop func()) {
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
	hub := &Hub{Owner: "test hub", Dial: dialer.dial}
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
	hub := &Hub{Owner: "test hub", Dial: dialer.dial}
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
	// before the backoff ends. A hub that redialed without one has dialed again before it arms any
	// timer (its LISTEN's deadline is the first), so the count read here shows it.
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

// A hub one of whose subscribers registered OnProven reports to it each round trip its connection
// proves - the LISTEN, each ping, each notification - and pings that connection once it has been
// quiet for the shortest within any registration asked for, well short of the listener's own
// DefaultListenIdle; a registration asking for longer shortens nothing. The hub runs on a fake
// (onFake), so its idle wait is a timer on the fake: seen armed within after the LISTEN's round
// trip, it is the read that the hub kept the quiet asked for, and once the row moves the fake
// there the ping's answer is the next round trip reported, at the moment the fake stands. The
// idle wait armed within after that ping says the hub kept the connection, and a notification
// is one more round trip reported.
//
// Controls, each a scratch change that fails the test:
//   - make OnProven keep no within (drop its last if): the idle wait is armed DefaultListenIdle
//     after the LISTEN, and "the idle wait within after the LISTEN" fails;
//   - make it keep the last within registered rather than the shortest: the idle wait is armed a
//     minute after the LISTEN, and the same line fails;
//   - drop `OnProven: h.onProven` from the Listener Run builds: "the round trip of the LISTEN"
//     fails.
func TestAHubPingsAsOftenAsItsOnProvenRegistrationsAsk(t *testing.T) {
	t.Parallel()
	const within = 2 * time.Second
	database := emptyStore(t)
	probe := newHubProbe()
	hub := probe.hub(database.Pool.Listener)
	fake := onFake(hub)
	proofs := make(chan time.Time, 16)
	hub.OnProven(within, func(at time.Time) { proofs <- at })
	hub.OnProven(time.Minute, func(time.Time) {})
	hub.Handle("hub_test_a", func(string) {})
	runHub(t, hub)

	listened := testwait.Receive(t, "the round trip of the LISTEN", proofs)
	testwait.Receive(t, "the first LISTEN", probe.connected)
	idleDue := listened.Add(within)
	fake.AwaitArmedAt(t, "the idle wait within after the LISTEN", idleDue)
	fake.Set(idleDue)
	if pinged := testwait.Receive(t, "the round trip of the ping", proofs); !pinged.Equal(idleDue) {
		t.Errorf("the ping's round trip is reported at %s, want %s, where the fake stood", pinged, idleDue)
	}
	fake.AwaitArmedAt(t, "the idle wait within after the ping", idleDue.Add(within))
	notifyChannel(t, database, "hub_test_a", "")
	if notified := testwait.Receive(t, "the round trip of the notification", proofs); !notified.Equal(idleDue) {
		t.Errorf("the notification's round trip is reported at %s, want %s, where the fake stood", notified, idleDue)
	}
}

// Registration is closed once Run starts: a channel registered late would never be listened on,
// so it panics rather than drop that channel's notifications without a word. Run twice panics too.
func TestARegistrationAfterRunStartsPanics(t *testing.T) {
	t.Parallel()
	dialed := make(chan struct{}, 1)
	hub := &Hub{Dial: func(ctx context.Context) (*pgx.Conn, error) {
		select {
		case dialed <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	hub.Handle("hub_test_a", func(string) {})
	runHub(t, hub)
	testwait.Receive(t, "the hub's first dial", dialed)

	for name, register := range map[string]func(){
		"Handle":         func() { hub.Handle("hub_test_b", func(string) {}) },
		"Wake":           func() { hub.Wake("hub_test_b") },
		"OnConnected":    func() { hub.OnConnected(func() {}) },
		"OnDisconnected": func() { hub.OnDisconnected(func() {}) },
		"OnProven":       func() { hub.OnProven(0, func(time.Time) {}) },
		"Run":            func() { hub.Run(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				recovered := recover()
				message, _ := recovered.(string)
				if !strings.Contains(message, "Hub."+name) {
					t.Fatalf("%s after Run started recovered %v, want a panic naming Hub.%s", name, recovered, name)
				}
			}()
			register()
		})
	}
}

// Registration is closed once Run has started, for a hub that registered no channel too: it opens
// nothing and waits for its context, and a channel added after that would be missing from a LISTEN
// statement no later Run sends.
func TestAHubRefusesRegistrationAfterRun(t *testing.T) {
	t.Parallel()
	hub := &Hub{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	hub.Run(ctx) // no channels: opens nothing, returns when ctx ends
	for name, register := range map[string]func(){
		"Wake":        func() { hub.Wake("hub_test_a") },
		"OnConnected": func() { hub.OnConnected(func() {}) },
		"Run":         func() { hub.Run(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("%s after Run did not panic", name)
				}
			}()
			register()
		})
	}
}
