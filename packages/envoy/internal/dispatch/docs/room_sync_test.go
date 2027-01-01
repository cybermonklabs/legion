package docs

import (
	"context"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/jackc/pgx/v5"
)

func newListenerHub(service *Service) *pglisten.Hub {
	return &pglisten.Hub{
		Owner: "dispatch test",
		Dial: func(ctx context.Context) (*pgx.Conn, error) {
			return service.store.Pool.Dedicated(ctx, store.ListenerApplicationPrefix+service.ProcessID())
		},
	}
}

func startRoomSync(t *testing.T, hub *pglisten.Hub, rs *roomSync) (listening <-chan struct{}, stop func()) {
	t.Helper()
	hub.Clock = clocktest.TimeoutsAtGiveUp(t, clock.Real())
	connected := make(chan struct{}, 4)
	run := rs.register(hub)
	hub.OnConnected(func() {
		select {
		case connected <- struct{}{}:
		default:
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Add(2)
	go func() {
		defer running.Done()
		hub.Run(ctx)
	}()
	go func() {
		defer running.Done()
		run(ctx)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			testwait.Returns(t, "the room sync and its listener hub to return once their context ended", running.Wait)
		})
	}
	testcleanup.Add(t, stop)
	return connected, stop
}

func runRoomSync(t *testing.T, rs *roomSync) (stop func()) {
	t.Helper()
	listening, stop := startRoomSync(t, newListenerHub(rs.service), rs)
	testwait.Receive(t, "the room sync's listener hub to listen", listening)
	awaitSignals(t, rs.service)
	return stop
}

func awaitSignals(t *testing.T, service *Service) {
	t.Helper()
	if !service.roomBus.Connected() {
		signalWireOf(service.store).AwaitReceiver(t, service.processID)
	}
}
