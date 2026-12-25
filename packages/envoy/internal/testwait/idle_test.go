package testwait

import (
	"testing"
	"time"
)

func TestABubblesDeadlineIsTheBinarysWholeTimeoutAfterItStartsHoweverLateItStarts(t *testing.T) {
	t.Parallel()
	timeout, bounded := timeoutFlag()
	Bubble(t, func(t testing.TB) {
		deadline, set := t.Deadline()
		if set != bounded {
			t.Fatalf("the bubble's deadline is set %t, want %t as the test binary's -test.timeout %s gives", set, bounded, timeout)
		}
		if got := time.Until(deadline); set && got != timeout {
			t.Fatalf("the bubble's deadline is %s after it starts, on its clock, want the test binary's whole -test.timeout %s: the real time the binary spent before the bubble began must not shorten the bubble's waits", got, timeout)
		}
	})
}
