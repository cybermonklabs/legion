//go:build unix && testhooks

package roombus_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAFaultHoldsAndDropsItsKindAlone(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	atB, hearsB := newInbox()
	faultsOfA, err := roombus.NewFaults(roombus.FaultSettings{})
	require.NoError(t, err)
	faultsOfB, err := roombus.NewFaults(roombus.FaultSettings{})
	require.NoError(t, err)
	a := startProcessWith(t, url, "process-a", receiver{}, roombus.Options{Faults: faultsOfA})
	startProcessWith(t, url, "process-b", hearsB, roombus.Options{Faults: faultsOfB})
	set := func(faults *roombus.Faults, settings roombus.FaultSettings) {
		t.Helper()
		require.NoError(t, faults.Set(settings))
	}
	relay := func(head uint64) {
		t.Helper()
		a.bus.PublishRelay(roombus.Relay{Room: document, Head: head})
		require.Equal(t, head, testwait.Receive(t, "a relay, which no fault names", atB.relays).Head)
	}

	set(faultsOfA, roombus.FaultSettings{Hold: []roombus.Kind{roombus.KindSignal}})
	publishHeads(a.bus, 1, 2)
	relay(1)
	require.Equal(t, 2, a.bus.FaultState().Held)
	require.Empty(t, atB.signals)
	set(faultsOfA, roombus.FaultSettings{})
	require.EqualValues(t, 1, testwait.Receive(t, "the first held signal", atB.signals).Head)
	require.EqualValues(t, 2, testwait.Receive(t, "the second held signal", atB.signals).Head)
	require.Zero(t, a.bus.FaultState().Held)

	set(faultsOfA, roombus.FaultSettings{DropSent: []roombus.Kind{roombus.KindSignal}})
	publishHeads(a.bus, 3, 3)
	relay(2)
	set(faultsOfA, roombus.FaultSettings{})
	publishHeads(a.bus, 4, 4)
	require.EqualValues(t, 4, testwait.Receive(t, "the signal after the one dropped on sending", atB.signals).Head)

	set(faultsOfB, roombus.FaultSettings{DropReceived: []roombus.Kind{roombus.KindQuery, roombus.KindOwner}})
	require.ErrorIs(t, a.bus.Probe(t.Context(), "process-b"), context.DeadlineExceeded)
	set(faultsOfB, roombus.FaultSettings{OwnerClosed: true})
	testwait.Eventually(t, "B's owner subscription to close", func() bool {
		return errors.Is(a.bus.Probe(t.Context(), "process-b"), roombus.ErrOwnerGone)
	})
	relay(3)
	set(faultsOfB, roombus.FaultSettings{})
	testwait.Eventually(t, "B's owner subscription to open again", func() bool {
		return a.bus.Probe(t.Context(), "process-b") == nil
	})
}

func TestAFaultThatCannotApplyIsRefused(t *testing.T) {
	t.Parallel()
	faults, err := roombus.NewFaults(roombus.FaultSettings{RereadOff: true, DropLegacy: []string{"dispatch_doc_head"}})
	require.NoError(t, err)
	require.Error(t, faults.Set(roombus.FaultSettings{Hold: []roombus.Kind{roombus.KindOwner}}))
	require.Error(t, faults.Set(roombus.FaultSettings{DropSent: []roombus.Kind{"relays"}}))
	require.True(t, faults.RereadOff(), "a refused setting replaced the one in force")
	require.True(t, faults.DropsLegacy("dispatch_doc_head"))
	require.False(t, faults.DropsLegacy("dispatch_doc_changed"))

	var none *roombus.Faults
	require.False(t, none.RereadOff())
	require.False(t, none.DropsLegacy("dispatch_doc_head"))
}

func TestASnapshotReadsTheQueueBesideTheSends(t *testing.T) {
	t.Parallel()
	transport := holdPublishes()
	bus := roombus.New(transport, "process-a", roombus.Options{Metrics: metrics.New()})
	publishHeads(bus, 1, 3)
	testwait.Receive(t, "the first publish to begin", transport.begun)
	held := bus.Snapshot()
	require.True(t, held.Sending)
	require.False(t, held.Flushed)
	require.Len(t, held.Queue, 2, "the first head is off the queue, in its publish")
	for i, queued := range held.Queue {
		var signal struct {
			Head int `json:"h"`
		}
		require.NoError(t, json.Unmarshal(queued.Body, &signal))
		require.Equal(t, i+2, signal.Head)
		require.Equal(t, roombus.KindSignal, queued.Kind)
		queued.Body[0] = 'x'
	}
	require.Positive(t, held.Bytes)
	idle, read := bus.Idle(), make(chan struct{})
	go func() {
		<-transport.release
		bus.Snapshot()
		close(read)
	}()
	close(transport.release)
	testwait.Receive(t, "the sends to end", idle)
	testwait.Receive(t, "the reads beside them to end", read)
	for n := 1; n <= 3; n++ {
		require.Equal(t, n, signalHead(t, transport.sent), "a change to a snapshot's copy reaches no sent message")
	}
	require.Equal(t, roombus.Snapshot{}, bus.Snapshot())
	testwait.Receive(t, "an idle bus's Idle", bus.Idle())
}
