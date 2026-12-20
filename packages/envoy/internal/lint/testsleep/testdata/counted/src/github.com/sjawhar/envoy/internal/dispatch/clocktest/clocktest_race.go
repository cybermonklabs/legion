//go:build race

package clocktest

import "time"

// settle holds a race build's helper: 4 sleeps, the last through a local that shadows the import,
// which the rule reads as the import in a file the build leaves out.
func settle(d time.Duration) {
	time.Sleep(d)
	<-time.Tick(d)
	pause := time.Sleep
	pause(d)
	time := clock{}
	time.Sleep(d)
}

// clock has a method of its own named Sleep.
type clock struct{}

func (clock) Sleep(time.Duration) {}
