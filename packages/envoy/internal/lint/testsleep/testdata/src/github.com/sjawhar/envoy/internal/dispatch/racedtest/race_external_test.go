//go:build race

package racedtest_test

import (
	"testing"
	"time"
)

func TestUnderTheRaceDetectorFromOutside(t *testing.T) {
	<-time.After(time.Millisecond)
}
