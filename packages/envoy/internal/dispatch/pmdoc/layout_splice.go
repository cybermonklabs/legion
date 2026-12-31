package pmdoc

import (
	"bytes"
	"math"
	"strings"
	"unsafe"

	"github.com/sjawhar/envoy/internal/dispatch/text"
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
	if l != nil && keepsEvery(runs, len(l.ends)) {
		return markdown, offsets, l, true
	}
	spliced, err := l.splice(markdown, offsets, runs, read, was)
	if err != nil || spliced == nil {
		return "", nil, nil, false
	}
	return spliced.markdown, spliced.offsets, spliced.layout, true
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
}

type touchedBlock struct {
	node, written *Node
	labels        []string
}

type spliceChange struct {
	labelsKept bool
	labels     []string
	touched    []touchedBlock
}

func (l *Layout) splice(markdown string, offsets []BlockOffset, runs []BlockRun, read, was func(int) (*Node, error)) (spliced *splicedRendering, err error) {
	defer recoverPanic(&spliced, &err, "splicing a document's blocks")
	if l == nil || !l.incremental || read == nil || len(l.ends) == 0 || len(markdown) != int(l.ends[len(l.ends)-1])+1 {
		return nil, nil
	}
	blocks, ok := newBlocks(runs, len(l.ends))
	if !ok || blocks < 2 {
		return nil, nil
	}
	change, ok := l.readChange(runs, read)
	if !ok {
		return nil, nil
	}
	footnotes := l.footnotes
	if !change.labelsKept {
		footnotes = footnoteLabelsOf(change.labels)
	}
	next := newLayout(blocks)
	keptCells := l.keptSpanCells(runs)
	next.footnotes = footnotes
	keptLabels := change.labelsKept && blocksKeepTheirIndexes(runs)
	if keptLabels {
		next.labels = l.labels
	} else if len(l.labels) > 0 {
		next.labels = make([]blockLabels, 0, len(l.labels))
	}
	s := &splicer{
		l: l, markdown: markdown, offsets: offsets, read: read, was: was, next: next,
		r:       &renderer{footnoteLabels: footnotes, spanBudget: maxSpanCells - keptCells},
		touched: change.touched, keptLabels: keptLabels,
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
			return nil, nil
		}
	}
	s.r.b.WriteByte('\n')
	if len(s.offsets) > 0 || uint64(s.r.b.Len()) > math.MaxUint32 {
		return nil, nil
	}
	answered := s.r.blockOffsets
	if len(answered) == 0 {
		answered = nil
	}
	next.compactStructure()
	written := s.r.b.Bytes()
	if next.flags[0]&blockHorizontalRule != 0 {
		copy(written, "***")
	}
	if cap(written) > 2*len(written) {
		written = bytes.Clone(written)
	}
	return &splicedRendering{
		markdown: unsafe.String(unsafe.SliceData(written), len(written)),
		offsets:  answered, layout: next,
	}, nil
}

func (l *Layout) readChange(runs []BlockRun, read func(int) (*Node, error)) (spliceChange, bool) {
	change := spliceChange{labelsKept: true}
	var opening [2]blockFlags
	old, index := 0, 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			if index == 0 && old != 0 {
				first, err := read(0)
				if err != nil || first == nil {
					return spliceChange{}, false
				}
			}
			if index < len(opening) {
				copy(opening[index:], l.flags[old:old+run.Blocks])
			}
			old, index = old+run.Blocks, index+run.Blocks
		case BlockChanged, BlockInserted:
			for range run.Blocks {
				node, err := read(index)
				if err != nil || node == nil {
					return spliceChange{}, false
				}
				written := asWritten(node)
				if index < len(opening) && written.Type == "hr" {
					opening[index] = blockHorizontalRule
				}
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
			change.labelsKept = change.labelsKept && !l.definesLabels(old, old+run.Blocks)
			old += run.Blocks
		}
	}
	if !canSpliceOpening(opening[:min(index, len(opening))]) {
		return spliceChange{}, false
	}
	if !change.labelsKept {
		change.labels = l.spliceLabels(runs, change.touched)
		if !sameLabels(l.footnoteLabels(), change.labels) {
			return spliceChange{}, false
		}
	}
	return change, true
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
