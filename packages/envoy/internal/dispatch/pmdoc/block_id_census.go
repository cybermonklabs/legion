package pmdoc

import (
	"fmt"
	"hash/maphash"
	"slices"
	"strings"
)

// BlockIDCensus retains live block IDs and top-level boundaries, without block text.
// Its open-addressed table holds one 32-bit first-holder index per slot; only
// repeated IDs need separate counts. ID strings belong to the live document.
type BlockIDCensus struct {
	ids      [][]string
	held     int
	ends     []uint32
	slots    []uint32
	repeated map[uint32]uint32
	repair   []int
	marks    markCensus

	strictRefused bool
}

var censusSeed = maphash.MakeSeed()

const (
	censusChunkBits = 7
	censusChunk     = 1 << censusChunkBits
)

// Blocks returns the number of top-level blocks the census walked.
func (c BlockIDCensus) Blocks() int { return len(c.ends) }

// Count returns the number of carriers of id, including nested blocks.
func (c BlockIDCensus) Count(id string) int {
	if len(c.slots) == 0 {
		return 0
	}
	first := c.slots[c.slotOf(id)]
	if first == 0 {
		return 0
	}
	if count := c.repeated[first]; count != 0 {
		return int(count)
	}
	return 1
}

// RepairBlocks returns the top-level ordinals whose missing or repeated IDs a
// whole-document stamp would replace. The returned slice belongs to the census.
func (c BlockIDCensus) RepairBlocks() []int { return c.repair }

// StrictReaderRefuses reports whether the walk passed text content that
// ReadInTransaction refuses and the readers of untouched blocks pass over.
func (c BlockIDCensus) StrictReaderRefuses() bool { return c.strictRefused }

func (c BlockIDCensus) id(index int) string {
	return c.ids[index>>censusChunkBits][index&(censusChunk-1)]
}

func (c *BlockIDCensus) addID(id string) {
	if c.held&(censusChunk-1) == 0 {
		c.ids = append(c.ids, make([]string, censusChunk))
	}
	c.ids[c.held>>censusChunkBits][c.held&(censusChunk-1)] = id
	c.held++
}

func (c BlockIDCensus) blockIDs(index int) (start, end int) {
	if index < 0 || index >= len(c.ends) {
		return 0, 0
	}
	if index > 0 {
		start = int(c.ends[index-1])
	}
	return start, int(c.ends[index])
}

func (c BlockIDCensus) firstBlock(id string) (int, bool) {
	if len(c.slots) == 0 {
		return 0, false
	}
	slot := c.slots[c.slotOf(id)]
	if slot == 0 {
		return 0, false
	}
	block, _ := slices.BinarySearch(c.ends, slot)
	return block, true
}

func (c BlockIDCensus) repairs(index int) bool {
	_, found := slices.BinarySearch(c.repair, index)
	return found
}

func (c BlockIDCensus) slotOf(id string) uint64 {
	mask := uint64(len(c.slots) - 1)
	at := maphash.String(censusSeed, id) & mask
	for c.slots[at] != 0 && c.id(int(c.slots[at])-1) != id {
		at = (at + 1) & mask
	}
	return at
}

func (c *BlockIDCensus) index(stamped []bool) {
	if c.held == 0 {
		c.repair = repairBlocksOf(stamped, nil)
		return
	}
	size := 8
	for size*3 < c.held*4 {
		size *= 2
	}
	c.slots = make([]uint32, size)
	block := 0
	for index := range c.held {
		for block+1 < len(c.ends) && index >= int(c.ends[block]) {
			block++
		}
		at := c.slotOf(c.id(index))
		if c.slots[at] == 0 {
			c.slots[at] = uint32(index + 1)
			continue
		}
		if c.repeated == nil {
			c.repeated = make(map[uint32]uint32)
		}
		first := c.slots[at]
		if count := c.repeated[first]; count == 0 {
			c.repeated[first] = 2
		} else {
			c.repeated[first] = count + 1
		}
		if block < len(stamped) {
			stamped[block] = true
		}
	}
	c.repair = repairBlocksOf(stamped, c.repair)
}

func repairBlocksOf(stamped []bool, dst []int) []int {
	for index, mark := range stamped {
		if mark {
			dst = append(dst, index)
		}
	}
	return dst
}

// BlockIDCensus reads every stored block ID in one streaming pass, including
// nested block IDs, and records the blocks a whole-document stamp would change
// and the places of the marks that anchor a comment, a suggestion or an ask.
func (f *LiveFinder) BlockIDCensus() (BlockIDCensus, error) {
	census := BlockIDCensus{}
	var stamped []bool
	if len(f.runs) == 0 && f.fragment != nil {
		if top := f.fragment.Len(); top > 0 {
			stamped = make([]bool, 0, top)
			census.ends = make([]uint32, 0, top)
		}
	}
	depth, missing := 0, false
	var runs markRuns
	closeBlock := func(mark bool) {
		census.marks.endBlock(uint32(len(stamped)), &runs)
		stamped = append(stamped, mark)
		census.ends = append(census.ends, uint32(census.held))
	}
	walk := f.walk()
	walk.intoLeaves = true
	walk.liveText = runs.liveText
	walk.enterElement = func(element elementView, _ int) error {
		if depth == 0 {
			missing = false
		}
		depth++
		if isInlineNodeType(element.name()) {
			return nil
		}
		id := element.id()
		if id == "" || strings.IndexByte(id, 0) >= 0 {
			missing = true
			return nil
		}
		census.addID(id)
		return nil
	}
	walk.leaveElement = func(elementView, int, int) error {
		depth--
		if depth == 0 {
			closeBlock(missing)
		}
		return nil
	}
	walk.closeTextNode = func(int, int) error {
		if depth == 0 {
			closeBlock(false)
		}
		return nil
	}
	if err := walk.run(); err != nil {
		return BlockIDCensus{}, err
	}
	census.strictRefused = walk.live.strictRefused
	census.index(stamped)
	return census, nil
}

