package pmdoc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// VersionBlocks records byte boundaries and parse constraints of a version's rendering.
type VersionBlocks struct {
	ends    []uint32
	spreads []int32
	flags   versionFlags
}

type versionFlags uint8

const (
	versionReadsOtherwise versionFlags = 1 << iota
	versionSpansCutShort
	versionBlankEmptyCode
	versionCarriesState
	versionOpensFrontMatter
	versionRuleFirst
	versionMarkTwice
)

var errVersionBlocks = errors.New("pmdoc: the version's blocks do not decode")

// VersionBlocks records only boundaries of the supplied rendering.
func (l *Layout) VersionBlocks(markdown string) (VersionBlocks, bool) {
	if l == nil || len(l.ends) == 0 || len(markdown) != int(l.ends[len(l.ends)-1])+1 {
		return VersionBlocks{}, false
	}
	blocks := VersionBlocks{ends: l.ends, flags: l.versionFlags()}
	for index, flags := range l.flags {
		if flags&blockUnheldSpread != 0 {
			blocks.spreads = append(blocks.spreads, int32(index))
		}
	}
	return blocks, true
}

func (l *Layout) versionFlags() versionFlags {
	var flags versionFlags
	switch cause := l.flaggedCause(); {
	case cause == markTwiceCause:
		flags |= versionMarkTwice
	case cause != "":
		flags |= versionReadsOtherwise
	case !l.blocksReadAlone():
		flags |= versionOpensFrontMatter
	}
	switch l.wholeCause {
	case causeSpansPastTheBudget:
		flags |= versionSpansCutShort
	case causeBlankEmptyCode:
		flags |= versionBlankEmptyCode
	}
	if l.renderingBareEmptyCode() {
		flags |= versionBlankEmptyCode
	}
	if !l.incremental && l.wholeCause == "" {
		flags |= versionCarriesState
	}
	if l.wholeCause == causeRuleFirst {
		flags |= versionRuleFirst
	}
	return flags
}

func (f versionFlags) standAloneCause(readsOtherwise bool) string {
	switch {
	case f&versionRuleFirst != 0:
		return causeRuleFirst
	case f&(versionCarriesState|versionSpansCutShort|versionBlankEmptyCode|versionOpensFrontMatter) != 0:
		return causeNotSpliceable
	case readsOtherwise && f&versionReadsOtherwise != 0:
		return verbatimTextCause
	case readsOtherwise && f&versionMarkTwice != 0:
		return markTwiceCause
	}
	return ""
}

// Encode writes delta-coded block ends, spread ordinals and rendering flags.
func (b VersionBlocks) Encode() (ends, spreads []byte, flags int16) {
	ends = make([]byte, 0, len(b.ends)*2)
	previous := uint32(0)
	for _, end := range b.ends {
		ends = binary.AppendUvarint(ends, uint64(end-previous))
		previous = end
	}
	ordinals := make([]int, len(b.spreads))
	for index, ordinal := range b.spreads {
		ordinals[index] = int(ordinal)
	}
	return ends, EncodeOrdinals(ordinals), int16(b.flags)
}

// DecodeVersionBlocks refuses malformed ranges before they can select stored text.
func DecodeVersionBlocks(ends, spreads []byte, flags int16) (VersionBlocks, error) {
	var blocks VersionBlocks
	previous := uint64(0)
	for at := 0; at < len(ends); {
		delta, read := binary.Uvarint(ends[at:])
		if read <= 0 || delta > math.MaxUint32-previous || len(blocks.ends) > 0 && delta < 2 {
			return VersionBlocks{}, fmt.Errorf("%w: invalid end at byte %d", errVersionBlocks, at)
		}
		previous += delta
		blocks.ends = append(blocks.ends, uint32(previous))
		at += read
	}
	ordinals, err := DecodeOrdinals(spreads)
	if err != nil {
		return VersionBlocks{}, err
	}
	for _, ordinal := range ordinals {
		if ordinal >= len(blocks.ends) {
			return VersionBlocks{}, fmt.Errorf("%w: spread %d of %d blocks", errVersionBlocks, ordinal, len(blocks.ends))
		}
		blocks.spreads = append(blocks.spreads, int32(ordinal))
	}
	if flags < 0 || flags > math.MaxUint8 {
		return VersionBlocks{}, fmt.Errorf("%w: flags %d", errVersionBlocks, flags)
	}
	blocks.flags = versionFlags(flags)
	return blocks, nil
}

