// Package testwait stands in for the module's waits: Pause, which the rule counts as a sleep, and
// Span, the named span it allows.
package testwait

import (
	"testing"
	"time"
)

// Pause holds its caller for d.
func Pause(d time.Duration) {
	time.Sleep(d) // allowed: internal/testwait is no package under internal/dispatch or cmd/dispatch
}

// Span holds the test for d, for the reason why.
func Span(t testing.TB, d time.Duration, why string) {}
