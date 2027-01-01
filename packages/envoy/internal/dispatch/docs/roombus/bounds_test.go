//go:build unix

package roombus_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const heapGrowth = 64 << 20

func heapInUse() uint64 {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapInuse
}

type stopped struct {
	entered, released chan struct{}
	release           func()
	handled           atomic.Int32
}

func newStopped() *stopped {
	released := make(chan struct{})
	return &stopped{entered: make(chan struct{}, 1), released: released, release: sync.OnceFunc(func() { close(released) })}
}

func (s *stopped) handle() {
	if s.handled.Add(1) == 1 {
		s.entered <- struct{}{}
	}
	<-s.released
}

//nolint:paralleltest // it reads the whole process's heap.
func TestAFloodPastEachReceiveBoundIsDroppedAndCounted(t *testing.T) {
	const large = 32 << 10
	for _, row := range []struct {
		kind    string
		subject string
		body    string
		sent    int
		size    int
		queued  int
	}{
		{kind: "relay", subject: "dispatch.rooms.doc-1.relay", body: `{"s":"process-b","g":1,"h":2}`, sent: 1500, queued: 1024},
		{kind: "relay", subject: "dispatch.rooms.doc-1.relay", body: `{"s":"process-b","g":1,"h":2}`, sent: 2500, size: large, queued: 512},
		{kind: "signal", subject: "dispatch.rooms.doc-1.signal", body: `{"s":"process-b","c":"head","h":2}`, sent: 1500, queued: 1024},
		{kind: "signal", subject: "dispatch.rooms.doc-1.signal", body: `{"s":"process-b","c":"head","h":2}`, sent: 2500, size: large, queued: 32},
		{kind: "awareness", subject: "dispatch.rooms.doc-1.awareness", body: `{"s":"process-b"}`, sent: 1500, queued: 1024},
		{kind: "awareness", subject: "dispatch.rooms.doc-1.awareness", body: `{"s":"process-b"}`, sent: 2500, size: large, queued: 128},
		{kind: "query", subject: "dispatch.rooms.doc-1.query", body: `{"id":"q","s":"process-b","r":"doc-1","k":"holds","o":"process-z"}`, sent: 500, queued: 256},
		{kind: "query", subject: "dispatch.rooms.doc-1.query", body: `{"id":"q","s":"process-b","r":"doc-1","k":"holds","o":"process-z"}`, sent: 2500, size: large, queued: 128},
		{kind: "owner", subject: "dispatch.rooms.process-a.owner", body: `{"id":"q","s":"process-b","r":"doc-1","k":"holds","o":"process-a"}`, sent: 500, queued: 256},
		{kind: "owner", subject: "dispatch.rooms.process-a.owner", body: `{"id":"q","s":"process-b","r":"doc-1","k":"holds","o":"process-a"}`, sent: 2500, size: large, queued: 128},
	} {
		t.Run(fmt.Sprintf("%s of %d bytes", row.kind, max(row.size, len(row.body))), func(t *testing.T) {
			_, url := testnats.Start(t)
			consumer := newStopped()
			defer consumer.release()
			var relayDrops atomic.Int32
			var refused atomic.Pointer[roombus.Query]
			countClock := clocktest.New(time.Now())
			a := startProcessWith(t, url, "process-a", receiver{
				relayed:      func(roombus.Relay) { consumer.handle() },
				relayDropped: func(string) { relayDrops.Add(1) },
				queryRefused: func(query roombus.Query) { refused.Store(&query) },
				signalled:    func(roombus.Signal) { consumer.handle() },
				heard:        func(string, []byte) { consumer.handle() },
				queried: func(context.Context, roombus.Query) (roombus.Answer, bool) {
					consumer.handle()
					return roombus.Answer{}, true
				},
			}, roombus.Options{Clock: clocktest.WithNow(countClock, time.Now)})
			b := connectRooms(t, url, "process-b")
			body := []byte(row.body)
			if pad := row.size - len(body) - len(`,"pad":""`); pad > 0 {
				body = fmt.Appendf(nil, `%s,"pad":"%s"}`, row.body[:len(row.body)-1], strings.Repeat("x", pad))
			}
			require.NoError(t, b.Publish(row.subject, body))
			testwait.Receive(t, "the first message to stop the consumer", consumer.entered)

			before := heapInUse()
			for range row.sent {
				require.NoError(t, b.Publish(row.subject, body))
			}
			testwait.Eventually(t, "each message past the bound to be dropped and counted", func() bool {
				countClock.Advance(time.Minute)
				return counted(t, a.registry, drops(row.kind)) == row.sent-row.queued
			})
			after := heapInUse()
			require.Less(t, after, before+heapGrowth, "heap in use: %d bytes before the flood, %d after", before, after)

			switch row.kind {
			case "relay":
				require.Positive(t, relayDrops.Load())
			case "query", "owner":
				type refusal struct {
					ID      string `json:"id"`
					Process string `json:"p"`
					Refused bool   `json:"refused"`
				}
				last := bytes.Replace(body, []byte(`"id":"q"`), []byte(`"id":"last"`), 1)
				var answer refusal
				_, err := b.Request(testwait.Context(t), row.subject, last, envoybus.QueueBound{Messages: 8, Bytes: 1 << 20}, func(m envoybus.RoomMessage) bool {
					require.NoError(t, json.Unmarshal(m.Data, &answer))
					return true
				})
				require.NoError(t, err)
				require.Equal(t, refusal{ID: "last", Process: "process-a", Refused: true}, answer)
				if row.kind == "owner" {
					prober := roombus.New(roombus.Over(b), "process-b", roombus.Options{})
					require.ErrorIs(t, prober.Probe(testwait.Context(t), "process-a"), roombus.ErrRefused)
					require.Equal(t, &roombus.Query{ID: "last", Sender: "process-b", Room: document, Kind: roombus.QueryHolds, Owner: "process-a"}, refused.Load())
				} else {
					require.Nil(t, refused.Load())
				}
			}
			consumer.release()
			testwait.Eventually(t, "the released consumer to take what was queued", func() bool {
				return int(consumer.handled.Load()) == 1+row.queued
			})
		})
	}
}

