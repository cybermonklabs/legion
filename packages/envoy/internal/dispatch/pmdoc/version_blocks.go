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

// What a version keeps of its rendering's top-level blocks for a load ahead of it, and the totals
// such a load takes from the version's (Layout.WithTotalsSince). A room loaded from stored state
// that holds changes no version holds renders that state, and no version stored the totals of that
// rendering. The latest version stored the totals of its own (DocumentTotals), and its Yjs state
// names the top-level blocks changed since; every other block's record is the record the version's
// totals counted for it, provided its bytes and its place read as they did. So the load's totals
// are the version's, less the records of the version blocks the change replaced or removed,
// measured from the bytes the version stored for each, plus the records of the blocks the load
// renders in their place, measured from the load's tree. A version records what those bytes need
// that they do not say themselves: where each block ends, which blocks hold a list whose spread
// the block as written holds none of (blockUnheldSpread), and whether its blocks' bytes stand alone
// (versionFlags).

// VersionBlocks is what a version keeps of the layout of its rendering: the end of each top-level
// block in its stored text, the separator after it excluded; the ordinals of the blocks flagged
// blockUnheldSpread, ascending; and what the render says of every block at once (versionFlags).
type VersionBlocks struct {
	ends    []uint32
	spreads []int32
	flags   versionFlags
}

// versionFlags is what a version's render says of every block's bytes at once. Each set flag is a
// reason a block's bytes in the version do not stand for that block alone, under the cause an
// agent edit's splice of that render declines with (AgentSplice): the narrowed rule's "verbatim
// text" for a flagged block, "a rule first or becoming first" for a render whose first block is a
// rule (versionRuleFirst), which the render spells from the whole document, and the cause of a
// render no splice continues for every other.
type versionFlags uint8

const (
	// versionReadsOtherwise: a block the narrowed rule flags (blockVerbatimText), beside which no
	// block's bytes read alone as the whole parse reads them there, so no record measured of a
	// block's bytes alone is the record the version's totals counted for it.
	versionReadsOtherwise versionFlags = 1 << iota
	// versionSpansCutShort: the span budget ran out in a table, which then wrote short.
	versionSpansCutShort
	// versionBlankEmptyCode: an empty code block was written with a line between its fences, and
	// the document written again with its empty code blocks bare.
	versionBlankEmptyCode
	// versionCarriesState: a block left the renderer holding state into the block after it.
	versionCarriesState
	// versionOpensFrontMatter: the first block opens front matter its own bytes leave open, which
	// every later line can end, so no block's bytes read alone.
	versionOpensFrontMatter
	versionRuleFirst
)

var errVersionBlocks = errors.New("pmdoc: the version's blocks do not decode")

