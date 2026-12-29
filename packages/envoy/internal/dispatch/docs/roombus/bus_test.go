//go:build unix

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

type inbox struct {
	relays    chan roombus.Relay
	signals   chan roombus.Signal
	awareness chan string
	rereads   chan struct{}
}

func newInbox() (inbox, receiver) {
	in := inbox{make(chan roombus.Relay, 64), make(chan roombus.Signal, 64), make(chan string, 64), make(chan struct{}, 64)}
	return in, receiver{
		relayed:   func(relay roombus.Relay) { in.relays <- relay },
		signalled: func(signal roombus.Signal) { in.signals <- signal },
		heard:     func(room string, body []byte) { in.awareness <- room + " " + string(body) },
		reread:    func() { in.rereads <- struct{}{} },
	}
}

func TestEachProcessHearsTheOthersAndNotItself(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	atA, hearsA := newInbox()
	atB, hearsB := newInbox()
	a, b := startProcess(t, url, "process-a", hearsA), startProcess(t, url, "process-b", hearsB)

	a.bus.PublishRelay(roombus.Relay{Room: document, Generation: 3, First: 7, Head: 8, Updates: [][]byte{{0, 1}, {255}}})
	a.bus.PublishSignal(roombus.Signal{Room: document, Change: roombus.ChangeRemoved, Generation: 3, Head: 8})
	a.bus.PublishSignal(roombus.Signal{Change: roombus.ChangeIssue, Issue: "INFRA-1"})
	a.bus.PublishAwareness(document, []byte(`{"s":"process-a","r":"doc-1"}`))
	require.Equal(t,
		roombus.Relay{Room: document, Sender: "process-a", Generation: 3, First: 7, Head: 8, Updates: [][]byte{{0, 1}, {255}}},
		testwait.Receive(t, "the relay at B", atB.relays))
	require.Equal(t,
		roombus.Signal{Room: document, Sender: "process-a", Change: roombus.ChangeRemoved, Generation: 3, Head: 8},
		testwait.Receive(t, "the document's signal at B", atB.signals))
	require.Equal(t,
		roombus.Signal{Sender: "process-a", Change: roombus.ChangeIssue, Issue: "INFRA-1"},
		testwait.Receive(t, "the issue's signal at B", atB.signals))
	require.Equal(t, `doc-1 {"s":"process-a","r":"doc-1"}`, testwait.Receive(t, "the awareness at B", atB.awareness))

	b.bus.PublishRelay(roombus.Relay{Room: document, Head: 9})
	b.bus.PublishSignal(roombus.Signal{Room: document, Change: roombus.ChangeHead, Head: 9})
	b.bus.PublishAwareness(document, []byte(`{"s":"process-b"}`))
	require.Equal(t, "process-b", testwait.Receive(t, "the first relay at A", atA.relays).Sender)
	require.Equal(t, "process-b", testwait.Receive(t, "the first signal at A", atA.signals).Sender)
	require.Equal(t, `doc-1 {"s":"process-b"}`, testwait.Receive(t, "the first awareness at A", atA.awareness))
}

func TestRowsPastThePayloadLimitGoAsTheirHead(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "max_payload: 4096", nil, true)
	atB, hearsB := newInbox()
	a := startProcess(t, url, "process-a", receiver{})
	startProcess(t, url, "process-b", hearsB)

	a.bus.PublishRelay(roombus.Relay{Room: document, Generation: 3, First: 7, Head: 7, Updates: [][]byte{make([]byte, 4096)}})
	a.bus.PublishRelay(roombus.Relay{Room: document, Generation: 3, First: 8, Head: 8, Updates: [][]byte{{1}}})
	require.Equal(t, roombus.Relay{Room: document, Sender: "process-a", Generation: 3, Head: 7},
		testwait.Receive(t, "the head of the rows that do not fit", atB.relays))
	require.Equal(t, roombus.Relay{Room: document, Sender: "process-a", Generation: 3, First: 8, Head: 8, Updates: [][]byte{{1}}},
		testwait.Receive(t, "the rows that fit", atB.relays))
}

func TestAServerThatComesBackIsReread(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	atA, hearsA := newInbox()
	a, b := startProcess(t, url, "process-a", hearsA), startProcess(t, url, "process-b", receiver{})

	server.Stop(t)
	testwait.Eventually(t, "both processes to lose the bus", func() bool { return !a.bus.Connected() && !b.bus.Connected() })
	for len(atA.rereads) > 0 {
		<-atA.rereads
	}
	err := b.bus.Probe(t.Context(), "process-a")
	require.Error(t, err)
	require.NotErrorIs(t, err, roombus.ErrOwnerGone)

	server.Start(t)
	testwait.Receive(t, "A to reread once the bus is back", atA.rereads)
	testwait.Eventually(t, "A to answer B again", func() bool { return b.bus.Probe(t.Context(), "process-a") == nil })
	b.bus.PublishSignal(roombus.Signal{Room: document, Change: roombus.ChangeHead, Head: 9})
	require.EqualValues(t, 9, testwait.Receive(t, "a signal after the return", atA.signals).Head)
}

