package pmdoc

import (
	"cmp"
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

// WithBlockIDs answers tree with each missing or repeated block id minted on a copy of its node,
// since another tree can share tree's own nodes.
func WithBlockIDs(tree *Node) *Node {
	if tree == nil {
		return nil
	}
	repaired, _ := stampBlockIDsCopy(tree, claimedBlockIDs{}, MintBlockID)
	return repaired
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
	WholeDocument(tree).StampMissingBlockIDs(BlockIDCensus{}, nodes...)
}

// StampMissingBlockIDs is StampMissingBlockIDs over d, whose unread blocks hold the ids census counts.
func (d *SparseDocument) StampMissingBlockIDs(census BlockIDCensus, nodes ...*Node) {
	if len(nodes) == 0 {
		return
	}
	seen := d.takenBlockIDs(census)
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
	WholeDocument(tree).StampFreshBlockIDs(BlockIDCensus{}, nodes...)
}

// StampFreshBlockIDs is StampFreshBlockIDs over d, whose unread blocks hold the ids census counts.
func (d *SparseDocument) StampFreshBlockIDs(census BlockIDCensus, nodes ...*Node) {
	if len(nodes) == 0 {
		return
	}
	seen := d.takenBlockIDs(census)
	for _, node := range nodes {
		if node == nil {
			continue
		}
		node.Attrs = node.Attrs.withID(mintUniqueBlockID(seen, MintBlockID))
	}
}

func (d *SparseDocument) takenBlockIDs(census BlockIDCensus) blockIDClaims {
	seen := make(claimedBlockIDs)
	walkBlockIDs(d.node(), func(id string) bool {
		seen[id] = struct{}{}
		return true
	})
	return censusBlockIDs{claimedBlockIDs: seen, census: census}
}

type blockIDClaims interface {
	claim(string) bool
}

type claimedBlockIDs map[string]struct{}

func (s claimedBlockIDs) claim(id string) bool {
	if _, duplicate := s[id]; duplicate {
		return false
	}
	s[id] = struct{}{}
	return true
}

type censusBlockIDs struct {
	claimedBlockIDs
	census BlockIDCensus
}

func (s censusBlockIDs) claim(id string) bool {
	return s.census.Count(id) == 0 && s.claimedBlockIDs.claim(id)
}

func ensureBlockIDs(tree *Node, mint func() string) int {
	return ensureBlockIDsSeen(tree, claimedBlockIDs{}, mint)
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
	return mintUniqueBlockID(seen, mint), true
}

func mintUniqueBlockID(seen blockIDClaims, mint func() string) string {
	for {
		if id := mint(); id != "" && strings.IndexByte(id, 0) < 0 && seen.claim(id) {
			return id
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
