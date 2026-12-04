package sleeps

import (
	"testing"
	"time"
)

// The list allows this file 3 sleeps.
func TestAListedFileUnderItsCount(t *testing.T) {
	time.Sleep(time.Millisecond) // allowed: sleeps.txt allows the file 3 sleeps, and it holds 2
	time.Sleep(time.Millisecond) // allowed: a file under its count is not reported
}
