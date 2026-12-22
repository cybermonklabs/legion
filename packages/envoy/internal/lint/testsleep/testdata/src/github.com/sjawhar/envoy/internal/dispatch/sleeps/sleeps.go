// Package sleeps is a server package: its own code is not a test helper.
package sleeps

import "time"

// Settle waits for the server's own reason.
func Settle() {
	time.Sleep(time.Millisecond) // allowed: a non-test file of a package that is no test helper is the server's code, which the rule does not read
}

// Clock has a method of its own named Sleep.
type Clock struct{}

// Sleep is no time.Sleep.
func (Clock) Sleep(time.Duration) {}
