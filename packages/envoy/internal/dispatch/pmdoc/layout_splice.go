package pmdoc

import (
	"bytes"
	"math"
	"slices"
	"strings"
	"unsafe"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	causeNotSpliceable      = "the rendering is not one a splice continues"
	causeFewerThanTwoBlocks = "fewer than two blocks"
	causeRuleFirst          = "a rule first or becoming first"
	causeLabelChanged       = "a footnote label added or removed"
	causeSpansPastTheBudget = "table spans past their budget"
	causeBlankEmptyCode     = "a blank empty code block"
	causeBlockRefused       = "a block does not read, validate or render"
	causeFirstBlockChanged  = "the document's first block changed"
	causeReadsAsOthers      = "a block that reads as none or several"
)

// Splice renders changed blocks and returns the whole render's markdown, offsets and layout.
// A false answer requires the caller to render the document whole.
//
// read answers a block of the document after the edit, and was one of the rendered document, each
// by its index there. Splice asks was for each changed table, and copies the lines of the rows that
// the edit left alone. A caller that has no tree of the rendered document gives nil, and each
// changed table is then rendered whole.
//
// A kept block stays as the block schema of the rendering wrote it, so a caller that wants the
// served one's text compares the two.
func (l *Layout) Splice(markdown string, offsets []BlockOffset, runs []BlockRun, read, was func(int) (*Node, error)) (string, []BlockOffset, *Layout, bool) {
	result, positions, next, ok, _, _ := l.spliceRendering(markdown, offsets, runs, read, was, false)
	return result, positions, next, ok
}

