package clocktest

import (
	"testing"
	"time"
)

// go ignores a file whose name starts with _, and neither counts this file.
func TestADraft(t *testing.T) {
	time.Sleep(time.Millisecond)
}
