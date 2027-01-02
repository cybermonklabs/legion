package docupload

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const alikeWithin = 64

// alike says whether s reads as the stored blocks in its place. They then keep their text, whatever
// backslashes the upload has.
func (s *stretch) alike() bool {
	if s.inner != nil {
		s.inner = slices.DeleteFunc(s.inner, (*stretch).alike)
		return len(s.inner) == 0
	}
	stored := s.in.blocks[s.from:s.to]
	return slices.EqualFunc(stored, s.blocks, func(block, read *pmdoc.Node) bool { return readsAs(bare(block), read) })
}

func readsAs(block, read *pmdoc.Node) bool {
	return block.Equal(read) && slices.Equal(typedIDs(block), typedIDs(read))
}

func typedIDs(block *pmdoc.Node) []string {
	var ids []string
	pmdoc.Walk(block, func(node *pmdoc.Node) bool {
		if pmdoc.IsTypedBlock(node.Type) {
			ids = append(ids, node.ID())
		}
		return true
	})
	return ids
}

// beside are the changes that make the blocks of a whole text of the stored ones, where a stored block
// that reads the same stays. ok is false where no block stays.
func beside(kept, blocks []*pmdoc.Node) (changes []doctext.Change, ok bool) {
	stored := make([]*pmdoc.Node, len(kept))
	for index, block := range kept {
		if block != nil {
			stored[index] = bare(block)
		}
	}
	from, first := 0, 0
	replace := func(to, last int) {
		if to > from || last > first {
			changes = append(changes, doctext.Change{From: from, To: to, Blocks: blocks[first:last:last]})
		}
	}
	for next := 0; next < len(blocks); next++ {
		for at := from; at < min(len(kept), from+alikeWithin); at++ {
			if stored[at] != nil && readsAs(stored[at], blocks[next]) {
				replace(at, next)
				from, first, ok = at+1, next+1, true
				break
			}
		}
	}
	replace(len(kept), len(blocks))
	return changes, ok
}
