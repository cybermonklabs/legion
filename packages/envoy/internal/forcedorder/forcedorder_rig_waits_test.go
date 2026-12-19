//go:build odatrace

package forcedorder_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/forcedorder"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lateBy is how long the Hosts and AwaitStoredFloor rows hold their fact once the helper waits for
// it: past 30 s, so a helper that gives up at a fixed 30 s fails these rows.
const lateBy = 31 * time.Second

// releaseWhileWaiting lets holds go after once the test's goroutine has been seen waiting inside the
// forcedorder helper whose frame is in, and not inside the one whose frame is out, through the
// shared wait: testwait's Until (poll), or its Holds and HoldsOnChange, through which testnats's
// own waits still go. With parked, the goroutine must be seen parked in one of those waits between
// two reads of the helper's fact (parkedInPoll), which it reaches only after a read that did not
// find it. Without it, one of those waits need only be on the stack, for a row that holds its fact
// for after once the helper waits, past a fixed give-up. One sighting is enough: it proves what the
// row needs, and the release then waits out after on the clock alone. The sampler looks every
// 500 ms until the give-up, and a helper that waits through the shared wait spends all but its
// reads parked in it, so it is seen. A helper that waits outside the shared wait is never seen, so
// it is never let go and fails on its own. A cleanup stops the release and waits for it to end, and
// a release that ends lets every hold go.
func releaseWhileWaiting(t *testing.T, in, out string, parked bool, after time.Duration, holds ...*testnats.Hold) {
	t.Helper()
	header := fmt.Sprintf("goroutine %d [", goroutinetest.ID())
	waiting := func() bool {
		for _, trace := range goroutinetest.Traces() {
			if strings.HasPrefix(trace, header) {
				inWait := inSharedWait(trace)
				if parked {
					inWait = parkedInPoll(trace)
				}
				return inWait && strings.Contains(trace, in) && (out == "" || !strings.Contains(trace, out))
			}
		}
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-done
	})
	go func() {
		defer close(done)
		defer func() {
			for _, hold := range holds {
				hold.Release()
			}
		}()
		var since time.Time
		for {
			if since.IsZero() && waiting() {
				since = time.Now()
			}
			if !since.IsZero() && time.Since(since) >= after {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
}

// sharedWaits are the frames of testwait's waits: Until's poll, and the waitUntil that Holds runs
// and HoldsOnChange.
var sharedWaits = []string{
	"github.com/sjawhar/envoy/internal/testwait.poll(",
	"github.com/sjawhar/envoy/internal/testwait.waitUntil(",
	"github.com/sjawhar/envoy/internal/testwait.HoldsOnChange(",
}

// inSharedWait reports whether trace's goroutine is inside one of testwait's waits.
func inSharedWait(trace string) bool {
	for _, wait := range sharedWaits {
		if strings.Contains(trace, wait) {
			return true
		}
	}
	return false
}

// parkedInPoll reports whether trace's goroutine is parked in the shared wait between two reads of
// its fact, at one of the three points testwait parks only after its read reported the fact
// missing: asleep in time.Sleep called from Until's asked or from waitUntil, or in HoldsOnChange's
// select. Frames inside the runtime are skipped.
func parkedInPoll(trace string) bool {
	lines := strings.Split(trace, "\n")
	var frames []string
	for _, line := range lines[1:] {
		if line != "" && !strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "runtime.") {
			frames = append(frames, line)
		}
	}
	switch {
	case strings.Contains(lines[0], " [sleep"):
		return len(frames) >= 2 && strings.HasPrefix(frames[0], "time.Sleep(") &&
			(strings.HasPrefix(frames[1], "github.com/sjawhar/envoy/internal/testwait.asked(") ||
				strings.HasPrefix(frames[1], "github.com/sjawhar/envoy/internal/testwait.waitUntil("))
	case strings.Contains(lines[0], " [select"):
		return len(frames) >= 1 && strings.HasPrefix(frames[0], "github.com/sjawhar/envoy/internal/testwait.HoldsOnChange(")
	}
	return false
}

// createConsumer creates consumer on stream through js on a goroutine of its own, and answers its
// error. A cleanup closes conn, which ends a create still waiting, and waits for the goroutine to end.
func createConsumer(t *testing.T, conn *natsgo.Conn, js natsgo.JetStreamContext, stream, consumer string) <-chan error {
	t.Helper()
	created := make(chan error, 1)
	done := make(chan struct{})
	t.Cleanup(func() {
		conn.Close()
		<-done
	})
	go func() {
		defer close(done)
		_, err := js.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: consumer, AckPolicy: natsgo.AckExplicitPolicy})
		created <- err
	}()
	return created
}

