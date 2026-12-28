package docs

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"

// createAskBlock opens an ask.
func createAskBlock(exec func(string, ...any)) {
	exec(`insert into asks (id, state) values ($1, 'open')`) // allowed: a writer formgate.AskOpeningWriterCensus names
}

// restoreRetractedAsk restores a retracted ask to the state it held.
func restoreRetractedAsk(state string) asks.Change {
	return asks.Restored(state) // allowed: a change formgate.AskOpeningChangeCensus names
}
