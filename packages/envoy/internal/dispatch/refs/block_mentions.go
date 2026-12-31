package refs

import (
	"maps"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ScannedBlocks selects top-level offsets covering every potentially resolved reference.
// A reference outside all listed blocks requires the whole-document reader.
func (i BlockIndex) ScannedBlocks(blocks []pmdoc.BlockOffset, held []Target, candidates []int) ([]int, bool) {
	if i.derived == nil {
		return nil, false
	}
	read := make(map[string]struct{}, len(i.derived.blocks)+len(i.links))
	maps.Copy(read, i.derived.blocks)
	linked := make(map[Target]struct{}, len(i.links))
	for _, link := range i.links {
		read[link.blockID] = struct{}{}
		linked[link.target] = struct{}{}
	}
	for _, target := range held {
		if _, found := linked[target]; !found {
			return nil, false
		}
	}
	var scan []int
	top, next := -1, 0
	mark := func(position int) {
		if len(scan) == 0 || scan[len(scan)-1] != position {
			scan = append(scan, position)
		}
	}
	for position, block := range blocks {
		if top < 0 || block.From > blocks[top].To {
			top = position
			if next < len(candidates) && candidates[next] < block.From {
				return nil, false
			}
			for next < len(candidates) && candidates[next] < block.To {
				mark(top)
				next++
			}
		}
		if _, found := read[block.ID]; found {
			mark(top)
		}
	}
	if next < len(candidates) {
		return nil, false
	}
	return scan, true
}
