package retry

import (
	"testing"
	"time"
)

// TestTesterPlantedReceive is INFRA-7379's tester's negative control: a sleep written as a
// receive from time.After in a _linux_test.go file that sleeps.txt does not list.
func TestTesterPlantedReceive(t *testing.T) {
	t.Parallel()
	<-time.After(time.Millisecond)
}
