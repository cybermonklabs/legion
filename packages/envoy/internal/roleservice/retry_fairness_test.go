package roleservice

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestStoreRetryPassProgressesIndependentHeldStores(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newPendingTestRig(t, false)
		_, record := r.record(t)
		record.WakePending, record.WakeID = true, "dddddddddddddddddddddddddddddddd"
		pendingTestPutRecord(t, r, record)
		rooms := map[string]int64{bus.Stream: 0, native.MailboxStream: 100000, "KV_" + rolelease.LeaseBucket: 100000}
		_ = retryEngine(t, r, rooms)
		r.notes.SetMaxBytes(1)
		_ = r.e.Pass(t.Context())
		synctest.Wait()
		if len(r.journal.Markers()) != 1 || len(r.journal.Of(rolelease.WriteSenderNotice)) != 0 {
			t.Fatal("negative control: blocked notifications monopolized pass or escaped notice barrier")
		}
		for range 3 {
			_ = r.e.Pass(t.Context())
		}
		if len(r.journal.Markers()) != 1 {
			t.Fatal("held notifications caused repeated marker stores")
		}
		r.cancel()
		synctest.Wait()
	})
}

func TestStoreRetryOnlyOneWritePerReleasedPeriod(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRetryFixture(t)
		f.refuse("a", retryWork{id: "two-steps", run: func(ctx context.Context) error {
			for range 2 {
				if err := f.retries.allow(ctx, "a", retryWork{}, false, time.Time{}); err != nil {
					return err
				}
				f.mu.Lock()
				f.writes = append(f.writes, "step")
				f.mu.Unlock()
			}
			return nil
		}}, time.Time{})
		f.room["a"] = 20
		f.advance(time.Second)
		if len(f.writes) != 1 {
			t.Fatalf("negative control: release wrote %d operations in one period", len(f.writes))
		}
	})
}
