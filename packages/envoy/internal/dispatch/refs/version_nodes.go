package refs

import (
	"cmp"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

type versionNodes struct {
	blocks   []pmdoc.BlockOffset
	refKey   string
	repeated map[string]int
	every    bool
}

func everyBlock(blocks []pmdoc.BlockOffset) versionNodes {
	return versionNodes{blocks: blocks, every: true}
}

func (n versionNodes) node(position int) bool {
	if n.every {
		return true
	}
	id := n.blocks[position].ID
	if !blockIDIndexable(id) {
		return false
	}
	first, repeated := n.repeated[id]
	return !repeated || first == position
}

func (n versionNodes) fits(position int) bool {
	return blockIDFits(n.refKey, n.blocks[position].ID)
}

func (n versionNodes) id(position int) string {
	return n.blocks[position].ID
}

func blockIDIndexable(id string) bool {
	return id != "" && text.Storable(id) && len(id) <= text.MaxBlockIDBytes
}

func longBlockID(id string) bool {
	return id != "" && text.Storable(id) && len(id) > text.MaxBlockIDBytes
}

func repeatedBlockIDs(blocks []pmdoc.BlockOffset) map[string]int {
	order := make([]int32, 0, len(blocks))
	for position, block := range blocks {
		if blockIDIndexable(block.ID) {
			order = append(order, int32(position))
		}
	}
	slices.SortFunc(order, func(a, b int32) int {
		return cmp.Or(strings.Compare(blocks[a].ID, blocks[b].ID), cmp.Compare(a, b))
	})
	var repeated map[string]int
	for at := 1; at < len(order); at++ {
		id := blocks[order[at]].ID
		if blocks[order[at-1]].ID != id {
			continue
		}
		if repeated == nil {
			repeated = map[string]int{}
		}
		if _, held := repeated[id]; !held {
			repeated[id] = int(order[at-1])
		}
	}
	return repeated
}
