package pmdoc

import "slices"

// The footnote labels a layout keeps of its document's blocks: as their nodes name them
// (Layout.labels) and as their own parses spell them (Layout.sources), the set and keys the readers
// of its blocks take from them (layoutFootnotes), and what a splice reads of them to hold the label
// set (G4).

// definesLabels reports whether any of old blocks [from, to) holds a footnote definition, whose
// labels the layout keeps for it (blockHoldsFootnoteDefinition, Layout.recordStructure): the blocks the
// change leaves behind, whose labels the new document keeps only where the change keeps them.
func (l *Layout) definesLabels(from, to int) bool {
	for _, flags := range l.flags[from:to] {
		if flags&blockHoldsFootnoteDefinition != 0 {
			return true
		}
	}
	return false
}

// spliceLabels is the footnote labels the document defines after the change runs makes, in
// document order: a kept block's as the layout keeps them, and a changed or inserted block's as
// readChange read them off that block (touched, in document order). Only a change that renders
// or leaves behind a definition is read for them (spliceChange.labelsKept).
func (l *Layout) spliceLabels(runs []BlockRun, touched []touchedBlock) []string {
	var labels []string
	old, at, took := 0, 0, 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			for block := range run.Blocks {
				var kept []string
				if kept, at = l.labelsFrom(at, old+block); len(kept) > 0 {
					labels = append(labels, kept...)
				}
			}
			old += run.Blocks
		case BlockChanged, BlockInserted:
			for range run.Blocks {
				labels = append(labels, touched[took].labels...)
				took++
			}
			if run.Edit == BlockChanged {
				old += run.Blocks
			}
		case BlockDeleted:
			old += run.Blocks
		}
	}
	return labels
}

// labelsFrom is the footnote labels old block index defines, as the render that wrote it recorded
// them, and the place in l.labels to read the next block's from: the labels are kept in block
// order and readChange reads them in that order, so each is found in one step.
func (l *Layout) labelsFrom(at, index int) ([]string, int) {
	for at < len(l.labels) && l.labels[at].block < int32(index) {
		at++
	}
	if at < len(l.labels) && l.labels[at].block == int32(index) {
		return l.labels[at].labels, at
	}
	return nil, at
}

// sameLabels reports whether a document defines the same set of footnote labels before and after
// a change, in any order and however many blocks define each: the escapes every block writes read
// the labels as a set (footnoteLabelSet), and every block's parse reads its calls against their
// keys (FootnoteLabelKeys), so a change that leaves the set alone - one that adds or removes a
// definition repeating a label another block defines among them - writes what a whole render
// writes.
func sameLabels(before, after []string) bool {
	if slices.Equal(before, after) {
		return true
	}
	ours, theirs := slices.Clone(before), slices.Clone(after)
	slices.Sort(ours)
	slices.Sort(theirs)
	return slices.Equal(slices.Compact(ours), slices.Compact(theirs))
}

// footnoteLabelsOf is the label set a render of a document defining labels writes with, from the
// labels alone: what definedFootnoteLabels reads from that document's definitions.
func footnoteLabelsOf(labels []string) footnoteLabelSet {
	set := newFootnoteLabelSet()
	for _, label := range labels {
		set.add(label)
	}
	return set
}

// layoutFootnotes is a document's footnote labels as the readers of its blocks take them: the
// set a render of one of them escapes against (footnoteLabelSet) and the keys a parse of one of
// them reads its calls against (FootnoteLabelKeys), each built once for the document, where the
// render or the splice that recorded the layout had the labels in hand. made says they were
// built: a layout no render handed them to builds them on demand and keeps neither, since a
// Layout is never modified once made.
type layoutFootnotes struct {
	set  footnoteLabelSet
	keys FootnoteLabelKeys
	made bool
}

// footnotesOf is the set of a document defining labels, in document order, which its blocks'
// renders escape against, and keys, the keys of the labels its blocks' parses define.
func footnotesOf(labels []string, keys FootnoteLabelKeys) layoutFootnotes {
	return layoutFootnotes{set: footnoteLabelsOf(labels), keys: keys, made: true}
}

// footnoteKeys is the keys of the footnote labels l's document's blocks define as their own
// parses spell them (keyFootnoteSources of SourceLabels), which a parse of one of its blocks reads
// that block's calls against: made once for the document, so a write that reads several of its
// blocks keys the labels no second time.
func (l *Layout) footnoteKeys() FootnoteLabelKeys {
	if l != nil && l.footnotes.made {
		return l.footnotes.keys
	}
	return keyFootnoteSources(l.SourceLabels())
}

// sourcesOf is the labels top-level block index of l's document defines as its parse spells them
// (Layout.sources), none for an index of no block, such as -1 for a block a splice inserts.
func (l *Layout) sourcesOf(index int) []string {
	at, found := slices.BinarySearchFunc(l.sources, int32(index), func(held blockLabels, block int32) int {
		return int(held.block - block)
	})
	if !found {
		return nil
	}
	return l.sources[at].labels
}

// definesSources reports whether any of old blocks [from, to) defines a label by its parse
// (Layout.sources): the blocks a change deletes, whose records the new layout no longer holds.
func (l *Layout) definesSources(from, to int) bool {
	at, _ := slices.BinarySearchFunc(l.sources, int32(from), func(held blockLabels, block int32) int {
		return int(held.block - block)
	})
	return at < len(l.sources) && int(l.sources[at].block) < to
}

// SourceLabels is every footnote label the blocks of l's document define as their own parses at
// their places spell them (sourceLabelsAt), each once and in document order: the labels every
// block's parse reads its calls against (Layout.footnoteKeys).
func (l *Layout) SourceLabels() []string {
	if l == nil {
		return nil
	}
	var labels []string
	for _, block := range l.sources {
		labels = appendUnheldLabels(labels, block.labels)
	}
	return labels
}

// FootnoteLabels is every footnote label the document l was recorded with defines, in document
// order, as FootnoteDefinitionLabels gives them: what a block's own parse reads its calls
// against, kept from the render that wrote each block that defines one, so no definition
// block is read again. A document that defines none answers none.
func (l *Layout) FootnoteLabels() []string {
	if l == nil || len(l.labels) == 0 {
		return nil
	}
	if len(l.labels) == 1 {
		return l.labels[0].labels
	}
	labels := make([]string, 0, len(l.labels))
	for _, block := range l.labels {
		labels = append(labels, block.labels...)
	}
	return labels
}