//nolint:paralleltest // it reads the whole process's heap.
func TestAFloodPastTheSendingBoundIsDroppedAndCounted(t *testing.T) {
	for _, row := range []struct {
		name            string
		sent, size, fit int
	}{
		{name: "messages", sent: 1500, size: 1, fit: 1024},
		{name: "bytes", sent: 40, size: 3 << 20, fit: 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			transport, registry := holdPublishes(), metrics.New()
			bus := roombus.New(transport, "process-a", roombus.Options{Metrics: registry})
			relay := roombus.Relay{Room: document, First: 1, Head: 1, Updates: [][]byte{make([]byte, row.size)}}
			bus.PublishRelay(relay)
			testwait.Receive(t, "the first publish to stop the sending", transport.begun)

			before := heapInUse()
			for range row.sent {
				bus.PublishRelay(relay)
			}
			after := heapInUse()
			require.Less(t, after, before+heapGrowth, "heap in use: %d bytes before the flood, %d after", before, after)
			require.Equal(t, row.sent-row.fit, counted(t, registry, drops("relay")))
			close(transport.release)
			bus.Flush(testwait.Context(t))
			require.Len(t, transport.sent, 1+row.fit)
		})
	}
}

type signalDrops struct {
	roombus.Transport
	dropped chan func(envoybus.RoomMessage)
}

func (s signalDrops) Subscribe(pattern string, bound envoybus.QueueBound, handler, dropped func(envoybus.RoomMessage)) (roombus.Subscription, error) {
	if strings.HasSuffix(pattern, ".signal") {
		s.dropped <- dropped
	}
	return s.Transport.Subscribe(pattern, bound, handler, dropped)
}

func TestADroppedSignalIsReread(t *testing.T) {
	t.Parallel()
	transport := signalDrops{Transport: roombus.None(), dropped: make(chan func(envoybus.RoomMessage), 1)}
	rereads, ended := make(chan struct{}, 1), make(chan error, 1)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go func() {
		ended <- roombus.New(transport, "process-a", roombus.Options{}).Run(ctx, receiver{reread: func() { rereads <- struct{}{} }})
	}()
	dropped := testwait.Receive(t, "the subscription to the signals", transport.dropped)
	require.NotNil(t, dropped)
	require.Empty(t, rereads)
	dropped(envoybus.RoomMessage{Subject: "dispatch.rooms.doc-1.signal"})
	testwait.Receive(t, "the dropped signal to cause a reread", rereads)
	stop()
	require.NoError(t, testwait.Receive(t, "Run to return", ended))
}

func TestALossBelowTheQueueIsReread(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	consumer, dropped := newStopped(), newStopped()
	defer consumer.release()
	defer dropped.release()
	rereads, markers := make(chan struct{}, 1024), make(chan struct{}, 1024)
	a := startProcess(t, url, "process-a", receiver{
		relayed:      func(roombus.Relay) { consumer.handle() },
		relayDropped: func(string) { dropped.handle() },
		signalled:    func(roombus.Signal) { markers <- struct{}{} },
		reread:       func() { rereads <- struct{}{} },
	})
	b := connectRooms(t, url, "process-b")
	send := func(n int) {
		t.Helper()
		for range n {
			require.NoError(t, b.Publish("dispatch.rooms.doc-1.relay", []byte(`{"s":"process-b","h":1}`)))
		}
		require.NoError(t, b.Publish("dispatch.rooms.doc-1.signal", []byte(`{"s":"process-b","c":"head"}`)))
		testwait.Receive(t, "the marker behind the relays", markers)
	}
	send(1)
	testwait.Receive(t, "the first relay to stop the consumer", consumer.entered)
	testwait.Eventually(t, "a relay past the full queue to hold up the ones behind it", func() bool {
		send(200)
		return dropped.handled.Load() > 0
	})
	for len(rereads) > 0 {
		<-rereads
	}

	send(1024 + 50)
	require.Empty(t, rereads)
	dropped.release()
	testwait.Receive(t, "the loss in the receive channel to cause a reread", rereads)
	testwait.Eventually(t, "the messages lost in the receive channel to be counted", func() bool {
		return counted(t, a.registry, drops("relay")) >= 50
	})
}
