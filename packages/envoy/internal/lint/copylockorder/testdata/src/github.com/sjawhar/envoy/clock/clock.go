// Package clock stands in for the module's clock, whose AfterFunc runs what it is handed on a
// goroutine of its own.
package clock

import "time"

// Clock is a clock.
type Clock interface {
	AfterFunc(d time.Duration, f func()) *time.Timer
}

// Real is the real clock.
type Real struct{}

func (Real) AfterFunc(d time.Duration, f func()) *time.Timer { return time.AfterFunc(d, f) }