// On R3, forcedorder.Hosts answers a consumer's three hosts when its replica group forms more than
// 30 s after Hosts begins to wait. The row holds every member before it applies the consumer's
// assignment (testnats.MetaApply).
func TestForcedOrderHostsWaitsForAReplicaGroupThatFormsLate(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (see the Stores row below).
	const stream, consumer = "HOSTS", "formed"
	servers := forcedorder.Start(t, forcedorder.Topologies[2])
	conn := testnats.Connect(t, servers.URL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"hosts.>"}, Replicas: 3}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	holds := make([]*testnats.Hold, len(servers.Servers))
	for i, srv := range servers.Servers {
		holds[i] = servers.Hooks.Hold(testnats.MetaApply, testnats.OnServer(srv), testnats.Stream(stream), testnats.Consumer(consumer))
	}
	created := createConsumer(t, conn, js, stream, consumer)
	for _, hold := range holds {
		t.Logf("held %s", hold.Reached(t))
	}
	// Hosts's read of the consumer's info is answered "consumer not found" after the server's
	// half-second delay while every member is held, so its goroutine spends most of each pass in a
	// read and is rarely asleep between two. The row needs only Hosts's poll on the stack: it holds
	// every member for lateBy once Hosts waits, so a helper that gives up at a fixed 30 s fails it.
	releaseWhileWaiting(t, "forcedorder.(*Servers).Hosts(", "", false, lateBy, holds...)
	if hosts := servers.Hosts(t, conn, stream, consumer); len(hosts) != 3 {
		t.Fatalf("Hosts answered %d hosts of %s, want 3", len(hosts), consumer)
	}
	if err := testwait.Receive(t, "the create of "+consumer+" once every member applied it", created); err != nil {
		t.Fatalf("create %s: %v", consumer, err)
	}
}

// On one copy, forcedorder.AwaitStoredFloor returns when the consumer's o.dat comes to hold the
// ack floor more than 30 s after it begins to wait. The row holds the state write that carries the
// floor at its I/O (testnats.WritePreIO).
func TestForcedOrderAwaitStoredFloorWaitsForAWriteThatLandsLate(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (see the Stores row below).
	const stream, consumer = "FLOOR", "floor"
	servers := forcedorder.Start(t, forcedorder.Topologies[0])
	conn := testnats.Connect(t, servers.URL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"floor.>"}}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	for i := range 2 {
		if _, err := js.Publish("floor.m", []byte{byte(i)}); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
	}
	if _, err := js.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: consumer, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatalf("create %s: %v", consumer, err)
	}
	store := servers.Stores(t, conn, stream, consumer)[0]
	hold := servers.Hooks.Hold(testnats.WritePreIO, testnats.OnServer(store.Server), testnats.Consumer(consumer),
		testnats.Where("the write of ack floor 2", func(e testnats.Event) bool { return e.State != nil && e.State.AckFloor.Stream == 2 }))
	sub, err := js.PullSubscribe("floor.m", consumer, natsgo.Bind(stream, consumer))
	if err != nil {
		t.Fatalf("bind %s: %v", consumer, err)
	}
	msgs, err := sub.Fetch(2, natsgo.Context(testwait.Context(t)))
	if err != nil || len(msgs) != 2 {
		t.Fatalf("fetch 2 of %s: %d messages, %v", consumer, len(msgs), err)
	}
	for _, msg := range msgs {
		if err := msg.AckSync(natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("ack: %v", err)
		}
	}
	t.Logf("held %s", hold.Reached(t))
	releaseWhileWaiting(t, "forcedorder.(*Servers).AwaitStoredFloor(", "forcedorder.(*Servers).Hosts(", true, lateBy, hold)
	servers.AwaitStoredFloor(t, conn, stream, consumer, 2)
	if state := forcedorder.StoredState(t, store.Server, stream, consumer); state == nil || state.AckFloor.Stream != 2 {
		t.Fatalf("AwaitStoredFloor returned, but %s's o.dat holds %+v, not ack floor 2", consumer, state)
	}
}

