// Package store is a fixture of the sweeping-read inventory
// (internal/kvwatch/sweeping_reads_test.go, TestTheSweepingReadInventoryNamesWhatItsTableLacks):
// it is parsed, never built. It holds the fixture's one cache and its one copy sweep.
package store

import "github.com/sjawhar/envoy/internal/kvwatch"

// cache is the fixture's cache: its CompleteRead takes the kvwatch.Read.
type cache struct {
	copy *kvwatch.Copy[string]
}

// CompleteRead is the fixture's copy sweep: it sweeps c.copy at the read's completion.
func (c cache) CompleteRead(read kvwatch.Read) {
	c.copy.CompleteRead()
}
