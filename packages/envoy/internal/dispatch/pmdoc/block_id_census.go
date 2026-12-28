package pmdoc

import (
	"fmt"
	"hash/maphash"
	"slices"
	"strings"
)

// The block-id census: a write stamps the document it stores
// (EnsureBlockIDsCount) and refuses a write that would name one id twice (RepeatedBlockID), and
// both read every block id of the document. An agent edit reads only the blocks it touches, so it
// takes the ids of the blocks it did not read from one streamed pass over the live document
// instead, which holds a table of its ids and nothing of its text.

// BlockIDCensus is every block id of a live document, read in one streamed pass
// (LiveFinder.BlockIDCensus): what a sparse document of it needs to be stamped
// (EnsureBlockIDsSparse) and judged (RepeatedBlockIDSparse) exactly as the whole document is.
//
// It holds each id as the live document's own string, in document order, and a 32-bit index per
// slot in the table that finds them. Counts greater than one are kept only for repeated ids.
// The top-level block boundaries and the blocks a stamp would write into are held separately.
// No id's text is copied, and nothing it holds is in proportion to the document's text.
//
// The zero BlockIDCensus is the census of a document with no blocks, which no document is: a
// caller takes one from the pass.
type BlockIDCensus struct {
	// ids is every stored block id of the document, in document order, nested blocks' included,
	// each the live document's own string, held in chunks of censusChunk that the pass fills and
	// never copies: one slice grown by appending reallocates and copies, and costs several times
	// what it ends up holding.
	ids [][]string
	// held is how many ids those chunks hold.
	held int
	// ends[i] is where block i's ids end in ids, so block i's own are ids[ends[i-1]:ends[i]] and
	// len(ends) is how many top-level blocks the document holds. Like a slot's id index, each
	// boundary is a 32-bit index into ids.
	ends []uint32
	// slots is the table those ids are found and counted in (index), empty for a document
	// carrying none.
	slots []uint32
	// repeated holds counts only for ids carried more than once, keyed by their first index
	// plus one (the value in slots). An id present in slots but absent here occurs once.
	repeated map[uint32]uint32
	// repair is the top-level index of each block EnsureBlockIDsCount would stamp anything in,
	// ascending: one holding a block with no stored id, or one whose id a block before it in
	// document order carries.
	repair []int
}

// The census's table: open addressing over the document's ids, one 32-bit index a slot and under
// three quarters full. A slot holds the index into ids of the id's first holder, plus one; an
// empty slot is 0, which no holder's slot is. Only repeated ids need a separate count.
//
// A hash of the id's text names the slot a probe starts at, and the probe compares the text of
// every id it passes (slotOf): two ids whose hashes meet are told apart there, so a collision
// costs a comparison and changes no answer the census gives.

// censusSeed is the seed an id's text is hashed with, drawn once for the process: a document's
// block ids are whatever a browser wrote, so a seed of this process's own keeps a document full of
// ids that hash alike from making the table's probes long.
var censusSeed = maphash.MakeSeed()

// censusChunk is how many ids one chunk of the census's id list holds: a chunk costs two words an
// id, a document wastes less than one chunk, and an id is read by two shifts (id).
const (
	censusChunkBits = 7
	censusChunk     = 1 << censusChunkBits
)

// Blocks is how many top-level blocks the live document holds, as a sparse document of it stands
// a block in for each (LiveFinder.BlockBounds counts them the same way).
func (c BlockIDCensus) Blocks() int {
	return len(c.ends)
}

// Count is how many blocks of the live document carry id, nested blocks included: 0 for an id no
// block carries, and more than 1 for one the document repeats until a stamp repairs it.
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

// RepairBlocks is the top-level index of each block a stamp of the whole document would write an
// id into, ascending: a block holding a block with no stored id, or one whose id a block before it
// carries. An edit fills those blocks, so that the stamp of its sparse document writes the ids the
// stamp of the whole document writes, and writes them in the blocks that hold them.
//
// The slice is the census's own; a caller that keeps it past the census copies it.
func (c BlockIDCensus) RepairBlocks() []int {
	return c.repair
}

