//go:build natslive

package markcheck

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMarksVLongStop9TransparentFirstAcquisitionObservation(t *testing.T) {
	r := StartRig(t, RigOptions{})
	seed := r.StartFanout(t, 0, r.FanoutOptions("fanout-observation-stopped"))
	r.AwaitMarksOn(t, seed)
	seed.Stop(t)
	receipts := newLongStopNinthReceipts(t, r, 0)
	captured := false
	defer func() {
		if !captured {
			receipts.capture(t)
		}
	}()
	listing := newVcopyHold(t)
	defer listing.Release()
	opts := r.FanoutOptions("fanout-observation-first")
	opts.AuthorityPassEvery, opts.FenceRefreshEvery = time.Hour, time.Hour
	opts.LagReadHooks.BeforeMarkcopyListing = listing.wait
	f := r.StartFanout(t, 0, opts, func(*testnats.Proxy) {
		receipts.baseline(t, r, 0, "stopped; ordinary storage connected, before KeepPinned and service.Run start the actual first acquisition")
	})
	listing.await(t, "the transparent first acquisition's reconcile listing")
	receipts.noteFirstAcquisition(t, r, f)
	if receipts.first == nil {
		t.Fatal("the transparent short observation did not prove its actual first acquisition")
	}
	if len(receipts.first.WitnessAttempts) != 1 {
		t.Fatal("the first acquisition did not retain its sole exact witness pair")
	}
	firstWitness := receipts.first.WitnessAttempts[0]
	trace := receipts.traces[0]
	var ordinaryID, pinnedID int
	for _, connection := range trace.Connections() {
		switch connection.Name {
		case f.conn.Opts.Name:
			ordinaryID = connection.Connection
		case f.pinned.Client().Connection().Opts.Name:
			pinnedID = connection.Connection
		}
	}
	if ordinaryID != receipts.first.Active.Connection || pinnedID == 0 || pinnedID == ordinaryID {
		t.Fatalf("actual acquisition is not on the distinct ordinary/pinned pair: evidence=%+v connections=%+v", receipts.first, trace.Connections())
	}
	ctx := testnats.Context(t)
	requireRelayInfo := func(trace *fanouttest.SocketTrace, connectionID, from int, label string) {
		t.Helper()
		for _, request := range trace.Exchanges() {
			if request.Connection == connectionID && request.Wrote >= from && request.Subject == "$JS.API.STREAM.INFO.KV_"+native.FanoutBucket {
				if _, err := fanouttest.PairedReply(request); err == nil {
					return
				}
			}
		}
		t.Fatalf("no completed paired state read observed on %s relay connection %d at or after mark %d", label, connectionID, from)
	}
	pinnedReadMark := trace.Mark()
	if _, err := f.pinned.Client().StreamStatus(ctx, "KV_"+native.FanoutBucket, ""); err != nil {
		t.Fatalf("read the state identity on the actual pinned connection: %v", err)
	}
	requireRelayInfo(trace, pinnedID, pinnedReadMark, "first pinned")
	listing.Release()
	r.AwaitMarksOn(t, f)
	f.Stop(t)
	f.pinned.Close()
	receipts.cutoff(t, time.Now())
	marks := receipts.traceMarks()
	origins, _ := receipts.origins(t, marks)
	testwait.Until(t, "the short observation's accepted checkpoint raw deliveries", func() (int, bool) {
		writes, err := receipts.raw.Seen()
		if err != nil {
			t.Fatal(err)
		}
		census, err := fanouttest.ReconcileRawCheckpoints(writes, receipts.stopped, origins)
		if err != nil {
			t.Fatal(err)
		}
		for _, missing := range census.Missing {
			if missing.Kind != "first-acquisition-preactivation-witness" || missing.StreamSequence != firstWitness.WitnessSequence-1 {
				return len(census.Observed), false
			}
		}
		return len(census.Observed), len(origins) > 2
	})
	if writes := receipts.checkpoints(t); len(writes) == 0 {
		t.Fatal("no real post-activation checkpoint remained checked")
	}
	receipts.capture(t)
	captured = true
	r.storageTarget = nil

	var lifecycle *fanouttest.SocketTrace
	conn, proxy := r.DialStorage(t, 0, func(target string) string {
		endpoint, trace := fanouttest.RelaySocketTrace(t, target)
		lifecycle = trace
		return endpoint
	})
	pinned := r.KeepPinned(t, proxy.URL())
	defer pinned.Close()
	if conn.Opts.PingInterval != time.Second || conn.Opts.MaxPingsOut != 2 || !strings.HasSuffix(fmt.Sprintf("%T", conn.Opts.CustomDialer), ".severableDialer") {
		t.Fatal("ordinary DialStorage lost its silent-cut or severable dial settings")
	}
	relayClients := func() (ordinaryID, pinnedID, lastID int) {
		t.Helper()
		current := pinned.Client()
		if current == nil || conn.Opts.Name == "" || current.Connection().Opts.Name == "" || current.Connection().Opts.Name == conn.Opts.Name {
			t.Fatal("ordinary and pinned lifetimes have no distinct connection names")
		}
		connections := lifecycle.Connections()
		for _, connection := range connections {
			lastID = max(lastID, connection.Connection)
			switch connection.Name {
			case conn.Opts.Name:
				ordinaryID = max(ordinaryID, connection.Connection)
			case current.Connection().Opts.Name:
				pinnedID = max(pinnedID, connection.Connection)
			}
		}
		if ordinaryID == 0 || pinnedID == 0 || ordinaryID == pinnedID {
			t.Fatalf("actual ordinary/pinned relay connections are absent or not distinct: %+v", connections)
		}
		return ordinaryID, pinnedID, lastID
	}
	initialOrdinary, initialPinned, beforeSeverID := relayClients()
	firstPinned := pinned.Client()
	if firstPinned == nil || firstPinned.Connection().Opts.AllowReconnect || firstPinned.Connection().Opts.PingInterval != time.Second || firstPinned.Connection().Opts.MaxPingsOut != 2 {
		t.Fatal("KeepPinned lost its no-reconnect or silent-cut settings")
	}
	if _, err := firstPinned.StreamStatus(ctx, "invalid.stream", ""); !errors.Is(err, bus.ErrInvalidSubject) {
		t.Fatalf("an invalid stream name answered %v, want bus.ErrInvalidSubject", err)
	}
	firstPinned.Sever()
	testwait.Until(t, "KeepPinned to replace its severed ordinary bus client", func() (bool, bool) {
		next := pinned.Client()
		replaced := next != nil && next != firstPinned && next.Connected()
		return replaced, replaced
	})
	severOrdinary, severPinned, _ := relayClients()
	if severOrdinary != initialOrdinary || severPinned <= beforeSeverID || severPinned == initialPinned || pinned.Client().Connection() == firstPinned.Connection() {
		t.Fatalf("Sever did not produce a distinct pinned relay lifetime beside the same ordinary connection: initial=%d/%d after=%d/%d", initialOrdinary, initialPinned, severOrdinary, severPinned)
	}
	severReadMark := lifecycle.Mark()
	if _, err := pinned.Client().StreamStatus(ctx, "KV_"+native.FanoutBucket, ""); err != nil {
		t.Fatalf("read state identity on the post-Sever pinned client: %v", err)
	}
	requireRelayInfo(lifecycle, severPinned, severReadMark, "post-Sever pinned")
	if _, err := firstPinned.StreamStatus(ctx, "KV_"+native.FanoutBucket, ""); !errors.Is(err, bus.ErrConnectionEnded) {
		t.Fatalf("the severed pinned lifetime answered %v, want bus.ErrConnectionEnded", err)
	}
	_, _, beforeCutID := relayClients()
	beforeCut := pinned.Client()
	reconnects := conn.Stats().Reconnects
	proxy.Freeze()
	defer proxy.Restore()
	cut := time.Now()
	testwait.Until(t, "ordinary and pinned clients to detect the silent cut", func() (natsgo.Status, bool) {
		status := conn.Status()
		return status, status != natsgo.CONNECTED && !beforeCut.Connected()
	})
	noticedAfter := time.Since(cut)
	if noticedAfter > 5*time.Second {
		t.Errorf("the transparent route detected the silent cut after %s, want within five seconds", noticedAfter)
	}
	proxy.Restore()
	testwait.Until(t, "ordinary reconnect and a fresh pinned lifetime after the silent cut", func() (natsgo.Status, bool) {
		next := pinned.Client()
		status := conn.Status()
		return status, status == natsgo.CONNECTED && conn.Stats().Reconnects > reconnects && next != nil && next != beforeCut && next.Connected()
	})
	restoredOrdinary, restoredPinned, _ := relayClients()
	if restoredOrdinary <= beforeCutID || restoredPinned <= beforeCutID || pinned.Client().Connection() == beforeCut.Connection() {
		t.Fatalf("silent-cut restore did not produce fresh ordinary/pinned relay lifetimes: prior_upper=%d restored=%d/%d", beforeCutID, restoredOrdinary, restoredPinned)
	}
	ordinaryReadMark := lifecycle.Mark()
	if _, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO.KV_"+native.FanoutBucket, []byte("{}")); err != nil {
		t.Fatalf("read state identity on the post-silent-cut ordinary connection: %v", err)
	}
	restoredPinnedReadMark := lifecycle.Mark()
	if _, err := pinned.Client().StreamStatus(ctx, "KV_"+native.FanoutBucket, ""); err != nil {
		t.Fatalf("read state identity on the post-silent-cut pinned client: %v", err)
	}
	requireRelayInfo(lifecycle, restoredOrdinary, ordinaryReadMark, "post-silent-cut ordinary")
	requireRelayInfo(lifecycle, restoredPinned, restoredPinnedReadMark, "post-silent-cut pinned")
	logLongStopNinthReceipt(t, map[string]any{"origin": "transparent-lifecycle-observation", "silent_cut_noticed_after": noticedAfter, "ordinary_reconnects_before": reconnects, "ordinary_reconnects_after": conn.Stats().Reconnects, "connections": lifecycle.Connections(), "complete_hold_predicate": "not observed here; reuse scan.TestFirstAcquisitionCorrelatesEveryCheckpointWithRealHoldSettlement"})
}
