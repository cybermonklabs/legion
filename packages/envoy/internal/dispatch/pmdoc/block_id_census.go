package pmdoc

import (
	"fmt"
	"hash/maphash"
	"strings"
)

// The block-id census of INFRA-7453 (its plan, section 6): a write stamps the document it stores
// (EnsureBlockIDsCount) and refuses a write that would name one id twice (RepeatedBlockID), and
// both read every block id of the document. An agent edit reads only the blocks it touches, so it
// takes the ids of the blocks it did not read from one streamed pass over the live document
// instead, which holds a table of its ids and nothing of its text.

// BlockIDCensus is every block id of a live document, read in one streamed pass
// (LiveFinder.BlockIDCensus): what a sparse document of it needs to be stamped
// (EnsureBlockIDsSparse) and judged (RepeatedBlockIDSparse) exactly as the whole document is.
//
// It holds two words for each id of the document - the id as the live document's own string, in
// document order - and two more in the table that counts and finds them (censusSlotIndex), one
// word for each top-level block, and one for each block a stamp would write into. No id's text is
// copied, and nothing it holds is in proportion to the document's text.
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
	// len(ends) is how many top-level blocks the document holds.
	ends []int
	// slots is the table those ids are found and counted in (index), empty for a document
	// carrying none.
	slots []uint64
	// repair is the top-level index of each block EnsureBlockIDsCount would stamp anything in,
	// ascending: one holding a block with no stored id, or one whose id a block before it in
	// document order carries.
	repair []int
}

// The census's table: open addressing over the document's ids, one word a slot and under three
// quarters full, so it costs two words an id and copies no text. A slot holds the index into ids
// of the id's first holder, plus one, in its low 32 bits, and how many blocks carry that id in its
// high 32; an empty slot is 0, which no holder's slot is.
//
// A hash of the id's text names the slot a probe starts at, and the probe compares the text of
// every id it passes (slotOf): two ids whose hashes meet are told apart there, so a collision
// costs a comparison and changes no answer the census gives.
const (
	censusSlotIndex = 1<<32 - 1
	censusSlotCount = 32
)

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
	return int(c.slots[c.slotOf(id)] >> censusSlotCount)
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
		start = c.ends[index-1]
	}
	return start, c.ends[index]
}

// slotOf is where id stands in the table, or the empty slot it would take: the slot its hash
// names, and the slots after it in turn, until one holds the id itself or holds nothing. Every
// occupied slot it passes is compared by its id's text, so two ids whose hashes meet take two
// slots and each is found by its own text.
func (c BlockIDCensus) slotOf(id string) uint64 {
	mask := uint64(len(c.slots) - 1)
	at := maphash.String(censusSeed, id) & mask
	for c.slots[at] != 0 && c.id(int((c.slots[at]&censusSlotIndex)-1)) != id {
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
	c.slots = make([]uint64, size)
	block := 0
	for index := range c.held {
		for block+1 < len(c.ends) && index >= c.ends[block] {
			block++
		}
		at := c.slotOf(c.id(index))
		if c.slots[at] == 0 {
			c.slots[at] = uint64(index+1) | 1<<censusSlotCount
			continue
		}
		// The first holder in document order keeps the id; every other is stamped again.
		c.slots[at] += 1 << censusSlotCount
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
// It allocates in proportion to the document's block ids - two words for each, and two more in the
// table that counts them - and never to its text. The error is the read's, as every streamed pass
// answers it.
func (f *LiveFinder) BlockIDCensus() (BlockIDCensus, error) {
	census := BlockIDCensus{}
	// stamped says, for each top-level block in turn, that a stamp of the whole document writes
	// an id into it; the duplicates the ids hold are added to it once the table is built (index).
	var stamped []bool
	// depth is how many elements the walk is inside, so a top-level block is the element entered
	// at depth 0, and missing says the block the walk is in holds a block with no stored id.
	depth, missing := 0, false
	// closeBlock ends the top-level block the walk has left, and the run of ids it holds with it.
	closeBlock := func(mark bool) {
		stamped = append(stamped, mark)
		census.ends = append(census.ends, census.held)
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
// holding one id twice.
func EnsureBlockIDsSparse(doc *Node, census BlockIDCensus) (stamped int, err error) {
	if doc == nil {
		return 0, nil
	}
	seen := make(map[string]struct{}, census.held)
	for _, child := range doc.Children {
		if !child.Unfilled() {
			if wrote := ensureBlockIDsSeen(child, seen, mintBlockID); wrote > 0 {
				// A block the stamp wrote into is one the write must carry into the fragment: a
				// filled stand-in keeps the live index of the block it stands for, which
				// SparseRuns reads as a block kept, and a kept block's run writes nothing, so
				// the minted id would never reach the document.
				child.forgetLiveIndex()
				stamped += wrote
			}
			continue
		}
		index, _ := child.LiveIndex()
		start, end := census.blockIDs(index)
		for at := start; at < end; at++ {
			id := census.id(at)
			if _, duplicate := seen[id]; duplicate {
				return 0, fmt.Errorf("%w: block %d carries the id %q a block before it carries, and a stamp of it needs the block", ErrStandIn, index, id)
			}
			seen[id] = struct{}{}
		}
	}
	return stamped, nil
}

// RepeatedBlockIDSparse is RepeatedBlockID's verdict for an operation on a sparse document: live
// and next are that document just before and just after the operation, named is what the operation
// itself wrote, and the census is the live document's.
//
// Only ids named by the operation can change this verdict (repeatedBlockID).
// Count those over both documents, including the census ids of unread blocks,
// without materializing a map of every untouched id.
func RepeatedBlockIDSparse(live, next, named *Node, census BlockIDCensus) error {
	ids := map[string]int{}
	walkBlockIDs(named, func(id string) bool {
		ids[id] = 0
		return true
	})
	if len(ids) == 0 {
		return nil
	}
	held := sparseBlockIDCounts(live, census, ids)
	written := sparseBlockIDCounts(next, census, ids)
	return repeatedBlockID(held, written, named)
}

// sparseBlockIDCounts counts only wanted ids, taking unread blocks' ids from the census.
func sparseBlockIDCounts(doc *Node, census BlockIDCensus, wanted map[string]int) map[string]int {
	counts := make(map[string]int, len(wanted))
	if doc == nil {
		return counts
	}
	for _, child := range doc.Children {
		if child.Unfilled() {
			index, _ := child.LiveIndex()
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