// id is the stored block id at index, in document order.
func (c BlockIDCensus) id(index int) string {
	return c.ids[index>>censusChunkBits][index&(censusChunk-1)]
}

// addID puts id at the end of the ids, in a new chunk where the last one is full.
func (c *BlockIDCensus) addID(id string) {
	if c.held&(censusChunk-1) == 0 {
		c.ids = append(c.ids, make([]string, censusChunk))
	}
	c.ids[c.held>>censusChunkBits][c.held&(censusChunk-1)] = id
	c.held++
}

// blockIDs is where the ids of the live document's top-level block index begin and end, which a
// caller reads with id: an empty range for an index the document has no block at.
func (c BlockIDCensus) blockIDs(index int) (start, end int) {
	if index < 0 || index >= len(c.ends) {
		return 0, 0
	}
	start = 0
	if index > 0 {
		start = int(c.ends[index-1])
	}
	return start, int(c.ends[index])
}

// firstBlock is the top-level index of the block holding the first carrier of id in document
// order, and false for an id no block of the live document carries: the block whose ids hold the
// id's first index, found by a binary search over ends.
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

// repairs reports whether a stamp of the whole document writes into the live document's
// top-level block index (RepairBlocks).
func (c BlockIDCensus) repairs(index int) bool {
	_, found := slices.BinarySearch(c.repair, index)
	return found
}

// slotOf is where id stands in the table, or the empty slot it would take: the slot its hash
// names, and the slots after it in turn, until one holds the id itself or holds nothing. Every
// occupied slot it passes is compared by its id's text, so two ids whose hashes meet take two
// slots and each is found by its own text.
func (c BlockIDCensus) slotOf(id string) uint64 {
	mask := uint64(len(c.slots) - 1)
	at := maphash.String(censusSeed, id) & mask
	for c.slots[at] != 0 && c.id(int(c.slots[at])-1) != id {
		at = (at + 1) & mask
	}
	return at
}

// index builds the table over the ids the pass collected, counts each id, and takes the blocks a
// stamp would write into: stamped[i] is already true where block i holds a block with no stored
// id, and a block holding an id a block before it carries is marked here, which is the rest of
// EnsureBlockIDsCount's rule. The table is sized for the ids the document holds and never grown.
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
		// The first holder in document order keeps the id; every other is stamped again.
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

// repairBlocksOf is the index of each block stamped marks, ascending, appended to dst.
func repairBlocksOf(stamped []bool, dst []int) []int {
	for index, mark := range stamped {
		if mark {
			dst = append(dst, index)
		}
	}
	return dst
}

