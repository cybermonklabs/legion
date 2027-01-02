//go:build testhooks

package push

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/push/pushstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestDevicesThatTurnPushOnWaitWithOneConnection turns push on for several devices while the sender's comparison holds the
// lock of the push waits.
func TestDevicesThatTurnPushOnWaitWithOneConnection(t *testing.T) {
	t.Parallel()
	const devices = 5
	f := newSenderTest(t)
	comparison, err := f.db.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	checkTest(t, err)
	t.Cleanup(func() { _ = comparison.Rollback(t.Context()) })
	checkTest(t, pushstore.LockWaits(f.ctx, comparison))
	stored := make(chan error, devices)
	for range devices {
		device := f.newSubscription(canonical, 1)
		go func() { stored <- f.storeDevice(f.ctx, device) }()
	}
	testwait.Until(t, "one device to wait in Postgres and the others in memory", func() ([2]int, bool) {
		inLine, inMemory := f.db.WritersWaitingForTest()
		return [2]int{inLine, inMemory}, inLine == 1 && inMemory == devices-1
	})
	checkTest(t, comparison.Rollback(f.ctx))
	for range devices {
		checkTest(t, testwait.Receive(t, "a device that waited", stored))
	}
	if got := f.number(`select count(*) from push_subscriptions where login = $1`, subscriberLogin); got != devices {
		t.Errorf("%d devices are stored, want %d", got, devices)
	}
}
