package pmdoc

import (
	"cmp"
	"crypto/rand"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"
)

const BlockIDAttr = "blockId"

var blockIDGenerator = struct {
	sync.RWMutex
	mint func() string
}{mint: newBlockID}

// SetBlockIDGenerator replaces the block ID generator for the whole process. Passing nil restores
// UUID v4 IDs (newBlockID). Tests use it to make the ids of a parse deterministic; a caller that
// needs its own ids beside other parses passes its generator to ParseWithBlockIDs instead.
func SetBlockIDGenerator(mint func() string) {
	blockIDGenerator.Lock()
	defer blockIDGenerator.Unlock()
	if mint == nil {
		blockIDGenerator.mint = newBlockID
		return
	}
	blockIDGenerator.mint = mint
}

// MintBlockID is the id the package-level generator gives a block that carries none, as
// EnsureBlockIDsCount stamps it, for a caller that stamps one block alone.
func MintBlockID() string {
	blockIDGenerator.RLock()
	mint := blockIDGenerator.mint
	blockIDGenerator.RUnlock()
	return mint()
}

// blockIDEntropy is the random bytes ids are minted from, read from crypto/rand a block at a time.
// The kernel is asked once per read, and a write mints an id for every block that names none: a
// document of 8,000 list items spent about half its parse inside sixteen-byte reads, one per item
// (the plain list of heavy_bodies_test.go). Every id still comes from those bytes alone, 122 of
// them as a version 4 UUID holds.
//
// google/uuid's own EnableRandPool buffers the same way, and this reader exists instead of it
// because that switch is process-wide and, as its doc says, "not thread-safe and should only be
// called when there is no possibility that New or any other UUID Version 4 generation function
// will be called concurrently": the server mints version 4 UUIDs from other goroutines while a
// document is parsed (a process id in dispatch/processes, a suggestion row's in dispatch/api), so
// there is no moment at which it may be turned on. This reader is handed to one call site
// instead, and the buffer it draws from is this package's own.
var blockIDEntropy blockIDBytes

const blockIDEntropyIDs = 256

type blockIDBytes struct {
	sync.Mutex
	bytes [blockIDEntropyIDs * len(uuid.UUID{})]byte
	// unread is how many bytes at the end of the buffer no id has taken yet: zero before the
	// first id of the process, and again once a block of them is spent.
	unread int
}

// Read fills p from the block of bytes read last, reading crypto/rand again once they are spent,
// so uuid.NewRandomFromReader mints an id without a read of its own. It is the io.Reader
// uuid.NewRandomFromReader draws from, so what a block id holds of those bytes, and where its
// version and variant go, is the library's own doing rather than this package's.
func (b *blockIDBytes) Read(p []byte) (int, error) {
	b.Lock()
	defer b.Unlock()
	if b.unread == 0 {
		if _, err := rand.Read(b.bytes[:]); err != nil {
			return 0, fmt.Errorf("pmdoc: reading randomness for a block id: %w", err)
		}
		b.unread = len(b.bytes)
	}
	read := copy(p, b.bytes[len(b.bytes)-b.unread:])
	b.unread -= read
	return read, nil
}

func newBlockID() string {
	return uuid.Must(uuid.NewRandomFromReader(&blockIDEntropy)).String()
}

func EnsureBlockIDs(tree *Node) bool {
	return EnsureBlockIDsCount(tree) > 0
}