// VersionBlocks is what a version whose stored text is markdown keeps of l, the layout of that
// rendering, and false where l records no rendering of markdown.
func (l *Layout) VersionBlocks(markdown string) (VersionBlocks, bool) {
	if l == nil || len(l.ends) == 0 || len(markdown) != int(l.ends[len(l.ends)-1])+len("\n") {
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

// versionFlags is what l says of every block's bytes at once (versionFlags).
func (l *Layout) versionFlags() versionFlags {
	var flags versionFlags
	switch {
	case l.holdsFlaggedBlock():
		flags |= versionReadsOtherwise
	case !l.measuredBlocks:
		flags |= versionOpensFrontMatter
	}
	switch l.carryWholeCause {
	case causeSpansPastTheBudget:
		flags |= versionSpansCutShort
	case causeBlankEmptyCode:
		flags |= versionBlankEmptyCode
	}
	if l.bareEmptyCode {
		flags |= versionBlankEmptyCode
	}
	if l.carriesState {
		flags |= versionCarriesState
	}
	if l.wholeCause == causeRuleFirst {
		flags |= versionRuleFirst
	}
	return flags
}

// standAloneCause is the cause a load ahead of a version declines for where the render flags
// say a block's bytes do not stand alone: what an agent edit's splice of that render declines with
// (AgentSplice), "a rule first or becoming first" for a render whose first block is a rule,
// "the rendering is not one a splice continues" for another render no splice continues (finish),
// and "verbatim text" for one holding a flagged block, which counts only where the load measures a
// block from the version's bytes (readsOtherwise).
func (flags versionFlags) standAloneCause(readsOtherwise bool) string {
	switch {
	case flags&versionRuleFirst != 0:
		return causeRuleFirst
	case flags&(versionCarriesState|versionSpansCutShort|versionBlankEmptyCode|versionOpensFrontMatter) != 0:
		return causeNotSpliceable
	case readsOtherwise && flags&versionReadsOtherwise != 0:
		return verbatimTextCause
	}
	return ""
}

// Encode is b as a version's row stores it: the ends as unsigned varints of the difference from
// the end before each, the spread ordinals as EncodeOrdinals writes them, and the flags.
func (b VersionBlocks) Encode() (ends, spreads []byte, flags int16) {
	ends = make([]byte, 0, len(b.ends)*2)
	previous := uint32(0)
	for _, end := range b.ends {
		ends = binary.AppendUvarint(ends, uint64(end-previous))
		previous = end
	}
	ordinals := make([]int, len(b.spreads))
	for at, ordinal := range b.spreads {
		ordinals[at] = int(ordinal)
	}
	return ends, EncodeOrdinals(ordinals), int16(b.flags)
}

// DecodeVersionBlocks is the VersionBlocks Encode wrote.
func DecodeVersionBlocks(ends, spreads []byte, flags int16) (VersionBlocks, error) {
	var blocks VersionBlocks
	previous := uint64(0)
	for at := 0; at < len(ends); {
		delta, read := binary.Uvarint(ends[at:])
		if read <= 0 || previous+delta > math.MaxUint32 {
			return VersionBlocks{}, fmt.Errorf("%w: a block end past byte %d", errVersionBlocks, at)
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
			return VersionBlocks{}, fmt.Errorf("%w: spread block %d of %d blocks", errVersionBlocks, ordinal, len(blocks.ends))
		}
		blocks.spreads = append(blocks.spreads, int32(ordinal))
	}
	if flags < 0 || flags > math.MaxUint8 {
		return VersionBlocks{}, fmt.Errorf("%w: flags %d", errVersionBlocks, flags)
	}
	blocks.flags = versionFlags(flags)
	return blocks, nil
}

// EncodeOrdinals is ordinals, ascending, as unsigned varints of the difference from the one before
// each, the first from 0: an empty slice, not nil, for none, which a column stores as no bytes
// rather than null.
func EncodeOrdinals(ordinals []int) []byte {
	out := []byte{}
	previous := 0
	for _, ordinal := range ordinals {
		out = binary.AppendUvarint(out, uint64(ordinal-previous))
		previous = ordinal
	}
	return out
}

// DecodeOrdinals is the ordinals EncodeOrdinals wrote.
func DecodeOrdinals(encoded []byte) ([]int, error) {
	var ordinals []int
	previous := uint64(0)
	for at := 0; at < len(encoded); {
		delta, read := binary.Uvarint(encoded[at:])
		if read <= 0 || previous+delta > math.MaxInt32 || (len(ordinals) > 0 && delta == 0) {
			return nil, fmt.Errorf("%w: an ordinal past byte %d", errVersionBlocks, at)
		}
		previous += delta
		ordinals = append(ordinals, int(previous))
		at += read
	}
	return ordinals, nil
}

// Blocks is how many top-level blocks the version's rendering holds.
func (b VersionBlocks) Blocks() int {
	return len(b.ends)
}

// Cut is where the bytes of the version's top-level block ordinal lie in its stored text: from,
// and how many.
func (b VersionBlocks) Cut(ordinal int) (from, length int) {
	if ordinal > 0 {
		from = int(b.ends[ordinal-1]) + len("\n\n")
	}
	return from, int(b.ends[ordinal]) - from
}

// unheldSpread reports whether the version's block ordinal is flagged blockUnheldSpread.
func (b VersionBlocks) unheldSpread(ordinal int) bool {
	_, found := slices.BinarySearch(b.spreads, int32(ordinal))
	return found
}

// WithTotalsSince is an edit's copy of l, the layout of markdown, a load's rendering of a state
// ahead of a version (WithDocumentTotals), holding the totals of l's blocks' records, taken from
// totals, the totals the version stored of its rendering, by the delta of the blocks runs changes
// (DocumentTotals): it answers l itself and the cause where that delta is not exact.
//
// runs is the change from the version's rendering, whose blocks version describes, to l's, in
// document order (BlockRun): each changed, inserted or deleted block, and every block whose stored
// text the version's writer transformed among the changed ones. old answers the bytes the version
// stored for each of its blocks a run changes or deletes, read through version's cuts, and read
// answers top-level block index of l's rendering as the tree given to its render held it. No other
// block is read, rendered or measured but a kept one whose bytes or place the change moved: a list
// whose other-list-marker flag a change before it flips, which takes the other marker it wrote in
// the version and is rendered with it, and the block that becomes or stops being the first. Each
// of those takes its record at its version place away and its record here in, as a room's splice
// takes them (splicer.rerender, splicer.carryFirstTotals).
//
// Every version block it measures is measured from its bytes alone, as a room's splice of a
// browser's commit measures a block it replaces (keptTotalsFromBytes): read with the footnote
// labels of l, which are the version's where the change leaves every label alone, and counted as
// spreading where the version flags its list as holding no spread. Every block of l it measures is
// measured from its node, as an edit measures a block it reads (MeasureBlock). It declines, with
// the cause a room's splice of the same rendering declines or keeps no totals for, where a block's
// bytes do not stand for it alone - in the version (versionFlags) or here - where the change adds
// or removes a footnote label, where a rule is or becomes the first block, where the first block
// changes and holds front matter its bytes leave open, and where a block does not read, validate or
// render.
func (l *Layout) WithTotalsSince(markdown string, read func(index int) (*Node, error), version VersionBlocks, totals DocumentTotals, runs []BlockRun, old func(ordinal int) (string, bool)) (withTotals *Layout, cause string) {
	var err error
	defer func() {
		if err != nil {
			withTotals, cause = l, causeBlockRefused
		}
	}()
	defer recoverPanic(&withTotals, &err, "measuring the totals of a load ahead of a version")
	if l == nil || len(l.ends) == 0 || len(markdown) != int(l.ends[len(l.ends)-1])+len("\n") || l.measuredRecords() != nil {
		return l, causeNotSpliceable
	}
	blocks, ok := newBlocks(runs, version.Blocks())
	if !ok || blocks != len(l.ends) || totals.Blocks != int64(version.Blocks()) {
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
		// The render spells a rule that opens the document from the whole document.
		return l, causeRuleFirst
	}
	since := totalsSince{l: l, markdown: markdown, read: read, version: version, old: old, keys: l.footnoteKeys(), totals: totals.clone()}
	if cause := since.walk(runs); cause != "" {
		return l, cause
	}
	if since.totals.Blocks != int64(len(l.ends)) {
		return l, causeNotSpliceable
	}
	return l.WithDocumentTotals(since.totals), ""
}

// totalsSince is one WithTotalsSince under way: the totals so far, the list markers of the version's
// blocks and of l's so far, and the footnote labels the blocks it measured define on either side.
type totalsSince struct {
	l        *Layout
	markdown string
	read     func(index int) (*Node, error)
	version  VersionBlocks
	old      func(ordinal int) (string, bool)
	keys     FootnoteLabelKeys
	totals   DocumentTotals
	// before and after are the list markers of the version's blocks and of l's so far.
	before, after listMarkers
	// labels and sources are the footnote labels the measured blocks define, as their nodes name
	// them and as their parses spell them, in the version ([0]) and here ([1]).
	labels, sources [2][]string
	// firstRule says a rule is the first block of the version or of l.
	firstRule bool
}

// walk takes each block runs reads, in document order, and answers the cause of a decline.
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
	return s.labelsKept()
}

// removed takes version block ordinal, which the change replaced or deleted, out of the totals:
// its record measured from the bytes the version stored for it.
func (s *totalsSince) removed(ordinal int) string {
	if cause := s.version.flags.standAloneCause(true); cause != "" {
		return cause
	}
	own, ok := s.old(ordinal)
	if !ok {
		return causeNotSpliceable
	}
	first := ordinal == 0
	var written *Node
	if own == "" {
		// The render writes an empty paragraph as nothing, and nothing else so.
		written = &Node{Type: "paragraph"}
	} else {
		read, measure := s.l.schemaContext().manifest.readRenderingBlock(own, first, blockStandIns(own, s.keys))
		if measure.read != nil || len(read) != 1 {
			return causeBlockRefused
		}
		written = asWritten(read[0])
	}
	s.firstRule = s.firstRule || (first && written.Type == "hr")
	s.before.next(markerClass(written))
	s.labels[0] = append(s.labels[0], FootnoteDefinitionLabels(written)...)
	s.sources[0] = append(s.sources[0], s.l.schemaContext().manifest.sourceLabelsAt(own, first)...)
	block := s.l.schemaContext().manifest.measureOneBlock(ordinal, written, own, s.keys)
	if s.version.unheldSpread(ordinal) && len(block.stored.spreads) == 0 {
		s.totals.Spreading--
	}
	s.totals.add(block, s.version.Blocks() == 1 || own != "", -1)
	return ""
}

// added puts block index of l, which the change replaced or inserted, into the totals: its record
// measured from its node, held to the bytes l's rendering holds for it.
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
	if _, ok := s.l.writesItsBytes(index, written, source, own, s.charge(index), false); !ok {
		return causeBlockRefused
	}
	s.labels[1] = append(s.labels[1], FootnoteDefinitionLabels(written)...)
	s.sources[1] = append(s.sources[1], s.l.schemaContext().manifest.sourceLabelsAt(own, index == 0)...)
	s.totals.add(s.l.schemaContext().manifest.measureOneBlock(index, written, own, s.keys), s.l.writtenAt(index), 1)
	return ""
}

