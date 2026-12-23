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
	return EnsureBlockIDsCount(tree) > 0
}

func RepeatedBlockID(live, next, named *Node) error {
	if err := wholeDocumentStandIn(live, "RepeatedBlockID"); err != nil {
		return err
	}
	if err := wholeDocumentStandIn(next, "RepeatedBlockID"); err != nil {
		return err
	}
	return repeatedBlockID(blockIDCounts(live), blockIDCounts(next), named)
}

// repeatedBlockID is RepeatedBlockID's verdict from the counts of the two documents: how many
// blocks of the document before the write carry each id, and how many of the one it would store.
// A sparse document counts its own way (RepeatedBlockIDSparse) and is judged here.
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

// walkBlockIDs visits every stored block id of tree, in document order: the id of every node but
// the document's own and the inline ones, which is the node set a stamp writes into.
//
// A top-level block of a sparse document the edit did not read (an unfilled stand-in) holds no id
// and is passed over: the ids its block holds are the census's (BlockIDCensus), and writing one
// into a stand-in would write it into every tree of the edit that shares the stand-in.
func walkBlockIDs(tree *Node, visit func(id string) bool) {
	Walk(tree, func(node *Node) bool {
		if node.Type == "doc" || isInlineNodeType(node.Type) || node.Unfilled() {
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
		if node.Type == "doc" || isInlineNodeType(node.Type) || node.Unfilled() {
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

func EnsureBlockIDsCount(tree *Node) (stamped int) {
	return ensureBlockIDs(tree, mintBlockID)
}

func ensureBlockIDs(tree *Node, mint func() string) (stamped int) {
	return ensureBlockIDsSeen(tree, blockIDSet{}, mint)
}

// blockIDClaims is the ids a stamp has passed: claim takes id for the node the stamp is at and
// reports true, or reports false where a node before it in document order carries id already.
// A whole tree's stamp holds them in a set (blockIDSet); a sparse document's holds the ids of the
// blocks the edit read and takes the others from the census (sparseBlockIDs).
type blockIDClaims interface {
	claim(id string) bool
}

// blockIDSet is every id a stamp of a whole tree has passed.
type blockIDSet map[string]struct{}

func (s blockIDSet) claim(id string) bool {
	if _, duplicate := s[id]; duplicate {
		return false
	}
	s[id] = struct{}{}
	return true
}

// ensureBlockIDsSeen is ensureBlockIDs over one tree of a document whose other trees the ids in
// seen come from: the stamp of a sparse document walks each block the edit read this way, with
// one seen for the whole document, so a block keeps an id only where no block before it in
// document order carries it (EnsureBlockIDsSparse).
func ensureBlockIDsSeen(tree *Node, seen blockIDClaims, mint func() string) (stamped int) {
	Walk(tree, func(node *Node) bool {
		if node.Type == "doc" || isInlineNodeType(node.Type) || node.Unfilled() {
			return true
		}
		if id, ok := storedBlockID(node); ok && seen.claim(id) {
			return true
		}
		var id string
		for {
			id = mint()
			if id != "" && seen.claim(id) {
				break
			}
		}
		node.Attrs = node.Attrs.withID(id)
		stamped++
		return true
	})
	return stamped
}

func storedBlockID(node *Node) (string, bool) {
	id := node.ID()
	return id, id != "" && strings.IndexByte(id, 0) < 0
}

// BlockIDForRange is the block id of the innermost block of tree holding r, "" where the blocks
// holding it carry none, and ErrTargetNotFound where tree is no document. A range inside a block
// of a sparse document the edit did not read is ErrStandIn: the block carries an id, and only the
// block itself holds it.
func BlockIDForRange(tree *Node, r Range) (string, error) {
	if tree == nil || tree.Type != "doc" {
		return "", ErrTargetNotFound
	}
	if err := standInWithin(tree, r); err != nil {
		return "", err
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