// RepeatedBlockID reports the first block id named carries, in named's document order, that next
// carries on two or more blocks and on more blocks than live does, or nil. next is the document a
// write would store over live (live is nil for a document with none before it), and named is what
// the write itself wrote: the markdown's tree, or the fragment it splices in. It reads the tree
// the splice made, before the write carries any id over it. Only named's ids are judged, because
// a splice that splits a block gives both halves the block's id until the write's own carry
// leaves it on the half holding the text it was written about and mints a fresh id for the other
// (docs' carryReplacedBlockIDs): that repeat is the write's own to decide, not the caller's. A
// repeat live already carries is the document's own - a browser write can leave one until
// settlement repairs it. Any other is refused rather than left to EnsureBlockIDs, which keeps the
// id for the first holder in document order: the write would move the id, and the ask row or
// anchor keyed on it, onto whichever of the blocks comes first. Only a typed block's markdown can
// name its id, so what this finds is markdown naming one id twice, naming an id live holds
// outside the text the write replaces, or naming the id of the textblock the write splits, which
// the carry would otherwise leave on the written block while the split textblock keeps none.
func RepeatedBlockID(live, next, named *Node) error {
	held := blockIDCounts(live)
	written := blockIDCounts(next)
	var repeated error
	walkBlockIDs(named, func(id string) bool {
		if written[id] > 1 && written[id] > held[id] {
			repeated = fmt.Errorf("block id %q would name two blocks; give one of them another id, or omit {%s} to have one minted", id, TypedBlockIDAttribute(id))
			return false
		}
		return true
	})
	return repeated
}

func blockIDCounts(tree *Node) map[string]int {
	counts := make(map[string]int)
	walkBlockIDs(tree, func(id string) bool {
		counts[id]++
		return true
	})
	return counts
}

func walkBlockIDs(tree *Node, visit func(id string) bool) {
	Walk(tree, func(node *Node) bool {
		if node.Type == "doc" || isInlineNodeType(node.Type) {
			return true
		}
		if id, ok := storedBlockID(node); ok {
			return visit(id)
		}
		return true
	})
}

func BlockIDRepairCount(tree *Node) (repairs int) {
	seen := make(map[string]struct{})
	Walk(tree, func(node *Node) bool {
		if node.Type == "doc" || isInlineNodeType(node.Type) {
			return true
		}
		if id, ok := storedBlockID(node); ok {
			if _, duplicate := seen[id]; !duplicate {
				seen[id] = struct{}{}
				return true
			}
		}
		repairs++
		return true
	})
	return repairs
}

// EnsureBlockIDsCount gives every block in tree a unique blockId and reports how many missing
// (storedBlockID) or duplicate IDs it replaced. The ids come from the package-level generator
// (SetBlockIDGenerator); ParseWithBlockIDs stamps a parse from a generator its caller holds.
//
// This is the one duplicated-id rule for a repeat no edit decided: the first holder in document
// order keeps the id and each later holder takes a fresh one. An edit decides for itself as it
// writes - a split keeps the id on the text it was written about (docs' carryReplacedBlockIDs),
// a move keeps the block, a written id that would repeat is refused (RepeatedBlockID), and each
// block an edit made is named when it is written - so a repeat that reaches this is one that
// peers' merged edits or a client running no such rule left, and the settlement repairs it
// whatever made it.
func EnsureBlockIDsCount(tree *Node) (stamped int) {
	return ensureBlockIDs(tree, MintBlockID)
}

// ensureBlockIDs is EnsureBlockIDsCount with mint minting every id it stamps. It walks in
// document order, so the first holder of a repeated id is the one that keeps it.
func ensureBlockIDs(tree *Node, mint func() string) (stamped int) {
	seen := make(map[string]struct{})
	Walk(tree, func(node *Node) bool {
		if node.Type == "doc" || isInlineNodeType(node.Type) {
			return true
		}
		if id, ok := storedBlockID(node); ok {
			if _, duplicate := seen[id]; !duplicate {
				seen[id] = struct{}{}
				return true
			}
		}
		var id string
		for {
			id = mint()
			if _, duplicate := seen[id]; !duplicate && id != "" {
				break
			}
		}
		node.Attrs = node.Attrs.withID(id)
		seen[id] = struct{}{}
		stamped++
		return true
	})
	return stamped
}

// storedBlockID is node's block id, and whether it has one an ask row or an anchor can store: any
// text but the empty string and one holding U+0000, which PostgreSQL's text cannot hold. A
// browser's update can set any string, so such an id is minted again as a missing one is. Every
// other id stays: the browser editor keeps whatever a pasted typed block's `#id` names up to a
// quote, `#`, `.`, `<`, `=`, `>`, a backtick, `}` or whitespace (`q:1`, `décision`), and an ask row
// or anchor stored under such an id is found by it. A typed block's markdown writes any such id so
// that it reads back (TypedBlockIDAttribute).
func storedBlockID(node *Node) (string, bool) {
	id := node.ID()
	return id, id != "" && strings.IndexByte(id, 0) < 0
}

