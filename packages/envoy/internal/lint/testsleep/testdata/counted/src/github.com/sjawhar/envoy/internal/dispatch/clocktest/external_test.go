package clocktest_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/clocktest"
	wait "github.com/sjawhar/envoy/internal/testwait"
)

// 2 sleeps.
func TestSettleFromOutside(t *testing.T) {
	time.Sleep(time.Millisecond)
	wait.Pause(time.Millisecond)
	clocktest.Settle(t, time.Millisecond)
}
