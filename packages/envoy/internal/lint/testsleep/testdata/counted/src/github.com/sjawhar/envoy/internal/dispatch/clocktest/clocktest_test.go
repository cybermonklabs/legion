package clocktest

import (
	"testing"
	clock "time"
)

// 4 sleeps.
func TestSettle(t *testing.T) {
	d := clock.Millisecond
	clock.Sleep(d)
	(<-clock.After(d))
	defer clock.Sleep(d)
	done := make(chan struct{})
	go func() {
		defer close(done)
		clock.Sleep(d)
	}()
	<-done
	Settle(t, d)
}
