//go:build race

package bytelru

import (
	"testing"
	tm "time"
)

// TestTesterPlantedRaceSleep is INFRA-7379's tester's negative control: a sleep through an
// aliased import in a file that no linux tag set of CI builds.
func TestTesterPlantedRaceSleep(t *testing.T) {
	t.Parallel()
	tm.Sleep(tm.Millisecond)
}
