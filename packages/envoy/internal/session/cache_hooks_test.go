//go:build testhooks

package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The cache gate answers only once the first read has ended: it gives an ended context's error while
// the test holds that read, and the copy holds the bucket's session once it answers. It would also
// answer for a scan that its idle timer ended, so that timer runs until the test's give-up.
func TestSessionWatch_BootstrapPopulatesExistingKeys(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	clock := clocktest.New(time.Now())
	reg1 := givenUpRegistry(t, client, WithSessionClock(clock.Now))
	if err := reg1.Put("ses_boot", SessionEntry{Port: 7, MachineID: "m1"}); err != nil {
		t.Fatalf("put: %v", err)
	}

	var read *kvwatchtest.WindowWatch
	reg2 := givenUpRegistry(t, client, WithSessionClock(clock.Now), WithSessionScanIdleTimeout(untilGiveUp(t)),
		WithSessionBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
			read = kvwatchtest.NewWindowWatch(kv.WatchHandle())
			return bus.NewKeyValue(kv.Legacy(), read, kv.Streams())
		}))
	t.Cleanup(read.LetThrough)
	testwait.Receive(t, "the first read's consumer to be made", read.Made())
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if err := reg2.WaitForCacheReady(ended); !errors.Is(err, context.Canceled) || reg2.watcher.Ready() {
		t.Fatalf("WaitForCacheReady under an ended context, while the first read is held = %v (watcher ready: %t), want the context's error", err, reg2.watcher.Ready())
	}
	read.LetThrough()
	cacheReady(t, "the session cache's first read to end", reg2)
	entries, err := reg2.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 1 || entries[0].SessionID != "ses_boot" {
		t.Fatalf("expected ses_boot after bootstrap, got %v", entries)
	}
	waitFollowing(t, reg2)
}
