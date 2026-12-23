// Package nogotest is the fixture of nogocheck.test.sh: a test helper package of internal/dispatch,
// whose files testsleep reads (its import path holds an element that ends in "test").
package nogotest

import "time"

// Wait sleeps behind //nolint comments, which silence no finding of a code rule.
func Wait() {
	time.Sleep(time.Millisecond) //nolint:testsleep
	time.Sleep(time.Millisecond) //nolint
}
