package clocktest_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/clocktest"
	wait "github.com/sjawhar/envoy/internal/testwait"
)

// 3 sleeps.
func TestSettleFromOutside(t *testing.T) {
	time.Sleep(time.Millisecond)
	wait.Pause(time.Millisecond)
	pauses := []func(time.Duration){wait.Pause}
	_ = pauses
	clocktest.Settle(t, time.Millisecond)
}