// AgentSplice declines documents whose contextual verbatim reading is not block-local. It renders
// whole a changed table for which was answers nil, where Splice declines.
// It also returns the decline cause and kept blocks rendered again.
func (l *Layout) AgentSplice(markdown string, offsets []BlockOffset, runs []BlockRun, read, was func(int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int) {
	return l.spliceRendering(markdown, offsets, runs, read, was, true)
}

func (l *Layout) spliceRendering(markdown string, offsets []BlockOffset, runs []BlockRun, read, was func(int) (*Node, error), agent bool) (string, []BlockOffset, *Layout, bool, string, []int) {
	if agent && l != nil {
		if cause := l.flaggedCause(); cause != "" {
			return "", nil, nil, false, cause, nil
		}
		if l.folded {
			return "", nil, nil, false, causeLabelChanged, nil
		}
	}
	if l != nil && keepsEvery(runs, len(l.ends)) {
		return markdown, offsets, l, true, "", nil
	}
	spliced, err := l.splice(markdown, offsets, runs, read, was, agent)
	if err != nil || spliced == nil {
		return "", nil, nil, false, causeBlockRefused, nil
	}
	if spliced.cause != "" {
		return "", nil, nil, false, spliced.cause, nil
	}
	return spliced.markdown, spliced.offsets, spliced.layout, true, "", spliced.rendered
}

func keepsEvery(runs []BlockRun, blocks int) bool {
	for _, run := range runs {
		if run.Edit != BlockKept || run.Blocks <= 0 || run.Blocks > blocks {
			return false
		}
		blocks -= run.Blocks
	}
	return blocks == 0
}

func newBlocks(runs []BlockRun, old int) (blocks int, ok bool) {
	for _, run := range runs {
		if run.Blocks <= 0 || run.Blocks > math.MaxInt32-blocks {
			return 0, false
		}
		switch run.Edit {
		case BlockKept, BlockChanged, BlockDeleted:
			if run.Blocks > old {
				return 0, false
			}
			old -= run.Blocks
			if run.Edit != BlockDeleted {
				blocks += run.Blocks
			}
		case BlockInserted:
			blocks += run.Blocks
		default:
			return 0, false
		}
	}
	return blocks, old == 0
}

type splicedRendering struct {
	markdown string
	offsets  []BlockOffset
	layout   *Layout
	rendered []int
	cause    string
}

type touchedBlock struct {
	node, written *Node
	labels        []string
}

type blockMarked struct {
	block int32
	node  *Node
}

type movedFirstBlock struct {
	index int
	flags blockFlags
}

type spliceChange struct {
	labelsKept     bool
	sourcesChanged bool
	labels         []string
	touched        []touchedBlock
	moved          []movedFirstBlock
}

func (l *Layout) splice(markdown string, offsets []BlockOffset, runs []BlockRun, read, was func(int) (*Node, error), agent bool) (spliced *splicedRendering, err error) {
	defer recoverPanic(&spliced, &err, "splicing a document's blocks")
	decline := func(cause string) (*splicedRendering, error) {
		return &splicedRendering{cause: cause}, nil
	}
	if l == nil || read == nil || len(l.ends) == 0 || len(markdown) != int(l.ends[len(l.ends)-1])+1 {
		return decline(causeNotSpliceable)
	}
	if !l.incremental {
		cause := l.wholeCause
		if cause == "" {
			cause = causeNotSpliceable
		}
		return decline(cause)
	}
	blocks, ok := newBlocks(runs, len(l.ends))
	if !ok {
		return decline(causeNotSpliceable)
	}
	if blocks < 2 {
		return decline(causeFewerThanTwoBlocks)
	}
	if agent && l.readsAsOthers() {
		return decline(causeReadsAsOthers)
	}
	change, cause := l.readChange(markdown, runs, read)
	if cause != "" {
		return decline(cause)
	}
	footnotes := l.footnotes
	if !change.labelsKept {
		footnotes.set = footnoteLabelsOf(change.labels)
	}
	next := newLayout(blocks)
	keptCells := l.keptSpanCells(runs)
	next.records.schema = l.Schema()
	if l.records != nil {
		next.records.rootEmpty, next.records.readAlone, next.records.bareEmptyCode = l.records.rootEmpty, l.records.readAlone, l.records.bareEmptyCode
	}
	next.spanCells, next.footnotes = keptCells, footnotes
	keepIndexes := blocksKeepTheirIndexes(runs)
	keptLabels := change.labelsKept && keepIndexes
	if keptLabels {
		next.labels = l.labels
	} else if len(l.labels) > 0 {
		next.labels = make([]blockLabels, 0, len(l.labels))
	}
	if keepIndexes {
		next.sources = l.sources
	}
	s := &splicer{
		l: l, markdown: markdown, offsets: offsets, read: read, was: was, next: next,
		r:       &renderer{footnoteLabels: footnotes.set, spanBudget: maxSpanCells - keptCells},
		touched: change.touched, moved: change.moved, agent: agent,
		keptLabels: keptLabels, keptSources: keepIndexes, pending: -1, census: l.spliceCensus(runs),
	}
	slack := min(len(markdown)/16, max(2048, len(change.touched)*2048))
	s.r.b.Grow(len(markdown) + slack)
	if len(offsets) > 0 {
		offsetSlack := min(len(offsets)/16, max(16, len(change.touched)*16))
		s.r.blockOffsets = make([]BlockOffset, 0, len(offsets)+offsetSlack)
	}
	old := 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			ok = s.keep(old, old+run.Blocks)
			old += run.Blocks
		case BlockDeleted:
			_, ok = s.takeOffsets(old, old+run.Blocks)
			old += run.Blocks
		case BlockChanged:
			for at := 0; ok && at < run.Blocks; at++ {
				ok = s.render(s.takeTouched(), old)
				old++
			}
		case BlockInserted:
			for at := 0; ok && at < run.Blocks; at++ {
				ok = s.render(s.takeTouched(), -1)
			}
		}
		if !ok {
			if s.cause == "" {
				s.cause = causeNotSpliceable
			}
			return decline(s.cause)
		}
	}
	if s.pending >= 0 && s.pendingOld+1 < len(l.ends) {
		s.decide = append(s.decide, blockMarked{block: int32(s.pending)})
	}
	for _, marked := range s.decide {
		node := marked.node
		if node == nil {
			block, err := read(int(marked.block))
			if err != nil || block == nil {
				return decline(causeBlockRefused)
			}
			node = asWritten(block)
		}
		next.flags[marked.block] &^= blockReadsOtherwise
		if next.declinesAt(node, s.r.b.Bytes(), int(marked.block), footnotes.keys) {
			next.flags[marked.block] |= flagOfCause(VerbatimTextCause(node, marked.block == 0))
		}
	}
	if change.sourcesChanged || s.sourcesChanged {
		if s.keptSources {
			next.sources = s.rebuiltSources()
		}
		sources := next.SourceLabels()
		if !sameLabels(l.SourceLabels(), sources) {
			return decline(causeLabelChanged)
		}
		next.footnotes.keys = keyFootnoteSources(sources)
	}
	if cause := next.flaggedCause(); agent && cause != "" {
		return decline(cause)
	}
	s.r.b.WriteByte('\n')
	if len(s.offsets) > 0 || uint64(s.r.b.Len()) > math.MaxUint32 {
		return decline(causeNotSpliceable)
	}
	answered := s.r.blockOffsets
	if len(answered) == 0 {
		answered = nil
	}
	next.compactStructure()
	s.census.finish(l, next)
	written := s.r.b.Bytes()
	if cap(written) > 2*len(written) {
		written = bytes.Clone(written)
	}
	rendered := unsafe.String(unsafe.SliceData(written), len(written))
	l.carryMeasurements(next, markdown, rendered, runs, read, s.rendered)
	if agent && next.readsAsOthers() {
		return decline(causeReadsAsOthers)
	}
	return &splicedRendering{
		markdown: rendered,
		offsets:  answered, layout: next, rendered: s.rendered,
	}, nil
}

