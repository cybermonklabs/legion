// Package fixtures is a test helper by HelperPackages alone: no element of its import path ends in
// "test".
package fixtures

import "time"

// Settle holds the test that calls it.
func Settle() {
	time.Sleep(time.Millisecond) // want `^testsleep: internal/dispatch/fixtures/fixtures\.go sleeps \(time\.Sleep\), and sleeps\.txt does not list the file`
}
