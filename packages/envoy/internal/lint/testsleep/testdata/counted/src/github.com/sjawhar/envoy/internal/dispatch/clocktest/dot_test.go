package clocktest

import (
	"testing"
	. "time"
)

// 3 sleeps.
func TestADotImport(t *testing.T) {
	Sleep(Millisecond)
	<-After(Millisecond)
	_, _ = <-Tick(Millisecond)
	t.Log(<-After(Millisecond))
}