// EncodeOrdinals writes ascending ordinals as unsigned differences.
func EncodeOrdinals(ordinals []int) []byte {
	out, previous := []byte{}, 0
	for _, ordinal := range ordinals {
		out = binary.AppendUvarint(out, uint64(ordinal-previous))
		previous = ordinal
	}
	return out
}

// DecodeOrdinals refuses overflowing or repeated ordinals.
func DecodeOrdinals(encoded []byte) ([]int, error) {
	var ordinals []int
	previous := uint64(0)
	for at := 0; at < len(encoded); {
		delta, read := binary.Uvarint(encoded[at:])
		if read <= 0 || delta > math.MaxInt32-previous || len(ordinals) > 0 && delta == 0 {
			return nil, fmt.Errorf("%w: invalid ordinal at byte %d", errVersionBlocks, at)
		}
		previous += delta
		ordinals = append(ordinals, int(previous))
		at += read
	}
	return ordinals, nil
}

// Blocks returns the number of recorded top-level blocks.
func (b VersionBlocks) Blocks() int { return len(b.ends) }

// Cut selects the bytes of one block, excluding its separator.
func (b VersionBlocks) Cut(ordinal int) (from, length int) {
	if ordinal > 0 {
		from = int(b.ends[ordinal-1]) + 2
	}
	return from, int(b.ends[ordinal]) - from
}

func (b VersionBlocks) unheldSpread(ordinal int) bool {
	_, found := slices.BinarySearch(b.spreads, int32(ordinal))
	return found
}

// WithTotalsSince derives a load's totals from a version and only the blocks changed since it.
func (l *Layout) WithTotalsSince(markdown string, read func(int) (*Node, error), version VersionBlocks, totals DocumentTotals, runs []BlockRun, old func(int) (string, bool)) (out *Layout, cause string) {
	var err error
	defer func() {
		if err != nil {
			out, cause = l, causeBlockRefused
		}
	}()
	defer recoverPanic(&out, &err, "measuring totals ahead of a version")
	if l == nil || len(l.ends) == 0 || len(markdown) != int(l.ends[len(l.ends)-1])+1 || l.BlocksMeasured() || l.Schema() != ServedSchema() {
		return l, causeNotSpliceable
	}
	blocks, ok := newBlocks(runs, version.Blocks())
	if !ok || blocks != len(l.ends) || totals.Blocks != int64(version.Blocks()) || !totals.valid() {
		return l, causeNotSpliceable
	}
	if cause := version.flags.standAloneCause(false); cause != "" {
		return l, cause
	}
	if cause := l.versionFlags().standAloneCause(false); cause != "" {
		return l, cause
	}
	if first, err := read(0); err != nil || first == nil {
		return l, causeBlockRefused
	} else if first.Type == "hr" {
		return l, causeRuleFirst
	}
	since := totalsSince{l: l, markdown: markdown, read: read, version: version, old: old, keys: l.footnoteKeys(), totals: totals.clone(), stored: totals.Stored}
	since.totals.Stored = nil
	if cause := since.walk(runs); cause != "" {
		return l, cause
	}
	if since.totals.Blocks != int64(len(l.ends)) || !since.totals.valid() || l.Schema() != ServedSchema() {
		return l, causeNotSpliceable
	}
	return l.WithDocumentTotals(since.totals), ""
}

type totalsSince struct {
	l               *Layout
	markdown        string
	read            func(int) (*Node, error)
	version         VersionBlocks
	old             func(int) (string, bool)
	keys            FootnoteLabelKeys
	totals          DocumentTotals
	stored          []StoredBlockReading
	addedStored     []StoredBlockReading
	before, after   listMarkers
	labels, sources [2][]string
	firstRule       bool
}

