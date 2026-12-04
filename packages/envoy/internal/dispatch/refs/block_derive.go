package refs

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The derived read of a document's block index (dispatch://INFRA-7453, section 8). A pass over
// one version's blocks compares each of them with the row the index holds for it
// (BlockIndexing.planBlockTexts), and the whole read of those rows builds a map of every one of
// them (ReadBlockIndex, storedBlocks), which costs a version write what the document holds rather
// than what it changed: 580 bytes a row on this pod, 5.8 MB for a document of 10,000 blocks.
//
// DeriveBlockIndex makes that comparison as it reads instead. It streams the stored rows in
// block-id order and walks the version's blocks in the same order, through a permutation of them
// by id (4 bytes a block, the plan's budget), hashing each block's own range of the markdown into
// one reused buffer as it goes. What it keeps is what the pass goes on to use: the row of each
// block whose text the version changed, of each block the store holds no row for and of each
// whose row names no node, the ids the version no longer holds, and nothing at all for a block
// that stands as the index holds it. The stream allocates nothing per row: the merge reads each
// row's id and state through pgx's raw values, which point into the connection's own buffer, and
// decodes a row whole only where the comparison found a difference.
//
// The stored rows are the one source of truth. The plan has a room cache the sums beside its
// rendering, so a warm pass reads no row at all while the stand it cached stands; that cache is
// not built here, and every pass streams the rows.

// DeriveBlockIndex is what a pass over the blocks of one version of document artifactID needs of
// the document's block index, read through q in the read phase of the write that plans the
// indexing (PlanBlocks), where ReadBlockIndex reads it whole: the version the document's blocks
// stand at, its links, and, of its blocks, the rows of those the version changed, dropped or
// holds no node for (the derived blocks). blocks are the version's rendered blocks in document
// order, each parent before its children, and markdown the text they index into, the two the pass
// plans against. queued is what an earlier indexing of the same document in this transaction left
// (BlockIndexing.Held), which the comparison reads before the stored rows, since that indexing's
// writes are queued and no read of the tables answers for them.
//
// A caller that holds no block list - a document this build cannot read, which the reconciliation
// indexes from its stored markdown with no block at all - reads the index whole instead
// (ReadBlockIndex): there is nothing to compare the rows with.
func DeriveBlockIndex(ctx context.Context, q Queryer, artifactID, markdown string, blocks []model.ArtifactBlock, queued BlockIndex) (BlockIndex, error) {
	// The rows an earlier indexing of this transaction wrote travel on: the pass that reads this
	// index writes what it changes over them and leaves both for the indexing after it (Held).
	// What that indexing left of the document as a whole - the links its blocks hold, where its
	// blocks stand and where it placed them - stands for the stored rows entirely, as it does
	// for a whole read (docs' versionBlockIndex): its writes are queued, so no read of the
	// tables answers for them.
	index := BlockIndex{
		blocks:      maps.Clone(queued.blocks),
		dropped:     queued.dropped,
		respellable: map[string]int{},
		links:       queued.links,
		stand:       queued.stand,
		placed:      queued.placed,
		derived:     &derivation{blocks: map[string]struct{}{}},
	}
	if index.blocks == nil {
		index.blocks = map[string]storedBlock{}
	}
	if !queued.overlay {
		var err error
		if index.links, err = readBlockLinks(ctx, q, artifactID); err != nil {
			return BlockIndex{}, err
		}
		if index.stand, err = readBlockStand(ctx, q, artifactID); err != nil {
			return BlockIndex{}, err
		}
	}
	if err := index.deriveBlocks(ctx, q, artifactID, markdown, blocks, queued); err != nil {
		return BlockIndex{}, err
	}
	return index, nil
}

// ReadBlockIndexOver is ReadBlockIndex with what an earlier indexing of the same document in
// this transaction left written over the stored rows (BlockIndexing.Held): the rows it wrote
// stand for the stored ones, and the ids it deleted are ids the index no longer holds, since
// neither its writes nor its delete has run. It is the read of a pass that holds no block of
// the version to compare those rows with (docs' versionBlockIndex).
func ReadBlockIndexOver(ctx context.Context, q Queryer, artifactID string, queued BlockIndex) (BlockIndex, error) {
	index, err := ReadBlockIndex(ctx, q, artifactID)
	if err != nil {
		return BlockIndex{}, err
	}
	if len(queued.blocks) == 0 && len(queued.dropped) == 0 {
		return index, nil
	}
	if index.blocks == nil {
		index.blocks = map[string]storedBlock{}
	}
	maps.Copy(index.blocks, queued.blocks)
	for id := range queued.dropped {
		delete(index.blocks, id)
	}
	if len(queued.respellable) > 0 {
		if index.respellable == nil {
			index.respellable = map[string]int{}
		}
		maps.Copy(index.respellable, queued.respellable)
	}
	index.dropped, index.links, index.placed = queued.dropped, queued.links, queued.placed
	return index, nil
}

