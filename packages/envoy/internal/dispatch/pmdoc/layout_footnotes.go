package pmdoc

import (
	"slices"
	"strings"
)

type blockLabels struct {
	block  int32
	labels []string
}

func exactLabelRecords(labels []blockLabels) []blockLabels {
	if len(labels) == 0 {
		return nil
	}
	if len(labels) == cap(labels) {
		return labels
	}
	exact := make([]blockLabels, len(labels))
	copy(exact, labels)
	return exact
}

func (l *Layout) compactStructure() {
	l.labels = exactLabelRecords(l.labels)
	if len(l.charges) != cap(l.charges) {
		exact := make([]blockCharge, len(l.charges))
		copy(exact, l.charges)
		l.charges = exact
	}
}

func (l *Layout) footnoteLabels() []string {
	if l == nil {
		return nil
	}
	if len(l.labels) == 1 {
		return l.labels[0].labels
	}
	var labels []string
	for _, block := range l.labels {
		labels = append(labels, block.labels...)
	}
	return labels
}

func footnoteLabelsOf(labels []string) footnoteLabelSet {
	set := newFootnoteLabelSet()
	for _, label := range labels {
		set.add(label)
	}
	return set
}

type footnoteMarks struct {
	labels []string
	keys   FootnoteLabelKeys
	keyed  bool
}

func (m *footnoteMarks) beside(parts []changedPart, free int) (next []documentText, fits bool) {
	if free < 0 {
		return nil, false
	}
	next = make([]documentText, len(parts))
	for index, part := range parts {
		next[index] = part.next
		named := m.named(part)
		if len(named) == 0 {
			continue
		}
		named = labelsBut(named, FootnoteDefinitionLabels(part.next.doc))
		size, countable := standInDefinitionsSize("", named)
		if free -= size; free < 0 || !countable {
			return nil, false
		}
		next[index] = part.next.beside(named)
	}
	return next, true
}

func (m *footnoteMarks) named(part changedPart) []string {
	if len(m.labels) == 0 || !strings.Contains(part.old.markdown, "[^") && !strings.Contains(part.next.markdown, "[^") {
		return nil
	}
	if !m.keyed {
		m.keys, m.keyed = KeyFootnoteLabels(m.labels), true
	}
	return m.keys.Written(part.old.markdown, part.next.markdown)
}

func sameLabels(before, after []string) bool {
	if slices.Equal(before, after) {
		return true
	}
	ours, theirs := slices.Clone(before), slices.Clone(after)
	slices.Sort(ours)
	slices.Sort(theirs)
	return slices.Equal(slices.Compact(ours), slices.Compact(theirs))
}

func (l *Layout) labelsFrom(at, index int) ([]string, int) {
	for at < len(l.labels) && l.labels[at].block < int32(index) {
		at++
	}
	if at < len(l.labels) && l.labels[at].block == int32(index) {
		return l.labels[at].labels, at
	}
	return nil, at
}

func (l *Layout) definesLabels(from, to int) bool {
	return slices.ContainsFunc(l.flags[from:to], func(flags blockFlags) bool {
		return flags&blockHoldsFootnoteDefinition != 0
	})
}

func (l *Layout) spliceLabels(runs []BlockRun, touched []touchedBlock) []string {
	var labels []string
	old, at, took := 0, 0, 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept:
			for block := range run.Blocks {
				var kept []string
				kept, at = l.labelsFrom(at, old+block)
				labels = append(labels, kept...)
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
