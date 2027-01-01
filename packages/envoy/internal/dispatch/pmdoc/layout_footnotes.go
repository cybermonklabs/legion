package pmdoc

import "slices"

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
	byKey  map[string]string
}

func (m *footnoteMarks) named(texts ...string) []string {
	if len(m.labels) == 0 {
		return nil
	}
	var named []string
	seen := map[string]bool{}
	for _, markdown := range texts {
		for _, key := range footnoteMarkKeys(markdown) {
			if m.byKey == nil {
				m.byKey = make(map[string]string, len(m.labels))
				for _, label := range m.labels {
					m.byKey[writtenLabelKey(label)] = label
				}
			}
			if label, defined := m.byKey[key]; defined && !seen[label] {
				seen[label] = true
				named = append(named, label)
			}
		}
	}
	return named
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
