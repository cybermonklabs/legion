package nested

import (
	"testing"
	"time"
)

// A module of its own is no package of this module, and neither counts this file.
func TestANestedModule(t *testing.T) {
	time.Sleep(time.Millisecond)
}