// kept is block ordinal of the version, unchanged as block index of l. Its record stands in the
// totals unless the change moved its other-list-marker flag, which a change of the marker class
// before it flips, or its place as the first block: then its record at its version place, its bytes
// there being its node written with the version's marker at that place, is taken away and its
// record here put in. A leading U+FEFF writes as a character reference at the first place and as
// itself at any other, so a block that opens with one is written again at its version place.
func (s *totalsSince) kept(ordinal, index int) string {
	class := s.l.flags[index] & blockMarkerClass
	other := s.before.next(class)
	if cause := s.marker(index); cause != "" {
		return cause
	}
	moved := (ordinal == 0) != (index == 0)
	flipped := other != (s.l.flags[index]&blockOtherListMarker != 0)
	if !moved && !flipped {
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
		s.sources[0] = append(s.sources[0], s.l.schemaContext().manifest.sourceLabelsAt(before, ordinal == 0)...)
		s.sources[1] = append(s.sources[1], s.l.schemaContext().manifest.sourceLabelsAt(own, index == 0)...)
	}
	empty := class == blockEmptyParagraph
	s.totals.add(s.l.schemaContext().manifest.measureOneBlock(ordinal, written, before, s.keys), s.version.Blocks() == 1 || !empty, -1)
	s.totals.add(s.l.schemaContext().manifest.measureOneBlock(index, written, own, s.keys), s.l.writtenAt(index), 1)
	return ""
}

