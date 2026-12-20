//go:build race

package clocktest

import (
	"testing"
	"time"
)

// 1 sleep.
func TestUnderTheRaceDetector(t *testing.T) {
	time.Sleep(time.Millisecond)
}