func BlockIDForRange(tree *Node, r Range) (string, error) {
	if tree == nil || tree.Type != "doc" {
		return "", ErrTargetNotFound
	}
	var blockID string
	walk(tree, func(node *Node, _ []int, pos, end int) bool {
		if node.Type == "doc" || isInlineNodeType(node.Type) || r.From < pos || r.To > end {
			return true
		}
		if id, ok := storedBlockID(node); ok {
			blockID = id
		}
		return true
	})
	return blockID, nil
}

// RangeBlock is where one range stands in a tree: the block id BlockIDForRange gives it, whether
// a read of that id resolves to the block the id came from, and whether a block of the tree holds
// the whole range.
type RangeBlock struct {
	// ID is the id of the deepest block holding the range, empty where no block holding it carries
	// one.
	ID string
	// FirstHolder is whether the block ID came from is the first holder of ID in document order,
	// the block every read of the id answers with (BlockPathOf, EnsureBlockIDsCount's rule for a
	// repeat). A second holder's range therefore names a block no read of the id reaches, and a
	// range with no id is no holder at all: false.
	FirstHolder bool
	// InsideBlock is whether a block holds the whole range. It tells the two ranges BlockIDForRange
	// gives no id for apart: a range inside a block that carries no id yet, as a peer's new
	// paragraph is until the settlement stamps it, and a range across top-level blocks, which no
	// block holds.
	InsideBlock bool
}

// BlockIDsForRanges is BlockIDForRange for many ranges in one walk, with the set of block ids the
// tree holds. Each range gets the id BlockIDForRange gives it, with what the one walk reads
// besides: whether a read of that id reaches the range's own block, and whether a block holds the
// range at all.
//
// The walk reads the ranges in the order of their starts (rangesByStart) beside the blocks in
// document order, so each block reads only the ranges that start inside it: the work grows with
// the blocks plus the ranges times the depth of the blocks that hold them, never with the blocks
// times the ranges. A write refreshes every anchor's block from the range of its mark, and a
// document carries thousands of them.
func BlockIDsForRanges(tree *Node, ranges []Range) ([]RangeBlock, map[string]struct{}, error) {
	if tree == nil || tree.Type != "doc" {
		return nil, nil, ErrTargetNotFound
	}
	blocks := make([]RangeBlock, len(ranges))
	ids := make(map[string]struct{})
	order := rangesByStart(ranges)
	// started is how many ranges of order start before the block being visited. Those can lie in
	// no block visited from here on, since the walk visits blocks in the order of their positions.
	started := 0
	walk(tree, func(node *Node, _ []int, pos, end int) bool {
		if node.Type == "doc" || isInlineNodeType(node.Type) {
			return true
		}
		id, carried := storedBlockID(node)
		first := false
		if carried {
			if _, held := ids[id]; !held {
				first = true
				ids[id] = struct{}{}
			}
		}
		for started < len(order) && ranges[order[started]].From < pos {
			started++
		}
		for _, index := range order[started:] {
			if ranges[index].From > end {
				break
			}
			if ranges[index].To > end {
				continue
			}
			blocks[index].InsideBlock = true
			if carried {
				// The walk is in document order, so the deepest block holding the range is the
				// last one to write here.
				blocks[index].ID, blocks[index].FirstHolder = id, first
			}
		}
		return true
	})
	return blocks, ids, nil
}

// rangesByStart is the indexes of ranges in the order of their starts, the earlier index first
// where two start together: the order in which a walk of the tree reaches them.
func rangesByStart(ranges []Range) []int {
	order := make([]int, len(ranges))
	for index := range order {
		order[index] = index
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(ranges[a].From, ranges[b].From) })
	return order
}
