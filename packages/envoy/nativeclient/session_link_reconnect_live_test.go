//go:build natslive

package nativeclient_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/nativeclient"
)

// A reconnect that a holder of the session's connection forces (nats.Conn.ForceReconnect, as
// natscred's keeper does at each token it renews), which nats.go makes with AllowReconnect off,
// ends the context's link as a lost connection does: the session closes the connection, dials a
// new one at its own reconnect period, and a live copy waits on the new connection until its new
// authenticated tail answer, then reaches the host once. Catches: a session that keeps the
// resumed connection, whose subscriptions missed every copy stored while it was away, and takes
// its frames with no new tail.
func TestAReconnectAHolderForcesEndsTheLinkBeforeAnyFrameIsTaken(t *testing.T) {
	t.Parallel()
	const reconnect = 20 * time.Minute
	r := newLiveRig(t, true)
	r.position()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	tap := newWireTap()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.ReconnectPeriod = reconnect
	})
	r.awaitView(s, "the initial authenticated tail and read", func(v nativeclient.ContextView) bool {
		return v.Held != "" && !v.Reading
	})
	r.readsEnded()
	first := r.conns.all()[0]
	before := r.clock.Now()
	if err := first.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the session closing the connection a holder forced to reconnect", func() (struct{}, bool) {
		return struct{}{}, first.IsClosed()
	})
	r.view(s, "the session observing the lost connection", func(v nativeclient.ContextView) bool { return !v.Subscribed })
	r.clock.AwaitArmedWhere(t, "the session's reconnect deadline", func(armed []time.Time) bool {
		return slices.ContainsFunc(armed, func(at time.Time) bool {
			return !at.Before(before.Add(reconnect)) && !at.After(r.clock.Now().Add(reconnect))
		})
	})
	due := armedWithin(t, r.clock, "the reconnect deadline", before.Add(reconnect), r.clock.Now().Add(reconnect))
	tail := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)
	held := proxy.Withhold(tail, "")
	defer held.Release()
	r.advanceTo(due)
	testwait.Receive(t, "the new connection's tail request", held.Held())
	live, _, _ := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	seq := r.store(1)
	v := r.view(s, "the live copy waiting for the authenticated tail", func(v nativeclient.ContextView) bool {
		return slices.Equal(v.Live, []uint64{seq})
	})
	if v.Held != "" || len(r.host.calls.all()) != 0 {
		t.Fatalf("the live copy passed before the new tail answer: view=%+v calls=%v", v, shown(r.host.calls.all()))
	}
	held.Release()
	if got := r.copies(1); !slices.Equal(got, []uint64{seq}) {
		t.Fatalf("the host received copies %v, want %d once after the authenticated tail", got, seq)
	}
	r.flushed(s)
	if conns, tails := len(r.conns.all()), len(sentOn(tap.carried.all(), tail)); conns != 2 || tails != 2 {
		t.Fatalf("the session opened %d connections and sent %d tails, want two of each", conns, tails)
	}
}
