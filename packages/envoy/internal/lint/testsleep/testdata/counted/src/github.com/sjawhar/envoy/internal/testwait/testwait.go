// Package testwait stands in for the module's waits: Pause, which the rule counts as a sleep, and
// Span, the named span it allows.
package testwait

import (
	"testing"
	"time"
)

// Pause holds its caller for d.
func Pause(d time.Duration) { time.Sleep(d) }

// Span holds the test for d, for the reason why.
func Span(t testing.TB, d time.Duration, why string) {}

// Meter has a method of its own named Pause.
type Meter struct{}

// Pause is no testwait.Pause.
func (Meter) Pause(time.Duration) {}
