package pmdoc

import (
	"crypto/rand"
	"fmt"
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
// the write itself wrote: the markdown's tree, or the fragment it splices in. Only named's ids are
// judged, because a splice that splits a block gives both halves the block's id, which is the
// document's to repair, not the caller's. A repeat live already carries is the document's own too
// - a browser write can leave one until settlement repairs it. Any other is refused rather than
// left to EnsureBlockIDs, which keeps the id for the first holder in document order: the write
// would move the id, and the ask row or anchor keyed on it, onto whichever of the blocks comes
// first. Only a typed block's markdown can name its id, so what this finds is markdown naming one
// id twice, or naming an id live holds outside the text the write replaces.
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
func EnsureBlockIDsCount(tree *Node) (stamped int) {
	return ensureBlockIDs(tree, mintBlockID)
}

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
