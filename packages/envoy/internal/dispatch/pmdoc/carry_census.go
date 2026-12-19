package pmdoc

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The carry census. An approval carry reads the carry unit of every top-level block it reads
// something of (carryUnit): the blocks holding a typed block, whose writings a carry neutralises
// differently, and the plain blocks whose escapes, list markers, leading byte-order mark or rule
// spelling a carry's dropped blocks could change. A layout whose records are measured
// (MeasureBlocks) holds every unit. Every other layout a render makes holds the units of the
// typed blocks alone, the blocks the render's offsets name as holding one, each written at its
// place (readsItsBytes) right after the render (renderWithLayout); a splice keeps them for the
// blocks it keeps and writes them for the blocks it renders, so an edit reads and renders no
// untouched block for them. It never holds a unit of a plain block: CarryStream composes such a
// block from its own bytes, and answers the whole carry (CarryWholeError, causeCensusPlainBlock)
// where a drop would change how one of them is written.

// causeCensusPlainBlock: a carry's dropped blocks change how a plain block the census holds no
// unit of is written: its footnote escapes, its list marker, its leading byte-order mark or its
// first rule's spelling.
const causeCensusPlainBlock = "a plain block the carry census holds no unit of"

// WithCarryCensus is a copy of l whose carry reads (CarryStream, CarryAskNodes, TypedFactsTree,
// WalkAskWordings, MarkedCheckBlocks) answer from the units of the top-level blocks of markdown,
// l's rendering, that hold a typed block, as offsets, that rendering's block offsets, name them:
// each block read through read and written at its place (readsItsBytes). It answers l itself
// where l's records are measured, which hold every unit, or l holds a census already (every
// render and splice keeps one), and an error where a block does not write the bytes the rendering
// holds for it.
func (l *Layout) WithCarryCensus(markdown string, offsets []BlockOffset, read func(index int) (*Node, error)) (census *Layout, err error) {
	defer recoverPanic(&census, &err, "taking a layout's carry census")
	if l == nil || l.measuredRecords() != nil || l.census != nil {
		return l, nil
	}
	units, err := l.carryCensusUnits(markdown, offsets, read)
	if err != nil {
		return nil, err
	}
	next := *l
	next.census = &units
	return &next, nil
}

// carryCensusUnits is the carry unit of each top-level block of l, of markdown, that holds a
// typed block (CarryCensusBlocks), each read through read and written at its place.
func (l *Layout) carryCensusUnits(markdown string, offsets []BlockOffset, read func(index int) (*Node, error)) ([]blockCarryUnit, error) {
	if len(l.ends) == 0 || len(markdown) != int(l.ends[len(l.ends)-1])+len("\n") {
		return nil, fmt.Errorf("%w: the layout records no rendering of %d bytes to take a census of", ErrSchema, len(markdown))
	}
	indexes := l.CarryCensusBlocks(offsets)
	units := make([]blockCarryUnit, 0, len(indexes))
	for _, index := range indexes {
		block, err := read(index)
		if err != nil {
			return nil, err
		}
		if block == nil || block.Unfilled() {
			return nil, fmt.Errorf("%w: the census reads no block %d", ErrStandIn, index)
		}
		written := asWritten(block)
		unit, ok := l.readsItsBytes(index, written, block, markdown[l.start(index):l.ends[index]], l.chargeOf(index))
		if !ok {
			return nil, fmt.Errorf("%w: block %d writes other bytes than the layout's rendering holds for it", ErrSchema, index)
		}
		if unit != nil {
			units = append(units, blockCarryUnit{block: int32(index), unit: unit})
		}
	}
	return units, nil
}

// holdsTypedBlock reports whether node is or holds a typed block (IsTypedBlock): a block the
// census holds the unit of.
func holdsTypedBlock(node *Node) bool {
	held := false
	Walk(node, func(n *Node) bool {
		held = held || IsTypedBlock(n.Type)
		return !held
	})
	return held
}

// CarryCensusBlocks is the index of each top-level block of l that holds a block offsets name as
// typed (IsTypedBlock), in document order, once each: the blocks a carry census reads
// (WithCarryCensus), and none where l's records are measured, which hold every unit.
func (l *Layout) CarryCensusBlocks(offsets []BlockOffset) []int {
	if l == nil || l.measuredRecords() != nil {
		return nil
	}
	var indexes []int
	for _, offset := range offsets {
		if !IsTypedBlock(offset.Type) {
			continue
		}
		index := sort.Search(len(l.ends), func(at int) bool { return int(l.ends[at]) > offset.From })
		if index < len(l.ends) && (len(indexes) == 0 || indexes[len(indexes)-1] != index) {
			indexes = append(indexes, index)
		}
	}
	slices.Sort(indexes)
	return slices.Compact(indexes)
}

// chargeOf is the span cells top-level block index's own tables charged the render.
func (l *Layout) chargeOf(index int) int {
	for _, held := range l.charges {
		if held.block == int32(index) {
			return int(held.cells)
		}
	}
	return 0
}

// censusUnit is the unit the census holds of top-level block index, and nil for a block it holds
// none of.
func censusUnit(units []blockCarryUnit, index int) *carryUnit {
	at, found := slices.BinarySearchFunc(units, int32(index), func(held blockCarryUnit, index int32) int { return int(held.block - index) })
	if !found {
		return nil
	}
	return units[at].unit
}

// censusPlainChange reports whether CarryStream, composing a census layout's stream, meets a plain
// block it holds no unit of whose writing the carry's drops change: flipped says its list marker
// flips, labelsChanged that the document's footnote labels changed, becomesFirst that it is the
// stream's first block where it was not or the other way, own its bytes.
func (l *Layout) censusPlainChange(flipped, labelsChanged, becomesFirst bool, own string) bool {
	switch {
	case flipped:
		return true
	case labelsChanged && len(l.footnotes.set.keys) > 0:
		return true
	case becomesFirst && (strings.HasPrefix(own, text.ByteOrderMark) || strings.HasPrefix(own, leadingMarkReference)):
		return true
	}
	return false
}
