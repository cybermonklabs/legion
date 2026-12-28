package docs

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"

// WriteRestoredAsks writes withdrawn asks open again.
func WriteRestoredAsks(ids []string) []asks.Settled {
	var settled []asks.Settled
	for _, id := range ids {
		settled = append(settled, asks.Settle(id, asks.Reopened())) // allowed: a change formgate.AskOpeningChangeCensus names
	}
	return settled
}
