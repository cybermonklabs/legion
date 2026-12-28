package docs

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

type lineWriter func(string) []*pmdoc.Node

func inlineWithCode(text string) []*pmdoc.Node {
	inline := inlineWithHardBreaks(text)
	withCode := make([]*pmdoc.Node, 0, len(inline))
	for _, node := range inline {
		if node.Type != "text" {
			withCode = append(withCode, node)
			continue
		}
		withCode = append(withCode, codeSpansOf(node.Text)...)
	}
	return withCode
}

func codeText(text string) string {
	return pmdoc.TextContent(&pmdoc.Node{Type: "paragraph", Children: inlineWithCode(text)})
}

func optionsRead(list *pmdoc.Node, options []model.AskOption) []model.AskOption {
	read := make([]model.AskOption, len(options))
	for index, merged := range mergeAskOptions(list, options, inlineWithCode) {
		if merged.whole {
			read[index] = optionOfItem(merged.held)
			continue
		}
		read[index] = model.AskOption{Label: codeText(options[index].Label), Description: codeText(options[index].Description)}
	}
	return normalizeAskOptions(read)
}

func codeSpansOf(line string) []*pmdoc.Node {
	var nodes []*pmdoc.Node
	text := func(value string) {
		if value = pmdoc.WithoutBacktickEscapes(value); value != "" {
			nodes = append(nodes, &pmdoc.Node{Type: "text", Text: value})
		}
	}
	start := 0
	for _, span := range pmdoc.CodeSpans(line) {
		opened := span[0]
		for line[opened] == '`' {
			opened++
		}
		code := line[opened : span[1]-(opened-span[0])]
		if pmdoc.CodeSpanPadded(code) {
			code = code[1 : len(code)-1]
		}
		text(line[start:span[0]])
		if code != "" {
			nodes = append(nodes, &pmdoc.Node{Type: "text", Text: code, Marks: []pmdoc.Mark{{Type: "inlineCode"}}})
		}
		start = span[1]
	}
	text(line[start:])
	return nodes
}