func (s *totalsSince) walk(runs []BlockRun) string {
	ordinal, index := 0, 0
	for _, run := range runs {
		for range run.Blocks {
			var cause string
			switch run.Edit {
			case BlockKept:
				cause = s.kept(ordinal, index)
				ordinal, index = ordinal+1, index+1
			case BlockChanged:
				if cause = s.removed(ordinal); cause == "" {
					cause = s.added(index)
				}
				ordinal, index = ordinal+1, index+1
			case BlockDeleted:
				cause = s.removed(ordinal)
				ordinal++
			case BlockInserted:
				cause = s.added(index)
				index++
			}
			if cause != "" {
				return cause
			}
		}
	}
	if s.firstRule {
		return causeRuleFirst
	}
	if cause := s.labelsKept(); cause != "" {
		return cause
	}
	s.totals.Stored = append(s.totals.Stored, s.addedStored...)
	slices.SortFunc(s.totals.Stored, func(a, b StoredBlockReading) int { return int(a.Block - b.Block) })
	return ""
}

func (s *totalsSince) removed(ordinal int) string {
	if cause := s.version.flags.standAloneCause(true); cause != "" {
		return cause
	}
	own, ok := s.old(ordinal)
	if !ok {
		return causeNotSpliceable
	}
	first := ordinal == 0
	written := &Node{Type: "paragraph"}
	if own != "" {
		read, measure := readRenderingBlock(own, first, blockStandIns(own, s.keys))
		if measure.read != nil || len(read) != 1 {
			return causeBlockRefused
		}
		written = asWritten(read[0])
	}
	s.firstRule = s.firstRule || first && written.Type == "hr"
	s.before.next(markerClass(written))
	s.labels[0] = append(s.labels[0], FootnoteDefinitionLabels(written)...)
	s.sources[0] = append(s.sources[0], sourceLabelsAt(own, first)...)
	block := s.l.measuredBlockAt(written, own, ordinal, s.keys)
	block = s.priorBlock(ordinal, block)
	s.remove(block, s.version.Blocks() == 1 || own != "")
	return ""
}

func (s *totalsSince) added(index int) string {
	written, source, cause := s.node(index)
	if cause != "" {
		return cause
	}
	if index == 0 {
		s.firstRule = s.firstRule || written.Type == "hr"
		if written.Type == "frontmatter" && !closedFrontMatter(written) {
			return verbatimTextCause
		}
	}
	if cause := s.marker(index); cause != "" {
		return cause
	}
	own := s.own(index)
	if _, ok := s.l.writesItsBytes(index, written, source, own, s.l.spanCharge(index)); !ok {
		return causeBlockRefused
	}
	s.labels[1] = append(s.labels[1], FootnoteDefinitionLabels(written)...)
	s.sources[1] = append(s.sources[1], sourceLabelsAt(own, index == 0)...)
	s.add(s.l.measuredBlockAt(written, own, index, s.keys), index, s.l.writtenAt(index))
	return ""
}

func (s *totalsSince) kept(ordinal, index int) string {
	class := s.l.flags[index] & blockMarkerClass
	other := s.before.next(class)
	if cause := s.marker(index); cause != "" {
		return cause
	}
	moved, flipped := (ordinal == 0) != (index == 0), other != (s.l.flags[index]&blockOtherListMarker != 0)
	if !moved && !flipped {
		if stored, found := s.storedAt(ordinal); found {
			stored.Block = int32(index)
			s.totals.Stored = append(s.totals.Stored, stored)
		}
		return ""
	}
	written, source, cause := s.node(index)
	if cause != "" {
		return cause
	}
	own := s.own(index)
	before := own
	markMoved := moved && (strings.HasPrefix(own, leadingMarkReference) || strings.HasPrefix(own, text.ByteOrderMark))
	if flipped || markMoved {
		var ok bool
		if before, ok = s.writtenWith(ordinal, index, written, source, other); !ok {
			return causeBlockRefused
		}
	}
	if moved {
		if written.Type == "hr" {
			return causeRuleFirst
		}
		if index == 0 && written.Type == "frontmatter" && !closedFrontMatter(written) {
			return verbatimTextCause
		}
		s.sources[0] = append(s.sources[0], sourceLabelsAt(before, ordinal == 0)...)
		s.sources[1] = append(s.sources[1], sourceLabelsAt(own, index == 0)...)
	}
	empty := class == blockEmptyParagraph
	previous := s.l.measuredBlockAt(written, before, ordinal, s.keys)
	previous = s.priorBlock(ordinal, previous)
	s.remove(previous, s.version.Blocks() == 1 || !empty)
	s.add(s.l.measuredBlockAt(written, own, index, s.keys), index, s.l.writtenAt(index))
	return ""
}

