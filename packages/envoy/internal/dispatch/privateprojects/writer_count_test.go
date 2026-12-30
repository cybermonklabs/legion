//go:build unix

package privateprojects

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWriterCountUsesTheEntryAndRowsAfterItsRepairs(t *testing.T) {
	r := newPublicRig(t)
	r.setVisibility(t, "ONE", "private")
	r.finishSwitch(t, "ONE")
	writer := r.restarted(t)
	timers := clocktest.New(time.Now())
	count := NewCount(CountConfig{
		Bucket: writer.Bucket, DB: writer.DB, Events: writer.Events, Wait: time.Hour,
		Stores: []string{"sessions"}, Clock: timers, Logger: writer.Logger,
		Restricted: func(context.Context) (bool, error) { return true, nil },
	})
	writer.Count, writer.Clock = count, timers
	writer.pass(t.Context())
	require.True(t, count.Compared())
	count.mu.Lock()
	entry := count.counts["ONE"]
	count.mu.Unlock()
	require.NotNil(t, entry, "the count received the committed row from before the missing-entry repair")
	require.Equal(t, writer.privacy["ONE"].Newest, entry.entry.Entry.Revision)
	require.Equal(t, "preparing", writer.privacy["ONE"].NewestState)
	r.requireCurrentEntry(t, "ONE")
}

func TestWriterJoinsItsCountLoopsWhenStopped(t *testing.T) {
	r := newPublicRig(t)
	r.setVisibility(t, "ONE", "private")
	writer := r.restarted(t)
	timers := clocktest.New(time.Now())
	started, stopped := make(chan struct{}), make(chan struct{})
	count := NewCount(CountConfig{
		Bucket: writer.Bucket, DB: writer.DB, Events: writer.Events, Wait: time.Hour,
		Stores: []string{"sessions"}, Clock: timers, Logger: writer.Logger,
		Restricted: func(context.Context) (bool, error) { return true, nil },
		EventStore: func(ctx context.Context) ([]string, error) {
			close(started)
			<-ctx.Done()
			close(stopped)
			return nil, ctx.Err()
		},
	})
	count.copies = func(context.Context) (envoybus.PrivateProjectsCopies, error) { return allCurrent, nil }
	writer.Count, writer.Clock = count, timers
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		writer.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the writer after cancellation", done)
	})
	testwait.Receive(t, "the count's event-store loop", started)
	cancel()
	testwait.Receive(t, "the count's event-store loop to stop", stopped)
	testwait.Receive(t, "the writer to join all count loops", done)
}