type heldPublish struct {
	roombus.Transport
	begun, release chan struct{}
	sent           chan []byte
	err            error
}

func holdPublishes() *heldPublish {
	return &heldPublish{Transport: roombus.None(), begun: make(chan struct{}, 4096), release: make(chan struct{}), sent: make(chan []byte, 4096)}
}

func (h *heldPublish) MaxPayload() int64 { return 8 << 20 }

func (h *heldPublish) Publish(_ string, data []byte) error {
	h.begun <- struct{}{}
	<-h.release
	h.sent <- data
	return h.err
}

func signalHead(t *testing.T, sent <-chan []byte) int {
	t.Helper()
	var signal struct {
		Head int `json:"h"`
	}
	require.NoError(t, json.Unmarshal(testwait.Receive(t, "a sent signal", sent), &signal))
	return signal.Head
}

func publishHeads(bus *roombus.Bus, first, last int) {
	for n := first; n <= last; n++ {
		bus.PublishSignal(roombus.Signal{Room: document, Change: roombus.ChangeHead, Head: uint64(n)})
	}
}

func TestFlushSendsWhatIsQueued(t *testing.T) {
	t.Parallel()
	transport, registry := holdPublishes(), metrics.New()
	bus := roombus.New(transport, "process-a", roombus.Options{Metrics: registry})
	publishHeads(bus, 1, 3)
	testwait.Receive(t, "the first publish to begin", transport.begun)
	ctx, flushed := testwait.Context(t), make(chan struct{})
	go func() {
		defer close(flushed)
		bus.Flush(ctx)
	}()
	close(transport.release)
	testwait.Receive(t, "Flush to return", flushed)
	require.Len(t, transport.sent, 3)
	publishHeads(bus, 4, 4)
	require.Equal(t, 1, counted(t, registry, drops("signal")))
	for n := 1; n <= 3; n++ {
		require.Equal(t, n, signalHead(t, transport.sent))
	}
	require.Equal(t, 3, counted(t, registry, `envoy_dispatch_room_bus_sends_total{kind="signal",result="sent"}`))
}

func TestFlushEndsWithItsContext(t *testing.T) {
	t.Parallel()
	transport, registry := holdPublishes(), metrics.New()
	transport.err = errors.New("the bus is gone")
	bus := roombus.New(transport, "process-a", roombus.Options{Metrics: registry})
	publishHeads(bus, 1, 3)
	testwait.Receive(t, "the first publish to begin", transport.begun)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	bus.Flush(ctx)
	require.Equal(t, 2, counted(t, registry, drops("signal")))
	close(transport.release)
	require.Equal(t, 1, signalHead(t, transport.sent))
	testwait.Eventually(t, "the failed publish to be counted", func() bool {
		return counted(t, registry, `envoy_dispatch_room_bus_sends_total{kind="signal",result="failed"}`) == 1
	})
	require.Empty(t, transport.sent)
}

func TestAFaultHoldsAndDropsItsKindAlone(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	atB, hearsB := newInbox()
	a, b := startProcess(t, url, "process-a", receiver{}), startProcess(t, url, "process-b", hearsB)
	set := func(p *process, settings roombus.FaultSettings) {
		t.Helper()
		require.NoError(t, p.faults.Set(settings))
	}
	relay := func(head uint64) {
		t.Helper()
		a.bus.PublishRelay(roombus.Relay{Room: document, Head: head})
		require.Equal(t, head, testwait.Receive(t, "a relay, which no fault names", atB.relays).Head)
	}

	set(a, roombus.FaultSettings{Hold: []roombus.Kind{roombus.KindSignal}})
	publishHeads(a.bus, 1, 2)
	relay(1)
	require.Equal(t, 2, a.bus.FaultState().Held)
	require.Empty(t, atB.signals)
	set(a, roombus.FaultSettings{})
	require.EqualValues(t, 1, testwait.Receive(t, "the first held signal", atB.signals).Head)
	require.EqualValues(t, 2, testwait.Receive(t, "the second held signal", atB.signals).Head)
	require.Zero(t, a.bus.FaultState().Held)

	set(a, roombus.FaultSettings{DropSent: []roombus.Kind{roombus.KindSignal}})
	publishHeads(a.bus, 3, 3)
	relay(2)
	set(a, roombus.FaultSettings{})
	publishHeads(a.bus, 4, 4)
	require.EqualValues(t, 4, testwait.Receive(t, "the signal after the one dropped on sending", atB.signals).Head)

	set(b, roombus.FaultSettings{DropReceived: []roombus.Kind{roombus.KindQuery, roombus.KindOwner}})
	require.ErrorIs(t, a.bus.Probe(t.Context(), "process-b"), context.DeadlineExceeded)
	set(b, roombus.FaultSettings{OwnerClosed: true})
	testwait.Eventually(t, "B's owner subscription to close", func() bool {
		return errors.Is(a.bus.Probe(t.Context(), "process-b"), roombus.ErrOwnerGone)
	})
	relay(3)
	set(b, roombus.FaultSettings{})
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
