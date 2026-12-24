// Package clocktest stands in for the fake clock, whose AfterFunc starts what it is handed on a
// goroutine of its own.
package clocktest

import "time"

// Fake is a fake clock.
type Fake struct{}

func (*Fake) AfterFunc(d time.Duration, f func()) *time.Timer {
	go f()
	return nil
}
