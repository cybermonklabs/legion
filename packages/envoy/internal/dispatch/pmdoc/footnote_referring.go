package pmdoc

import (
	"slices"
	"strings"
)

// An edit's markdown is parsed as a document of its own, which holds none of the footnote
// definitions of the document it is written into, so a `[^label]` in it read as text and was
// stored escaped, `\[^label]`, though the document, or the same batch, defined that label
// (dispatch://INFRA-1134, INFRA-4345 R5). ParseFragmentReferring and ParseInlineReferring parse
// that markdown with a definition for each such label written after it, which the parse then
// drops, so the reference is read as one and refers to the document's own definition. A label no
// definition outside the markdown names stays as the markdown alone reads it: a text main already
// stores is not refused.

// DefinedFootnoteLabels is every footnote label markdown defines, each once, in order: the labels
// of the footnote definitions its own parse holds, which are the labels an edit's insert or
// replacement defines and the batch's other operations may refer to. A `[^label]:` line the
// parser reads as no definition - in a fenced or an indented code block - defines nothing, where a
// match of the line alone counted it, and a reference to it was written as a footnote reference
// that no definition of the document answers (INFRA-4345 R5).
//
// The parse reads a front-matter block opening the markdown as front matter, as markdown written
// where the document begins is read: of the two ways to be wrong where the markdown lands
// elsewhere, a label missed leaves a reference to it the text main stores, and the other would
// write a reference with no definition. Markdown the parse refuses defines nothing: the write that
// sends it is refused, or reads it as text.
func DefinedFootnoteLabels(markdown string) []string {
	if !strings.Contains(markdown, "[^") {
		return nil
	}
	doc, err := parseMarkdown(blockReader, LineFeeds(markdown), fromStart, keepLeadingMark, true, "", NewWriteBudget(), nil)
	if err != nil {
		return nil
	}
	return FootnoteLabelsOf(doc)
}

// FootnoteLabelsOf is every footnote label tree defines, each once, in document order.
func FootnoteLabelsOf(tree *Node) []string {
	var labels []string
	Walk(tree, func(node *Node) bool {
		if node.Type == "footnote_definition" {
			if label, ok := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Get(); ok && !slices.Contains(labels, label) {
				labels = append(labels, label)
			}
		}
		return true
	})
	return labels
}

// referredLabels is each of labels, the labels defined outside markdown, that markdown writes a
// reference to, compared as the parser compares labels (FootnoteLabelKey), and does not define
// itself. What markdown defines takes a parse of it (DefinedFootnoteLabels), made only once some
// label is referred to.
func referredLabels(markdown string, labels []string) []string {
	if len(labels) == 0 || !strings.Contains(markdown, "[^") {
		return nil
	}
	key := FootnoteLabelKey(markdown)
	var referred []string
	for _, label := range labels {
		if strings.Contains(key, FootnoteLabelKey("[^"+label+"]")) {
			referred = append(referred, label)
		}
	}
	if len(referred) == 0 {
		return nil
	}
	own := DefinedFootnoteLabels(markdown)
	return slices.DeleteFunc(referred, func(label string) bool { return slices.Contains(own, label) })
}

// ParseFragmentReferring is ParseFragmentHolding of markdown written into live in which a reference
// to one of labels, the footnote labels the document or its batch defines outside markdown, is read
// as a reference (parseReferring).
func ParseFragmentReferring(markdown string, opensDocument bool, labels []string, budget *WriteBudget, live *Node) (*Node, error) {
	return parseReferring(markdown, labels, func(markdown string) (*Node, error) {
		return ParseFragmentHolding(markdown, opensDocument, budget, live)
	})
}

// ParseFragmentIntoReferring is ParseFragmentInto of markdown written inside a block of type parent
// of live in which a reference to one of labels is read as a reference (parseReferring), as
// ParseFragmentReferring reads one written between blocks: an insert into a block is an insert,
// whose `[^label]` refers to the document's definition as any insert's does (INFRA-4345 R5).
func ParseFragmentIntoReferring(markdown, parent string, labels []string, budget *WriteBudget, live *Node) (*Node, error) {
	return parseReferring(markdown, labels, func(markdown string) (*Node, error) {
		return ParseFragmentInto(markdown, parent, budget, live)
	})
}

// parseReferring is markdown as parse reads it with a stand-in definition written after it for
// each of labels, the footnote labels the document or its batch defines outside markdown, that
// markdown refers to (WithStandInDefinitions), so each such reference is read as one. The
// stand-ins are dropped from the tree it answers (withoutStandIns). Where they do not come back as
// definitions of their own at its end - markdown that leaves a fence or a container open takes
// them in - the markdown is parsed alone.
func parseReferring(markdown string, labels []string, parse func(markdown string) (*Node, error)) (*Node, error) {
	referred := referredLabels(markdown, labels)
	if len(referred) == 0 {
		return parse(markdown)
	}
	if doc, err := parse(WithStandInDefinitions(markdown, referred)); err == nil {
		if kept, ok := withoutStandIns(doc, referred); ok {
			return kept, nil
		}
	}
	return parse(markdown)
}

// withoutStandIns is doc, a parse of markdown with the stand-in definitions of referred after it
// (WithStandInDefinitions), without those definitions, and whether each came back as a definition
// of its own after something of markdown's. A stand-in is a definition of one of referred holding
// standInDefinitionText. No definition the writer sent is one: referred holds no label markdown
// defines (referredLabels), and a stand-in after markdown changes none of its blocks but an open
// one, which then takes the stand-in in.
func withoutStandIns(doc *Node, referred []string) (*Node, bool) {
	kept := slices.DeleteFunc(slices.Clone(doc.Children), func(node *Node) bool {
		return node.Type == "footnote_definition" &&
			slices.Contains(referred, attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value()) &&
			TextContent(node) == standInDefinitionText
	})
	if len(doc.Children)-len(kept) != len(referred) || len(kept) == 0 {
		return nil, false
	}
	doc.Children = kept
	return doc, true
}

// ParseInlineReferring is ParseInline of markdown in which a reference to one of labels, the
// footnote labels the document or its batch defines outside markdown, is read as a reference. The
// markdown is held to ParseInline's refusals and budget first; the references are then read with a
// definition for each label after it (parseInlineWithDefinitions), as the renderer reads a run it
// wrote back.
func ParseInlineReferring(markdown string, labels []string, budget *WriteBudget) ([]*Node, error) {
	nodes, err := ParseInline(markdown, budget)
	if err != nil || strings.ContainsRune(markdown, 0) {
		return nodes, err
	}
	referred := referredLabels(markdown, labels)
	if len(referred) == 0 {
		return nodes, nil
	}
	referring, _, err := parseInlineWithDefinitions(markdown, referred, inlineMarkdown)
	if err != nil {
		return nodes, nil
	}
	return referring, nil
}
