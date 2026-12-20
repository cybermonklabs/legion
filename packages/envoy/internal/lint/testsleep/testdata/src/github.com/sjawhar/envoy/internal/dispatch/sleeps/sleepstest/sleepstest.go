// Package sleepstest is a test helper: an element of its import path ends in "test".
package sleepstest

import "time"

// Settle holds the test that calls it.
func Settle() {
	time.Sleep(time.Millisecond) // want `^testsleep: internal/dispatch/sleeps/sleepstest/sleepstest\.go sleeps \(time\.Sleep\), and sleeps\.txt does not list the file`
}
