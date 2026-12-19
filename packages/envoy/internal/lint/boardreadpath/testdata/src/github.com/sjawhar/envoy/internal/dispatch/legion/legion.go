// Package legion holds the rules the board calls.
package legion

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
)

// Column is the column an issue stands in, which grows the facts itself.
func Column(facts metrics.IssueFacts, start time.Time) metrics.IssueFacts {
	return facts.Grown(start, time.Now()) // allowed: a method call through a value is no call of the metrics package
}

// Waiting computes the population on the read path.
func Waiting(project string) int {
	return len(metrics.ReadProject(project).Issues) // want `^boardreadpath: the board's read path computes a fact \(a call of metrics\.ReadProject\):`
}

// Wait is how long a card has waited.
func Wait(since time.Time) time.Duration {
	return time.Since(since) // allowed: a length that names no stored fact
}

// Every computes every project's facts on the read path, through legionfacts.
func Every() int {
	return len(legionfacts.Compute()) // want `^boardreadpath: the board's read path computes a fact \(a call of legionfacts\.Compute\):`
}
