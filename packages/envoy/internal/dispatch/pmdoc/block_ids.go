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

func SetBlockIDGenerator(mint func() string) {
	blockIDGenerator.Lock()
	defer blockIDGenerator.Unlock()
	if mint == nil {
		blockIDGenerator.mint = newBlockID
		return
	}
	blockIDGenerator.mint = mint
}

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

// WithBlockIDs repairs block ids without changing nodes shared with another tree.
func WithBlockIDs(tree *Node) *Node {
	return withBlockIDs(tree, make(map[string]struct{}))
}

func withBlockIDs(node *Node, seen map[string]struct{}) *Node {
	if node == nil {
		return nil
	}
	out := node
	if id := blockIDToStamp(node, seen, mintBlockID); id != "" {
		copied := *node
		copied.Attrs = copied.Attrs.withID(id)
		out = &copied
	}
	copiedChildren := false
	for index, child := range node.Children {
		if next := withBlockIDs(child, seen); next != child {
			if out == node {
				copied := *node
				out = &copied
			}
			if !copiedChildren {
				out.Children = slices.Clone(node.Children)
				copiedChildren = true
			}
			out.Children[index] = next
		}
	}
	return out
}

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

// StampFreshBlockIDs assigns each non-nil node in nodes a freshly minted storable blockId that does
// not repeat any storable blockId in tree or any id minted earlier in the call.
func StampFreshBlockIDs(tree *Node, nodes ...*Node) {
	if len(nodes) == 0 {
		return
	}
	seen := blockIDSet(tree)
	for _, node := range nodes {
		if node == nil {
			continue
		}
		node.Attrs = node.Attrs.withID(mintUniqueBlockID(seen, MintBlockID))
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
		if id := blockIDToStamp(node, seen, mint); id != "" {
			node.Attrs = node.Attrs.withID(id)
			stamped++
		}
		return true
	})
	return stamped
}

func blockIDToStamp(node *Node, seen map[string]struct{}, mint func() string) string {
	if node.Type == "doc" || isInlineNodeType(node.Type) {
		return ""
	}
	if id, ok := storedBlockID(node); ok {
		if _, duplicate := seen[id]; !duplicate {
			seen[id] = struct{}{}
			return ""
		}
	}
	return mintUniqueBlockID(seen, mint)
}

func mintUniqueBlockID(seen map[string]struct{}, mint func() string) string {
	for {
		id := mint()
		if id != "" && strings.IndexByte(id, 0) < 0 {
			if _, duplicate := seen[id]; !duplicate {
				seen[id] = struct{}{}
				return id
			}
		}
	}
}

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
