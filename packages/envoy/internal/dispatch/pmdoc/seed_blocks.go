package pmdoc

import (
	"encoding/binary"
	"fmt"
	"hash/maphash"
	"math"
	"slices"
	"sort"
)

// Seeds is a stored version's top-level blocks, each node holding the rung its stored bytes wrote
// it at (Node.source), for a tree that holds no markdown of its own, such as a room's: Spell starts
// every node of such a tree at its first choice, so a write that changes one block would store
// another block it left unchanged in another spelling than the version holds, and near the byte
// bound lose there where that spelling lost nothing.
type Seeds struct {
	blocks []*Node
	sums   []uint64
	sizes  []int
	// bySum is the index of each stored block under its sum, in document order.
	bySum map[uint64][]int
}

// StoredSeeds reads markdown, a stored version, as a room's read of it does (ParseRendering), and
// keeps its blocks' seeds.
func StoredSeeds(markdown string) (*Seeds, error) {
	stored, err := ParseRendering(markdown)
	if err != nil {
		return nil, err
	}
	seeds := &Seeds{blocks: stored.Children, bySum: map[uint64][]int{}}
	seeds.sums, seeds.sizes = blockSums(stored.Children)
	for index, sum := range seeds.sums {
		seeds.bySum[sum] = append(seeds.bySum[sum], index)
	}
	return seeds, nil
}

// Seed gives each top-level block of tree that a stored block equals node for node, a typed block
// under the same id, that stored block's seeds, and answers how many blocks it seeded. A seed is a
// start, which Spell's block readings verify, so an equal block in the other spelling of a repeated
// text is as good a source as its own.
//
// The blocks align in document order, so a block inserted or deleted before an unchanged one does
// not move its match: the blocks whose content one block alone holds on each side anchor it,
// those anchors in the order both sides keep (the longest increasing run of their stored indexes),
// and between two anchors the blocks that agree from either end. A block the alignment leaves
// unmatched, such as one of several equal blocks between two inserts, takes the seeds of the first
// equal stored block.
func (s *Seeds) Seed(tree *Node) int {
	if s == nil || tree == nil || len(s.blocks) == 0 {
		return 0
	}
	blocks := tree.Children
	sums, _ := blockSums(blocks)
	counts := make(map[uint64]int, len(sums))
	for _, sum := range sums {
		counts[sum]++
	}
	type pair struct{ at, stored int }
	var candidates []pair
	for index, sum := range sums {
		if stored := s.bySum[sum]; len(stored) == 1 && counts[sum] == 1 && s.same(blocks[index], stored[0]) {
			candidates = append(candidates, pair{index, stored[0]})
		}
	}
	anchors := make([]pair, 0, len(candidates)+2)
	anchors = append(anchors, pair{-1, -1})
	for _, index := range increasingStored(len(candidates), func(i int) int { return candidates[i].stored }) {
		anchors = append(anchors, candidates[index])
	}
	anchors = append(anchors, pair{len(blocks), len(s.blocks)})
	matched := make([]bool, len(blocks))
	match := func(at, stored int) bool {
		if sums[at] != s.sums[stored] || !s.same(blocks[at], stored) {
			return false
		}
		copySeeds(blocks[at], s.blocks[stored])
		matched[at] = true
		return true
	}
	for k := 1; k < len(anchors); k++ {
		from, to := anchors[k-1], anchors[k]
		at, stored := from.at+1, from.stored+1
		for at < to.at && stored < to.stored && match(at, stored) {
			at, stored = at+1, stored+1
		}
		for last, lastStored := to.at-1, to.stored-1; last >= at && lastStored >= stored && match(last, lastStored); {
			last, lastStored = last-1, lastStored-1
		}
		if to.at < len(blocks) {
			copySeeds(blocks[to.at], s.blocks[to.stored])
			matched[to.at] = true
		}
	}
	seeded := 0
	for at, block := range blocks {
		// A block the alignment left unmatched takes the seeds of the first stored block of its
		// sum where that block is equal; one that is not shares the sum by a collision, and the
		// room's block is then spelled from its first choice.
		if stored := s.bySum[sums[at]]; !matched[at] && len(stored) > 0 && s.same(block, stored[0]) {
			copySeeds(block, s.blocks[stored[0]])
			matched[at] = true
		}
		if matched[at] {
			seeded++
		}
	}
	return seeded
}