// BlockIDCensus is every block id of the document the finder answers over, read in one streamed
// pass that holds no block: each stored id (storedBlockID's rule, read from the element's own
// attribute) of every block element, nested ones included, which is the node set a stamp of the
// whole tree walks (walkBlockIDs); the count of each over the document; and the top-level index of
// every block that stamp would write an id into.
//
// It allocates in proportion to the document's block ids - each string and the 32-bit table that
// finds it, with a separate count only for repeated ids - and never to its text. The error is the
// read's, as every streamed pass answers it.
func (f *LiveFinder) BlockIDCensus() (BlockIDCensus, error) {
	census := BlockIDCensus{}
	// stamped says, for each top-level block in turn, that a stamp of the whole document writes
	// an id into it; the duplicates the ids hold are added to it once the table is built (index).
	var stamped []bool
	if len(f.runs) == 0 && f.fragment != nil {
		if top := f.fragment.Len(); top > 0 {
			stamped = make([]bool, 0, top)
			census.ends = make([]uint32, 0, top)
		}
	}
	// depth is how many elements the walk is inside, so a top-level block is the element entered
	// at depth 0, and missing says the block the walk is in holds a block with no stored id.
	depth, missing := 0, false
	// closeBlock ends the top-level block the walk has left, and the run of ids it holds with it.
	closeBlock := func(mark bool) {
		stamped = append(stamped, mark)
		census.ends = append(census.ends, uint32(census.held))
	}
	walk := f.walk()
	walk.intoLeaves = true
	walk.enterElement = func(e elementView, _ int) error {
		if depth == 0 {
			missing = false
		}
		depth++
		// A stamp walks every node but the document's own and the inline ones, and takes the id
		// an element carries as a read of that element would serve it.
		if isInlineNodeType(e.name()) {
			return nil
		}
		id := e.id()
		if id == "" || strings.IndexByte(id, 0) >= 0 {
			// An id an ask row or an anchor cannot be stored under is minted again, as a missing
			// one is (storedBlockID).
			missing = true
			return nil
		}
		census.addID(id)
		return nil
	}
	walk.leaveElement = func(_ elementView, _, _ int) error {
		depth--
		if depth == 0 {
			closeBlock(missing)
		}
		return nil
	}
	walk.closeTextNode = func(int, int) error {
		if depth == 0 {
			// A run of a top-level text is a top-level block of its own, and carries no attribute,
			// so it holds no id and no stamp writes one into it.
			closeBlock(false)
		}
		return nil
	}
	if err := walk.run(); err != nil {
		return BlockIDCensus{}, err
	}
	census.index(stamped)
	return census, nil
}

// EnsureBlockIDsSparse stamps doc, a sparse document whose blocks the census says a stamp writes
// into (RepairBlocks) are filled, as EnsureBlockIDsCount stamps the live document the census read:
// the first holder of an id in document order keeps it, every later holder and every block with no
// stored id takes a newly minted one, and the ids an unfilled stand-in's block holds come from the
// census rather than from the block. It answers how many ids it wrote.
//
// It refuses (ErrStandIn) a document where a block no edit read would itself be stamped, which is
// a block the caller was told to fill and did not: a stand-in holds none of its block's content,
// so there is nothing to write an id into, and leaving the id as it is would store a document
// holding one id twice. Such a block is a RepairBlocks entry left unfilled, a second stand-in for
// a block an earlier one stood for, or a block holding an id a filled block before it took.
//
// It holds no set of the document's ids (sparseBlockIDs): a block left unfilled is no RepairBlocks
// entry, so every id it holds is that id's first carrier in the live document, and the census
// answers which block that is. What it allocates is a bit for each top-level block and the ids of
// the blocks the edit filled.
func EnsureBlockIDsSparse(doc *SparseDocument, census BlockIDCensus) (stamped int, err error) {
	return ensureBlockIDsSparse(doc, census, mintBlockID)
}

// ensureBlockIDsSparse is EnsureBlockIDsSparse with mint minting every id it stamps.
func ensureBlockIDsSparse(sparse *SparseDocument, census BlockIDCensus, mint func() string) (stamped int, err error) {
	doc := sparse.node()
	if doc == nil {
		return 0, nil
	}
	seen := sparseBlockIDs{census: census, passed: make([]uint64, (census.Blocks()+63)/64)}
	for _, child := range doc.Children {
		if !child.unfilled() {
			if wrote := ensureBlockIDsSeen(child, &seen, mint); wrote > 0 {
				// A block the stamp wrote into is one the write must carry into the fragment: a
				// filled stand-in keeps the live index of the block it stands for, which
				// sparseRuns reads as a block kept, and a kept block's run writes nothing, so
				// the minted id would never reach the document.
				sparse.forgetLiveIndex(child)
				stamped += wrote
			}
			continue
		}
		index := child.standInIndex()
		if census.repairs(index) {
			return 0, fmt.Errorf("%w: block %d is one a stamp writes into, and the edit did not read it", ErrStandIn, index)
		}
		start, end := census.blockIDs(index)
		if start == end {
			continue
		}
		if seen.hasPassed(index) {
			return 0, fmt.Errorf("%w: block %d carries the id %q a block before it carries, and a stamp of it needs the block", ErrStandIn, index, census.id(start))
		}
		if _, taken := seen.pending[index]; taken {
			// A filled block before this one took an id this block holds: the first of them in
			// this block's order is the one the stamp would write over.
			for at := start; at < end; at++ {
				if id := census.id(at); seen.filled[id] {
					return 0, fmt.Errorf("%w: block %d carries the id %q a block before it carries, and a stamp of it needs the block", ErrStandIn, index, id)
				}
			}
		}
		seen.pass(index)
	}
	return stamped, nil
}

