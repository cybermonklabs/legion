//go:build testhooks

package embed

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed/embedtest"
)

// After throttling backs the limiter off past rateLimitFloor, ResetForTest restores the floor
// interval and a fresh token bucket so the first call after a reset proceeds at once and the gap to
// the following call is rateLimitFloor rather than the pre-reset backoff. Negative control: no
// reset, and the throttled rate stays.
func TestRateLimitedEmbedderResetForTestStartsAtTheFloor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		throttleErr := embedtest.FakeThrottleError{Code: "ThrottlingException"}
		inner := &countingEmbedder{errs: []error{throttleErr, throttleErr, nil, nil}}
		limiter := NewRateLimitedEmbedder(inner)

		ctx := context.Background()
		for range 2 {
			if _, err := limiter.Embed(ctx, []string{"x"}, InputDocument); err == nil {
				t.Fatal("expected throttle error from countingEmbedder")
			}
		}
		throttled := limiter.Interval()
		if throttled != 4*rateLimitFloor {
			t.Fatalf("Interval() after two throttles = %v, want %v", throttled, 4*rateLimitFloor)
		}

		if err := limiter.ResetForTest(ctx); err != nil {
			t.Fatalf("ResetForTest: %v", err)
		}
		if got := limiter.Interval(); got != rateLimitFloor {
			t.Fatalf("Interval() after ResetForTest = %v, want %v", got, rateLimitFloor)
		}

		beforeResetCalls := time.Now()
		for range 2 {
			if _, err := limiter.Embed(ctx, []string{"x"}, InputDocument); err != nil {
				t.Fatalf("Embed after ResetForTest: %v", err)
			}
		}
		if len(inner.calls) != 4 {
			t.Fatalf("calls = %d, want 4", len(inner.calls))
		}
		if firstWait := inner.calls[2].Sub(beforeResetCalls); firstWait != 0 {
			t.Errorf("first call after ResetForTest waited %v, want 0 (fresh burst token)", firstWait)
		}
		if gap := inner.calls[3].Sub(inner.calls[2]); gap != rateLimitFloor {
			t.Errorf("gap between calls after ResetForTest = %v, want %v", gap, rateLimitFloor)
		}
	})
}