func (s *totalsSince) storedAt(ordinal int) (StoredBlockReading, bool) {
	at, found := slices.BinarySearchFunc(s.stored, int32(ordinal), func(entry StoredBlockReading, index int32) int { return int(entry.Block - index) })
	if !found {
		return StoredBlockReading{}, false
	}
	return s.stored[at], true
}

func (s *totalsSince) priorBlock(ordinal int, block measuredBlock) measuredBlock {
	block.stored.block = int32(ordinal)
	block.stored.found, block.stored.spreads = nil, nil
	if stored, found := s.storedAt(ordinal); found {
		exact := stored.stored()
		block.stored.found, block.stored.spreads = exact.found, exact.spreads
		block.record.spanless, block.record.written = stored.Measure.Spanless, stored.Measure.Written
		block.record.tasks, block.record.checked = stored.Measure.Tasks, stored.Measure.Checked
		block.since, block.uncreatable = stored.Measure.Since, stored.Measure.Uncreatable
	}
	return block
}

func (s *totalsSince) remove(block measuredBlock, written bool) {
	stored := s.totals.Stored
	s.totals.Stored = nil
	s.totals.add(block, written, -1)
	s.totals.Stored = stored
}

func (s *totalsSince) add(block measuredBlock, index int, written bool) {
	block.stored.block = int32(index)
	stored := s.totals.Stored
	s.totals.Stored = nil
	s.totals.add(block, written, 1)
	s.addedStored = append(s.addedStored, s.totals.Stored...)
	s.totals.Stored = stored
}

func (s *totalsSince) marker(index int) string {
	if s.after.next(s.l.flags[index]&blockMarkerClass) != (s.l.flags[index]&blockOtherListMarker != 0) {
		return causeNotSpliceable
	}
	return ""
}

func (s *totalsSince) node(index int) (written, source *Node, cause string) {
	block, err := s.read(index)
	if err != nil || block == nil || block.unfilled() {
		return nil, nil, causeBlockRefused
	}
	return asWritten(block), block, ""
}

func (s *totalsSince) own(index int) string { return s.markdown[s.l.start(index):s.l.ends[index]] }

func (s *totalsSince) writtenWith(ordinal, index int, written, source *Node, other bool) (string, bool) {
	r := &renderer{footnoteLabels: s.l.footnotes.set, breakLineHTML: htmlOnBreakLines(source, written), otherListMarker: other, bareEmptyCode: s.l.renderingBareEmptyCode(), spanBudget: maxSpanCells - s.l.spanCells + s.l.spanCharge(index)}
	if ordinal > 0 {
		r.b.WriteString("\n\n")
	}
	start := r.b.Len()
	r.block(written, "")
	return string(r.b.Bytes()[start:]), r.err == nil
}

func (s *totalsSince) labelsKept() string {
	for _, labels := range [][2][]string{s.labels, s.sources} {
		slices.Sort(labels[0])
		slices.Sort(labels[1])
		if !slices.Equal(labels[0], labels[1]) {
			return causeLabelChanged
		}
	}
	if (len(s.labels[0]) > 0 || len(s.sources[0]) > 0) && (s.l.folded || foldedLabels(s.l.SourceLabels())) {
		return causeLabelChanged
	}
	return ""
}