// same reports whether block equals the stored block at index node for node, a typed block's id
// included: stored markdown writes a typed block's id, and none of an untyped block's, whose parse
// mints a fresh one.
func (s *Seeds) same(block *Node, index int) bool {
	spellScanWork.Add(uint64(s.sizes[index]))
	stored := s.blocks[index]
	if _, typed := typedBlock(block.Type); typed && !equalAttr(block.Attrs.BlockID, stored.Attrs.BlockID) {
		return false
	}
	return block.Equal(stored)
}

var blockSumSeed = maphash.MakeSeed()

// blockSums is a sum of each block over what Equal compares, the attributes it holds included,
// with a typed block's id and no untyped one's, so blocks Seed takes as equal have one sum, and the
// bytes each sum read. Equal takes a null attribute, which a room's live read makes of the
// editor's empty one, as an absent one, which a parse leaves, so neither is in the sum.
func blockSums(blocks []*Node) ([]uint64, []int) {
	sums, sizes := make([]uint64, len(blocks)), make([]int, len(blocks))
	var count [8]byte
	var entries []attrEntry
	writeEntries := func(sum *maphash.Hash) int {
		slices.SortFunc(entries, compareAttrEntries)
		size := 0
		for _, entry := range entries {
			if entry.name == BlockIDAttr || entry.value == nil {
				continue
			}
			sum.WriteString(entry.name)
			sum.WriteByte(0)
			size += len(entry.name) + 2 + writeAttrValue(sum, entry.value)
			sum.WriteByte(0)
		}
		return size
	}
	for index, block := range blocks {
		var sum maphash.Hash
		sum.SetSeed(blockSumSeed)
		if _, typed := typedBlock(block.Type); typed {
			sum.WriteString(block.Attrs.BlockID.Value())
		}
		size := 0
		Walk(block, func(node *Node) bool {
			sum.WriteString(node.Type)
			sum.WriteByte(0)
			sum.WriteString(node.Text)
			sum.WriteByte(0)
			entries = node.Attrs.appendEntries(entries[:0], node.Type, false)
			size += writeEntries(&sum)
			for _, mark := range node.Marks {
				sum.WriteString(mark.Type)
				sum.WriteByte(0)
				entries = mark.Attrs.appendEntries(entries[:0], mark.Type, appendAttrs)
				size += writeEntries(&sum) + len(mark.Type) + 1
			}
			binary.LittleEndian.PutUint64(count[:], uint64(len(node.Children)))
			sum.Write(count[:])
			size += len(node.Type) + len(node.Text) + 2
			return true
		})
		sums[index], sizes[index] = sum.Sum64(), size
	}
	total := 0
	for _, size := range sizes {
		total += size
	}
	spellScanWork.Add(uint64(total))
	return sums, sizes
}

// writeAttrValue writes value, an attribute a node holds, into sum, and answers the bytes it
// read: a string as its bytes, a number as its float64 bits, zero and NaN each as one, a bool as a
// byte, and a list or a map as fmt prints it, its keys sorted.
func writeAttrValue(sum *maphash.Hash, value any) int {
	switch v := value.(type) {
	case string:
		sum.WriteString(v)
		return len(v)
	case bool:
		if v {
			sum.WriteByte(1)
		} else {
			sum.WriteByte(0)
		}
		return 1
	}
	if number, ok := coreNumber(value); ok {
		switch {
		case number == 0:
			number = 0
		case math.IsNaN(number):
			number = math.NaN()
		}
		var bits [8]byte
		binary.LittleEndian.PutUint64(bits[:], math.Float64bits(number))
		sum.Write(bits[:])
		return len(bits)
	}
	text := fmt.Sprint(value)
	sum.WriteString(text)
	return len(text)
}

// increasingStored answers the indexes, in order, of a longest run of n items whose stored(i)
// increases.
func increasingStored(n int, stored func(int) int) []int {
	var tails []int
	previous := make([]int, n)
	for i := range n {
		at := sort.Search(len(tails), func(k int) bool { return stored(tails[k]) >= stored(i) })
		previous[i] = -1
		if at > 0 {
			previous[i] = tails[at-1]
		}
		if at == len(tails) {
			tails = append(tails, i)
		} else {
			tails[at] = i
		}
	}
	run := make([]int, len(tails))
	if len(tails) == 0 {
		return run
	}
	for k, i := len(tails)-1, tails[len(tails)-1]; k >= 0; k, i = k-1, previous[i] {
		run[k] = i
	}
	return run
}

// copySeeds gives each node of to the seed of the node of from in its place; the two are equal
// node for node.
func copySeeds(to, from *Node) {
	to.source = from.source
	for index, child := range to.Children {
		copySeeds(child, from.Children[index])
	}
}
