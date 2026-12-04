package retry

import (
	"testing"
	"time"
)

// TestTesterValueSleep is INFRA-7379's tester's negative control: time.Sleep taken as a value in a
// test file that sleeps.txt does not list.
func TestTesterValueSleep(t *testing.T) {
	t.Parallel()
	f := time.Sleep
	f(time.Millisecond)
}