// derivation is what a derived read found of a version's blocks against the rows the index holds:
// which of them the pass must read the text of, which ids the index holds that the version does
// not, whether the index holds any row of the document at all, and whether every block of the
// version is a node of the index.
type derivation struct {
	// blocks is each id the pass reads and writes: its text's sum differs from the row's, the
	// index holds no row for it, or its row names no node. A block the index holds as it stands
	// is in no entry, and the pass reads nothing of it.
	blocks map[string]struct{}
	// deleted is the ids the index holds that the version does not, in block-id order.
	deleted []string
	// rows says the index holds a row of the document - stored, or written by an earlier
	// indexing of this transaction - which is what says this is not the document's first
	// indexing (BlockIndexing.firstIndexing).
	rows bool
	// nodes says every block of the version is a node of the index: its id is one the index can
	// key (blockIDIndexable) and no block before it holds that id, which is the index's own
	// eligibility (uniqueBlocks). Where a block is not, a mention it holds writes no block_refs
	// row, so the rows the index holds do not say what every block of the document cites and a
	// pass cannot derive the version's mentions from them (ScannedBlocks).
	nodes bool
	// repeated is, for each id more than one block of the version holds, the position of the
	// first block holding it, as the permutation the merge ordered the blocks by found them
	// (blockIDOrder). The plan over the same blocks takes them from here
	// (BlockIndex.repeatedBlocks) rather than ordering those blocks again, so one pass over a
	// document builds one permutation.
	repeated map[string]int
	// merged is the version's blocks as the merge read them, the list repeated stands for: a
	// plan over that very list takes repeated, and a plan over any other - another render of
	// the same document - works out its own.
	merged []model.ArtifactBlock
}

// derives reports whether the pass reads block id: every block for a whole read (ReadBlockIndex,
// which compared nothing), and the derived blocks alone for a derived read.
func (i BlockIndex) derives(id string) bool {
	if i.derived == nil {
		return true
	}
	_, found := i.derived.blocks[id]
	return found
}

// droppedBlocks is the ids the version no longer holds as a derived read found them, and false
// for a whole read, whose caller works them out from the rows it holds.
func (i BlockIndex) droppedBlocks() ([]string, bool) {
	if i.derived == nil {
		return nil, false
	}
	return i.derived.deleted, true
}

// derivedIDs is the ids a derived read found this version changed, dropped or holds no node
// for, and false for a whole read, which compared nothing: a pass over such a read places every
// node of the version, as it writes every block's row (blockPlacements).
func (i BlockIndex) derivedIDs() (map[string]struct{}, bool) {
	if i.derived == nil {
		return nil, false
	}
	return i.derived.blocks, true
}

// holdsRows reports whether the index holds a row of the document, which a derived read counts as
// it streams and a whole read reads off the rows it holds.
func (i BlockIndex) holdsRows() bool {
	if i.derived == nil {
		return len(i.blocks) > 0
	}
	return i.derived.rows
}

// repeatedBlocks is, for each id more than one block of blocks holds, the position of the first
// block holding it, which is the node the index keys (uniqueBlocks). A derived read merged the
// stored rows against a permutation of the version's blocks by id and found them as it went
// (deriveBlocks), so a plan over that very block list takes them from here and orders the same
// blocks no second time: one pass over a document builds one permutation, which a pass finding
// no buffer to take costs 4 bytes a block. A whole read compared no block of the version, and
// a plan over any other list builds the permutation it needs itself (repeatedBlockIDs).
func (i BlockIndex) repeatedBlocks(blocks []model.ArtifactBlock) map[string]int {
	if i.derived != nil && sameBlocks(i.derived.merged, blocks) {
		return i.derived.repeated
	}
	return repeatedBlockIDs(blocks)
}

// sameBlocks reports whether two block lists are the one list: the same length over the same
// array, which is what one pass hands its derived read and its plan (docs' indexVersion).
func sameBlocks(a, b []model.ArtifactBlock) bool {
	if len(a) != len(b) {
		return false
	}
	return len(a) == 0 || &a[0] == &b[0]
}