func (l *Layout) readChange(markdown string, runs []BlockRun, read func(int) (*Node, error)) (spliceChange, string) {
	change := spliceChange{labelsKept: true}
	old, index := 0, 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			if (old == 0) != (index == 0) {
				moved, cause := l.movedFlags(markdown, read, old, index)
				if cause != "" {
					return spliceChange{}, cause
				}
				change.moved = append(change.moved, moved)
			}
			old, index = old+run.Blocks, index+run.Blocks
		case BlockChanged, BlockInserted:
			for range run.Blocks {
				node, err := read(index)
				if err != nil || node == nil {
					return spliceChange{}, causeBlockRefused
				}
				written := asWritten(node)
				labels := FootnoteDefinitionLabels(written)
				change.touched = append(change.touched, touchedBlock{node: node, written: written, labels: labels})
				change.labelsKept = change.labelsKept && len(labels) == 0
				index++
			}
			if run.Edit == BlockChanged {
				change.labelsKept = change.labelsKept && !l.definesLabels(old, old+run.Blocks)
				old += run.Blocks
			}
		case BlockDeleted:
			change.sourcesChanged = change.sourcesChanged || l.definesSources(old, old+run.Blocks)
			change.labelsKept = change.labelsKept && !l.definesLabels(old, old+run.Blocks)
			old += run.Blocks
		}
	}
	if !change.labelsKept {
		change.labels = l.spliceLabels(runs, change.touched)
		if !sameLabels(l.FootnoteLabels(), change.labels) {
			return spliceChange{}, causeLabelChanged
		}
	}
	return change, ""
}

func (l *Layout) movedFlags(markdown string, read func(int) (*Node, error), old, index int) (movedFirstBlock, string) {
	block, err := read(index)
	if err != nil || block == nil {
		return movedFirstBlock{}, causeBlockRefused
	}
	if index == 0 && block.Type == "hr" {
		return movedFirstBlock{}, causeRuleFirst
	}
	written := asWritten(block)
	if index == 0 && written.Type == "frontmatter" && !closedFrontMatter(written) {
		return movedFirstBlock{}, verbatimTextCause
	}
	if !slices.Equal(sourceLabelsAt(markdown[l.start(old):l.ends[old]], index == 0), l.sourcesOf(old)) {
		return movedFirstBlock{}, causeLabelChanged
	}
	flags := l.flags[old]
	if written.Type == "frontmatter" {
		flags &^= blockVerbatimText
		if VerbatimTextCause(written, index == 0) != "" {
			flags |= blockVerbatimText
		}
	}
	return movedFirstBlock{index: index, flags: flags}, ""
}

func (l *Layout) keptSpanCells(runs []BlockRun) int {
	cells, old, at := 0, 0, 0
	for _, run := range runs {
		if run.Edit == BlockInserted {
			continue
		}
		old += run.Blocks
		for at < len(l.charges) && int(l.charges[at].block) < old {
			if run.Edit == BlockKept {
				cells += int(l.charges[at].cells)
			}
			at++
		}
	}
	return cells
}

func (l *Layout) leadingMarkMoves(markdown string, old, index int) bool {
	if (old == 0) == (index == 0) {
		return false
	}
	mark := text.ByteOrderMark
	if old == 0 {
		mark = leadingMarkReference
	}
	return strings.HasPrefix(markdown[l.start(old):], mark)
}

func blocksKeepTheirIndexes(runs []BlockRun) bool {
	for _, run := range runs {
		if run.Edit != BlockKept && run.Edit != BlockChanged {
			return false
		}
	}
	return true
}
