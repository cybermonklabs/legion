package pglisten

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type hubProbe struct {
	connected chan struct{}
	dials     atomic.Int32
}

func newHubProbe() *hubProbe {
	return &hubProbe{connected: make(chan struct{}, 16)}
}

func (p *hubProbe) hub(dial func(context.Context) (*pgx.Conn, error)) *Hub {
	hub := &Hub{Owner: "pglisten hub test", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		conn, err := dial(ctx)
		if err == nil {
			p.dials.Add(1)
		}
		return conn, err
	}}
	hub.OnConnected(func() { p.connected <- struct{}{} })
	return hub
}

func onFake(hub *Hub) *clocktest.Fake {
	fake := clocktest.New(fakeStart)
	hub.Clock = fake
	hub.backoff = func(int) time.Duration { return testBackoff }
	return fake
}

type hubDialer struct {
	database *testDatabase
	mu       sync.Mutex
	conns    []*pgx.Conn
}

func (d *hubDialer) dial(ctx context.Context) (*pgx.Conn, error) {
	conn, err := d.database.Listener(ctx)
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

func runHub(t *testing.T, hub *Hub) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "Run's return after its context ended", done)
	})
}

func counting() (func(), chan struct{}) {
	ran := make(chan struct{}, 16)
	return func() {
		select {
		case ran <- struct{}{}:
		default:
		}
	}, ran
}

func wantNoSignal[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("%s: got %v, want nothing", what, v)
	default:
	}
}

func TestTheHubDeliversEachChannelToEveryHandlerAndWakeRegisteredOnIt(t *testing.T) {
	t.Parallel()
	database := emptyDatabase(t)
	probe := newHubProbe()
	hub := probe.hub(database.Listener)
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
	if dialed := probe.dials.Load(); dialed != 1 {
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

func TestAHubSignalsEveryWakeAgainAfterAReconnect(t *testing.T) {
	t.Parallel()
	database := emptyDatabase(t)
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

func TestAWakeNobodyReadsFoldsItsSignalsAndBlocksNothing(t *testing.T) {
	t.Parallel()
	database := emptyDatabase(t)
	probe := newHubProbe()
	hub := probe.hub(database.Listener)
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

func TestSignalReachesEveryRegistrationOfItsChannelWithNoConnection(t *testing.T) {
	t.Parallel()
	hub := &Hub{}
	first, second, other := hub.Wake("hub_test_a"), hub.Wake("hub_test_a"), hub.Wake("hub_test_b")
	heard := make(chan string, 4)
	hub.Handle("hub_test_a", func(payload string) { heard <- payload })

	hub.Signal("hub_test_a")
	testwait.Receive(t, "the first wake of hub_test_a", first)
	testwait.Receive(t, "the second wake of hub_test_a", second)
	if got := testwait.Receive(t, "the handler of hub_test_a", heard); got != "" {
		t.Fatalf("the handler heard %q, want the empty payload", got)
	}
	wantNoSignal(t, other, "the wake of hub_test_b")
}

func TestANotificationOnASignalOnlyChannelReachesNobody(t *testing.T) {
	t.Parallel()
	database := emptyDatabase(t)
	probe := newHubProbe()
	hub := probe.hub(database.Listener)
	before := hub.Wake("hub_test_a")
	hub.SignalOnly("hub_test_a")
	after := hub.Wake("hub_test_a")
	heard, marker := make(chan string, 4), make(chan string, 1)
	hub.Handle("hub_test_a", func(payload string) { heard <- payload })
	hub.Handle("hub_test_marker", func(payload string) { marker <- payload })
	runHub(t, hub)
	testwait.Receive(t, "the first LISTEN", probe.connected)
	testwait.Receive(t, "the wake registered before SignalOnly, after the first LISTEN", before)
	testwait.Receive(t, "the wake registered after it, after the first LISTEN", after)

	notifyChannel(t, database, "hub_test_a", "notified")
	notifyChannel(t, database, "hub_test_marker", "after a")
	testwait.Receive(t, "the marker after the notification on a", marker)
	wantNoSignal(t, before, "the wake registered before SignalOnly, after a notification")
	wantNoSignal(t, after, "the wake registered after SignalOnly, after a notification")
	wantNoSignal(t, heard, "the handler after a notification")

	hub.Signal("hub_test_a")
	testwait.Receive(t, "the wake registered before SignalOnly, after a signal", before)
	testwait.Receive(t, "the wake registered after it, after a signal", after)
	testwait.Receive(t, "the handler after a signal", heard)
}

func TestAPayloadPassedOnFromASignalOnlyChannelRunsItsCallbackAlone(t *testing.T) {
	t.Parallel()
	database := emptyDatabase(t)
	probe := newHubProbe()
	hub := probe.hub(database.Listener)
	wake := hub.Wake("hub_test_a")
	hub.SignalOnly("hub_test_a")
	passed, ran := counting()
	hub.OnPayload("hub_test_a", "passed", passed)
	heard, marker := make(chan string, 4), make(chan string, 1)
	hub.Handle("hub_test_a", func(payload string) { heard <- payload })
	hub.Handle("hub_test_marker", func(payload string) { marker <- payload })
	runHub(t, hub)
	testwait.Receive(t, "the first LISTEN", probe.connected)
	testwait.Receive(t, "the wake, after the first LISTEN", wake)
	wantNoSignal(t, ran, "the callback after the first LISTEN")

	notifyChannel(t, database, "hub_test_a", "other")
	notifyChannel(t, database, "hub_test_marker", "after other")
	testwait.Receive(t, "the marker after another payload on a", marker)
	wantNoSignal(t, ran, "the callback after another payload on a")
	wantNoSignal(t, wake, "the wake after another payload on a")
	wantNoSignal(t, heard, "the handler after another payload on a")

	notifyChannel(t, database, "hub_test_a", "passed")
	testwait.Receive(t, "the callback after its payload", ran)
	notifyChannel(t, database, "hub_test_marker", "after passed")
	testwait.Receive(t, "the marker after the payload passed on", marker)
	wantNoSignal(t, wake, "the wake after the payload passed on")
	wantNoSignal(t, heard, "the handler after the payload passed on")

	hub.Signal("hub_test_a")
	testwait.Receive(t, "the wake after a signal", wake)
	testwait.Receive(t, "the handler after a signal", heard)
	wantNoSignal(t, ran, "the callback after a signal")
}
