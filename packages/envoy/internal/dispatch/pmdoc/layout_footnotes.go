package pmdoc

import (
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"

	"github.com/sjawhar/envoy/internal/dispatch/text"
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
	l.labels, l.sources = exactLabelRecords(l.labels), exactLabelRecords(l.sources)
	if len(l.charges) != cap(l.charges) {
		exact := make([]blockCharge, len(l.charges))
		copy(exact, l.charges)
		l.charges = exact
	}
	if len(l.marked) != cap(l.marked) {
		exact := make([]int32, len(l.marked))
		copy(exact, l.marked)
		l.marked = exact
	}
}

type layoutFootnotes struct {
	set  footnoteLabelSet
	keys FootnoteLabelKeys
}

// FootnoteLabels returns the node labels recorded for the document, in block order.
// The returned labels belong to the immutable layout.
func (l *Layout) FootnoteLabels() []string {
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

// SourceLabels returns the labels as the rendering's definition bytes spell them.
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

func (l *Layout) footnoteKeys() FootnoteLabelKeys {
	if l == nil {
		return FootnoteLabelKeys{}
	}
	return l.footnotes.keys
}

func footnoteLabelsOf(labels []string) footnoteLabelSet {
	set := newFootnoteLabelSet()
	for _, label := range labels {
		set.add(label)
	}
	return set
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

func foldedLabels(labels []string) bool {
	if len(labels) < 2 {
		return false
	}
	held := make(map[string]string, len(labels))
	for _, label := range labels {
		key := FootnoteLabelKey(label)
		if spelling, seen := held[key]; seen && spelling != label {
			return true
		}
		held[key] = label
	}
	return false
}

func appendUnheldLabels(labels, more []string) []string {
	for _, label := range more {
		if !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
	}
	return labels
}

func sourceFootnoteLabels(root ast.Node) []string {
	var labels []string
	var walk func(ast.Node)
	walk = func(node ast.Node) {
		if definition, ok := node.(*extensionast.Footnote); ok {
			if label := string(definition.Ref); !slices.Contains(labels, label) {
				labels = append(labels, label)
			}
		}
		for child := node.FirstChild(); child != nil; child = child.NextSibling() {
			walk(child)
		}
	}
	walk(root)
	return labels
}

func sourceLabelsAt(markdown string, first bool) []string {
	if !strings.Contains(markdown, "[^") || !strings.Contains(markdown, "]:") {
		return nil
	}
	if first {
		markdown, _ = text.WithoutLeadingMark(markdown)
	}
	source := []byte(nulAsReplacement(markdown))
	unclosed := false
	if first {
		var rest int
		_, rest, unclosed = parseFrontmatterBlock(source)
		source = source[rest:]
	}
	root, err := blockReader.parse(source, unclosed, readBackBudget(), fromStart)
	if err != nil {
		return nil
	}
	return sourceFootnoteLabels(root)
}

func blockStandIns(markdown string, keys FootnoteLabelKeys) string {
	return standInDefinitions(keys.Written(markdown))
}

func standInDefinitions(labels []string) string {
	if len(labels) == 0 {
		return ""
	}
	size := 0
	for _, label := range labels {
		size += len("\n\n[^]: x") + len(label)
	}
	var out strings.Builder
	out.Grow(size)
	for _, label := range labels {
		out.WriteString("\n\n[^")
		out.WriteString(label)
		out.WriteString("]: x")
	}
	return out.String()
}

func (l *Layout) sourcesOf(index int) []string {
	at, found := slices.BinarySearchFunc(l.sources, int32(index), func(record blockLabels, index int32) int {
		return int(record.block - index)
	})
	if found {
		return l.sources[at].labels
	}
	return nil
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

func (l *Layout) definesSources(from, to int) bool {
	at, _ := slices.BinarySearchFunc(l.sources, int32(from), func(held blockLabels, block int32) int {
		return int(held.block - block)
	})
	return at < len(l.sources) && int(l.sources[at].block) < to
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
