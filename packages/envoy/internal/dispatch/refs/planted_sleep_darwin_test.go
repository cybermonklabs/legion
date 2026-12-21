package refs

import (
	"testing"
	"time"
)

// A planted code-rule violation in a file no linux build compiles (parity control, not for merge).
func TestPlantedSleepOnDarwin(t *testing.T) {
	time.Sleep(time.Millisecond)
}
