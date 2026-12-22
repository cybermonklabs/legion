//go:build odatrace

package forcedorder_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/forcedorder"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lateBy is how long each row holds its fact once its clock starts (releaseLate): past 30 s, so a
// helper that gives up at a fixed 30 s fails the row.
const lateBy = 31 * time.Second

// releaseLate lets every hold go lateBy after from closes, on a goroutine of its own. A cleanup
// stops the release and waits for it to end, and a release that ends, stopped or not, lets every
// hold go, so a row that fails early leaves none held.
func releaseLate(t *testing.T, from <-chan struct{}, holds ...*testnats.Hold) {
	t.Helper()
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
		select {
		case <-from:
		case <-ctx.Done():
			return
		}
		select {
		case <-time.After(lateBy):
		case <-ctx.Done():
		}
	}()
}

// fromTheCall is a channel already closed, so releaseLate times the release from its own call,
// which the row makes just before it calls the helper. The floor row takes it: its helper reads
// o.dat from the disk, which no hook sees.
func fromTheCall() <-chan struct{} {
	called := make(chan struct{})
	close(called)
	return called
}

// atFirstRequest answers a channel closed when a hooked server takes the first JetStream API
// request on subject (testnats.APIWorker) that comes after every event reported so far. A hold
// armed there and released at once parks nothing: the hook marks it reached at that request and
// closes the channel then (testnats.SetOnReached). A helper that sends no such request leaves the
// hold armed and never reached, which fails the row.
func atFirstRequest(hooks *testnats.Hooks, subject string) <-chan struct{} {
	sent := make(chan struct{})
	first := hooks.Hold(testnats.APIWorker, testnats.Subject(subject), testnats.After(hooks.Mark()))
	testnats.SetOnReached(first, func() { close(sent) })
	first.Release()
	return sent
}

// atFirstMiss answers a channel closed at the first read of the recorded store.loaded events that
// selects late's store of consumer on stream and finds none (testnats.SetOnRead): the first read by
// Stores, called next, of a store late has not loaded. A read selects late's store when every one
// of its matches accepts a store.loaded event of consumer under late's store directory, and some
// match refuses the same event under each other member's, whatever the matches are called. The
// hooks see a read through Hooks.Events and each poll of Hooks.Await. A Stores that read the events
// some other way would never start the release, and would fail at the shared wait's give-up,
// naming its wait.
func atFirstMiss(servers *forcedorder.Servers, late *testnats.Server, stream, consumer string) <-chan struct{} {
	storeOn := func(srv *testnats.Server) testnats.Event {
		return testnats.Event{Point: "store.loaded", Consumer: consumer, Store: filepath.Join(srv.StoreDir(), "jetstream", "$G", "streams", stream)}
	}
	lateStore := storeOn(late)
	var others []testnats.Event
	for _, srv := range servers.Servers {
		if srv != late {
			others = append(others, storeOn(srv))
		}
	}
	missed := make(chan struct{})
	var once sync.Once
	testnats.SetOnRead(servers.Hooks, func(point testnats.Point, match []testnats.Match, found int) {
		if point != lateStore.Point || found != 0 || !acceptAll(match, lateStore) {
			return
		}
		for _, other := range others {
			if acceptAll(match, other) {
				return
			}
		}
		once.Do(func() { close(missed) })
	})
	return missed
}

// acceptAll reports whether every match accepts e.
func acceptAll(match []testnats.Match, e testnats.Event) bool {
	for _, m := range match {
		if !m.Accepts(e) {
			return false
		}
	}
	return true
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
// assignment (testnats.MetaApply), and lets them go lateBy after a member takes the first read of
// the consumer's info that Hosts sends.
//
//nolint:paralleltest // it installs the server's forced-order hook (see the Stores row below).
func TestForcedOrderHostsWaitsForAReplicaGroupThatFormsLate(t *testing.T) {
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
	// nats.go's AddConsumer reads the consumer's info before it creates it, and every member takes
	// its own copy of that read. Once each member has, the next read of the info a member takes is
	// the first one Hosts sends.
	info := "$JS.API.CONSUMER.INFO." + stream + "." + consumer
	for _, srv := range servers.Servers {
		t.Logf("the create's read of the info: %s", servers.Hooks.Await(t, testnats.APIWorker, testnats.OnServer(srv), testnats.Subject(info)))
	}
	releaseLate(t, atFirstRequest(servers.Hooks, info), holds...)
	if hosts := servers.Hosts(t, conn, stream, consumer); len(hosts) != 3 {
		t.Fatalf("Hosts answered %d hosts of %s, want 3", len(hosts), consumer)
	}
	if err := testwait.Receive(t, "the create of "+consumer+" once every member applied it", created); err != nil {
		t.Fatalf("create %s: %v", consumer, err)
	}
}

// On one copy, forcedorder.AwaitStoredFloor returns when the consumer's o.dat comes to hold the
// ack floor more than 30 s after it begins to wait. The row holds the state write that carries the
// floor at its I/O (testnats.WritePreIO), and lets it go lateBy after it calls AwaitStoredFloor.
//
//nolint:paralleltest // it installs the server's forced-order hook (see the Stores row below).
func TestForcedOrderAwaitStoredFloorWaitsForAWriteThatLandsLate(t *testing.T) {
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
	// AwaitStoredFloor reads o.dat from the disk (forcedorder.StoredState), and on one copy its
	// Hosts sends no request, so no hook sees its reads.
	releaseLate(t, fromTheCall(), hold)
	servers.AwaitStoredFloor(t, conn, stream, consumer, 2)
	if state := forcedorder.StoredState(t, store.Server, stream, consumer); state == nil || state.AckFloor.Stream != 2 {
		t.Fatalf("AwaitStoredFloor returned, but %s's o.dat holds %+v, not ack floor 2", consumer, state)
	}
}

// On R3, forcedorder.Stores answers a store on every host of a consumer when one follower loads its
// store only after Stores begins to wait for it. The row holds one member that does not lead the
// meta group before it applies the consumer's assignment (testnats.MetaApply), so that member has
// loaded no store of the consumer when the other two answer the create, and lets it go lateBy
// after Stores's first read of that member's store finds none.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderStoresWaitsForAFollowerThatLoadsItsStoreLate(t *testing.T) {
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
	// The clock starts at Stores's first read that misses the late member's store, not at the call:
	// Stores calls Hosts first, which sends its read again while no member answers it, for as long
	// as that takes. The row's own reads above come before the seam is set.
	releaseLate(t, atFirstMiss(servers, late, stream, consumer), hold)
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
