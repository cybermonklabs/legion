//go:build natslive

package router_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A router's read after a reconnect that has no answer decides nothing: the router reads again a
// retry interval later, and its run goes on. The router runs on a connection that reconnects
// through its proxy, and partition 0's owner on another. The proxy cuts the router's connection,
// and from then on loses the answer to each STREAM.INFO request of ENVOY_NOTIFICATIONS the router
// sends, as the first read after a possible writer hold makes (readAfterHold), until a second such
// request comes, past the storage connection's request wait. The router's run has not ended, and
// once the answers come back the owner copies a source stored then.
func TestARouterReadAfterAReconnectWithNoAnswerIsReadAgainAndTheRunGoesOn(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	w.startOwners(t, 1, w.config("owners"))
	conn, proxy := w.rig.ConnectFanout(t, 0, func(o *natsgo.Options) error { o.AllowReconnect = true; return nil }, natsgo.MaxReconnects(-1), natsgo.ReconnectWait(10*time.Millisecond))
	r, err := router.ActivateRouter(testnats.Context(t), conn, w.pinnedThrough(t, proxy, w.config("router")))
	if err != nil {
		t.Fatalf("acquire the router: %v", err)
	}
	t.Cleanup(r.Close)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	running := func(what string) {
		select {
		case err := <-done:
			done <- err
			t.Fatalf("the router's run ended with %v %s", err, what)
		default:
		}
	}
	sid := w.sessionIn(t, "ses_reconnect", 0)
	w.register(t, sid, ctxN(1), alpha)
	w.awaitMarker(t, sid, ctxN(1))

	lost := proxy.LoseAnswers(fanouttest.StreamInfo(bus.Stream), "", 1<<20, 0)
	reconnects := conn.Stats().Reconnects
	proxy.Cut()
	testwait.Until(t, "the router's connection to drop", func() (natsgo.Status, bool) {
		status := conn.Status()
		return status, status != natsgo.CONNECTED
	})
	proxy.Restore()
	testwait.Until(t, "the router's connection to reconnect and send two reads of "+bus.Stream+" that have no answer", func() (int, bool) {
		running("while its reads of " + bus.Stream + " had no answer")
		return lost.Requests(), conn.Stats().Reconnects > reconnects && lost.Requests() >= 2
	})
	lost.Stop()
	src := w.directMail(t, sid)
	testwait.Until(t, "partition 0 to copy the source stored once the answers came back", func() ([]uint64, bool) {
		running("after its reads of " + bus.Stream + " had no answer")
		got := w.copiedSources(t, sid, ctxN(1))
		return got, slices.Contains(got, src)
	})
}

// A router whose run ends with an error that stopped nothing stops its slot's owner
// (store.Owner.Abandon): it renews its liveness no more, so the key ages out and another replica
// takes the router within 15 s of the run's end. Router A's proxy answers its first copy step with
// a refusal at a higher term, which ends its run, and A is not closed, as a caller that leaves an
// ended run behind leaves it; partition 0's owner runs on another connection, and replica B's arm
// beside them.
func TestARouterWhoseRunEndsWithAnErrorStopsAndAnotherReplicaTakesTheRouter(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	w.startOwners(t, 1, w.config("owners"))
	conn, proxy := w.rig.ConnectFanout(t, 0)
	a, err := router.ActivateRouter(testnats.Context(t), conn, w.pinnedThrough(t, proxy, w.config("replica-a")))
	if err != nil {
		t.Fatalf("acquire the router as replica-a: %v", err)
	}
	t.Cleanup(a.Close)
	refusal, err := json.Marshal(router.Confirmation{Status: router.StatusRefused, Term: a.Term() + 1, Reason: "a refusal the proxy forged"})
	if err != nil {
		t.Fatal(err)
	}
	proxy.StaleAnswers(router.RouteSubject(0), `"step":"copy"`, 1, testnats.Answer{Data: refusal})
	done := make(chan error, 1)
	go func() { done <- a.Run(context.Background()) }()
	b, _ := w.startArm(t, 2, w.config("replica-b"))
	sid := w.sessionIn(t, "ses_refused", 0)
	w.register(t, sid, ctxN(1), alpha)

	err = testwait.Receive(t, "router A's run to end at the forged refusal", done)
	ended := time.Now()
	if err == nil {
		t.Fatal("router A's run ended with no error at the forged refusal")
	}
	t.Logf("router A's run ended with %v", err)
	taken := testwait.Holds(time.Until(ended.Add(15*time.Second)), 100*time.Millisecond, b.Routing)
	if !taken {
		t.Fatalf("replica B did not take the router within 15 s of A's run's end")
	}
	t.Logf("replica B took the router %v after A's run ended", time.Since(ended))
}
