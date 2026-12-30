package upkeep_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep/parentcopy"
)

func init() {
	joinedParent = func(t *testing.T, f *fixture) joinedWorker {
		leases := storetest.RawLeases(t, f.Pool)
		id := uuid.New()
		hold, err := duty.TryHold(t.Context(), leases, parentcopy.HoldName, id, duty.HoldOptions{
			TTL: time.Minute, Renew: 5 * time.Second, Margin: 2 * time.Second,
		})
		must(t, err)
		if hold == nil {
			t.Fatal("search upkeep hold was not available")
		}
		t.Cleanup(func() { _ = hold.Release(context.Background()) })
		return parentcopy.NewTestWorker(leases, id)
	}
}
