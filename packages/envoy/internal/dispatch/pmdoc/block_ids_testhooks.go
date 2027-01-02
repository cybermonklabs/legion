//go:build testhooks

package pmdoc

import (
	"maps"
	"slices"
)

// ListForTest is every id of ids, in order.
func (ids *DistinctBlockIDs) ListForTest() []string {
	joined := *ids
	joined.join()
	return slices.Sorted(maps.Keys(joined.held))
}

func SetBlockIDGenerator(mint func() string) {
	blockIDGenerator.Lock()
	defer blockIDGenerator.Unlock()
	if mint == nil {
		blockIDGenerator.mint = newBlockID
		return
	}
	blockIDGenerator.mint = mint
}
