//go:build race

package racedtest

import (
	"testing"
	"time"
)

// raceEnabled reports that the package was built with the race detector.
const raceEnabled = true

func TestUnderTheRaceDetector(t *testing.T) {
	time.Sleep(time.Millisecond)
}