// EnsureBlockIDsSparse path-copies ID repairs because an edit's before tree can
// share every untouched node. Unread blocks must not need repairs.
func EnsureBlockIDsSparse(doc *SparseDocument, census BlockIDCensus) (*SparseDocument, int, error) {
	return ensureBlockIDsSparse(doc, census, MintBlockID)
}

func ensureBlockIDsSparse(sparse *SparseDocument, census BlockIDCensus, mint func() string) (*SparseDocument, int, error) {
	doc := sparse.node()
	if doc == nil {
		return sparse, 0, nil
	}
	next, stamped := doc, 0
	seen := sparseBlockIDs{census: census, passed: make([]uint64, (census.Blocks()+63)/64)}
	for at, child := range doc.Children {
		if !child.unfilled() {
			repaired, wrote := stampBlockIDsCopy(child, &seen, mint)
			if wrote > 0 {
				if next == doc {
					copy := *doc
					copy.Children = slices.Clone(doc.Children)
					next = &copy
				}
				next.Children[at] = repaired
				stamped += wrote
			}
			continue
		}
		index := child.standInIndex()
		if index < 0 || index >= census.Blocks() {
			return nil, 0, fmt.Errorf("%w: unread block %d has no census", ErrStandIn, index)
		}
		if census.repairs(index) {
			return nil, 0, fmt.Errorf("%w: block %d needs an ID repair and was not read", ErrStandIn, index)
		}
		start, end := census.blockIDs(index)
		if start == end {
			continue
		}
		if seen.hasPassed(index) {
			return nil, 0, fmt.Errorf("%w: block %d repeats the unread carrier of ID %q", ErrStandIn, index, census.id(start))
		}
		if _, taken := seen.pending[index]; taken {
			for ordinal := start; ordinal < end; ordinal++ {
				if id := census.id(ordinal); seen.filled[id] {
					return nil, 0, fmt.Errorf("%w: block %d carries ID %q claimed by a block before it", ErrStandIn, index, id)
				}
			}
		}
		seen.pass(index)
	}
	if next == doc {
		return sparse, 0, nil
	}
	return sparse.derived(next), stamped, nil
}

func stampBlockIDsCopy(node *Node, seen blockIDClaims, mint func() string) (*Node, int) {
	next, stamped := node, 0
	if id, replace := claimBlockID(node, seen, mint); replace {
		cloned := *node
		cloned.Attrs = cloned.Attrs.withID(id)
		cloned.Children = slices.Clone(node.Children)
		next, stamped = &cloned, 1
	}
	for index, child := range node.Children {
		repaired, wrote := stampBlockIDsCopy(child, seen, mint)
		if wrote == 0 {
			continue
		}
		if next == node {
			cloned := *node
			cloned.Children = slices.Clone(node.Children)
			next = &cloned
		}
		next.Children[index] = repaired
		stamped += wrote
	}
	return next, stamped
}

type sparseBlockIDs struct {
	census  BlockIDCensus
	filled  map[string]bool
	passed  []uint64
	pending map[int]struct{}
}

func (s *sparseBlockIDs) claim(id string) bool {
	if s.filled[id] {
		return false
	}
	block, carried := s.census.firstBlock(id)
	if carried && s.hasPassed(block) {
		return false
	}
	if s.filled == nil {
		s.filled = make(map[string]bool)
	}
	s.filled[id] = true
	if carried {
		if s.pending == nil {
			s.pending = make(map[int]struct{})
		}
		s.pending[block] = struct{}{}
	}
	return true
}

func (s *sparseBlockIDs) hasPassed(index int) bool {
	return index >= 0 && index>>6 < len(s.passed) && s.passed[index>>6]&(1<<(index&63)) != 0
}

func (s *sparseBlockIDs) pass(index int) {
	if index >= 0 && index>>6 < len(s.passed) {
		s.passed[index>>6] |= 1 << (index & 63)
	}
}

// RepeatedBlockIDSparse gives the whole check's verdict while counting only IDs
// named by the operation; unread blocks supply their IDs from the census.
func RepeatedBlockIDSparse(live, next *SparseDocument, named *Node, census BlockIDCensus) error {
	wanted := map[string]int{}
	walkBlockIDs(named, func(id string) bool {
		wanted[id] = 0
		return true
	})
	if len(wanted) == 0 {
		return nil
	}
	return repeatedBlockID(sparseBlockIDCounts(live.node(), census, wanted), sparseBlockIDCounts(next.node(), census, wanted), named)
}

func sparseBlockIDCounts(doc *Node, census BlockIDCensus, wanted map[string]int) map[string]int {
	counts := make(map[string]int, len(wanted))
	if doc == nil {
		return counts
	}
	for _, child := range doc.Children {
		if child.unfilled() {
			start, end := census.blockIDs(child.standInIndex())
			for at := start; at < end; at++ {
				if id := census.id(at); containsID(wanted, id) {
					counts[id]++
				}
			}
			continue
		}
		walkBlockIDs(child, func(id string) bool {
			if containsID(wanted, id) {
				counts[id]++
			}
			return true
		})
	}
	return counts
}

// HoldsBlockID is whether a block of d carries id. Its unread blocks carry the ids census holds.
func (d *SparseDocument) HoldsBlockID(census BlockIDCensus, id string) bool {
	return id != "" && sparseBlockIDCounts(d.node(), census, map[string]int{id: 0})[id] > 0
}

func containsID(ids map[string]int, id string) bool {
	_, held := ids[id]
	return held
}
