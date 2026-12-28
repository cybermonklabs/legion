package pmdoc

import (
	"slices"
	"strings"
)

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

func ParseFragmentReferring(markdown string, opensDocument bool, labels []string, budget *WriteBudget, live *Node) (*Node, error) {
	return parseReferring(markdown, labels, budget, func(markdown string, budget *WriteBudget) (*Node, error) {
		return ParseFragmentHolding(markdown, opensDocument, budget, live)
	})
}

func ParseFragmentIntoReferring(markdown, parent string, labels []string, budget *WriteBudget, live *Node) (*Node, error) {
	return parseReferring(markdown, labels, budget, func(markdown string, budget *WriteBudget) (*Node, error) {
		return ParseFragmentInto(markdown, parent, budget, live)
	})
}

func ParseFragmentAsBaseReferring(markdown string, opensDocument bool, labels []string) (*Node, error) {
	return parseReferring(markdown, labels, nil, func(markdown string, _ *WriteBudget) (*Node, error) {
		return ParseFragmentAsBase(markdown, opensDocument)
	})
}

func ParseFragmentIntoAsBaseReferring(markdown, parent string, labels []string) (*Node, error) {
	return parseReferring(markdown, labels, nil, func(markdown string, _ *WriteBudget) (*Node, error) {
		return ParseFragmentIntoAsBase(markdown, parent)
	})
}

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

func sameButReferences(plain, referring []*Node) bool {
	return referenceText(plain) == referenceText(referring)
}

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

func ParseInlineReferring(markdown string, labels []string, budget *WriteBudget) ([]*Node, error) {
	nodes, err := ParseInline(markdown, budget)
	return inlineReferring(markdown, labels, nodes, err, inlineMarkdown)
}

func ParseInlineAsBaseReferring(markdown string, labels []string) ([]*Node, error) {
	nodes, err := ParseInlineAsBase(markdown)
	reader := inlineMarkdown
	reader.baseEmails = true
	return inlineReferring(markdown, labels, nodes, err, reader)
}

func inlineReferring(markdown string, labels []string, nodes []*Node, err error, reader inlineReader) ([]*Node, error) {
	if err != nil || strings.ContainsRune(markdown, 0) {
		return nodes, err
	}
	referred := referredLabels(markdown, labels)
	if len(referred) == 0 {
		return nodes, nil
	}
	referring, _, _, err := parseInlineWithDefinitions(markdown, referred, reader)
	if err != nil || !sameButReferences(nodes, referring) {
		return nodes, nil
	}
	return referring, nil
}
