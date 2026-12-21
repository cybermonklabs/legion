package refs

import (
	"testing"
	"time"
)

// A planted code-rule violation (parity control, not for merge).
func TestPlantedSleep(t *testing.T) {
	time.Sleep(time.Millisecond)
	time.Sleep(time.Millisecond) //nolint:testsleep
}
