package store

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A reconciliation which waits for history owns its deadline on the registry's timer clock.
// Passing that deadline ends the history read and keeps a row the delete did not remove.
func TestDeleteReconciliationHistoryWaitRunsOnTheRegistryClock(t *testing.T) {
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
		// This history stub reads no stream. Keep the real client's refusal notifier outside the bubble.
		kv := bus.NewKeyValue(base.Legacy(), deleteHistoryDeadlineWatch{KeyValue: base.WatchHandle(), began: began}, nil)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		ended := make(chan struct{})
		go func() {
			reg.reconcileDeleted(ctx, kv, epoch, session, 0, false)
			close(ended)
		}()
		history := testwait.Receive(t, "the delete reconciliation to begin its history read", began)
		fake.Advance(bus.RequestTimeout)
		// ReadHistory derives a context from the clock's. Let cancellation propagate without
		// advancing the bubble's machine clock to the deadline this test must reject.
		synctest.Wait()
		select {
		case <-history.Done():
			if !errors.Is(history.Err(), context.DeadlineExceeded) {
				t.Errorf("history ended with %v, want the registry clock's deadline", history.Err())
			}
		default:
			t.Error("the history read still waits after the registry clock passed its production deadline")
		}
		// End the held read even on the broken implementation, before closing its client.
		cancel()
		testwait.Receive(t, "the delete reconciliation to return after its history read ended", ended)
	})
	if got := reg.Match(machine, topic); len(got) != 1 || got[0].SessionID != session {
		t.Fatalf("history refusal after a delete that removed nothing lost its row: %v", got)
	}
}

// The real bucket and cache remain in use; only this history read stays unanswered until its context ends.
type deleteHistoryDeadlineWatch struct {
	jetstream.KeyValue
	began chan<- context.Context
}

func (w deleteHistoryDeadlineWatch) Watch(ctx context.Context, _ string, _ ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	w.began <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}
