package docs

import (
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/metrics"
)

type overflowSubscription struct {
	*envoybus.RoomSubscription
	bound envoybus.QueueBound
}

type overflowReceive struct {
	roombus.Transport
	kind          roombus.Kind
	filler        string
	opened        chan overflowSubscription
	entered       chan struct{}
	dropped       chan envoybus.RoomMessage
	handlerWait   chan struct{}
	dropWait      chan struct{}
	releaseHandle func()
	releaseDrop   func()
}

func newOverflowReceive(rooms *envoybus.Rooms, kind roombus.Kind) *overflowReceive {
	handlerWait, dropWait := make(chan struct{}), make(chan struct{})
	return &overflowReceive{
		Transport: roombus.Over(rooms), kind: kind,
		filler: envoybus.RoomSubjectPrefix + uuid.NewString() + "." + string(kind),
		opened: make(chan overflowSubscription, 1), entered: make(chan struct{}, 1),
		dropped: make(chan envoybus.RoomMessage, 4), handlerWait: handlerWait, dropWait: dropWait,
		releaseHandle: sync.OnceFunc(func() { close(handlerWait) }),
		releaseDrop:   sync.OnceFunc(func() { close(dropWait) }),
	}
}

func (o *overflowReceive) Subscribe(pattern string, bound envoybus.QueueBound, handler, dropped func(envoybus.RoomMessage)) (roombus.Subscription, error) {
	if !strings.HasSuffix(pattern, "."+string(o.kind)) {
		return o.Transport.Subscribe(pattern, bound, handler, dropped)
	}
	var first sync.Once
	sub, err := o.Transport.Subscribe(pattern, bound, func(message envoybus.RoomMessage) {
		if message.Subject == o.filler {
			first.Do(func() {
				o.entered <- struct{}{}
				<-o.handlerWait
			})
		}
		handler(message)
	}, func(message envoybus.RoomMessage) {
		o.dropped <- message
		<-o.dropWait
		dropped(message)
	})
	if err != nil {
		return nil, err
	}
	o.opened <- overflowSubscription{RoomSubscription: sub.(*envoybus.RoomSubscription), bound: bound}
	return sub, nil
}

func (o *overflowReceive) release() {
	o.releaseDrop()
	o.releaseHandle()
}

func overflowReads(statements []string) (rereads, catchUps int) {
	for _, statement := range statements {
		switch statement {
		case currentRoomsStatement:
			rereads++
		case catchUpStatement, guardedCatchUpStatement:
			catchUps++
		}
	}
	return rereads, catchUps
}

func overflowDropCount(t *testing.T, registry *metrics.Registry, kind roombus.Kind) float64 {
	t.Helper()
	const counter = "envoy_dispatch_room_bus_drops_total"
	return sampleOf(t, registry, counter, counter, `{kind="`+string(kind)+`"}`)
}
