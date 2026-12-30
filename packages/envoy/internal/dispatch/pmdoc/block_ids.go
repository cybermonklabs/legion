package pmdoc

import (
	"crypto/rand"
	"fmt"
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

func SetBlockIDGenerator(mint func() string) {
	blockIDGenerator.Lock()
	defer blockIDGenerator.Unlock()
	if mint == nil {
		blockIDGenerator.mint = newBlockID
		return
	}
	blockIDGenerator.mint = mint
}

func mintBlockID() string {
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

func EnsureBlockIDs(tree *Node) bool {
	return ensureBlockIDs(tree, mintBlockID) > 0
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
	if id, replace := claimBlockID(node, seen, mintBlockID); replace {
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
	return repeatedBlockID(held, written, named)
}

func repeatedBlockID(held, written map[string]int, named *Node) error {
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

// EnsureBlockIDsWith gives each block that lacks an id of its own the next id of mint,
// or a random one where mint is nil, and counts them.
func EnsureBlockIDsWith(tree *Node, mint func() string) (stamped int) {
	if mint == nil {
		mint = mintBlockID
	}
	return ensureBlockIDs(tree, mint)
}

type blockIDClaims interface {
	claim(string) bool
}

type blockIDSet map[string]struct{}

func (s blockIDSet) claim(id string) bool {
	if _, duplicate := s[id]; duplicate {
		return false
	}
	s[id] = struct{}{}
	return true
}

func ensureBlockIDs(tree *Node, mint func() string) int {
	return ensureBlockIDsSeen(tree, blockIDSet{}, mint)
}

func ensureBlockIDsSeen(tree *Node, seen blockIDClaims, mint func() string) (stamped int) {
	Walk(tree, func(node *Node) bool {
		if id, replace := claimBlockID(node, seen, mint); replace {
			node.Attrs = node.Attrs.withID(id)
			stamped++
		}
		return true
	})
	return stamped
}

func claimBlockID(node *Node, seen blockIDClaims, mint func() string) (string, bool) {
	if node.Type == "doc" || isInlineNodeType(node.Type) || node.unfilled() {
		return "", false
	}
	if id, ok := storedBlockID(node); ok && seen.claim(id) {
		return id, false
	}
	for {
		if id := mint(); id != "" && seen.claim(id) {
			return id, true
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
