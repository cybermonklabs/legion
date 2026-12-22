// Package journaltest is what package api's tests hand the journal. No non-test file imports it,
// so no route makes a value of its types, though each writes a file or runs what it embeds.
package journaltest

import (
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/journal"
)

// fileClock ticks by writing a file.
type fileClock struct{}

func (fileClock) Tick() {
	_ = os.WriteFile("steps.ticks", nil, 0o600)
}

// Clock is a journal clock for a test.
func Clock() journal.Clock {
	return fileClock{}
}

// heldSink takes a key through the sink it embeds, a method no summary lists.
type heldSink struct {
	journal.Sink
}

// Sink is s, held for a test.
func Sink(s journal.Sink) journal.Sink {
	return heldSink{Sink: s}
}
