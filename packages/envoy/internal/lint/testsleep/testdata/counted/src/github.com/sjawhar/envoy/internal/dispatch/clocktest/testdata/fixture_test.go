package fixture

import (
	"testing"
	"time"
)

// go builds no package under a testdata directory, and neither counts this file.
func TestAFixture(t *testing.T) {
	time.Sleep(time.Millisecond)
}
