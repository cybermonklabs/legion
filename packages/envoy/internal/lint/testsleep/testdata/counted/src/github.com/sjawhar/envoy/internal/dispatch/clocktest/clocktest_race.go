//go:build race

package clocktest

import "time"

// settle holds a race build's helper: 2 sleeps.
func settle(d time.Duration) {
	time.Sleep(d)
	<-time.Tick(d)
}
