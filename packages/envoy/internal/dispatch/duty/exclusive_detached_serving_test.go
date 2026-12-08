package duty_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A pass of ExclusiveServing that is still running when the lease pool detaches its session at the
// exit deadline leaves its period unserved even when it then reports its period served: the
// detached session is never written through, and a later process runs the period.
func TestTesterExclusiveServingLeavesADetachedPassUnservedThoughItReportsServed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	other := storetest.SecondProcess(t, database)
	leases, otherLeases := leasesOf(t, database), leasesOf(t, other)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()

	const name, period = "exit-held-serving-pass", time.Hour
	entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	letPassReturn := sync.OnceFunc(func() { close(release) })
	var ran bool
	go func() {
		defer close(returned)
		ran = duty.ExclusiveServing(ctx, nil, leases, name, tickDue, period, func(context.Context) bool {
			close(entered)
			<-release
			return true
		})
	}()
	defer func() {
		letPassReturn()
		testwait.Receive(t, "the leased pass to return", returned)
	}()
	testwait.Receive(t, "the leased callback to start", entered)

	stop()
	database.Pool.ArmLeaseExit(time.Now())
	testwait.Returns(t, "the pool to close while the callback is still held", database.Pool.Close)

	letPassReturn()
	testwait.Receive(t, "the detached pass to return", returned)
	if ran {
		t.Error("ExclusiveServing answered true for a pass whose session the pool detached at the exit deadline")
	}
	observer := testwait.Context(t)
	waitForRelease(t, other, name)
	if served, err := duty.PeriodServed(observer, other.Pool, name, tickDue, period); err != nil || served {
		t.Fatalf("the period of a detached pass reads served=%t, %v; want unserved", served, err)
	}
	if !duty.ExclusiveServing(observer, nil, otherLeases, name, tickDue, period, func(context.Context) bool { return true }) {
		t.Fatal("the surviving process could not run the period the detached pass left unserved")
	}
}
