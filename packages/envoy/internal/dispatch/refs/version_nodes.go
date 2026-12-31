package refs

import (
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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
	buffer := takeBlockPositions(len(blocks))
	defer putBlockPositions(buffer)
	_, repeated := blockIDOrder(versionNodes{blocks: blocks}, buffer[:0])
	return repeated
}