// On R3, forcedorder.Stores answers a store on every host of a consumer when one follower loads its
// store only after Stores begins to wait for it. The row holds one member that does not lead the
// meta group before it applies the consumer's assignment (testnats.MetaApply), so that member has
// loaded no store of the consumer when the other two answer the create.
func TestForcedOrderStoresWaitsForAFollowerThatLoadsItsStoreLate(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start), a process-wide CompareAndSwap that refuses a second test hooking the
	// server at once.
	const stream, consumer = "STORES", "late"
	servers := forcedorder.Start(t, forcedorder.Topologies[2])
	conn := testnats.Connect(t, servers.URL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"stores.>"}, Replicas: 3}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	leader := testwait.Until(t, "a member to lead the meta group", func() (int, bool) {
		i := servers.Cluster.MetaLeader()
		return i, i >= 0
	})
	late := servers.Servers[(leader+1)%len(servers.Servers)]
	hold := servers.Hooks.Hold(testnats.MetaApply, testnats.OnServer(late), testnats.Stream(stream), testnats.Consumer(consumer))
	created := createConsumer(t, conn, js, stream, consumer)
	t.Logf("held %s", hold.Reached(t))
	if err := testwait.Receive(t, "the create of "+consumer+" while one member is held before it applies it", created); err != nil {
		t.Fatalf("create %s: %v", consumer, err)
	}
	for _, srv := range servers.Servers {
		if srv != late {
			servers.Hooks.Await(t, testnats.Point("store.loaded"), testnats.OnServer(srv), testnats.Consumer(consumer))
		}
	}
	if events := servers.Hooks.Events(testnats.Point("store.loaded"), testnats.OnServer(late), testnats.Consumer(consumer)); len(events) != 0 {
		t.Fatalf("the held member %q loaded its store of %s before it applied the assignment: %s", late.Name(), consumer, events[0])
	}
	releaseWhileWaiting(t, "forcedorder.(*Servers).Stores(", "forcedorder.(*Servers).Hosts(", true, 0, hold)
	stores := servers.Stores(t, conn, stream, consumer)
	if len(stores) != 3 {
		t.Fatalf("Stores answered %d stores of %s, want 3: %+v", len(stores), consumer, stores)
	}
	// Stores must answer the late member's own store: the generation of a store.loaded event that
	// member has already reported, read once now, after Stores returned.
	loaded := servers.Hooks.Events(testnats.Point("store.loaded"), testnats.OnServer(late), testnats.Consumer(consumer))
	if len(loaded) == 0 {
		t.Fatalf("Stores returned, but the late member %q has reported no store of %s: %+v", late.Name(), consumer, stores)
	}
	for _, store := range stores {
		if store.Server == late {
			if store.Gen != loaded[len(loaded)-1].Gen {
				t.Fatalf("Stores answered store %d of %s on the late member %q, which reported store %d", store.Gen, consumer, late.Name(), loaded[len(loaded)-1].Gen)
			}
			return
		}
	}
	t.Fatalf("Stores answered no store of %s on the late member %q: %+v", consumer, late.Name(), stores)
}
