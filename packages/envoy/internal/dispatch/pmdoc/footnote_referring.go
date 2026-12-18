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
	return parseReferring(markdown, labels, budget, func(markdown string, budget *WriteBudget) (*Node, error) {
		return ParseFragmentHolding(markdown, opensDocument, budget, live)
	})
}

// ParseFragmentIntoReferring is ParseFragmentInto of markdown written inside a block of type parent
// of live in which a reference to one of labels is read as a reference (parseReferring), as
// ParseFragmentReferring reads one written between blocks: an insert into a block is an insert,
// whose `[^label]` refers to the document's definition as any insert's does (INFRA-4345 R5).
func ParseFragmentIntoReferring(markdown, parent string, labels []string, budget *WriteBudget, live *Node) (*Node, error) {
	return parseReferring(markdown, labels, budget, func(markdown string, budget *WriteBudget) (*Node, error) {
		return ParseFragmentInto(markdown, parent, budget, live)
	})
}

// parseReferring is markdown as parse reads it on budget, or, where markdown refers to one of
// labels, the footnote labels the document or its batch defines outside markdown, as parse reads
// it with a stand-in definition of each such label after it (WithStandInDefinitions), so each such
// reference is read as one. That reading is taken only where its stand-ins come back as
// definitions of their own, which it drops (withoutStandIns), and it differs from markdown's own
// reading in nothing but `[^label]` text read as a reference (sameButReferences): a stand-in that
// an open fence or container takes in, a definition line that ends a paragraph, or a reference in
// an image's alt, which the alt drops, would store something the writer did not send. budget pays
// for one reading: the one taken.
func parseReferring(markdown string, labels []string, budget *WriteBudget, parse func(string, *WriteBudget) (*Node, error)) (*Node, error) {
	referred := referredLabels(markdown, labels)
	if len(referred) == 0 {
		return parse(markdown, budget)
	}
	var attempt *WriteBudget
	if budget != nil {
		before := *budget
		attempt = &before
	}
	plain, err := parse(markdown, budget)
	if err != nil {
		return plain, err
	}
	doc, err := parse(WithStandInDefinitions(markdown, referred), attempt)
	if err != nil {
		return plain, nil
	}
	kept, ok := withoutStandIns(doc, referred)
	if !ok || !sameButReferences(plain.Children, kept.Children) {
		return plain, nil
	}
	if budget != nil {
		*budget = *attempt
	}
	return kept, nil
}

// sameButReferences reports whether two readings of the same markdown, one with the stand-in
// definitions of the labels it refers to and one without, differ in nothing but a reference read
// where the other read its `[^label]` as text (referenceText).
func sameButReferences(plain, referring []*Node) bool {
	return referenceText(plain) == referenceText(referring)
}

// referenceText is nodes written as one string in which a footnote reference is the `[^label]` it
// was written as, a node other than text is its type around its children, with an image's alt,
// and marks count for nothing: a reference that leaves the span its text stood in, as a
// whole-document write moves it too, is no difference, and lost or added text, alt or structure is.
func referenceText(nodes []*Node) string {
	var out strings.Builder
	var write func(nodes []*Node)
	write = func(nodes []*Node) {
		for _, node := range nodes {
			switch node.Type {
			case "text":
				out.WriteString(node.Text)
			case "footnote_reference":
				out.WriteString("[^" + attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value() + "]")
			default:
				out.WriteString("<" + node.Type)
				if image, ok := node.Attrs.Core.(ImageAttrs); ok {
					out.WriteString(" " + image.Alt.Value())
				}
				out.WriteString(">")
				write(node.Children)
				out.WriteString("</>")
			}
		}
	}
	write(nodes)
	return out.String()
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
// wrote back. That reading is taken only where it differs from ParseInline's in nothing but
// `[^label]` text read as a reference (sameButReferences): it keeps its first paragraph alone, so a
// line of the markdown that opens with `[^label]:` would end the paragraph, and the text from it on
// would be lost.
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
	if err != nil || !sameButReferences(nodes, referring) {
		return nodes, nil
	}
	return referring, nil
}