// sparseBlockIDs is the ids a stamp of a sparse document has passed, as ensureBlockIDsSeen claims
// them: the ids of the blocks the edit filled, kept and minted, and the ids of the stand-ins it
// passed unfilled, which it holds as the stand-ins' top-level indices alone. An unfilled block is
// no RepairBlocks entry, so an id it holds is first carried there, and an id is among a passed
// stand-in's exactly where the census's first carrier of it is a block passed unfilled.
type sparseBlockIDs struct {
	census BlockIDCensus
	// filled is every id a filled block has claimed.
	filled map[string]bool
	// passed holds a bit for each top-level block of the live document, set once the stamp has
	// passed that block's stand-in unfilled.
	passed []uint64
	// pending is each top-level block whose first carriage of an id a filled block claimed before
	// the stamp passed that block: a stand-in of it passed later holds that id a second time.
	pending map[int]struct{}
}

// claim takes id for the filled block the stamp is in and reports true, or reports false where a
// block before it already carries id.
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

// hasPassed reports whether the stamp has passed the stand-in of the live document's top-level
// block index unfilled.
func (s *sparseBlockIDs) hasPassed(index int) bool {
	return index >= 0 && index>>6 < len(s.passed) && s.passed[index>>6]&(1<<(index&63)) != 0
}

// pass records that the stamp has passed the stand-in of block index unfilled.
func (s *sparseBlockIDs) pass(index int) {
	if index >= 0 && index>>6 < len(s.passed) {
		s.passed[index>>6] |= 1 << (index & 63)
	}
}

// RepeatedBlockIDSparse is RepeatedBlockID's verdict for an operation on a sparse document: live
// and next are that document just before and just after the operation, named is what the operation
// itself wrote, and the census is the live document's.
//
// Only ids named by the operation can change this verdict (repeatedBlockID).
// Count those over both documents, including the census ids of unread blocks,
// without materializing a map of every untouched id.
func RepeatedBlockIDSparse(live, next *SparseDocument, named *Node, census BlockIDCensus) error {
	ids := map[string]int{}
	walkBlockIDs(named, func(id string) bool {
		ids[id] = 0
		return true
	})
	if len(ids) == 0 {
		return nil
	}
	held := sparseBlockIDCounts(live.node(), census, ids)
	written := sparseBlockIDCounts(next.node(), census, ids)
	return repeatedBlockID(held, written, named)
}

// sparseBlockIDCounts counts only wanted ids, taking unread blocks' ids from the census.
func sparseBlockIDCounts(doc *Node, census BlockIDCensus, wanted map[string]int) map[string]int {
	counts := make(map[string]int, len(wanted))
	if doc == nil {
		return counts
	}
	for _, child := range doc.Children {
		if child.unfilled() {
			index := child.standInIndex()
			start, end := census.blockIDs(index)
			for at := start; at < end; at++ {
				id := census.id(at)
				if _, named := wanted[id]; named {
					counts[id]++
				}
			}
			continue
		}
		walkBlockIDs(child, func(id string) bool {
			if _, named := wanted[id]; named {
				counts[id]++
			}
			return true
		})
	}
	return counts
}