// deriveBlocks streams the stored rows of the document, compares each of the version's blocks
// with the row the index holds for it and records on the index the ids the pass must read and
// the ids the version no longer holds. The stream reads of each row only what the comparison
// reads - the block's id and its state - and in no order: each row finds its block of the
// version through the permutation (blockPositionOf), so the database neither sorts the
// document's rows nor joins them to anything, and the rows of the blocks the comparison found a
// difference at are read whole afterwards, in one statement for those ids alone
// (storedBlocksOf).
//
// The permutation it orders the blocks by is the pass's one permutation: the merge keeps the
// ids more than one block holds, which the plan after it reads (BlockIndex.repeatedBlocks)
// rather than ordering the same blocks again, so a pass that finds no buffer to take
// (blockIDOrders) builds 4 bytes a block once and no more.
func (i *BlockIndex) deriveBlocks(ctx context.Context, q Queryer, artifactID, markdown string, blocks []model.ArtifactBlock, queued BlockIndex) error {
	order, repeated, nodes := blockIDOrder(blocks)
	defer putBlockIDOrder(order)
	i.derived.nodes, i.derived.repeated, i.derived.merged = nodes, repeated, blocks
	i.derived.rows = len(queued.blocks) > 0 || len(queued.dropped) > 0
	var sums blockSummer
	// The blocks of the version a stored row named, a bit a block: what is left are the blocks
	// the index holds no row for, which the version writes afresh.
	matched := make([]uint64, (len(blocks)+63)/64)
	rows, err := q.Query(ctx, derivedBlocksQuery, artifactID)
	if err != nil {
		return fmt.Errorf("stream the blocks of %s: %w", artifactID, err)
	}
	defer rows.Close()
	for rows.Next() {
		raw := rows.RawValues()
		id, state := raw[0], raw[1]
		i.derived.rows = true
		position, held := blockPositionOf(blocks, order, id)
		if held {
			matched[position/64] |= 1 << (position % 64)
		}
		if _, dropped := queued.dropped[string(id)]; dropped {
			// An earlier indexing of this transaction deleted the id, so the index no longer
			// holds the row the stream reads. A version that holds the id again writes it afresh.
			if held {
				i.derived.blocks[blocks[position].ID] = struct{}{}
			}
			continue
		}
		if _, overlaid := queued.blocks[string(id)]; overlaid {
			// The row that indexing left stands for the stored one; deriveQueued compares it.
			continue
		}
		if !held {
			i.derived.deleted = append(i.derived.deleted, string(id))
			continue
		}
		block := blocks[position]
		if sums.differs(markdown[block.From:block.To], state) {
			i.derived.blocks[block.ID] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("stream the blocks of %s: %w", artifactID, err)
	}
	rows.Close()
	for at, position := range order {
		if at > 0 && blocks[order[at-1]].ID == blocks[position].ID {
			continue
		}
		if matched[position/64]&(1<<(position%64)) == 0 {
			i.derived.blocks[blocks[position].ID] = struct{}{}
		}
	}
	if err := i.readDerivedRows(ctx, q, artifactID); err != nil {
		return err
	}
	i.deriveQueued(markdown, blocks, order, queued, &sums)
	return nil
}

// readDerivedRows reads the rows the index holds of the blocks the comparison named, and of no
// others: each one's sum, the time it was written and whether it names the block's node, with the
// version its text last changed in where another renderer version stored that version or none
// stamped it (pmdoc.OtherRenderer), which makes the block a respell candidate (PlanBlocks). A
// block the version writes afresh has no row and answers none.
func (i *BlockIndex) readDerivedRows(ctx context.Context, q Queryer, artifactID string) error {
	if len(i.derived.blocks) == 0 {
		return nil
	}
	stored, respellable, err := storedBlocksOf(ctx, q, artifactID, slices.Sorted(maps.Keys(i.derived.blocks)))
	if err != nil {
		return err
	}
	maps.Copy(i.blocks, stored)
	maps.Copy(i.respellable, respellable)
	return nil
}

// blockPositionOf is the position among blocks of the first block holding the stored id, found
// through the permutation of the version's blocks by id (blockIDOrder), which the merge reads
// where the raw bytes of the row stand (compareIDBytes): a row of a block the version no longer
// holds finds none.
func blockPositionOf(blocks []model.ArtifactBlock, order []int32, id []byte) (int, bool) {
	at, found := slices.BinarySearchFunc(order, id, func(position int32, id []byte) int {
		return compareIDBytes(blocks[position].ID, id)
	})
	if !found {
		return 0, false
	}
	for at > 0 && blocks[order[at-1]].ID == blocks[order[at]].ID {
		at--
	}
	return int(order[at]), true
}

// deriveQueued compares the version's blocks with the rows an earlier indexing of this
// transaction left (BlockIndexing.Held), which stand for the stored rows of the ids they name: a
// block whose text that indexing wrote stands as it wrote it, and an id it wrote that the version
// no longer holds is one this pass deletes.
func (i *BlockIndex) deriveQueued(markdown string, blocks []model.ArtifactBlock, order []int32, queued BlockIndex, sums *blockSummer) {
	for id, previous := range queued.blocks {
		block, held := blockOfID(blocks, order, id)
		if !held {
			i.derived.deleted = append(i.derived.deleted, id)
			continue
		}
		if previous.named && string(sums.of(markdown[block.From:block.To])) == previous.sum {
			// The block stands as that indexing wrote it: this one reads nothing of it, and
			// carries its row on for the indexing after it (planBlockTexts' held).
			delete(i.derived.blocks, id)
			continue
		}
		i.derived.blocks[id] = struct{}{}
		i.blocks[id] = previous
		if version, respellable := queued.respellable[id]; respellable {
			i.respellable[id] = version
		}
	}
	slices.Sort(i.derived.deleted)
	i.derived.deleted = slices.Compact(i.derived.deleted)
}

// blockOfID is the block of the version that holds id, the first holder of it, found through the
// permutation of the version's blocks by id (blockIDOrder).
func blockOfID(blocks []model.ArtifactBlock, order []int32, id string) (model.ArtifactBlock, bool) {
	at, found := slices.BinarySearchFunc(order, id, func(position int32, id string) int {
		return strings.Compare(blocks[position].ID, id)
	})
	if !found {
		return model.ArtifactBlock{}, false
	}
	for at > 0 && blocks[order[at-1]].ID == id {
		at--
	}
	return blocks[order[at]], true
}

// derivedBlocksQuery is the statement the derived read streams: the id and the state of every
// row of the document, in whatever order the database reads them. The state carries the two
// things the comparison reads of a row - the sha256 of its text and whether it names the block's
// node - as one text, so the merge reads a row out of the raw bytes the connection holds and
// decodes nothing per row, and it is all the stream reads: the rows of the blocks it finds a
// difference at are read whole in a statement of their own (storedBlocksOf), so the database
// joins nothing to the document's rows and sorts none of them.
const derivedBlocksQuery = `
	select b.block_id,
	       b.text_sha256 || case when b.node_kind is not null and b.node_address is not null then '1' else '0' end
	from document_blocks b
	where b.artifact_id = $1
`

// blockSummer hashes a block's text into one buffer it keeps, so a pass over a document's blocks
// allocates nothing for the blocks it hashes: the conversion to bytes a hash of a string makes
// allocates a copy of that text otherwise.
type blockSummer struct {
	body []byte
	sum  blockSumHex
}

// of is the sha256 (hex) of body, held in the summer's own buffer until the next call.
func (s *blockSummer) of(body string) []byte {
	s.body = append(s.body[:0], body...)
	blockTextSumOf(&s.sum, s.body)
	return s.sum[:]
}

// differs reports whether body's sha256 is not the sum state carries, or state names no node:
// either makes the block one the pass reads (blockState).
func (s *blockSummer) differs(body string, state []byte) bool {
	if len(state) != len(blockSumHex{})+1 || state[len(blockSumHex{})] != '1' {
		return true
	}
	return !bytes.Equal(s.of(body), state[:len(blockSumHex{})])
}

// compareIDBytes compares a block id with the raw bytes of a stored one, as strings.Compare
// compares two ids, reading the raw bytes where they stand: a conversion either way would
// allocate a copy for every row the merge reads.
func compareIDBytes(id string, stored []byte) int {
	shared := min(len(id), len(stored))
	for at := range shared {
		if id[at] != stored[at] {
			return cmp.Compare(id[at], stored[at])
		}
	}
	return cmp.Compare(len(id), len(stored))
}

// blockIDOrder is the version's blocks by block id in Go's byte order, each as its position among
// blocks; the ids more than one of those blocks holds, each as the position of the first block
// holding it (repeatedBlockIDs); and whether every block of the version is a node of the index:
// the permutation the derived read merges the stored rows against, 4 bytes a block, which the
// plan has the render keep beside the offsets it writes. Blocks the index can key no row for are
// left out, as uniqueBlocks leaves them out, and every holder of a repeated id is kept, in
// document order, so the merge stands at the first of them as uniqueBlocks does.
//
// The 4 bytes a block are one buffer the passes share (blockIDOrders), which no collection
// takes: a pass holds the permutation while it reads it and hands it back when it is done, and
// the pass after it over a document no bigger takes that buffer and allocates nothing at all.
// A pass that finds none - the first over a document of its size, or one running beside another
// - builds one, and one is all it builds, whatever reads it: the merge's permutation answers
// the repeated ids the plan after it needs (BlockIndex.repeatedBlocks). The plan reaches the
// same end by having every render keep the permutation beside the offsets it writes; this
// build's renders do not, and no pass keeps one.
func blockIDOrder(blocks []model.ArtifactBlock) ([]int32, map[string]int, bool) {
	order := takeBlockIDOrder(len(blocks))
	nodes := true
	for position, block := range blocks {
		if !blockIDIndexable(block.ID) {
			nodes = false
			continue
		}
		order = append(order, int32(position))
	}
	slices.SortFunc(order, func(a, b int32) int {
		if found := strings.Compare(blocks[a].ID, blocks[b].ID); found != 0 {
			return found
		}
		return cmp.Compare(a, b)
	})
	var repeated map[string]int
	for position := 1; position < len(order); position++ {
		id := blocks[order[position]].ID
		if blocks[order[position-1]].ID != id {
			continue
		}
		if repeated == nil {
			repeated = map[string]int{}
		}
		if _, held := repeated[id]; !held {
			repeated[id] = int(order[position-1])
		}
	}
	return order, repeated, nodes && repeated == nil
}

// blockIDOrders holds the permutation buffer the passes share: the one buffer no pass is
// reading, the largest a pass has handed back. A pass takes it where it is big enough, builds
// one of its own where it is not, and hands back the bigger of the two once it has read it
// (deriveBlocks, repeatedBlockIDs); nothing outlives that read, since the permutation is read
// only while the stream and the version's blocks are walked together, and a pass running beside
// another takes none, builds its own and hands that back.
//
// It is held here rather than in a sync.Pool because the collector empties a pool, and whatever
// a pass finds empty it pays for: 4 bytes a block, 40 KB over a document of 10,000, which is
// the whole cost this buffer exists to spare and which the row that measures an edit's index
// reads as the document's own (docs' TestAnEditsIndexAllocatesInProportion, where a pass over
// 10,000 blocks collects inside the measured window and a pass over 100 does not). What is held
// is one buffer of 4 bytes a block of the largest document this process has indexed; the plan
// holds the same permutation per document instead, beside the offsets a render writes, which
// this build's renders do not keep.
var blockIDOrders struct {
	sync.Mutex
	held []int32
}

// takeBlockIDOrder is an empty permutation that holds blocks positions.
func takeBlockIDOrder(blocks int) []int32 {
	blockIDOrders.Lock()
	if held := blockIDOrders.held; cap(held) >= blocks {
		blockIDOrders.held = nil
		blockIDOrders.Unlock()
		return held[:0]
	}
	blockIDOrders.Unlock()
	return make([]int32, 0, blocks)
}

// putBlockIDOrder hands a permutation back for the pass after this one, which keeps it while no
// bigger one is held: a buffer that serves the largest document serves every smaller one.
func putBlockIDOrder(order []int32) {
	blockIDOrders.Lock()
	if cap(order) > cap(blockIDOrders.held) {
		blockIDOrders.held = order
	}
	blockIDOrders.Unlock()
}

// ScannedBlocks is, of blocks, the position of each top-level block whose own bytes a pass over
// this index reads for the mentions it holds, in document order, and whether those blocks hold
// every mention the version's index stands on.
//
// They are the blocks the version changed (the derived blocks) and the blocks that hold a link
// the index already holds: a block whose text no version moved holds the mentions its stored rows
// name, and a block that holds no stored link held no mention the index wrote a row for. Nothing
// else of the document is read, so an edit resolves the references of the blocks it changed and
// takes every other block's as the index holds them.
//
// It answers false where the index does not account for every mention of the document: a whole
// read, which compared nothing; a version holding a block that is no node of the index
// (derivation.nodes), whose mentions no block_refs row names; and a document whose own edges
// (held, HeldTargets) name a target no block of it holds a link to, which is a mention some
// earlier version wrote in a block the index keys no row for. Its caller then reads the whole
// markdown, as the whole pass does.
func (i BlockIndex) ScannedBlocks(blocks []model.ArtifactBlock, held []Target) ([]int, bool) {
	if i.derived == nil || !i.derived.nodes {
		return nil, false
	}
	read := make(map[string]struct{}, len(i.derived.blocks)+len(i.links))
	for id := range i.derived.blocks {
		read[id] = struct{}{}
	}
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
	top := -1
	for position, block := range blocks {
		if top < 0 || block.From > blocks[top].To {
			top = position
		}
		if _, found := read[block.ID]; !found {
			continue
		}
		if len(scan) == 0 || scan[len(scan)-1] != top {
			scan = append(scan, top)
		}
	}
	return scan, true
}
