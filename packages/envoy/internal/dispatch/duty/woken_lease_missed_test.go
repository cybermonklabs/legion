package duty_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWokenLoopReportsARefusedLeaseOnly(t *testing.T) {
	t.Parallel()
	events := make(chan string, 4)
	lease := &fakeLease{refusals: 1}
	cancel, done := runLoop(duty.WokenLoop{
		Lease:       "lease-missed-test",
		Retry:       time.Millisecond,
		LeaseMissed: func() { events <- "missed" },
		Pass: func(context.Context) time.Time {
			events <- "ran"
			return time.Time{}
		},
		Idle: func() { events <- "idle" },
	}, lease.exclusive)
	defer func() {
		cancel()
		testwait.Receive(t, "WokenLoop stopped", done)
	}()
	for _, want := range []string{"missed", "ran", "idle"} {
		if got := testwait.Receive(t, "lease attempt, pass or idle", events); got != want {
			t.Fatalf("next loop event = %q, want %q", got, want)
		}
	}
}