// marker moves l's list markers past block index and holds the flag the simulation gives it to
// the one l's render recorded: they differ only for a layout that is not this rendering's.
func (s *totalsSince) marker(index int) string {
	if s.after.next(s.l.flags[index]&blockMarkerClass) != (s.l.flags[index]&blockOtherListMarker != 0) {
		return causeNotSpliceable
	}
	return ""
}

// node is l's block index as written and as the tree held it.
func (s *totalsSince) node(index int) (written, source *Node, cause string) {
	block, err := s.read(index)
	if err != nil || block == nil || block.unfilled() {
		return nil, nil, causeBlockRefused
	}
	return asWritten(block), block, ""
}

// own is the bytes l's rendering holds for block index.
func (s *totalsSince) own(index int) string {
	return s.markdown[s.l.start(index):s.l.ends[index]]
}

// charge is the span cells block index's tables charged in l's render.
func (s *totalsSince) charge(index int) int {
	for _, held := range s.l.charges {
		if held.block == int32(index) {
			return int(held.cells)
		}
	}
	return 0
}

// writtenWith is the bytes of l's block index, written as written with other as its
// other-list-marker flag, at ordinal: the bytes the version holds for the block where its marker
// was the other one, since a kept block writes as it did but for that flag (Layout.writesItsBytes).
func (s *totalsSince) writtenWith(ordinal, index int, written, source *Node, other bool) (string, bool) {
	r := &renderer{
		manifest:        s.l.schemaContext().manifest,
		footnoteLabels:  s.l.footnotes.set,
		breakLineHTML:   htmlOnBreakLines(source, written),
		otherListMarker: other,
		bareEmptyCode:   s.l.bareEmptyCode,
		spanBudget:      maxSpanCells - s.l.spanCells + s.charge(index),
	}
	if ordinal > 0 {
		r.b.WriteString("\n\n")
	}
	start := r.b.Len()
	r.block(written, "")
	return string(r.b.Bytes()[start:]), r.err == nil
}

// labelsKept is the decline of a change that adds or removes a footnote label among the blocks it
// measured, or that touches one in a document whose labels fold, and "" otherwise.
func (s *totalsSince) labelsKept() string {
	for _, labels := range [][2][]string{s.labels, s.sources} {
		slices.Sort(labels[0])
		slices.Sort(labels[1])
		if !slices.Equal(labels[0], labels[1]) {
			return causeLabelChanged
		}
	}
	if (len(s.labels[0]) > 0 || len(s.sources[0]) > 0) && (s.l.folded || s.l.labelsFold) {
		return causeLabelChanged
	}
	return ""
}
