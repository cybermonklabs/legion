package docs

import "github.com/sjawhar/envoy/internal/dispatch/asks"

// createAskBlock no longer opens an ask.
func createAskBlock(exec func(string, ...any)) { // want `^formgate: formgate\.AskOpeningWriterCensus names createAskBlock in internal/dispatch/docs/ask_blocks\.go, which writes no statement that opens an ask there`
	exec(`update asks set state = 'answered' where id = $1`)
}

// restoreRetractedAsk restores a retracted ask to the state it held.
func restoreRetractedAsk(state string) asks.Change {
	return asks.Restored(state) // allowed: a change formgate.AskOpeningChangeCensus names
}
