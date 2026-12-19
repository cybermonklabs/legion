package clocktest

import (
	"testing"
	. "time"
)

// naps has a field of its own named Sleep, and napper a method: neither is time.Sleep.
type (
	naps   struct{ Sleep func(Duration) }
	napper struct{}
)

func (napper) Sleep(Duration) {}

// 4 sleeps.
func TestADotImport(t *testing.T) {
	Sleep(Millisecond)
	<-After(Millisecond)
	_, _ = <-Tick(Millisecond)
	t.Log(<-After(Millisecond))
	_ = naps{Sleep: Sleep}
	napper{}.Sleep(Millisecond)
}

// A label named Sleep is no reference to time.Sleep: 0 sleeps.
func TestALabelNamedSleep(t *testing.T) {
Sleep:
	for range 1 {
		break Sleep
	}
}
