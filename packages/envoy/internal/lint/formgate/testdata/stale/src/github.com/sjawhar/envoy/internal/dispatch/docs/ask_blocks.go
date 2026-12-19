package docs

import "github.com/sjawhar/envoy/internal/dispatch/asks"

// createAskBlock no longer opens an ask.
func createAskBlock(exec func(string, ...any)) { // want `^formgate: formgate\.AskOpeningWriterCensus names createAskBlock in internal/dispatch/docs/ask_blocks\.go, which writes no statement that opens an ask there`
	exec(`update asks set state = 'answered' where id = $1`)
}

// restoreRetractedAsk builds another change than the census names.
func restoreRetractedAsk() asks.Change { // want `^formgate: formgate\.AskOpeningChangeCensus names asks\.Restored: restoreRetractedAsk in internal/dispatch/docs/ask_blocks\.go, which builds no such change there`
	return asks.Answered()
}
