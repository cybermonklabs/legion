package roleservice

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestStoreRetryUncertaintyDoesNotRepeatExecutor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newEngineRig(t)
		rooms := map[string]int64{"KV_" + rolelease.LeaseBucket: 0}
		clk := retryEngine(t, r, rooms)
		calls := 0
		r.e.cfg.Execute = func(context.Context, native.RoleExecuteRequest) error {
			calls++
			return errors.New("execution reply lost")
		}
		r.store.beforeApply = func(batch rolelease.Batch) error {
			if batch.Class == rolelease.Settling {
				return rolelease.ErrStoreFull
			}
			return nil
		}
		answer, err := r.e.HandleSend(t.Context(), r.caller, r.request)
		if err != nil || answer.Outcome != "unavailable" {
			t.Fatalf("send=%+v %v", answer, err)
		}
		synctest.Wait()
		_, before := r.record(t)
		if before.State != rolelease.SendAccepting || calls != 1 {
			t.Fatalf("refused uncertainty=%+v calls=%d", before, calls)
		}
		r.store.beforeApply = nil
		rooms["KV_"+rolelease.LeaseBucket] = 100000
		clk.Advance(time.Second)
		synctest.Wait()
		_, after := r.record(t)
		if after.State != rolelease.SendUncertain || calls != 1 || !after.CreatedAt.Equal(before.CreatedAt) {
			t.Fatalf("negative control: uncertainty retried execution or lost transition: %+v calls=%d", after, calls)
		}
		r.cancel()
		synctest.Wait()
	})
}
