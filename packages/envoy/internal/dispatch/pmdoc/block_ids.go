package pmdoc

import (
	"cmp"
	"crypto/rand"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const BlockIDAttr = text.BlockIDAttr

var blockIDGenerator = struct {
	sync.RWMutex
	mint func() string
}{mint: newBlockID}

func MintBlockID() string {
	blockIDGenerator.RLock()
	mint := blockIDGenerator.mint
	blockIDGenerator.RUnlock()
	return mint()
}

var blockIDEntropy blockIDBytes

const blockIDEntropyIDs = 256

type blockIDBytes struct {
	sync.Mutex
	bytes  [blockIDEntropyIDs * len(uuid.UUID{})]byte
	unread int
}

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

// EnsureBlockIDs gives every block in tree a unique storable blockId and reports whether any block
// was stamped.
//
// Duplicated-id rule: the block that held an id before an edit keeps it and each block the edit
// made gets a new id. Where no edit decides a repeat, EnsureBlockIDs walks in document order so the
// first holder keeps the id and each later holder receives a fresh id.
func EnsureBlockIDs(tree *Node) bool {
	return ensureBlockIDs(tree, MintBlockID) > 0
}

func RepeatedBlockID(live, next, named *Node) error {
	return repeatedBlockID(live, next, named, func(added map[string]int) map[string]bool {
		held := map[string]bool{}
		walkBlockIDs(live, func(id string) bool {
			if added[id] > 0 {
				held[id] = true
			}
			return true
		})
		return held
	})
}

// RepeatedBlockID is the RepeatedBlockID of an edit of d. In a batch it reads the ids of a block
// once, as long as no edit changes the block.
func (d ValidDocument) RepeatedBlockID(next, named *Node) error {
	return repeatedBlockID(d.doc, next, named, func(added map[string]int) map[string]bool {
		held := map[string]bool{}
		d.eachBlockID(func(id string) {
			if added[id] > 0 {
				held[id] = true
			}
		})
		return held
	})
}

func (d ValidDocument) eachBlockID(visit func(id string)) {
	reads := d.NodeReads()
	reads.idSearches++
	for _, block := range d.doc.Children {
		reads.eachBlockID(block, visit)
	}
}

// HoldsOnce says whether one block of d alone has the id.
func (d ValidDocument) HoldsOnce(blockID string) bool {
	holders := 0
	d.eachBlockID(func(id string) {
		if id == blockID {
			holders++
		}
	})
	return holders == 1
}

// StampFreshBlockID gives node, one of the nodes that an edit made of d, a freshly minted id that no
// block of d and none of made has.
func (d ValidDocument) StampFreshBlockID(made []*Node, node *Node) {
	for {
		id := MintBlockID()
		_, _, held := d.findBlock(id)
		if held || !storableBlockID(id) || slices.ContainsFunc(made, func(node *Node) bool { return node.ID() == id }) {
			continue
		}
		node.SetID(id)
		return
	}
}

func repeatedBlockID(live, next, named *Node, heldAmong func(added map[string]int) map[string]bool) error {
	written := blockIDCounts(named)
	if len(written) == 0 {
		return nil
	}
	added := map[string]int{}
	count := func(by int) func(*Node) {
		return func(node *Node) {
			if id, ok := countedBlockID(node); ok && written[id] > 0 {
				added[id] += by
			}
		}
	}
	var before []*Node
	if live != nil {
		before = live.Children
	}
	eachChangedNode(before, next.Children, count(-1), count(1))
	maps.DeleteFunc(added, func(_ string, count int) bool { return count <= 0 })
	if len(added) == 0 {
		return nil
	}
	held := heldAmong(added)
	var repeated error
	walkBlockIDs(named, func(id string) bool {
		if added[id] > 1 || added[id] > 0 && held[id] {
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
		if id, ok := countedBlockID(node); ok {
			return visit(id)
		}
		return true
	})
}

func countedBlockID(node *Node) (string, bool) {
	if node.Type == "doc" || isInlineNodeType(node.Type) {
		return "", false
	}
	return storedBlockID(node)
}

func holdsBlockID(fragment, block *Node) bool {
	if fragment == nil || block == nil {
		return false
	}
	id, ok := storedBlockID(block)
	if !ok {
		return false
	}
	held := false
	walkBlockIDs(fragment, func(other string) bool {
		held = other == id
		return !held
	})
	return held
}

func BlockIDRepairCount(tree *Node) (repairs int) {
	seen := make(map[string]struct{})
	Walk(tree, func(node *Node) bool {
		if lacksOwnBlockID(node, seen) {
			repairs++
		}
		return true
	})
	return repairs
}

func lacksOwnBlockID(node *Node, seen map[string]struct{}) bool {
	if node.Type == "doc" || isInlineNodeType(node.Type) {
		return false
	}
	id, ok := storedBlockID(node)
	if _, duplicate := seen[id]; !ok || duplicate {
		return true
	}
	seen[id] = struct{}{}
	return false
}

// EnsureBlockIDsWith gives each block that lacks an id of its own the next id of mint,
// or a random one where mint is nil, and counts them.
func EnsureBlockIDsWith(tree *Node, mint func() string) (stamped int) {
	if mint == nil {
		mint = MintBlockID
	}
	return ensureBlockIDs(tree, mint)
}

// StampMissingBlockIDs stamps missing or unstorable ids in nodes and their descendants without
// repeating any storable blockId in tree. Existing repeats that an edit did not decide belong to
// settlement and are left unchanged.
func StampMissingBlockIDs(tree *Node, nodes ...*Node) {
	if len(nodes) == 0 {
		return
	}
	seen := blockIDSet(tree)
	for _, root := range nodes {
		Walk(root, func(node *Node) bool {
			if node.Type == "doc" || isInlineNodeType(node.Type) {
				return true
			}
			if _, ok := storedBlockID(node); !ok {
				node.Attrs = node.Attrs.withID(mintUniqueBlockID(seen, MintBlockID))
			}
			return true
		})
	}
}

func blockIDSet(tree *Node) map[string]struct{} {
	seen := make(map[string]struct{})
	walkBlockIDs(tree, func(id string) bool {
		seen[id] = struct{}{}
		return true
	})
	return seen
}

func ensureBlockIDs(tree *Node, mint func() string) (stamped int) {
	seen := make(map[string]struct{})
	Walk(tree, func(node *Node) bool {
		if lacksOwnBlockID(node, seen) {
			node.Attrs = node.Attrs.withID(mintUniqueBlockID(seen, mint))
			stamped++
		}
		return true
	})
	return stamped
}

// WithBlockIDs is tree with the ids that EnsureBlockIDs would give it. It writes nothing into tree,
// and shares with it each block that keeps its id and holds no block that is given one.
func WithBlockIDs(tree *Node) *Node {
	return withBlockIDs(tree, make(map[string]struct{}), MintBlockID)
}

func withBlockIDs(node *Node, seen map[string]struct{}, mint func() string) *Node {
	out := node
	if lacksOwnBlockID(node, seen) {
		out = shallowCopy(node)
		out.Attrs = out.Attrs.withID(mintUniqueBlockID(seen, mint))
	}
	return withChangedChildren(node, out, func(child *Node) *Node { return withBlockIDs(child, seen, mint) })
}

func mintUniqueBlockID(seen map[string]struct{}, mint func() string) string {
	for {
		id := mint()
		if storableBlockID(id) {
			if _, duplicate := seen[id]; !duplicate {
				seen[id] = struct{}{}
				return id
			}
		}
	}
}

func storedBlockID(node *Node) (string, bool) {
	id := node.ID()
	return id, storableBlockID(id)
}

func storableBlockID(id string) bool { return id != "" && strings.IndexByte(id, 0) < 0 }

func BlockIDForRange(tree *Node, r Range) (string, error) {
	if tree == nil || tree.Type != "doc" {
		return "", ErrTargetNotFound
	}
	return blockIDForRange(r, walkOf(tree)), nil
}

func (d ValidDocument) BlockIDForRange(r Range) string {
	return blockIDForRange(r, d.near(r))
}

func blockIDForRange(r Range, walk treeWalk) string {
	var blockID string
	walk(func(node *Node, _ []int, pos, end int) bool {
		if node.Type == "doc" || isInlineNodeType(node.Type) || r.From < pos || r.To > end {
			return true
		}
		if id, ok := storedBlockID(node); ok {
			blockID = id
		}
		return true
	})
	return blockID
}

type RangeBlock struct {
	ID          string
	FirstHolder bool
	InsideBlock bool
}

func BlockIDsForRanges(tree *Node, ranges []Range) ([]RangeBlock, map[string]struct{}, error) {
	if tree == nil || tree.Type != "doc" {
		return nil, nil, ErrTargetNotFound
	}
	blocks := make([]RangeBlock, len(ranges))
	ids := make(map[string]struct{})
	order := rangesByStart(ranges)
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
				blocks[index].ID, blocks[index].FirstHolder = id, first
			}
		}
		return true
	})
	return blocks, ids, nil
}

func rangesByStart(ranges []Range) []int {
	order := make([]int, len(ranges))
	for index := range order {
		order[index] = index
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(ranges[a].From, ranges[b].From) })
	return order
}
