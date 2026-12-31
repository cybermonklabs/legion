package store

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestDeleteReconciliationNewestReadWaitRunsOnTheRegistryClock(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, _ := coldRegistry(t, conn)
	const session, machine, topic = "ses_history_clock", "example-host", "notifications.history"
	if _, err := reg.Upsert(Interest{SessionID: session, MachineID: machine}, []string{topic}); err != nil {
		t.Fatalf("seed interest: %v", err)
	}
	base, epoch := reg.watcher.Handle()
	testwait.Bubble(t, func(t testing.TB) {
		fake := clocktest.New(registryClockStart)
		reg.timers = fake
		began := make(chan context.Context, 1)
		kv := bus.NewKeyValue(deleteNewestDeadlineRead{KeyValue: base.Legacy(), began: began}, base.WatchHandle(), nil)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		ended := make(chan struct{})
		go func() {
			reg.reconcileDeleted(ctx, kv, epoch, session, 0)
			close(ended)
		}()
		read := testwait.Receive(t, "the delete reconciliation to begin its read of the key's newest entry", began)
		fake.Advance(bus.RequestTimeout)
		synctest.Wait()
		select {
		case <-read.Done():
			if !errors.Is(read.Err(), context.DeadlineExceeded) {
				t.Errorf("the read ended with %v, want the registry clock's deadline", read.Err())
			}
		default:
			t.Error("the read still waits after the registry clock passed its production deadline")
		}
		cancel()
		testwait.Receive(t, "the delete reconciliation to return after its read ended", ended)
	})
}

type deleteNewestDeadlineRead struct {
	natsgo.KeyValue
	began chan<- context.Context
}

func (r deleteNewestDeadlineRead) NewestFromLeader(ctx context.Context, _ string) (natsgo.KeyValueEntry, error) {
	r.began <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}
