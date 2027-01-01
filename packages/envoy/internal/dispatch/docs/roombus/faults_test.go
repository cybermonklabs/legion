//go:build unix && testhooks

package roombus_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
